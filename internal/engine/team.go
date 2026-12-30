package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/pairing"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/relayclient"
	"github.com/1450digital/portal/internal/vaultlog"
)

// Teams (SYNC-RULES.md §4, T1).
//
// A project belongs to the account that created it: its owner. The owner's
// machines can share it with other accounts, each a member with a role:
//
//   - admin: a writer who also manages the team and the project's rules
//     (T2): invites, removes and changes writers and readers, sets who
//     follows and who settles, and changes the key. Only the owner makes
//     or unmakes admins, and only the owner deletes or renames the project
//     or chooses which of its own machines read it.
//   - writer: shares changes to the shared values (`portal share`)
//   - reader: receives the shared values and keeps its own, can't share
//
// The member list is a file in the project's vault, membersPath, and only
// versions written by the owner's machines count (and, per A1, not by one
// of its followers). Every machine replays it in log order, so every
// machine agrees on who may write what at each point of the log:
//
//   - an entry by an account that is neither the owner nor a member at that
//     point makes the log invalid (the relay only stores entries from
//     accounts the owner listed, so only a lying relay can cause this);
//   - a member's write to a shared file counts only if the member is a
//     writer; a member never changes the project's own records (.portal/),
//     except its machines' values and the access list for its own machines.
//
// Edits on a team project go to each account's personal layer first
// (personal.go): they reach the team with `portal share`.

const membersPath = ".portal/members.json"

// Member roles.
const (
	RoleOwner  = "owner"
	RoleAdmin  = "admin"
	RoleWriter = pairing.RoleWriter
	RoleReader = pairing.RoleReader
)

// Member is another account a project is shared with.
type Member struct {
	Account string `json:"account"`
	Name    string `json:"name"`
	Role    string `json:"role"`
	// Service marks a team-owned machine (T2): a CI runner or shared agent
	// box with an account of its own, a reader that only injects. Any
	// admin removes it like a member.
	Service bool `json:"service,omitempty"`
	// Envs, for a service machine, are the environments it was invited to
	// (E1b): it reads those and development, and no other. Empty: like
	// any member.
	Envs []string `json:"envs,omitempty"`
	// Person, with Service and Envs, marks someone whose teams are limited
	// to those environments (PROTOCOL.md §5.9): clients from before teams
	// keep them out of the others as they do a service machine.
	Person bool `json:"person,omitempty"`
}

// Limited reports whether a member reads only Envs: a service machine, or
// a person whose teams are limited to them.
func (m Member) Limited() bool { return len(m.Envs) > 0 }

type memberList struct {
	// OwnerName is what the owner calls themself, for teammates' displays.
	OwnerName string   `json:"owner_name,omitempty"`
	Members   []Member `json:"members"`
}

type memberState struct {
	list memberList
	by   string
	at   time.Time
}

// OwnerAccount returns the account the vault belongs to.
func (v *Vault) OwnerAccount() string { return v.owner() }

// EverShared reports whether the project has been shared with a team.
func (v *Vault) EverShared() bool { return v.everShared() }

func (v *Vault) owner() string {
	if v.Owner != "" {
		return v.Owner
	}
	return v.e.Config.AccountID
}

// Members returns the accounts the project is shared with, as the log has
// them now.
func (v *Vault) Members() []Member {
	out := slices.Clone(v.mem.list.Members)
	for i := range out {
		out[i].Service = v.isService(&out[i])
	}
	return out
}

// OwnerName is what the project's owner calls themself ("" if unset).
func (v *Vault) OwnerName() string { return v.mem.list.OwnerName }

// Team reports whether the project is shared with another account.
func (v *Vault) Team() bool { return len(v.mem.list.Members) > 0 }

// Mine reports whether this machine's account owns the vault.
func (v *Vault) Mine() bool { return v.owner() == v.e.Config.AccountID }

// RoleOf returns an account's role in the project ("" for none).
func (v *Vault) RoleOf(account string) string {
	if account == v.owner() {
		return RoleOwner
	}
	for _, m := range v.mem.list.Members {
		if m.Account == account {
			return m.Role
		}
	}
	return ""
}

// MyRole is this machine's account's role.
func (v *Vault) MyRole() string { return v.RoleOf(v.e.Config.AccountID) }

// MayShare reports whether this account may change the shared values.
func (v *Vault) MayShare() bool {
	r := v.MyRole()
	return r == RoleOwner || r == RoleAdmin || r == RoleWriter
}

// manages reports whether account runs the team at this point of the log:
// the owner or an admin. Until the log shows this machine a member list,
// so does the admin who invited this account (see vouched).
func (v *Vault) manages(account string) bool {
	r := v.RoleOf(account)
	return r == RoleOwner || r == RoleAdmin || v.vouchedFor(account)
}

// vouchedFor: an admin invited this account to a teammate's project. It
// reads from the epoch the admin started for it, whose first entries are
// the admin's (a rotate, then the member list): the member list that names
// the admin lies in epochs this account can't read. So the inviter, whom
// this account met through the invite code, counts as running the team
// until a member list is in force; from then on the list decides.
//
// An environment's vouchers are the admins its project's own member list
// names. A project that came through a team has none: only its owner's
// machines let someone in through a team (mayKey).
func (v *Vault) vouchedFor(account string) bool {
	return account != "" && v.mem.by == "" && !v.Mine() && v.joinedLate() && (account == v.vouched || slices.Contains(v.vouchers, account))
}

// Manages reports whether this account runs the team: the owner or an admin.
func (v *Vault) Manages() bool { return v.manages(v.e.Config.AccountID) }

// admins lists the accounts that are admins.
func (l memberList) admins() []string {
	var out []string
	for _, m := range l.Members {
		if m.Role == RoleAdmin {
			out = append(out, m.Account)
		}
	}
	sort.Strings(out)
	return out
}

// counts reports whether a version written by author (on account) changes
// what the vault holds, or is ignored (see the top of this file).
func (v *Vault) counts(account string, ver *Version) bool {
	if ver.Path == teamsPath {
		return v.countsTeams(account, ver)
	}
	if account == v.owner() {
		return true
	}
	path, role := ver.Path, v.RoleOf(account)
	if strings.HasPrefix(path, ReservedPrefix) {
		if dev, _, ok := splitMachinePath(path); ok {
			return dev == ver.Author
		}
		if v.vouchedFor(account) && path == membersPath {
			return true
		}
		if role != RoleAdmin {
			return false
		}
		switch path {
		case policyPath, envsPath:
			return true
		case teamPath:
			return v.countsTeamMeta(account, ver)
		case membersPath:
			// An admin changes writers and readers, not admins.
			var next memberList
			if ver.Op != vaultlog.OpPut || json.Unmarshal(ver.Content, &next) != nil {
				return false
			}
			return slices.Equal(next.admins(), v.mem.list.admins()) && next.OwnerName == v.mem.list.OwnerName
		}
		// The owner's own records: an admin only writes them again
		// unchanged, under a new key (reseal). A machine that joined at
		// the admin's new key never saw them, and takes the admin's copy.
		cur := v.Latest(path)
		if cur == nil {
			return v.joinedLate()
		}
		return cur.Op == ver.Op && bytes.Equal(cur.Content, ver.Content)
	}
	return role == RoleAdmin || role == RoleWriter
}

// applyMembers replays a version of the member list, and reports whether it
// counts.
func (v *Vault) applyMembers(ver *Version, account string) bool {
	if !v.manages(account) || !v.pol.p.Admin(ver.Author) {
		return false
	}
	var l memberList
	if ver.Op == vaultlog.OpPut && json.Unmarshal(ver.Content, &l) != nil {
		return false
	}
	v.noteHands(l)
	v.mem = memberState{list: l, by: ver.Author, at: ver.At}
	return true
}

// Person names who wrote something: "Sara · sara-mbp" for a teammate's
// machine, the machine's name for this account's own.
func (v *Vault) Person(deviceID string) string {
	name := v.DeviceName(deviceID)
	acct := v.accountOf(deviceID)
	if acct == "" || acct == v.e.Config.AccountID {
		return name
	}
	return v.accountName(acct) + " · " + name
}

// accountName is what an account is called in this project.
func (v *Vault) accountName(account string) string {
	if account == v.owner() && v.mem.list.OwnerName != "" {
		return v.mem.list.OwnerName
	}
	for _, m := range v.mem.list.Members {
		if m.Account == account && m.Name != "" {
			return m.Name
		}
	}
	return v.e.PeerName(account)
}

// accounts are the accounts whose machines may write the vault now.
func (v *Vault) accounts() []string {
	out := []string{v.owner()}
	if v.mem.by == "" {
		if v.vouched != "" {
			out = append(out, v.vouched)
		}
		out = append(out, v.vouchers...)
	}
	for _, m := range v.mem.list.Members {
		out = append(out, m.Account)
	}
	return out
}

// --- invite, accept, remove ----------------------------------------------

// InviteOptions configures Invite.
type InviteOptions struct {
	Role string // RoleWriter or RoleReader
	// Service invites a team-owned machine: always a reader.
	Service bool
	// Envs, for a service machine, are the environments it reads besides
	// development (E1b); empty, every open one.
	Envs []string
	// Name is what the owner calls themself, shown to the team.
	Name string
	// ShowCode is called with the code to send the teammate.
	ShowCode func(code string)
	// Commit, if set, runs the steps that use the vaults (above all the
	// last, adding the member) where the caller wants them: the daemon runs
	// them on its own loop, while the wait for the teammate runs beside it.
	// Nothing outside them may read the engine's settings or a vault.
	Commit func(step func(context.Context) error) error
}

// commit runs step where the caller wants it.
func (o InviteOptions) commit(ctx context.Context, step func(context.Context) error) error {
	if o.Commit != nil {
		return o.Commit(step)
	}
	return step(ctx)
}

// Invite shares the project v with another account: it shows a code for the
// teammate to enter with `portal team accept`, and once they have, adds
// their account as a member with the role given and moves the project to a
// new key that their machines get. They read the project from then on, not
// its history.
func (e *Engine) Invite(ctx context.Context, v *Vault, o InviteOptions) (Member, error) {
	var none Member
	if o.Service {
		o.Role = RoleReader
	}
	if o.Role != RoleWriter && o.Role != RoleReader {
		return none, fmt.Errorf("unknown role %q: writer or reader", o.Role)
	}
	if len(o.Envs) > 0 && !o.Service {
		return none, errors.New("only a service machine is invited to chosen environments: grant a person a restricted one with `portal env grant`")
	}
	var ownerName string
	var inv pairing.Invite
	look := func(context.Context) error {
		if err := e.mayManageTeam(v); err != nil {
			return err
		}
		for _, en := range o.Envs {
			if v.Environments().entry(en) == nil {
				return fmt.Errorf("%s has no environment called %s", v.ProjectID, en)
			}
		}
		ownerName = cmp.Or(o.Name, v.mem.list.OwnerName)
		inv = pairing.Invite{
			Kind: pairing.InviteKind, Account: e.Config.AccountID, Name: ownerName,
			Project: v.ProjectID, Vault: v.ID, Role: o.Role, Service: o.Service,
		}
		e.nameOwner(&inv, v, o)
		return nil
	}
	if err := o.commit(ctx, look); err != nil {
		return none, err
	}
	ans, err := e.offer(ctx, o, inv)
	if err != nil {
		return none, err
	}
	// The answer is sealed with the code, so this is the account of whoever
	// entered it: pin it.
	m := Member{Account: ans.Account, Name: cmp.Or(strings.TrimSpace(ans.Name), short(ans.Account)), Role: o.Role, Service: o.Service, Envs: o.Envs}
	step := func(ctx context.Context) error {
		if err := v.refresh(ctx); err != nil {
			return err
		}
		if v.RoleOf(ans.Account) != "" {
			return fmt.Errorf("%s is already in this project", v.accountName(ans.Account))
		}
		if err := e.Home.SavePeer(&home.Peer{Account: m.Account, Name: m.Name}); err != nil {
			return err
		}
		return e.addMember(ctx, v, m, ownerName)
	}
	return m, o.commit(ctx, step)
}

// nameOwner names v's owner in an admin's invite: the teammate will trust
// them on this admin's word.
func (e *Engine) nameOwner(inv *pairing.Invite, v *Vault, o InviteOptions) {
	if !v.Mine() {
		inv.Name = cmp.Or(o.Name, v.accountName(e.Config.AccountID))
		inv.Owner, inv.OwnerName = v.owner(), v.mem.list.OwnerName
	}
}

// InviteToTeam invites someone to team t with one code. Once they accept,
// they're in the team, and get what it reaches, now and later. The result
// says what isn't done yet.
func (e *Engine) InviteToTeam(ctx context.Context, t *Vault, o InviteOptions) (Member, *TeamResult, error) {
	var none Member
	var ownerName string
	var inv pairing.Invite
	look := func(ctx context.Context) error {
		if err := e.mayRunTeam(t); err != nil {
			return err
		}
		ownerName = cmp.Or(o.Name, t.mem.list.OwnerName)
		inv = pairing.Invite{
			Kind: pairing.TeamInviteKind, Account: e.Config.AccountID, Name: ownerName,
			Team: t.TeamName(), Vault: t.ID, Projects: e.teamOffer(ctx, t),
		}
		e.nameOwner(&inv, t, o)
		for len(inv.Projects) > 0 {
			if b, _ := json.Marshal(inv); len(b) <= maxInvite {
				break
			}
			inv.Projects, inv.More = inv.Projects[:len(inv.Projects)-1], inv.More+1
		}
		return nil
	}
	if err := o.commit(ctx, look); err != nil {
		return none, nil, err
	}
	ans, err := e.offer(ctx, o, inv)
	if err != nil {
		return none, nil, err
	}
	m := Member{Account: ans.Account, Name: cmp.Or(strings.TrimSpace(ans.Name), short(ans.Account)), Role: RoleReader}
	var res *TeamResult
	step := func(ctx context.Context) error {
		if err := e.joinTeam(ctx, t, m, ownerName); err != nil {
			return err
		}
		res, err = e.settled(ctx, t.ID, nil)
		return err
	}
	err = o.commit(ctx, step)
	return m, res, err
}

// maxInvite keeps an invite well inside a mailbox slot (16 KiB).
const maxInvite = 8 << 10

// offer runs the inviter's side of an invite: it shows a code, and once
// someone has typed it, sends them inv and returns their
// answer, which names their account.
func (e *Engine) offer(ctx context.Context, o InviteOptions, inv pairing.Invite) (pairing.InviteAnswer, error) {
	var none pairing.InviteAnswer
	words, err := pairing.NewWords()
	if err != nil {
		return none, err
	}
	session, err := pairing.NewSessionID()
	if err != nil {
		return none, err
	}
	j, a1, err := pairing.StartJoin(words, session)
	if err != nil {
		return none, err
	}
	n, token, err := e.Client.OpenPairing(ctx, session, a1)
	if err != nil {
		return none, err
	}
	if o.ShowCode != nil {
		o.ShowCode(pairing.Code{Nameplate: n, Words: words}.String())
	}
	b1, err := e.Client.AwaitPairing(ctx, n, "b1", token)
	if err != nil {
		return none, waitErr(err)
	}
	// A ticket, in case the teammate has no account on this relay yet.
	ticket, err := e.Client.CreateTicket(ctx)
	if err != nil {
		return none, err
	}
	inv.Ticket = ticket
	body, _ := json.Marshal(inv)
	a2, err := j.HandleApproverBody(b1, body)
	if err != nil {
		_ = e.Client.PutPairing(ctx, n, "a2", token, []byte{0})
		return none, err
	}
	if err := e.Client.PutPairing(ctx, n, "a2", token, a2); err != nil {
		return none, err
	}
	b2, err := e.Client.AwaitPairing(ctx, n, "b2", token)
	if err != nil {
		return none, waitErr(err)
	}
	pt, err := j.OpenReplyBody(b2)
	if err != nil {
		return none, err
	}
	ans, err := pairing.ParseInviteAnswer(pt)
	if err != nil {
		return none, err
	}
	if !ans.Accepted {
		if inv.ToTeam() && ans.Reason == pairing.NotAnInvite {
			return none, ErrTeamsTooNew
		}
		return none, fmt.Errorf("%w: %s", ErrDeclined, cmp.Or(ans.Reason, "the invite was declined"))
	}
	if ans.Account == e.Config.AccountID {
		return none, errors.New("that code was entered on one of your own machines: to add a machine, use `portal join` there")
	}
	return ans, nil
}

// ErrTeamsTooNew: a team's code was typed into a Portal from before teams.
var ErrTeamsTooNew = errors.New("Portal on their machine is too old for teams: ask them to update it, then send a new code")

// mayManageTeam: only the machines that send of the owner and the admins
// change who is in a project.
func (e *Engine) mayManageTeam(v *Vault) error {
	if v.Kind != "" || v.Deleted {
		return errors.New("not a project")
	}
	return e.mayRun(v)
}

// mayRun returns ErrNotOwner unless this account runs v's team (its owner
// or an admin), and ErrNotAdmin if this machine follows in v.
func (e *Engine) mayRun(v *Vault) error {
	if !v.Manages() {
		return &ErrNotOwner{Owner: v.accountName(v.owner()), Role: v.MyRole()}
	}
	if e.Follows(v) {
		return ErrNotAdmin
	}
	return nil
}

// setRelayMembers tells the relay who may use the vault, and who of them
// are admins, as the member list now stands.
func (e *Engine) setRelayMembers(ctx context.Context, v *Vault, l memberList) error {
	var accounts []string
	for _, x := range l.Members {
		accounts = append(accounts, x.Account)
	}
	err := e.Client.SetMembers(ctx, v.ID, accounts, l.admins())
	if !isNoAccount(err) {
		return err
	}
	// One of them doesn't exist, and the relay refuses the lot. Who is taken
	// out goes first, then the others one by one, without that one.
	have, _, err := e.Client.MemberList(ctx, v.ID)
	if err != nil {
		return err
	}
	in := func(list []string) (admins []string) {
		for _, a := range l.admins() {
			if slices.Contains(list, a) {
				admins = append(admins, a)
			}
		}
		return admins
	}
	served := slices.DeleteFunc(slices.Clone(accounts), func(a string) bool { return !slices.Contains(have, a) })
	if err := e.Client.SetMembers(ctx, v.ID, served, in(served)); err != nil {
		return err
	}
	for _, a := range accounts {
		if slices.Contains(served, a) {
			continue
		}
		next := append(slices.Clone(served), a)
		if err := e.Client.SetMembers(ctx, v.ID, next, in(next)); isNoAccount(err) {
			continue
		} else if err != nil {
			return err
		}
		served = next
	}
	return nil
}

// isNoAccount: the relay knows no account by one of the IDs it was given.
func isNoAccount(err error) bool {
	var api *relayclient.APIError
	return errors.As(err, &api) && api.Status == http.StatusBadRequest && strings.Contains(err.Error(), "no such account")
}

// addMember lets m into project v by name. The list comes first, then the
// key: a machine that stops in between leaves a member without a key, which
// the next one that runs the project gives them (finishList).
func (e *Engine) addMember(ctx context.Context, v *Vault, m Member, ownerName string) error {
	e.noteInvited(v, m.Account)
	return e.changeProject(ctx, v, func(p *teamPlan) error {
		p.ownerName = ownerName
		x := p.at(m.Account)
		x.name = cmp.Or(m.Name, x.name)
		if m.Service {
			x.cur, x.opaque = &m, true
			return nil
		}
		x.direct, x.out = m.Role, false
		return nil
	})
}

// setMembers rewrites the member list as change returns it.
func (v *Vault) setMembers(ctx context.Context, change func(memberList) memberList) error {
	for try := 0; ; try++ {
		next := change(memberList{OwnerName: v.mem.list.OwnerName, Members: slices.Clone(v.mem.list.Members)})
		var base uint64
		if l := v.Latest(membersPath); l != nil {
			base = l.Seq
		}
		b, _ := json.Marshal(next)
		_, err := v.write(ctx, vaultlog.OpPut, membersPath, b, base)
		if errors.Is(err, ErrMoved) && try < maxTries {
			if err := v.refresh(ctx); err != nil {
				return err
			}
			continue
		}
		return err
	}
}

// reseal writes every file and record again under the current key, so a
// member who holds only that key reads the project as it is now. Machine
// values stay out: they belong to the machine's own account.
func (v *Vault) reseal(ctx context.Context) error {
	for try := 0; ; try++ {
		from, _ := v.readableFrom()
		var paths []string
		for p, ver := range v.latest {
			if _, _, layer := splitMachinePath(p); layer || ver.Op != vaultlog.OpPut || p == basesPath {
				continue
			}
			if v.entries[ver.Seq-1].Epoch != v.head.Epoch || ver.Seq < from {
				paths = append(paths, p)
			}
		}
		sort.Strings(paths)
		var err error
		for _, p := range paths {
			ver := v.latest[p]
			if _, err = v.write(ctx, vaultlog.OpPut, p, ver.Content, ver.Seq); err != nil {
				break
			}
		}
		if errors.Is(err, ErrMoved) && try < maxTries {
			if err := v.refresh(ctx); err != nil {
				return err
			}
			continue
		}
		return err
	}
}

// listedFrom is the seq of the first member list, from epoch on, that
// someone who reads from that epoch goes by (0 if there's none yet). Until
// they've read a list they know the owner and whoever gave them their first
// key (vouched), so another admin's list says nothing to them, nor does what
// that admin writes after it.
func (v *Vault) listedFrom(epoch uint64) uint64 {
	keyedBy := v.keyedBy(epoch)
	for i, ver := range v.versions {
		if v.entries[i].Epoch < epoch || ver.Path != membersPath || ver.Ignored {
			continue
		}
		if v.Kind == kindEnvironment { // its project names every admin (vouchers)
			return ver.Seq
		}
		if a := v.accountOf(ver.Author); a == v.owner() || a == keyedBy {
			return ver.Seq
		}
	}
	return 0
}

// keyedBy is the account whose machine began epoch.
func (v *Vault) keyedBy(epoch uint64) string {
	for i := range v.entries {
		if en := &v.entries[i]; en.Epoch == epoch {
			return v.accountOf(en.AuthorID)
		}
	}
	return ""
}

// mayList reports whether a list this machine writes counts for those who
// read from epoch (listedFrom).
func (v *Vault) mayList(epoch uint64) bool {
	return v.Mine() || v.Kind == kindEnvironment || v.keyedBy(epoch) == v.e.Config.AccountID
}

// AcceptOptions configures AcceptInvite.
type AcceptOptions struct {
	// Name is what this account's person calls themself, shown to the team.
	Name string
	// Inject makes a new account's machine inject-only: secret files never
	// go on its disk (`portal run`). A service invite implies it.
	Inject bool
	// Decide sees the authenticated invite and accepts it or not.
	Decide func(pairing.Invite) bool
	// Commit, if set, runs the step that saves whom this account now trusts
	// where the caller wants it, as InviteOptions.Commit does.
	Commit func(step func(context.Context) error) error
}

// AcceptInvite answers a team invite code. On acceptance the inviting
// account is pinned as one whose projects this account trusts; the project
// reaches this machine once the owner has added it (AwaitProject).
func (e *Engine) AcceptInvite(ctx context.Context, code string, o AcceptOptions) (pairing.Invite, error) {
	_, inv, err := acceptInvite(ctx, e.Client, code, o, func(inv pairing.Invite) (*Engine, error) {
		if inv.Service {
			return nil, ErrServiceNeedsNew
		}
		return e, nil
	})
	return inv, err
}

// AcceptInviteNew answers a team invite on a machine with no account: it
// makes one on relayURL (the relay the invite came through) with the
// invite's ticket, so the teammate needs no registration token.
func AcceptInviteNew(ctx context.Context, h *home.Home, relayURL, deviceName, code string, o AcceptOptions) (*Engine, pairing.Invite, error) {
	if cfg, err := h.LoadConfig(); err == nil {
		return nil, pairing.Invite{}, fmt.Errorf("%w to account %s", ErrAlreadyIn, cfg.AccountID)
	}
	tmp, err := build(h, &home.Config{Relay: relayURL}, deviceName)
	if err != nil {
		return nil, pairing.Invite{}, err
	}
	return acceptInvite(ctx, tmp.Client, code, o, func(inv pairing.Invite) (*Engine, error) {
		e, err := CreateAccount(ctx, h, relayURL, deviceName, inv.Ticket)
		if err != nil || !(o.Inject || inv.Service) {
			return e, err
		}
		e.Config.Mode = ModeInject
		return e, h.SaveConfig(e.Config)
	})
}

// acceptInvite runs the teammate's side of an invite. account returns the
// engine to accept with, once the invite is known.
func acceptInvite(ctx context.Context, client *relayclient.Client, code string, o AcceptOptions, account func(pairing.Invite) (*Engine, error)) (*Engine, pairing.Invite, error) {
	var inv pairing.Invite
	c, err := pairing.ParseCode(code)
	if err != nil {
		return nil, inv, err
	}
	claim, err := client.ClaimPairing(ctx, c.Nameplate)
	var apiErr *relayclient.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusNotFound:
			return nil, inv, fmt.Errorf("no invite is waiting with code %d-… (codes expire after 10 minutes; check the number)", c.Nameplate)
		case http.StatusConflict:
			return nil, inv, errors.New("this code was already answered: ask for a new invite")
		}
	}
	if err != nil {
		return nil, inv, err
	}
	a, b1, err := pairing.Approve(c, claim.Session, claim.A1)
	if err != nil {
		return nil, inv, err
	}
	if err := client.PutPairing(ctx, c.Nameplate, "b1", claim.Token, b1); err != nil {
		return nil, inv, err
	}
	wctx, cancel := context.WithTimeout(ctx, approverWait)
	a2, err := client.AwaitPairing(wctx, c.Nameplate, "a2", claim.Token)
	cancel()
	if err != nil {
		return nil, inv, waitErr(err)
	}
	pt, err := a.OpenRequestBody(a2)
	if err != nil {
		return nil, inv, err
	}
	answer := func(ans pairing.InviteAnswer) error {
		ans.Kind = cmp.Or(inv.Kind, pairing.InviteKind)
		body, _ := json.Marshal(ans)
		b2, err := a.SealReplyBody(body)
		if err != nil {
			return err
		}
		return client.PutPairing(ctx, c.Nameplate, "b2", claim.Token, b2)
	}
	if inv, err = pairing.ParseInvite(pt); err != nil {
		_ = answer(pairing.InviteAnswer{Reason: pairing.NotAnInvite})
		return nil, inv, err
	}
	if o.Decide != nil && !o.Decide(inv) {
		if err := answer(pairing.InviteAnswer{Reason: "declined"}); err != nil {
			return nil, inv, err
		}
		return nil, inv, ErrDeclined
	}
	e, err := account(inv)
	if err != nil {
		_ = answer(pairing.InviteAnswer{Reason: "couldn't set up an account to join with"})
		return nil, inv, err
	}
	if inv.Account == e.Config.AccountID {
		_ = answer(pairing.InviteAnswer{Reason: "already your own project"})
		return nil, inv, fmt.Errorf("that invite is from your own account: %s is already yours", cmp.Or(inv.Team, "the project"))
	}
	owner := inv.OwnerAccount()
	if owner == e.Config.AccountID {
		_ = answer(pairing.InviteAnswer{Reason: "already your own project"})
		return nil, inv, fmt.Errorf("%s is already yours", cmp.Or(inv.Team, "that project"))
	}
	trust := func(ctx context.Context) error {
		if err := e.trustProject(inv.Vault, owner, inv.OwnerName, inv.Account, inv.Name); err != nil {
			return err
		}
		// Told to this account's other machines. If that fails now, the
		// daemon's next sync does it.
		if o, err := e.OpenAll(ctx); err == nil {
			_ = e.ShareTrust(ctx, o.Vaults)
		}
		return nil
	}
	if o.Commit != nil {
		err = o.Commit(trust)
	} else {
		err = trust(ctx)
	}
	if err != nil {
		return nil, inv, err
	}
	name := strings.TrimSpace(o.Name)
	if inv.Service {
		name = e.Device.Public().Name // a team-owned machine goes by its name
	}
	return e, inv, answer(pairing.InviteAnswer{Accepted: true, Account: e.Config.AccountID, Name: name})
}

// trustProject records that this account joined a teammate's vault: owned
// by owner, and added by via (the owner, or an admin who vouches for the
// owner). Both are trusted to own projects this account accepted.
func (e *Engine) trustProject(vault, owner, ownerName, via, viaName string) error {
	if o, sure := e.knownOwner(vault); sure && o != owner {
		return errors.New("SECURITY: that invite is to something this machine already knows as someone else's: don't accept it, and ask who sent it")
	}
	trust := map[string]string{via: viaName}
	if owner != via {
		trust[owner] = ownerName
	}
	for account, name := range trust {
		p, err := e.Home.LoadPeer(account)
		if err != nil {
			return err
		}
		if p == nil {
			p = &home.Peer{Account: account}
		}
		p.Inviter, p.Name = true, cmp.Or(strings.TrimSpace(name), p.Name)
		if err := e.Home.SavePeer(p); err != nil {
			return err
		}
	}
	if e.Config.Owners == nil {
		e.Config.Owners = map[string]string{}
	}
	e.Config.Owners[vault] = owner
	if owner != via {
		if e.Config.InvitedBy == nil {
			e.Config.InvitedBy = map[string]string{}
		}
		e.Config.InvitedBy[vault] = via
	}
	if err := e.Home.SaveConfig(e.Config); err != nil {
		return err
	}
	e.Client.SetOwner(vault, owner)
	return nil
}

// AwaitProject waits until the owner has added this account to a project
// it accepted an invite to, and opens it.
func (e *Engine) AwaitProject(ctx context.Context, inv pairing.Invite) (*Vault, error) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		v, err := e.OpenVault(ctx, inv.Vault)
		switch {
		case err == nil && v.RoleOf(e.Config.AccountID) != "":
			if err := e.remember(v); err != nil {
				return nil, err
			}
			return v, nil
		case err != nil && !errors.Is(err, ErrNoAccess) && !isNotFound(err) && !errors.Is(err, ErrOutOfTeam):
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, waitErr(ctx.Err())
		case <-t.C:
		}
	}
}

// ErrServiceNeedsNew: a service invite makes a machine an account of its own.
var ErrServiceNeedsNew = errors.New("that invite is for a team-owned machine, which gets a Portal account of its own: accept it on a machine with no account (a CI runner, an agent box)")

// ErrOutOfTeam: this account was taken out of a teammate's project.
var ErrOutOfTeam = errors.New("you're no longer in this project")

// outOfTeam turns the relay's "no such vault" for a teammate's project
// into ErrOutOfTeam.
func (e *Engine) outOfTeam(vaultID string, err error) error {
	if isNotFound(err) && e.Config.Owners[vaultID] != "" && e.Config.Owners[vaultID] != e.Config.AccountID {
		return fmt.Errorf("%w: you were taken out of %s's project. Your files here stay as they are", ErrOutOfTeam, e.PeerName(e.Config.Owners[vaultID]))
	}
	return err
}

func isForbidden(err error) bool {
	var apiErr *relayclient.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden
}

func isNotFound(err error) bool {
	var apiErr *relayclient.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

// FindMember resolves a member by name or account ID (or its start).
func (v *Vault) FindMember(who string) (Member, error) { return v.findIn(who, "this project") }

func (v *Vault) findIn(who, where string) (Member, error) {
	var found []Member
	for _, m := range v.Members() {
		if strings.EqualFold(m.Name, who) || m.Account == who || (len(who) >= 6 && strings.HasPrefix(m.Account, who)) {
			found = append(found, m)
		}
	}
	switch len(found) {
	case 0:
		return Member{}, fmt.Errorf("no one called %q is in %s", who, where)
	case 1:
		return found[0], nil
	}
	return Member{}, fmt.Errorf("%d people match %q: use their account ID (`portal team`)", len(found), who)
}

// SetRole changes a member's role. Taking writing away needs no new key:
// what they already read, they keep reading. Only the owner makes or
// unmakes admins.
func (e *Engine) SetRole(ctx context.Context, v *Vault, who, role string) (Member, error) {
	if err := e.mayManageTeam(v); err != nil {
		return Member{}, err
	}
	if role != RoleAdmin && role != RoleWriter && role != RoleReader {
		return Member{}, fmt.Errorf("unknown role %q: admin, writer or reader", role)
	}
	m, err := v.FindMember(who)
	if err != nil || m.Role == role {
		return m, err
	}
	if m.Service {
		return m, fmt.Errorf("%s is a team-owned machine: it only reads", m.Name)
	}
	if (role == RoleAdmin || m.Role == RoleAdmin) && !v.Mine() {
		return m, fmt.Errorf("only %s makes or unmakes admins", v.accountName(v.owner()))
	}
	if t := v.teamRole(m.Account); roleRank(role) < roleRank(t) {
		return m, fmt.Errorf("%s is a %s here through %s: give the team less, or take %s out of it", m.Name, t, v.teamNames(m.Account), m.Name)
	}
	m.Role = role
	return m, e.changeProject(ctx, v, func(p *teamPlan) error {
		p.at(m.Account).direct = role
		return nil
	})
}

// teamRole is the highest role account's teams give it in project v.
func (v *Vault) teamRole(account string) string {
	role := ""
	if p := v.teams.rec.person(account); p != nil {
		for _, t := range p.Teams {
			if g := v.teams.rec.grant(t); g != nil {
				role = higher(role, g.Role)
			}
		}
	}
	return role
}

// RemoveMember takes a member out of the project: their account loses
// access on the relay, and the project moves to a new key their machines
// don't get. It returns the keys they could read until now, which are
// worth changing at their source. Someone a team brings in stays out until
// let back in (LetBackIn).
func (e *Engine) RemoveMember(ctx context.Context, v *Vault, who string) (Member, []string, error) {
	if err := e.mayManageTeam(v); err != nil {
		return Member{}, nil, err
	}
	m, err := v.FindMember(who)
	if err != nil {
		return m, nil, err
	}
	if m.Role == RoleAdmin && !v.Mine() {
		return m, nil, fmt.Errorf("%s is an admin: only %s takes admins out", m.Name, v.accountName(v.owner()))
	}
	return m, v.readable(), e.changeProject(ctx, v, func(p *teamPlan) error {
		x := p.at(m.Account)
		x.direct, x.out = "", len(x.teams) > 0
		if x.opaque {
			x.opaque = false // a service machine: gone
		}
		return nil
	})
}

// readable lists what a member could read: the keys of every .env file, and
// the paths of other files.
func (v *Vault) readable() []string {
	seen := map[string]bool{}
	for _, p := range v.Paths() {
		l := v.Latest(p)
		if !project.IsEnvFormat(p) {
			seen[p] = true
			continue
		}
		for _, k := range envfile.Parse(l.Content).Keys() {
			seen[k] = true
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// joinedLate reports whether this machine reads the vault from a later epoch
// than its first: its early entries are only linked (Vault.before).
func (v *Vault) joinedLate() bool {
	return len(v.versions) > 0 && v.versions[0].Ignored && v.versions[0].Path == ""
}
