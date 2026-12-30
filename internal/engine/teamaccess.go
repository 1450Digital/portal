package engine

// Teams in a project (SYNC-RULES.md §4.11, PROTOCOL.md §5.9).
//
// A project says which teams it lets in, with what role and how far, in
// teamsPath; `people` there says how each account that came through a team
// is in the member list. The member list (team.go) stays what every client
// enforces: this file works out what it should say, and why.
//
// Everything is worked out from the signed logs each time (fold, then
// resolve), so doing it again changes nothing, an interrupted change is
// finished by whoever sees it next, and two machines that do it at once
// write the same thing.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/1450digital/portal/internal/devicechain"
	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

const teamsPath = ".portal/teams.json"

// EnvRef names an environment by its vault too: one made later with the
// same name is another environment.
type EnvRef struct {
	Name  string `json:"name"`
	Vault string `json:"vault"`
}

// TeamGrant is what a project gives a team.
type TeamGrant struct {
	Team  string `json:"team"`  // the team's vault
	Owner string `json:"owner"` // the account the team belongs to
	Name  string `json:"name"`
	Role  string `json:"role"` // RoleWriter or RoleReader
	// Limited: development and Envs only. Otherwise development and every
	// open environment, those added later included.
	Limited bool     `json:"limited,omitempty"`
	Envs    []EnvRef `json:"envs,omitempty"`
	// Seen is the head of the team's log this was last worked out from: a
	// machine the relay shows less to doesn't apply the team.
	Seen uint64 `json:"seen,omitempty"`
}

// reaches reports whether the team reads environment en.
func (g *TeamGrant) reaches(en EnvEntry) bool {
	if g.Limited {
		return slices.ContainsFunc(g.Envs, func(r EnvRef) bool { return r.Vault == en.Vault })
	}
	return !en.Restricted
}

// through is how an account that came through a team is in a vault's
// member list.
type through struct {
	Account string `json:"account"`
	Name    string `json:"name,omitempty"`
	// Direct is the role it was given by name ("" for none). In a
	// restricted environment's vault: the role it was granted there.
	Direct string   `json:"direct,omitempty"`
	Teams  []string `json:"teams,omitempty"`
	// Role is the role the member list should give it.
	Role string `json:"role,omitempty"`
	// Out: taken out by hand while a team still gives it the project.
	Out bool `json:"out,omitempty"`
	// OutEnvs is Out for restricted environments, by vault.
	OutEnvs []string `json:"out_envs,omitempty"`
}

type teamRecord struct {
	// Rev goes up by one with each change. Only a higher one counts, so a
	// client from before teams that re-seals the last version it knew of
	// brings nothing back.
	Rev    uint64      `json:"rev"`
	Teams  []TeamGrant `json:"teams,omitempty"`
	People []through   `json:"people,omitempty"`
}

func (r *teamRecord) person(account string) *through {
	for i := range r.People {
		if r.People[i].Account == account {
			return &r.People[i]
		}
	}
	return nil
}

func (r *teamRecord) grant(team string) *TeamGrant {
	for i := range r.Teams {
		if r.Teams[i].Team == team {
			return &r.Teams[i]
		}
	}
	return nil
}

// same reports whether two records say the same (Rev and Seen aside).
func (r teamRecord) same(o teamRecord) bool {
	norm := func(r teamRecord) string {
		r.Rev = 0
		r.Teams = slices.Clone(r.Teams)
		for i := range r.Teams {
			r.Teams[i].Seen = 0
		}
		b, _ := json.Marshal(r)
		return string(b)
	}
	return norm(r) == norm(o)
}

// teamState is the record as the log makes it, and what was done to the
// member list by hand since: by a client from before teams, as newer ones
// write the record first.
type teamState struct {
	rec teamRecord
	// stale: an older version was written back since.
	stale bool
	taken map[string]bool   // taken out of the list
	given map[string]string // given another role than the record's
}

// countsTeams reports whether a version of teamsPath by account counts.
func (v *Vault) countsTeams(account string, ver *Version) bool {
	if ver.Op != vaultlog.OpPut || !v.manages(account) || !v.pol.p.Admin(ver.Author) {
		return false
	}
	var next teamRecord
	if json.Unmarshal(ver.Content, &next) != nil || next.Rev > ver.Seq {
		return false
	}
	if account != v.owner() && !v.keepsAdmins(&next) {
		return false
	}
	cur := v.latest[teamsPath]
	switch {
	case cur == nil || next.Rev > v.teams.rec.Rev:
		return true
	case next.Rev == v.teams.rec.Rev && bytes.Equal(cur.Content, ver.Content):
		return true
	}
	v.teams.stale = true
	return false
}

// keepsAdmins reports whether a record makes no one an admin and takes none
// out: only the owner's machines do, and they carry out what it says.
func (v *Vault) keepsAdmins(r *teamRecord) bool {
	for _, g := range r.Teams {
		if g.Role != RoleWriter && g.Role != RoleReader {
			return false
		}
	}
	for _, p := range r.People {
		m := v.mem.list.get(p.Account)
		is := m != nil && m.Role == RoleAdmin
		if (p.Direct == RoleAdmin) != is || (p.Role == RoleAdmin) != is || is && p.Out {
			return false
		}
	}
	return true
}

// applyTeamRecord replays a version of teamsPath that counts.
func (v *Vault) applyTeamRecord(ver *Version) {
	var r teamRecord
	_ = json.Unmarshal(ver.Content, &r)
	if r.Rev == v.teams.rec.Rev && r.same(v.teams.rec) {
		v.teams.stale = false // written again under a new key
		return
	}
	v.teams = teamState{rec: r}
}

// noteHands compares a new version of the member list with the record of
// who came through a team, to spot what someone did by hand.
func (v *Vault) noteHands(next memberList) {
	for i := range v.teams.rec.People {
		p := &v.teams.rec.People[i]
		was, is := v.mem.list.get(p.Account), next.get(p.Account)
		switch {
		case is == nil && was != nil && !p.Out && (len(p.Teams) > 0 || p.Direct != ""):
			if v.teams.taken == nil {
				v.teams.taken = map[string]bool{}
			}
			v.teams.taken[p.Account] = true
			delete(v.teams.given, p.Account)
		case is != nil && (was == nil || was.Role != is.Role):
			if !p.Out && p.Role == is.Role && !v.teams.taken[p.Account] {
				delete(v.teams.given, p.Account) // as the record says
				continue
			}
			if v.teams.given == nil {
				v.teams.given = map[string]string{}
			}
			v.teams.given[p.Account] = is.Role
			delete(v.teams.taken, p.Account)
		}
	}
}

func (l *memberList) get(account string) *Member {
	for i := range l.Members {
		if l.Members[i].Account == account {
			return &l.Members[i]
		}
	}
	return nil
}

// hasTeams reports whether a team was ever given this project, or brought
// anyone into this environment.
func (v *Vault) hasTeams() bool { return v.Latest(teamsPath) != nil }

// isService reports whether m is a service machine, and not a person whose
// team is limited to chosen environments (written the same way for clients
// from before teams).
func (v *Vault) isService(m *Member) bool {
	return m.Service && !m.Person && v.teams.rec.person(m.Account) == nil
}

// --- working out who should be in ---------------------------------------------

// place is one account's place in a vault while a change is worked out.
type place struct {
	name    string
	cur     *Member // in the member list now (nil: not)
	entry   bool    // in the record now
	opaque  bool    // a service machine: left as it is
	direct  string
	teams   []string
	role    string // the record's
	out     bool
	outEnvs []string
}

// teamPlan is a project's teams and people, to be changed and resolved.
type teamPlan struct {
	ownerName string // what the owner calls themself, if it changes
	teams     []TeamGrant
	people    map[string]*place
	order     []string
}

func (p *teamPlan) at(account string) *place {
	x := p.people[account]
	if x == nil {
		x = &place{}
		p.people[account] = x
		p.order = append(p.order, account)
	}
	return x
}

// fold reads a vault's people as the log has them: the member list, the
// record of how they came in, and what was done by hand since.
func (v *Vault) foldTeams() *teamPlan {
	p := &teamPlan{people: map[string]*place{}}
	for _, g := range v.teams.rec.Teams {
		g.Envs = slices.Clone(g.Envs)
		p.teams = append(p.teams, g)
	}
	for _, m := range v.mem.list.Members {
		x := p.at(m.Account)
		x.cur, x.name, x.direct = &m, m.Name, m.Role
		x.opaque = m.Service && v.teams.rec.person(m.Account) == nil
	}
	for _, e := range v.teams.rec.People {
		x := p.at(e.Account)
		x.entry, x.name = true, cmp.Or(x.name, e.Name)
		x.direct, x.teams, x.role = e.Direct, slices.Clone(e.Teams), e.Role
		x.out, x.outEnvs = e.Out, slices.Clone(e.OutEnvs)
		if r, ok := v.teams.given[e.Account]; ok {
			switch {
			case e.Out:
				x.out, x.direct = false, r // let back in by name
			case roleRank(r) >= roleRank(e.Role), e.Direct != "":
				x.direct = r // raised, or their own role changed
			}
			// Lowered below what a team gives: the team's role stands.
		}
		if v.teams.taken[e.Account] {
			x.direct, x.out = "", len(e.Teams) > 0
		}
	}
	return p
}

func higher(a, b string) string {
	if roleRank(b) > roleRank(a) {
		return b
	}
	return a
}

func lower(a, b string) string {
	if roleRank(b) < roleRank(a) {
		return b
	}
	return a
}

// resolveTeams works out the record and the member list of project v from p
// and the teams this machine can read (views, by vault). held are the
// accounts it can't add, as no one their machines trust vouches for it.
func (e *Engine) resolveTeams(v *Vault, p *teamPlan, views map[string]*teamView) (rec teamRecord, list memberList, held []string) {
	list.OwnerName = v.mem.list.OwnerName // an admin's machine never changes it
	if v.Mine() {
		list.OwnerName = cmp.Or(p.ownerName, list.OwnerName)
	}
	me := e.Config.AccountID
	via := map[string][]*TeamGrant{}
	vouched := map[string]bool{}
	var teams []TeamGrant
	for _, g := range p.teams {
		if tv := views[g.Team]; tv != nil && tv.gone {
			continue
		}
		g.Envs = v.liveEnvs(g.Envs)
		teams = append(teams, g)
	}
	for i := range teams {
		g := &teams[i]
		tv := views[g.Team]
		if tv == nil || tv.owner != g.Owner || tv.head < g.Seen {
			// Not readable here: its people stay as they came.
			for _, a := range p.order {
				if slices.Contains(p.people[a].teams, g.Team) {
					via[a] = append(via[a], g)
				}
			}
			continue
		}
		g.Name, g.Seen = tv.name, tv.head
		if list.OwnerName == "" && v.Mine() && tv.owner == me {
			list.OwnerName = tv.ownerName
		}
		for _, m := range tv.people {
			if m.Account == v.owner() {
				if list.OwnerName == "" && v.Mine() {
					list.OwnerName = m.Name
				}
				continue
			}
			x := p.at(m.Account)
			x.name = cmp.Or(x.name, m.Name)
			via[m.Account] = append(via[m.Account], g)
			if tv.vouches(v, me) {
				vouched[m.Account] = true
			}
		}
	}
	rec.Teams = teams
	for i := range rec.Teams {
		if g := &rec.Teams[i]; g.Role != RoleWriter {
			g.Role = RoleReader // a team makes no one an admin
		}
	}

	var added []Member
	for _, a := range p.order {
		x := p.people[a]
		if x.opaque {
			list.Members = append(list.Members, *x.cur)
			continue
		}
		var want *Member
		var ent *through
		var ids []string
		for _, g := range via[a] {
			ids = append(ids, g.Team)
		}
		switch {
		case x.out && x.direct == "":
			if len(ids) > 0 {
				ent = &through{Account: a, Name: x.name, Teams: ids, Out: true}
			}
		case len(ids) == 0:
			if x.direct != "" {
				want = &Member{Account: a, Name: x.name, Role: x.direct}
			}
		default:
			role, limited := x.direct, x.direct == ""
			names := map[string]bool{}
			var outEnvs []string
			for _, g := range via[a] {
				role = higher(role, g.Role)
				limited = limited && g.Limited
				for _, r := range g.Envs {
					if slices.Contains(x.outEnvs, r.Vault) {
						if !slices.Contains(outEnvs, r.Vault) {
							outEnvs = append(outEnvs, r.Vault)
						}
						continue
					}
					names[r.Name] = true
				}
			}
			slices.Sort(outEnvs)
			ent = &through{Account: a, Name: x.name, Direct: x.direct, Teams: ids, Role: role, OutEnvs: outEnvs}
			want = &Member{Account: a, Name: x.name, Role: role}
			if limited {
				delete(names, DefaultEnv)
				want.Service, want.Person, want.Envs = true, true, append([]string{DefaultEnv}, sortedKeys(names)...)
			}
		}
		if want != nil && x.cur == nil && x.direct == "" && !vouched[a] {
			held = append(held, a)
			want = nil
			if !x.entry {
				continue
			}
		}
		if !v.Mine() && (want != nil && want.Role == RoleAdmin) != (x.cur != nil && x.cur.Role == RoleAdmin) {
			want = x.cur // admins come and go by the owner's machines
		}
		if ent == nil && x.entry && !sameMember(x.cur, want) {
			// Leaving the record: not before the list says what it will
			// say without it.
			ent = &through{Account: a, Name: x.name}
			if want != nil {
				ent.Direct, ent.Role = want.Role, want.Role
			}
		}
		if ent != nil {
			rec.People = append(rec.People, *ent)
		}
		switch {
		case want == nil:
		case x.cur != nil:
			list.Members = append(list.Members, *want)
		default:
			added = append(added, *want)
		}
	}
	sort.Slice(added, func(i, j int) bool { return added[i].Account < added[j].Account })
	list.Members = append(list.Members, added...)
	sort.Slice(rec.People, func(i, j int) bool { return rec.People[i].Account < rec.People[j].Account })
	slices.Sort(held)
	return rec, list, held
}

func sameMember(a, b *Member) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Account == b.Account && a.Name == b.Name && a.Role == b.Role && a.Service == b.Service && a.Person == b.Person && slices.Equal(a.Envs, b.Envs)
}

// liveEnvs drops environments the project no longer has.
func (v *Vault) liveEnvs(refs []EnvRef) []EnvRef {
	var out []EnvRef
	for _, r := range refs {
		for _, en := range v.envs.list.Envs {
			if en.Vault == r.Vault {
				out = append(out, EnvRef{Name: en.Name, Vault: en.Vault})
			}
		}
	}
	return out
}

// envRole is the role project member m has in environment en, where named
// is the role they were granted there by name ("" if none); teams are those
// that bring them in while it is restricted.
func (v *Vault) envRole(m *Member, en EnvEntry, named string) (role string, teams []string) {
	if m.Role == RoleAdmin {
		return RoleAdmin, nil
	}
	if en.Restricted && named != "" && named != RoleAdmin {
		role = lower(named, m.Role)
	}
	p := v.teams.rec.person(m.Account)
	if p == nil || len(p.Teams) == 0 {
		if m.Service && len(m.Envs) > 0 {
			if slices.Contains(m.Envs, en.Name) {
				return m.Role, nil
			}
			return "", nil
		}
		if !en.Restricted {
			return m.Role, nil
		}
		return role, nil
	}
	if !en.Restricted {
		role = p.Direct
	}
	for _, t := range p.Teams {
		g := v.teams.rec.grant(t)
		if g == nil || !g.reaches(en) || en.Restricted && slices.Contains(p.OutEnvs, en.Vault) {
			continue
		}
		role = higher(role, g.Role)
		if en.Restricted {
			teams = append(teams, t)
		}
	}
	return role, teams
}

// resolveEnv works out the record and member list of environment en's
// vault ev from the project's and who was granted it by name (p). lost are
// members someone took out of it by hand that a team still brings in.
func resolveEnv(dev *Vault, en EnvEntry, p *teamPlan, ownerName string) (rec teamRecord, list memberList, lost []string) {
	list.OwnerName = cmp.Or(dev.mem.list.OwnerName, ownerName)
	seen := map[string]bool{}
	for i := range dev.mem.list.Members {
		m := dev.mem.list.Members[i]
		seen[m.Account] = true
		x := p.people[m.Account]
		if x == nil {
			x = &place{}
		}
		role, teams := dev.envRole(&m, en, x.direct)
		if len(teams) > 0 && x.out {
			lost = append(lost, m.Account)
		}
		var want *Member
		if role != "" {
			m.Role = role
			want = &m
		}
		named := ""
		if en.Restricted && x.direct != RoleAdmin {
			named = x.direct
		}
		switch {
		case len(teams) > 0:
			rec.People = append(rec.People, through{Account: m.Account, Name: m.Name, Direct: named, Teams: teams, Role: role})
		case x.entry && !sameMember(x.cur, want):
			rec.People = append(rec.People, through{Account: m.Account, Name: m.Name, Direct: role, Role: role})
		}
		if want != nil {
			list.Members = append(list.Members, *want)
		}
	}
	for _, a := range p.order {
		if x := p.people[a]; !seen[a] && x.entry && x.cur != nil {
			rec.People = append(rec.People, through{Account: a, Name: x.name})
		}
	}
	sort.Slice(rec.People, func(i, j int) bool { return rec.People[i].Account < rec.People[j].Account })
	return rec, list, lost
}

// --- writing it ----------------------------------------------------------------

// writeTeams makes rec and list what v says: the record first, so every
// machine knows why the list changes. ErrMoved: v moved on, decide again.
// It reports whether it wrote anything, and errUncounted if what it wrote
// changed nothing: writing it again wouldn't either.
func (e *Engine) writeTeams(ctx context.Context, v *Vault, rec teamRecord, list memberList) (bool, error) {
	wrote := false
	cur := v.Latest(teamsPath)
	if (cur != nil || len(rec.Teams) > 0 || len(rec.People) > 0) && (v.teams.stale || !rec.same(v.teams.rec)) {
		rec.Rev = v.teams.rec.Rev + 1
		var base uint64
		if cur != nil {
			base = cur.Seq
		}
		b, _ := json.Marshal(rec)
		ver, err := v.write(ctx, vaultlog.OpPut, teamsPath, b, base)
		if err != nil {
			return wrote, err
		}
		if ver.Ignored {
			return wrote, errUncounted
		}
		wrote = true
	}
	if v.everShared() && sameTeam(v.mem.list, list) || !v.everShared() && v.Kind == "" && len(list.Members) == 0 {
		return wrote, nil // an environment says who reads it even if it's no one else
	}
	for _, m := range list.Members {
		if err := e.namePeer(m); err != nil {
			return wrote, err
		}
	}
	if err := e.widenRelay(ctx, v, list); err != nil {
		return wrote, err
	}
	var base uint64
	if l := v.Latest(membersPath); l != nil {
		base = l.Seq
	}
	b, _ := json.Marshal(list)
	ver, err := v.write(ctx, vaultlog.OpPut, membersPath, b, base)
	if err == nil && ver.Ignored {
		return wrote, errUncounted
	}
	return true, err
}

// errUncounted: this machine may not change who is in the vault, by its
// rules (a follower in it, say).
var errUncounted = errors.New("this machine may not change who reads it: do it from one that sends there")

// widenRelay tells the relay who v's member list is about to let in. It
// lets admins change the list, and passes on the machines of those in it,
// so it learns of both first. Who is taken out goes after the list says so
// (matchRelay).
func (e *Engine) widenRelay(ctx context.Context, v *Vault, next memberList) error {
	both := memberList{Members: slices.Clone(next.Members)}
	wider := v.Mine() && !slices.Equal(next.admins(), v.mem.list.admins())
	for _, m := range v.mem.list.Members {
		if next.get(m.Account) == nil {
			if m.Role == RoleAdmin && wider {
				m.Role = RoleWriter
			}
			both.Members = append(both.Members, m)
		}
	}
	if !wider && len(both.Members) == len(v.mem.list.Members) {
		return nil
	}
	return e.setRelayMembers(ctx, v, both)
}

// sealedTo returns the machines the key of rot's epoch was sealed to when
// the epoch began. Nil for the first epoch.
func sealedTo(rot *vaultlog.Entry) map[string]bool {
	var p rotatePayload
	if rot == nil || json.Unmarshal(rot.Ciphertext, &p) != nil {
		return nil
	}
	out := map[string]bool{}
	for _, g := range p.Grants {
		out[g.RecipientID] = true
	}
	return out
}

// hasOf reports whether ids holds a machine that is or was on chain st.
func hasOf(st *devicechain.State, ids map[string]bool) bool {
	for id := range ids {
		if _, _, ok := st.Ever(id); ok {
			return true
		}
	}
	return false
}

// mayKey reports whether this machine may be the one that first gives
// account a key of v. Theirs takes a project's key from its owner's
// machines, or from the admin who invited them by name: a key from anyone
// else they'd refuse, and the point they start to read at would stay
// closed to them. In an environment, any admin its project names will do.
func (v *Vault) mayKey(account string) bool {
	return v.Mine() || v.Kind == kindEnvironment || v.e.invited[v.ID+"/"+account]
}

func (e *Engine) noteInvited(v *Vault, account string) {
	if e.invited == nil {
		e.invited = map[string]bool{}
	}
	e.invited[v.ID+"/"+account] = true
}

// unkeyed lists the members without a key that this machine may give one,
// and those that have to wait for the owner's machines. An account that
// has no machines, or doesn't exist, needs none.
func (v *Vault) unkeyed() (mine, owners []string) {
	ids := sealedTo(v.lastRotate())
	chains := v.e.chains()
	for _, m := range v.mem.list.Members {
		st := chains.Account(m.Account)
		if st == nil || st.Active() == 0 || hasOf(st, ids) {
			continue
		}
		if v.mayKey(m.Account) {
			mine = append(mine, m.Account)
		} else {
			owners = append(owners, m.Account)
		}
	}
	return mine, owners
}

// strangers reports whether the key was sealed to a machine of no one in
// the member list.
func (v *Vault) strangers() bool {
	var in devicechain.Set
	for _, a := range append([]string{v.owner()}, sortedKeys(accountsOf(v.mem.list))...) {
		if st := v.e.chains().Account(a); st != nil {
			in = append(in, st)
		}
	}
	for id := range sealedTo(v.lastRotate()) {
		if _, ok := in.ChainOf(id); !ok {
			return true
		}
	}
	return false
}

// needsListKey reports whether the vault's key and its member list
// disagree in a way this machine can put right: someone taken out still
// holds the key, or someone let in doesn't.
func (v *Vault) needsListKey() bool {
	if mine, _ := v.unkeyed(); len(mine) > 0 {
		return true
	}
	if !v.strangers() {
		return false
	}
	// Someone holds the key who isn't in the list. A client from before
	// teams adds people in that order, key first: give it time to finish.
	rot := v.lastRotate()
	return rot.Seq < v.Latest(membersPath).Seq || v.e.Now().Sub(time.Unix(rot.IssuedAt, 0)) > lettingIn
}

// sealTo is who a new key of v goes to: those with access, but for members
// who have to get their first one from the owner's machines.
func (v *Vault) sealTo(ids []string) []string {
	_, wait := v.unkeyed()
	for _, a := range wait {
		st := v.e.chains().Account(a)
		ids = slices.DeleteFunc(ids, func(id string) bool { _, ok := st.Device(id); return ok })
	}
	return ids
}

// lettingIn is how long after a new key the member list that goes with it
// may take.
const lettingIn = 2 * time.Minute

// startEpochs is the epoch each member started to read at: the first of
// those in a row, up to now, whose key they were given.
func (v *Vault) startEpochs() map[string]uint64 {
	since := map[string]uint64{}
	open := map[string]bool{}
	for _, m := range v.mem.list.Members {
		open[m.Account] = true
	}
	for i := len(v.entries) - 1; i >= 0 && len(open) > 0; i-- {
		if v.entries[i].Op != vaultlog.OpRotate {
			continue
		}
		ids := sealedTo(&v.entries[i])
		for a := range open {
			if st := v.e.chains().Account(a); st != nil && hasOf(st, ids) {
				since[a] = v.entries[i].Epoch
			} else {
				delete(open, a)
			}
		}
	}
	return since
}

// readableFrom is the seq everything current has to be written at or after,
// so that every member can read it: after the list each of them goes by.
// unlisted: someone has no such list yet, and this machine may write it.
// While only another account's may, it's left to that one.
func (v *Vault) readableFrom() (seq uint64, unlisted bool) {
	done := map[uint64]bool{}
	for _, epoch := range v.startEpochs() {
		if done[epoch] {
			continue
		}
		done[epoch] = true
		if l := v.listedFrom(epoch); l > 0 {
			seq = max(seq, l)
		} else if v.mayList(epoch) {
			unlisted = true
		}
	}
	return seq, unlisted
}

// needsReseal reports whether a member can't read something current: it was
// last written before the epoch they started to read at, or before the
// member list they go by.
func (v *Vault) needsReseal() bool {
	from, unlisted := v.readableFrom()
	if unlisted {
		return true
	}
	var newest uint64
	for _, n := range v.startEpochs() {
		newest = max(newest, n)
	}
	for p, ver := range v.latest {
		if _, _, layer := splitMachinePath(p); layer || ver.Op != vaultlog.OpPut || p == basesPath {
			continue
		}
		if v.entries[ver.Seq-1].Epoch < newest || ver.Seq < from {
			return true
		}
	}
	return false
}

// finishList does what the member list of v still asks for: the relay
// serves exactly the accounts in it, the key is held by exactly them, and
// each can read everything current. All of it is worked out from the log
// (and the relay's own list), so it finishes what another run, or another
// machine, left half done.
func (e *Engine) finishList(ctx context.Context, v *Vault) error {
	if !v.everShared() {
		return nil
	}
	told := false
	for try := 0; ; try++ {
		list := v.Latest(membersPath).Seq
		due := v.needsListKey() || v.NeedsRotation()
		if due || e.listed[v.ID] != list {
			if err := e.matchRelay(ctx, v); err != nil {
				return err
			}
		}
		if err := e.learnMembers(ctx, v, due); err != nil {
			return err
		}
		if !told && slices.ContainsFunc(v.mem.list.Members, func(m Member) bool { return v.e.chains().Account(m.Account) == nil }) {
			// The relay doesn't show someone's machines: another machine
			// may have told it less since. Once more, then go on without.
			told = true
			delete(e.listed, v.ID)
			continue
		}
		if due {
			if _, err := v.rotate(ctx, func() bool { return v.needsListKey() || v.NeedsRotation() }, v.Access); err != nil {
				return err
			}
		} else if err := e.regrant(ctx, v); err != nil {
			return err
		}
		if !v.needsListKey() && v.needsReseal() {
			// Those let in read from the new key: the list that names
			// them comes first there, then everything else again.
			_, unlisted := v.readableFrom()
			if l := v.Latest(membersPath); unlisted || v.entries[l.Seq-1].Epoch != v.head.Epoch {
				if err := v.setMembers(ctx, func(l memberList) memberList { return l }); err != nil {
					return err
				}
			}
			if err := v.reseal(ctx); err != nil {
				return err
			}
		}
		if !v.needsListKey() && e.listed[v.ID] == v.Latest(membersPath).Seq {
			return nil
		}
		if try == 5 {
			return errors.New("it keeps changing on another machine")
		}
	}
}

// matchRelay makes the relay serve v to exactly the accounts in its member
// list, as it stands once the relay has been told.
func (e *Engine) matchRelay(ctx context.Context, v *Vault) error {
	for try := 0; try < 5; try++ {
		seq := v.Latest(membersPath).Seq
		l := v.mem.list
		have, admins, err := e.Client.MemberList(ctx, v.ID)
		if err != nil {
			return e.outOfTeam(v.ID, err)
		}
		var want []string
		for _, m := range l.Members {
			want = append(want, m.Account)
		}
		if !slices.Equal(sorted(have), sorted(want)) || v.Mine() && !slices.Equal(sorted(admins), sorted(l.admins())) {
			if err := e.setRelayMembers(ctx, v, l); err != nil {
				return err
			}
			// Another machine may have changed the list, and told the relay,
			// in between: the last word has to be the newest list.
			if err := v.refresh(ctx); err != nil {
				return err
			}
		}
		if v.Latest(membersPath).Seq == seq {
			if e.listed == nil {
				e.listed = map[string]uint64{}
			}
			e.listed[v.ID] = seq
			return nil
		}
	}
	return errors.New("it keeps changing on another machine")
}

// regrant hands the relay the grants of the key this machine last made
// again, once per run: it may have stopped between the two.
func (e *Engine) regrant(ctx context.Context, v *Vault) error {
	rot := v.lastRotate()
	if rot == nil || rot.AuthorID != e.Device.ID() || e.granted[v.ID] >= rot.Epoch {
		return nil
	}
	var p rotatePayload
	if err := json.Unmarshal(rot.Ciphertext, &p); err != nil {
		return err
	}
	to := v.Access()
	p.Grants = slices.DeleteFunc(p.Grants, func(g vault.Grant) bool { return !slices.Contains(to, g.RecipientID) })
	if len(p.Grants) > 0 {
		if err := e.Client.PutGrants(ctx, v.ID, p.Grants); err != nil {
			return err
		}
	}
	e.noteGranted(v.ID, rot.Epoch)
	return nil
}

func (e *Engine) noteGranted(vaultID string, epoch uint64) {
	if e.granted == nil {
		e.granted = map[string]uint64{}
	}
	e.granted[vaultID] = epoch
}

// maxTries is how often a change is decided again when other machines keep
// changing the same vault.
const maxTries = 10

// applyProject brings project v's record, member list and key in line with
// its teams (views: those this machine reads), after change, if given, has
// altered the plan. change may run more than once. It returns the accounts
// it couldn't add yet.
func (e *Engine) applyProject(ctx context.Context, v *Vault, views map[string]*teamView, change func(*teamPlan) error) ([]string, error) {
	for try := 0; ; try++ {
		p := v.foldTeams()
		if change != nil {
			if err := change(p); err != nil {
				return nil, err
			}
		}
		rec, list, held := e.resolveTeams(v, p, views)
		wrote, err := e.writeTeams(ctx, v, rec, list)
		if errors.Is(err, ErrMoved) {
			if try == maxTries {
				return held, err
			}
			if err := v.refresh(ctx); err != nil {
				return held, err
			}
			continue
		}
		if err != nil {
			return held, err
		}
		if wrote && try < maxTries {
			continue // until there's nothing left to write
		}
		return held, e.finishList(ctx, v)
	}
}

// applyEnv is applyProject for environment en (vault ev) of project dev.
func (e *Engine) applyEnv(ctx context.Context, dev, ev *Vault, en EnvEntry, change func(*teamPlan)) error {
	for try := 0; ; try++ {
		p := ev.foldTeams()
		if l := ev.Latest(membersPath); en.Restricted && en.Since > 0 && l != nil && l.Seq <= en.Since {
			for _, x := range p.people {
				x.direct = "" // from before it was restricted: no one is granted yet
			}
		}
		if change != nil {
			change(p)
		}
		rec, list, lost := resolveEnv(dev, en, p, ev.mem.list.OwnerName)
		if len(lost) > 0 {
			// Taken out of this environment by hand, from a client that
			// knows no teams: they stay out.
			if _, err := e.applyProject(ctx, dev, nil, func(p *teamPlan) error {
				for _, a := range lost {
					p.at(a).outEnvs = append(p.at(a).outEnvs, en.Vault)
				}
				return nil
			}); err != nil {
				return err
			}
			if try < maxTries {
				continue
			}
		}
		me := e.Config.AccountID
		if !ev.Mine() {
			list.OwnerName = ev.mem.list.OwnerName // the owner's to change
		}
		if !ev.Mine() && (!slices.Contains(ev.mem.list.admins(), me) || !slices.Equal(ev.mem.list.admins(), list.admins())) {
			return nil // admins come and go by the owner's machines
		}
		wrote, err := e.writeTeams(ctx, ev, rec, list)
		if errors.Is(err, ErrMoved) && try < maxTries {
			if err := ev.refresh(ctx); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if wrote && try < maxTries {
			continue
		}
		return e.finishList(ctx, ev)
	}
}

// changeProject alters who is in project v and how, then brings its
// environments along. Its teams' people are left as they are.
func (e *Engine) changeProject(ctx context.Context, v *Vault, change func(*teamPlan) error) error {
	if err := v.refresh(ctx); err != nil {
		return err
	}
	if _, err := e.applyProject(ctx, v, nil, change); err != nil {
		return err
	}
	return e.syncEnvTeams(ctx, v)
}

// --- for display ----------------------------------------------------------------

// TeamRef names a team.
type TeamRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Through says how an account is in a project: by name, through teams, or
// kept out although a team has it.
type Through struct {
	Account string `json:"account"`
	Name    string `json:"name"`
	// Direct is the role given by name ("" for none).
	Direct string    `json:"direct,omitempty"`
	Teams  []TeamRef `json:"teams"`
	// Out: taken out by hand, and kept out until let back in.
	Out bool `json:"out,omitempty"`
}

// TeamGrants are the teams the project is given to.
func (v *Vault) TeamGrants() []TeamGrant { return slices.Clone(v.teams.rec.Teams) }

// GivenTeam is a team a project is given to, for display.
type GivenTeam struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
	// Reads are the environments it reads, development first; All when
	// that is every open one, those added later included.
	Reads []string `json:"reads"`
	All   bool     `json:"all"`
}

// reads lists the environments team grant g reads, development first.
func (v *Vault) reads(g *TeamGrant) []string {
	out := []string{DefaultEnv}
	for _, en := range v.envs.list.Envs {
		if g.reaches(en) {
			out = append(out, en.Name)
		}
	}
	return out
}

// GivenTo lists the teams the project is given to, for display.
func (v *Vault) GivenTo() []GivenTeam {
	var out []GivenTeam
	for i := range v.teams.rec.Teams {
		g := &v.teams.rec.Teams[i]
		out = append(out, GivenTeam{ID: g.Team, Name: g.Name, Role: g.Role, Reads: v.reads(g), All: !g.Limited})
	}
	return out
}

// Through lists the accounts that came to the project through a team.
func (v *Vault) Through() []Through {
	var out []Through
	for _, p := range v.teams.rec.People {
		if len(p.Teams) == 0 {
			continue
		}
		t := Through{Account: p.Account, Name: cmp.Or(p.Name, short(p.Account)), Direct: p.Direct, Out: p.Out, Teams: []TeamRef{}}
		for _, id := range p.Teams {
			if g := v.teams.rec.grant(id); g != nil {
				t.Teams = append(t.Teams, TeamRef{ID: id, Name: g.Name})
			}
		}
		out = append(out, t)
	}
	return out
}

// teamNames says through which teams account is in v, for messages.
func (v *Vault) teamNames(account string) string {
	p := v.teams.rec.person(account)
	if p == nil {
		return ""
	}
	var names []string
	for _, id := range p.Teams {
		if g := v.teams.rec.grant(id); g != nil {
			names = append(names, g.Name)
		}
	}
	return andList(names)
}

func andList(xs []string) string {
	switch len(xs) {
	case 0:
		return ""
	case 1:
		return xs[0]
	}
	s := xs[0]
	for _, x := range xs[1 : len(xs)-1] {
		s += ", " + x
	}
	return fmt.Sprintf("%s and %s", s, xs[len(xs)-1])
}
