package engine

// Teams that span projects (SYNC-RULES.md §4.11, PROTOCOL.md §5.9).
//
// A team is a vault with people and no files. Who is in it is its member
// list, run by its owner and admins like a project's (team.go). What it
// reaches is written in each project (teamaccess.go) by those who run the
// project, whose machines bring the project in line when the team changes
// (SettleTeams).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/pairing"
	"github.com/1450digital/portal/internal/vaultlog"
)

const (
	kindTeam = "team"
	teamPath = ".portal/team.json"
	// maxTeamName keeps names to one line in the app.
	maxTeamName = 40
)

// RoleMember is what a team's plain members are called; its member list
// has them as readers.
const RoleMember = "member"

// TeamProject is the team's word to its people on a project it was given:
// whose it is.
type TeamProject struct {
	Vault     string `json:"vault"`
	Owner     string `json:"owner"`
	OwnerName string `json:"owner_name,omitempty"`
	Project   string `json:"project"`
}

type teamMeta struct {
	Name     string        `json:"name"`
	Deleted  bool          `json:"deleted,omitempty"`
	Projects []TeamProject `json:"projects,omitempty"`
}

func (m *teamMeta) project(vault string) *TeamProject {
	for i := range m.Projects {
		if m.Projects[i].Vault == vault {
			return &m.Projects[i]
		}
	}
	return nil
}

// IsTeam reports whether v is a team's vault.
func (v *Vault) IsTeam() bool { return v.Kind == kindTeam }

// teamMeta is the team's own record.
func (v *Vault) teamMeta() teamMeta {
	var m teamMeta
	if l := v.Latest(teamPath); l != nil && l.Op == vaultlog.OpPut {
		_ = json.Unmarshal(l.Content, &m)
	}
	return m
}

// TeamName is what the team v is called.
func (v *Vault) TeamName() string { return cmp.Or(v.teamMeta().Name, "team "+short(v.ID)) }

// countsTeamMeta: an admin of the team names it and says which projects it
// has; only its owner deletes it.
func (v *Vault) countsTeamMeta(account string, ver *Version) bool {
	if account == v.owner() {
		return true
	}
	var next teamMeta
	if ver.Op != vaultlog.OpPut || !v.manages(account) || json.Unmarshal(ver.Content, &next) != nil {
		return false
	}
	cur := v.Latest(teamPath)
	return cur == nil || next.Deleted == v.teamMeta().Deleted
}

func (v *Vault) setTeamMeta(ctx context.Context, change func(*teamMeta) error) error {
	for try := 0; ; try++ {
		m := v.teamMeta()
		before, _ := json.Marshal(m)
		if err := change(&m); err != nil {
			return err
		}
		b, _ := json.Marshal(m)
		if string(b) == string(before) {
			return nil
		}
		var base uint64
		if l := v.Latest(teamPath); l != nil {
			base = l.Seq
		}
		_, err := v.write(ctx, vaultlog.OpPut, teamPath, b, base)
		if errors.Is(err, ErrMoved) && try < maxTries {
			if err := v.refresh(ctx); err != nil {
				return err
			}
			continue
		}
		return err
	}
}

// teamView is a team as this machine reads it, for applying it to projects.
type teamView struct {
	id, name, owner, ownerName string
	head                       uint64
	gone                       bool
	people                     []Member // the owner first
	meta                       teamMeta
}

// viewOf returns the team for applying it, or nil if this account isn't in
// it or this machine may not have all of it.
func (e *Engine) viewOf(t *Vault) *teamView {
	if t == nil || !t.IsTeam() || t.RoleOf(e.Config.AccountID) == "" || t.heldBack() {
		return nil
	}
	m := t.teamMeta()
	tv := &teamView{id: t.ID, name: t.TeamName(), owner: t.owner(), ownerName: t.mem.list.OwnerName, head: t.Head(), gone: m.Deleted, meta: m}
	tv.people = append(tv.people, Member{Account: t.owner(), Name: cmp.Or(t.mem.list.OwnerName, short(t.owner()))})
	for _, x := range t.mem.list.Members {
		tv.people = append(tv.people, Member{Account: x.Account, Name: x.Name})
	}
	return tv
}

// heldBack reports whether the relay is keeping part of team t from this
// machine, as a machine that runs the team has seen more of it. A plain
// member's word isn't enough: it would keep a removal from being applied.
func (v *Vault) heldBack() bool {
	for id, n := range v.seen {
		if _, ok := v.receipts[id]; ok && n > v.head.Seq && id != v.e.Device.ID() && v.manages(v.accountOf(id)) {
			return true
		}
	}
	return false
}

// vouches reports whether the team's people will trust project v, and a
// key account me makes for it. They take the team's word on whose project
// it is, and nobody's on who else runs it: only the owner's machines let
// someone in through a team.
func (tv *teamView) vouches(v *Vault, me string) bool {
	if me != v.owner() {
		return false
	}
	p := tv.meta.project(v.ID)
	return p == nil && v.owner() == tv.owner || p != nil && p.Owner == v.owner()
}

func checkTeamName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		return "", errors.New("give the team a name")
	}
	if utf8.RuneCountInString(name) > maxTeamName {
		return "", fmt.Errorf("that name is too long: %d characters at most", maxTeamName)
	}
	return name, nil
}

// CreateTeam makes a team owned by this account; as is what its people see
// this person called.
func (e *Engine) CreateTeam(ctx context.Context, name, as string) (*Vault, error) {
	name, err := checkTeamName(name)
	if err != nil {
		return nil, err
	}
	if e.Config.Follower() {
		return nil, errors.New("this machine is a follower, so it doesn't run teams: do it on a machine that sends")
	}
	ts, err := e.Teams(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		if t.Mine() && strings.EqualFold(t.TeamName(), name) {
			return nil, fmt.Errorf("you already have a team called %s", t.TeamName())
		}
	}
	to, err := e.NewProjectMachines(ctx)
	if err != nil {
		return nil, err
	}
	t, err := e.createVault(ctx, projectMeta{Kind: kindTeam}, to)
	if err != nil {
		return nil, err
	}
	if err := t.setTeamMeta(ctx, func(m *teamMeta) error { m.Name = name; return nil }); err != nil {
		return nil, err
	}
	if as = strings.TrimSpace(as); as != "" {
		// Like an invite's: what the team calls its owner.
		if err := t.setMembers(ctx, func(l memberList) memberList { l.OwnerName = as; return l }); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// Teams opens the teams this account is in, by name. Deleted ones are left
// out.
func (e *Engine) Teams(ctx context.Context) ([]*Vault, error) {
	o, err := e.OpenAll(ctx)
	if err != nil {
		return nil, err
	}
	var out []*Vault
	for _, v := range o.Vaults { // one that can't be opened stops no other
		if v.IsTeam() && !v.teamMeta().Deleted && v.TeamSetUp() {
			out = append(out, v)
		}
	}
	sortTeams(out)
	return out, nil
}

// TeamSetUp reports whether the team has been named: one whose making was
// cut short hasn't, and is never shown.
func (v *Vault) TeamSetUp() bool { return v.Latest(teamPath) != nil }

func sortTeams(ts []*Vault) {
	sort.Slice(ts, func(i, j int) bool {
		a, b := strings.ToLower(ts[i].TeamName()), strings.ToLower(ts[j].TeamName())
		if a != b {
			return a < b
		}
		return ts[i].ID < ts[j].ID
	})
}

// FindTeam resolves a team by name or ID (or its start).
func (e *Engine) FindTeam(ctx context.Context, name string) (*Vault, error) {
	ts, err := e.Teams(ctx)
	if err != nil {
		return nil, err
	}
	var found []*Vault
	for _, t := range ts {
		if strings.EqualFold(t.TeamName(), strings.TrimSpace(name)) || t.ID == name || len(name) >= 6 && strings.HasPrefix(t.ID, name) {
			found = append(found, t)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("you're in no team called %q (`portal teams` lists them)", name)
	case 1:
		return found[0], nil
	}
	return nil, fmt.Errorf("%d teams are called %q: use the ID from `portal teams`", len(found), name)
}

// mayRunTeam: only machines that send of a team's owner and admins change
// it.
func (e *Engine) mayRunTeam(t *Vault) error {
	if !t.IsTeam() || t.teamMeta().Deleted {
		return errors.New("that team is gone")
	}
	if !t.Manages() {
		return fmt.Errorf("%s runs the team %s: ask them, or one of its admins", t.accountName(t.owner()), t.TeamName())
	}
	if e.Config.Follower() {
		return errors.New("this machine is a follower, so it doesn't run teams: do it on a machine that sends")
	}
	return nil
}

// RunsTeam reports whether this machine may change the team t.
func (e *Engine) RunsTeam(t *Vault) bool { return e.mayRunTeam(t) == nil }

// RenameTeam changes what a team is called.
func (e *Engine) RenameTeam(ctx context.Context, t *Vault, name string) error {
	if err := e.mayRunTeam(t); err != nil {
		return err
	}
	name, err := checkTeamName(name)
	if err != nil {
		return err
	}
	return t.setTeamMeta(ctx, func(m *teamMeta) error { m.Name = name; return nil })
}

// changeTeamList changes who is in team t, then finishes it: the relay's
// list, the key, and what those let in read.
func (e *Engine) changeTeamList(ctx context.Context, t *Vault, change func(memberList) memberList) error {
	next := change(memberList{OwnerName: t.mem.list.OwnerName, Members: slices.Clone(t.mem.list.Members)})
	if err := e.widenRelay(ctx, t, next); err != nil {
		return err
	}
	if err := t.setMembers(ctx, change); err != nil {
		return err
	}
	return e.finishList(ctx, t)
}

// joinTeam adds m to team t: the last step of an invite.
func (e *Engine) joinTeam(ctx context.Context, t *Vault, m Member, ownerName string) error {
	if err := t.refresh(ctx); err != nil {
		return err
	}
	if err := e.mayRunTeam(t); err != nil {
		return err
	}
	if t.RoleOf(m.Account) != "" {
		return fmt.Errorf("%s is already in %s", t.accountName(m.Account), t.TeamName())
	}
	if err := e.namePeer(m); err != nil {
		return err
	}
	mine := t.Mine()
	e.noteInvited(t, m.Account)
	return e.changeTeamList(ctx, t, func(l memberList) memberList {
		if mine && ownerName != "" {
			l.OwnerName = ownerName
		}
		l.Members = append(slices.DeleteFunc(l.Members, func(x Member) bool { return x.Account == m.Account }), m)
		return l
	})
}

// SetTeamRole makes a member of team t an admin of it, or a plain member.
func (e *Engine) SetTeamRole(ctx context.Context, t *Vault, who, role string) (Member, error) {
	if err := e.mayRunTeam(t); err != nil {
		return Member{}, err
	}
	want := map[string]string{RoleAdmin: RoleAdmin, RoleMember: RoleReader}[role]
	if want == "" {
		return Member{}, fmt.Errorf("unknown role %q: admin or member", role)
	}
	m, err := t.findIn(who, t.TeamName())
	if err != nil || m.Role == want {
		return m, err
	}
	if !t.Mine() {
		return m, fmt.Errorf("only %s makes or unmakes admins of %s", t.accountName(t.owner()), t.TeamName())
	}
	m.Role = want
	return m, e.changeTeamList(ctx, t, func(l memberList) memberList {
		if x := l.get(m.Account); x != nil {
			x.Role = want
		}
		return l
	})
}

// LeaveTeam takes someone out of team t: the team moves to a new key, then
// every project this machine runs takes them out of what only this team
// gave them. The result says what that reached and what is left to do.
func (e *Engine) LeaveTeam(ctx context.Context, t *Vault, who string) (Member, *TeamResult, error) {
	if err := e.mayRunTeam(t); err != nil {
		return Member{}, nil, err
	}
	m, err := t.findIn(who, t.TeamName())
	if err != nil {
		return m, nil, err
	}
	if m.Role == RoleAdmin && !t.Mine() {
		return m, nil, fmt.Errorf("%s is an admin of %s: only %s takes admins out", m.Name, t.TeamName(), t.accountName(t.owner()))
	}
	was := e.readingOf(ctx, t.ID)
	if err := e.changeTeamList(ctx, t, func(l memberList) memberList {
		l.Members = slices.DeleteFunc(l.Members, func(x Member) bool { return x.Account == m.Account })
		return l
	}); err != nil {
		return m, nil, err
	}
	res, err := e.settled(ctx, t.ID, was)
	return m, res, err
}

// DeleteTeam ends a team: every project takes out those who came through
// it alone.
func (e *Engine) DeleteTeam(ctx context.Context, t *Vault) (*TeamResult, error) {
	if err := e.mayRunTeam(t); err != nil {
		return nil, err
	}
	if !t.Mine() {
		return nil, fmt.Errorf("only %s deletes %s", t.accountName(t.owner()), t.TeamName())
	}
	was := e.readingOf(ctx, t.ID)
	if err := t.setTeamMeta(ctx, func(m *teamMeta) error { m.Deleted = true; return nil }); err != nil {
		return nil, err
	}
	return e.settled(ctx, t.ID, was)
}

// TeamAccess is what to give a team of a project.
type TeamAccess struct {
	Role string // RoleWriter or RoleReader
	// Limited: development and Envs (names) only; otherwise development
	// and every open environment.
	Limited bool
	Envs    []string
}

// GiveTeam gives team t the project v, or changes what it has of it. Both
// have to be run by this account.
func (e *Engine) GiveTeam(ctx context.Context, t, v *Vault, a TeamAccess) (*TeamResult, error) {
	if err := e.mayManageTeam(v); err != nil {
		return nil, err
	}
	if err := e.mayRunTeam(t); err != nil {
		return nil, err
	}
	if t.RoleOf(v.owner()) == "" {
		return nil, fmt.Errorf("%s has to be in %s first: the project is theirs, and only their machines let a team's people in", v.accountName(v.owner()), t.TeamName())
	}
	if a.Role != RoleWriter && a.Role != RoleReader {
		return nil, fmt.Errorf("unknown role %q: writer or reader (admins of a project are made by name)", a.Role)
	}
	if err := v.refresh(ctx); err != nil {
		return nil, err
	}
	g := TeamGrant{Team: t.ID, Owner: t.owner(), Name: t.TeamName(), Role: a.Role, Limited: a.Limited}
	if len(a.Envs) > 0 && !a.Limited {
		return nil, errors.New("choose environments, or give every open one: not both")
	}
	for _, name := range a.Envs {
		if name == DefaultEnv || slices.ContainsFunc(g.Envs, func(r EnvRef) bool { return r.Name == name }) {
			continue // development is always included
		}
		en := v.Environments().entry(name)
		if en == nil {
			return nil, fmt.Errorf("%s has no environment called %s", v.ProjectID, name)
		}
		if _, err := e.EnvVault(ctx, v, name); errors.Is(err, ErrNoAccess) {
			return nil, fmt.Errorf("this machine can't read %s, so it can't let anyone in: do this on one that does", name)
		} else if err != nil {
			return nil, err
		}
		g.Envs = append(g.Envs, EnvRef{Name: en.Name, Vault: en.Vault})
	}
	was := e.readingOf(ctx, t.ID)
	// The team's word first: without it the people's machines wouldn't
	// trust what they're given.
	if err := e.vouchFor(ctx, t, v); err != nil {
		return nil, err
	}
	views := map[string]*teamView{t.ID: e.viewOf(t)}
	if views[t.ID] == nil {
		return nil, errors.New("the relay isn't showing this machine all of the team: try again in a moment")
	}
	if _, err := e.applyProject(ctx, v, views, func(p *teamPlan) error {
		if i := slices.IndexFunc(p.teams, func(x TeamGrant) bool { return x.Team == t.ID }); i >= 0 {
			p.teams[i] = g
		} else {
			p.teams = append(p.teams, g)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return e.settled(ctx, t.ID, was)
}

// TakeTeam takes the project v off a team. Running the project is enough.
func (e *Engine) TakeTeam(ctx context.Context, team string, v *Vault) (*TeamResult, error) {
	if err := e.mayManageTeam(v); err != nil {
		return nil, err
	}
	if v.teams.rec.grant(team) == nil {
		return nil, fmt.Errorf("that team doesn't have %s", v.ProjectID)
	}
	was := e.readingOf(ctx, team)
	if err := e.changeProject(ctx, v, func(p *teamPlan) error {
		p.teams = slices.DeleteFunc(p.teams, func(g TeamGrant) bool { return g.Team == team })
		return nil
	}); err != nil {
		return nil, err
	}
	return e.settled(ctx, team, was)
}

// LetBackIn lets someone taken out of project v by hand have what their
// teams give them again.
func (e *Engine) LetBackIn(ctx context.Context, v *Vault, who string) (Through, error) {
	if err := e.mayManageTeam(v); err != nil {
		return Through{}, err
	}
	if !v.Mine() {
		return Through{}, fmt.Errorf("only %s lets someone back in who came through a team", v.accountName(v.owner()))
	}
	var found []Through
	for _, t := range v.Through() {
		if t.Out && (strings.EqualFold(t.Name, who) || t.Account == who || len(who) >= 6 && strings.HasPrefix(t.Account, who)) {
			found = append(found, t)
		}
	}
	if len(found) != 1 {
		return Through{}, fmt.Errorf("no one called %q is kept out of this project", who)
	}
	a := found[0]
	if err := v.refresh(ctx); err != nil {
		return a, err
	}
	// Those who come back start to read at a new key, like anyone let in:
	// the teams have to be at hand to vouch for it.
	o, err := e.OpenAll(ctx)
	if err != nil {
		return a, err
	}
	views := e.viewsOf(o)
	held, err := e.applyProject(ctx, v, views, func(p *teamPlan) error {
		p.at(a.Account).out = false
		return nil
	})
	if err != nil {
		return a, err
	}
	if slices.Contains(held, a.Account) {
		return a, fmt.Errorf("%s has to be let back in by someone who is in %s too", a.Name, v.teamNames(a.Account))
	}
	return a, e.syncEnvTeams(ctx, v)
}

// vouchFor records in team t whose project v is.
func (e *Engine) vouchFor(ctx context.Context, t, v *Vault) error {
	return t.setTeamMeta(ctx, func(m *teamMeta) error {
		p := m.project(v.ID)
		if p == nil {
			m.Projects = append(m.Projects, TeamProject{Vault: v.ID})
			p = &m.Projects[len(m.Projects)-1]
		}
		p.Owner, p.Project = v.owner(), v.ProjectID
		p.OwnerName = cmp.Or(v.mem.list.OwnerName, p.OwnerName)
		if v.Mine() {
			p.OwnerName = cmp.Or(p.OwnerName, e.PeerNameOf(t))
		}
		return nil
	})
}

// --- keeping projects in line ------------------------------------------------------

// Projects are the opened projects.
func (o *Opened) Projects() []*Vault {
	var out []*Vault
	for _, v := range o.Vaults {
		if v.Kind == "" && !v.Deleted {
			out = append(out, v)
		}
	}
	return out
}

// Teams are the opened teams, deleted ones included.
func (o *Opened) Teams() []*Vault {
	var out []*Vault
	for _, v := range o.Vaults {
		if v.IsTeam() && v.TeamSetUp() {
			out = append(out, v)
		}
	}
	sortTeams(out)
	return out
}

func (o *Opened) get(id string) *Vault {
	for _, v := range o.Vaults {
		if v.ID == id {
			return v
		}
	}
	return nil
}

func (e *Engine) viewsOf(o *Opened) map[string]*teamView {
	out := map[string]*teamView{}
	for _, t := range o.Teams() {
		if tv := e.viewOf(t); tv != nil && e.Offline == nil {
			out[t.ID] = tv
		}
	}
	return out
}

// SettleTeams brings every project this machine runs in line with the
// teams that have it, and finishes what another run or machine left undone.
// One project failing doesn't stop the others. It returns what failed, by
// vault; each is tried again the next time.
func (e *Engine) SettleTeams(ctx context.Context, o *Opened) map[string]error {
	failed := map[string]error{}
	if e.Offline != nil || e.Config.Follower() {
		return failed
	}
	teams := o.Teams()
	for _, t := range teams {
		if !t.Manages() {
			continue
		}
		if !t.everShared() {
			if _, err := t.RotateIfNeeded(ctx); err != nil {
				failed[t.ID] = err
			}
		}
		if err := e.finishList(ctx, t); err != nil {
			failed[t.ID] = err
			continue
		}
		if t.teamMeta().Deleted {
			continue
		}
		if err := e.tendTeam(ctx, t, o); err != nil {
			failed[t.ID] = err
		}
	}
	views := e.viewsOf(o)
	for _, v := range o.Projects() {
		if !v.Manages() || e.Follows(v) {
			continue
		}
		var err error
		if v.hasTeams() {
			_, err = e.applyProject(ctx, v, views, nil)
		} else {
			err = e.finishList(ctx, v)
		}
		if serr := e.syncEnvs(ctx, v, o); err == nil {
			err = serr
		}
		if err != nil {
			failed[v.ID] = err
		}
	}
	return failed
}

// tendTeam keeps the team's word on its projects true: the ones that have
// it, their names and whose they are.
func (e *Engine) tendTeam(ctx context.Context, t *Vault, o *Opened) error {
	for _, v := range o.Projects() {
		if v.teams.rec.grant(t.ID) == nil {
			continue
		}
		if err := e.vouchFor(ctx, t, v); err != nil {
			return err
		}
	}
	return t.setTeamMeta(ctx, func(m *teamMeta) error {
		m.Projects = slices.DeleteFunc(m.Projects, func(p TeamProject) bool {
			v := o.get(p.Vault)
			return v != nil && (v.Deleted || v.teams.rec.grant(t.ID) == nil)
		})
		return nil
	})
}

// --- what a change did ---------------------------------------------------------------

// TeamResult says what a change to a team reached.
type TeamResult struct {
	// Exposed lists, per project, the keys and files people could read
	// until now and no longer do: worth changing where they're issued.
	Exposed map[string][]string `json:"exposed,omitempty"`
	// Rotated are the projects (and "project · environment") whose key
	// changed because someone lost them.
	Rotated []string `json:"rotated,omitempty"`
	// Pending lists what isn't done yet, per project, and why.
	Pending []TeamPending `json:"pending,omitempty"`
}

// TeamPending is a project a team's change hasn't fully reached.
type TeamPending struct {
	Project string `json:"project"`
	Why     string `json:"why"`
}

// reading is who reads what of the projects a team has, before a change.
type reading struct {
	accounts map[string]bool
	keys     []string
	// unread, for an environment this machine can't change, is its entry:
	// accounts are then who should read it.
	unread *EnvEntry
}

// readingOf notes who reads each project team has, and its environments.
func (e *Engine) readingOf(ctx context.Context, team string) map[string]reading {
	out := map[string]reading{}
	o, err := e.OpenAll(ctx)
	if err != nil {
		return out
	}
	for _, v := range o.Projects() {
		if v.teams.rec.grant(team) == nil || !v.Manages() {
			continue
		}
		for name, r := range e.readingIn(ctx, v) {
			out[name] = r
		}
	}
	return out
}

func (e *Engine) readingIn(ctx context.Context, v *Vault) map[string]reading {
	out := map[string]reading{v.ProjectID: {accounts: accountsOf(v.mem.list), keys: v.readable()}}
	_ = e.eachEnv(ctx, v, func(ev *Vault) error {
		if !e.Follows(ev) {
			out[v.ProjectID+" · "+ev.Environment] = reading{accounts: accountsOf(ev.mem.list), keys: ev.readable()}
		}
		return nil
	})
	for _, en := range v.Environments().Envs {
		name := v.ProjectID + " · " + en.Name
		if _, ok := out[name]; ok {
			continue
		}
		r := reading{accounts: map[string]bool{}, unread: &en}
		for _, m := range v.mem.list.Members {
			if role, _ := v.envRole(&m, en, ""); role != "" {
				r.accounts[m.Account] = true
			}
		}
		out[name] = r
	}
	return out
}

// stillServed says who of lost the relay still serves environment en of
// project v to, which this machine can't take them out of. Those out of the
// project altogether are stillIn's.
func (e *Engine) stillServed(ctx context.Context, v *Vault, en *EnvEntry, lost []string) string {
	have, _, err := e.Client.MemberList(ctx, en.Vault)
	var names []string
	for _, a := range lost {
		if v.RoleOf(a) != "" && (err != nil || slices.Contains(have, a)) {
			names = append(names, v.accountName(a))
		}
	}
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("%s may still read %s, which this machine can't change: a machine that runs it takes them out", andList(names), en.Name)
}

// settled brings the team's projects in line, and compares who reads them
// with was.
func (e *Engine) settled(ctx context.Context, team string, was map[string]reading) (*TeamResult, error) {
	res := &TeamResult{}
	o, err := e.OpenAll(ctx)
	if err != nil {
		// The change itself is made; what it means for the projects isn't.
		res.Pending = []TeamPending{{Project: "its projects", Why: "couldn't be reached: " + err.Error()}}
		return res, nil
	}
	failed := e.SettleTeams(ctx, o)
	now := map[string]reading{}
	of := map[string]*Vault{}
	for _, v := range o.Projects() {
		if v.Manages() {
			if _, ok := was[v.ProjectID]; ok {
				for name, r := range e.readingIn(ctx, v) {
					now[name], of[name] = r, v
				}
			}
		}
	}
	for _, name := range sortedKeys(was) {
		n, ok := now[name]
		if !ok {
			continue
		}
		var lost []string
		for _, a := range sortedKeys(was[name].accounts) {
			if !n.accounts[a] {
				lost = append(lost, a)
			}
		}
		if len(lost) == 0 {
			continue
		}
		if n.unread != nil {
			if why := e.stillServed(ctx, of[name], n.unread, lost); why != "" {
				res.Pending = append(res.Pending, TeamPending{Project: of[name].ProjectID, Why: why})
			}
			continue
		}
		res.Rotated = append(res.Rotated, name)
		if len(was[name].keys) > 0 {
			if res.Exposed == nil {
				res.Exposed = map[string][]string{}
			}
			res.Exposed[name] = was[name].keys
		}
	}
	if t := o.get(team); t != nil {
		res.Pending = append(res.Pending, e.TeamInfo(ctx, t, o, failed).pending()...)
	}
	return res, nil
}

// --- for display --------------------------------------------------------------------

// TeamInfo is a team as the app and the CLI show it.
type TeamInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Owner     string `json:"owner"`
	OwnerName string `json:"owner_name"`
	Me        string `json:"me"`   // this account
	Role      string `json:"role"` // this account's: owner, admin or member
	// Runs: this machine may change who is in it, its name and its
	// projects. Mine: this account owns it.
	Runs    bool         `json:"runs"`
	Mine    bool         `json:"mine"`
	Deleted bool         `json:"deleted,omitempty"`
	People  []TeamPerson `json:"people"`
	Reach   []TeamReach  `json:"projects"`
	// Error: the team itself isn't up to date, and why.
	Error string `json:"error,omitempty"`
}

// TeamPerson is someone in a team.
type TeamPerson struct {
	Account string `json:"account"`
	Name    string `json:"name"`
	Role    string `json:"role"` // owner, admin or member
}

// TeamReach is a project a team has.
type TeamReach struct {
	VaultID string `json:"vault_id"`
	Project string `json:"project"`
	// Owner is who the project belongs to.
	Owner string `json:"owner"`
	Role  string `json:"role,omitempty"`
	// Reads are the environments the team reads, development first; All
	// when that is every open one, those added later included.
	Reads []string `json:"reads"`
	All   bool     `json:"all"`
	// Runs: this machine may change what the team has of it.
	Runs bool `json:"runs"`
	// Joining aren't in yet, Leaving still read it, KeptOut were taken out
	// of it by hand. Names.
	Joining []string `json:"joining,omitempty"`
	Leaving []string `json:"leaving,omitempty"`
	KeptOut []string `json:"kept_out,omitempty"`
	// Rekeying: it still has to move to a new key.
	Rekeying bool `json:"rekeying,omitempty"`
	// Stuck says who still reads an environment this machine can't take
	// them out of.
	Stuck string `json:"stuck,omitempty"`
	// Unread: this machine can't read the project (not let in yet, or not
	// reachable: Error).
	Unread bool   `json:"unread,omitempty"`
	Error  string `json:"error,omitempty"`
	// Waiting says whose machine finishes it, when this one can't.
	Waiting string `json:"waiting,omitempty"`
	// Older names machines that run the project on a Portal from before
	// teams.
	Older []string `json:"older,omitempty"`
	// Undone is Why, for the app.
	Undone string `json:"undone,omitempty"`
}

// Done reports whether the project is as the team says it should be.
func (r *TeamReach) Done() bool {
	return len(r.Joining)+len(r.Leaving) == 0 && r.Stuck == "" && !r.Rekeying && !r.Unread && r.Error == ""
}

// Why says what's left to do, in a sentence.
func (r *TeamReach) Why() string {
	var s string
	switch {
	case r.Done():
		return ""
	case len(r.Leaving) > 0:
		s = andList(r.Leaving) + " can still read it"
	case r.Stuck != "":
		return r.Stuck
	case len(r.Joining) > 0:
		s = andList(r.Joining) + plural(len(r.Joining), " isn't", " aren't") + " in yet"
	case r.Rekeying:
		s = "it still has to move to a new key"
	case r.Unread && r.Error == "":
		s = "you aren't let in yet"
	default:
		s = "it couldn't be brought up to date"
	}
	switch {
	case r.Error != "":
		s += ": " + r.Error
	case r.Waiting != "":
		s += ": waiting for " + r.Waiting
	}
	return s
}

func (t *TeamInfo) pending() []TeamPending {
	var out []TeamPending
	for i := range t.Reach {
		if r := &t.Reach[i]; !r.Done() {
			out = append(out, TeamPending{Project: r.Project, Why: r.Why()})
		}
	}
	return out
}

// TeamRoleOf is an account's role in team t: owner, admin or member.
func (v *Vault) TeamRoleOf(account string) string {
	if r := v.RoleOf(account); r != RoleReader && r != RoleWriter {
		return r
	}
	return RoleMember
}

// TeamInfo describes team t: its people, what it reaches and what isn't
// done yet. failed are the errors of the last SettleTeams.
func (e *Engine) TeamInfo(ctx context.Context, t *Vault, o *Opened, failed map[string]error) *TeamInfo {
	me := e.Config.AccountID
	meta := t.teamMeta()
	out := &TeamInfo{ID: t.ID, Name: t.TeamName(), Owner: t.owner(), OwnerName: t.accountName(t.owner()), Me: me,
		Role: t.TeamRoleOf(me), Runs: e.RunsTeam(t), Mine: t.Mine(), Deleted: meta.Deleted, Reach: []TeamReach{}}
	if err := failed[t.ID]; err != nil {
		out.Error = err.Error()
	}
	in := map[string]string{}
	if !meta.Deleted {
		in[t.owner()] = t.accountName(t.owner())
		out.People = append(out.People, TeamPerson{Account: t.owner(), Name: in[t.owner()], Role: RoleOwner})
		for _, m := range t.mem.list.Members {
			in[m.Account] = m.Name
			out.People = append(out.People, TeamPerson{Account: m.Account, Name: m.Name, Role: t.TeamRoleOf(m.Account)})
		}
	}
	if out.People == nil {
		out.People = []TeamPerson{}
	}
	seen := map[string]bool{}
	for _, v := range o.Projects() {
		if v.teams.rec.grant(t.ID) != nil {
			seen[v.ID] = true
			out.Reach = append(out.Reach, e.teamReach(ctx, o, v, t, in, failed[v.ID]))
		}
	}
	for _, p := range meta.Projects {
		if seen[p.Vault] || o.get(p.Vault) != nil || meta.Deleted && o.Failed[p.Vault] == nil {
			continue
		}
		r := TeamReach{VaultID: p.Vault, Project: p.Project, Owner: p.OwnerName, Reads: []string{}, Unread: true, Waiting: cmp.Or(p.OwnerName, "the project's owner")}
		if err := o.Failed[p.Vault]; err != nil && !errors.Is(err, ErrNotTrusted) {
			r.Error, r.Waiting = err.Error(), ""
		}
		out.Reach = append(out.Reach, r)
	}
	for i := range out.Reach {
		out.Reach[i].Undone = out.Reach[i].Why()
	}
	sort.SliceStable(out.Reach, func(i, j int) bool { return out.Reach[i].Project < out.Reach[j].Project })
	return out
}

func (e *Engine) teamReach(ctx context.Context, o *Opened, v, t *Vault, in map[string]string, err error) TeamReach {
	g := v.teams.rec.grant(t.ID)
	r := TeamReach{VaultID: v.ID, Project: v.ProjectID, Owner: v.accountName(v.owner()), Role: g.Role, All: !g.Limited, Reads: v.reads(g),
		Runs: e.mayManageTeam(v) == nil, Rekeying: v.Manages() && v.needsListKey()}
	if v.Mine() {
		r.Owner = cmp.Or(v.mem.list.OwnerName, e.PeerNameOf(t))
	}
	for _, a := range sortedKeys(in) {
		p := v.teams.rec.person(a)
		switch {
		case a == v.owner():
		case p != nil && p.Out && v.mem.list.get(a) != nil:
			// The record comes first: the list still has to follow.
			r.Leaving = append(r.Leaving, in[a])
		case p != nil && p.Out:
			r.KeptOut = append(r.KeptOut, in[a])
		case p == nil || !slices.Contains(p.Teams, t.ID) || v.mem.list.get(a) == nil:
			if m := v.mem.list.get(a); m == nil || !v.isService(m) {
				r.Joining = append(r.Joining, in[a])
			}
		}
	}
	for _, p := range v.teams.rec.People {
		_, still := in[p.Account]
		listed := v.mem.list.get(p.Account) != nil
		if !still && (slices.Contains(p.Teams, t.ID) && (!p.Out || listed) || p.Role == "" && listed) {
			r.Leaving = append(r.Leaving, cmp.Or(p.Name, short(p.Account)))
		}
	}
	if v.Manages() {
		r.Stuck = e.stillIn(ctx, o, v)
	}
	if err != nil {
		r.Error = err.Error()
	} else if !r.Done() && (!r.Runs || len(r.Joining) > 0 && !v.Mine()) {
		r.Waiting = r.Owner // someone new is let in by the owner's machines
		if _, ok := in[v.owner()]; !ok && len(r.Joining) > 0 {
			r.Waiting += ", who isn't in the team"
		}
	}
	for _, id := range v.OlderForTeams() {
		r.Older = append(r.Older, v.Person(id))
	}
	return r
}

// stillIn says who reads an environment of project v without being in the
// project any more, where this machine can't take them out: it can't read
// the environment, or only follows there. The relay knows whom it serves.
func (e *Engine) stillIn(ctx context.Context, o *Opened, v *Vault) string {
	for _, en := range v.envs.list.Envs {
		ev := o.get(en.Vault)
		if ev != nil && !e.Follows(ev) || ev == nil && (o.Failed[en.Vault] != nil || e.Offline != nil) {
			continue
		}
		accounts, known := o.left[en.Vault]
		if !known {
			if ev != nil {
				accounts = sortedKeys(accountsOf(ev.mem.list))
			} else if accounts, _, _ = e.Client.MemberList(ctx, en.Vault); accounts == nil {
				accounts = []string{}
			}
			accounts = slices.DeleteFunc(accounts, func(a string) bool { return v.RoleOf(a) != "" })
			if o.left == nil {
				o.left = map[string][]string{}
			}
			o.left[en.Vault] = accounts
		}
		if len(accounts) == 0 {
			continue
		}
		var names []string
		for _, a := range accounts {
			names = append(names, v.accountName(a))
		}
		why := "this machine can't read"
		if ev != nil {
			why = "this machine only follows in"
		}
		return fmt.Sprintf("%s can still read %s, which %s: a machine that runs it takes them out", andList(names), en.Name, why)
	}
	return ""
}

// teamOffer is what an invite to t says it reaches.
func (e *Engine) teamOffer(ctx context.Context, t *Vault) []pairing.TeamProject {
	o, err := e.OpenAll(ctx)
	if err != nil {
		return nil
	}
	var out []pairing.TeamProject
	for _, r := range e.TeamInfo(ctx, t, o, nil).Reach {
		if r.Role == "" || len(out) == 50 {
			continue
		}
		p := pairing.TeamProject{Project: r.Project, Role: r.Role}
		if !r.All {
			p.Envs = r.Reads
		}
		out = append(out, p)
	}
	return out
}

// namePeer remembers what an account is called, the first time it's seen.
func (e *Engine) namePeer(m Member) error {
	p, err := e.Home.LoadPeer(m.Account)
	if err != nil || p != nil && p.Name != "" || m.Account == e.Config.AccountID {
		return err
	}
	if p == nil {
		p = &home.Peer{Account: m.Account}
	}
	p.Name = m.Name
	return e.Home.SavePeer(p)
}

// noteTeam keeps what a team says of its projects on this machine: which
// account owns each (PROTOCOL.md §5.9). Once this machine opened a project
// it knows that itself, and no team changes it.
func (e *Engine) noteTeam(t *Vault) error {
	if !t.IsTeam() || t.RoleOf(e.Config.AccountID) == "" {
		return nil
	}
	changed := false
	for _, p := range t.teamMeta().Projects {
		if o, sure := e.knownOwner(p.Vault); p.Owner == e.Config.AccountID || sure && o != p.Owner {
			continue
		}
		cur := e.Config.TeamProjects[p.Vault].Owner
		if cur == p.Owner || cur != "" && !e.Client.Lists(p.Vault, p.Owner) {
			continue // put right only when that account really has it
		}
		if e.Config.TeamProjects == nil {
			e.Config.TeamProjects = map[string]home.TeamProject{}
		}
		e.Config.TeamProjects[p.Vault] = home.TeamProject{Owner: p.Owner}
		changed = true
		if p.OwnerName != "" {
			if err := e.namePeer(Member{Account: p.Owner, Name: p.OwnerName}); err != nil {
				return err
			}
		}
	}
	if !changed {
		return nil
	}
	return e.Home.SaveConfig(e.Config)
}
