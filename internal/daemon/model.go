package daemon

import (
	"context"
	"errors"
	"path"
	"slices"
	"sort"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/version"
)

// Model is everything the desktop app shows, rebuilt on every sync and
// served from memory. Key names and masked values only: never a secret.
type Model struct {
	Built     time.Time     `json:"built"`
	Me        string        `json:"me"`
	Machines  []Machine     `json:"machines"`
	Projects  []Project     `json:"projects"`
	Teams     []Team        `json:"teams"` // the teams this account is in
	// Person is what this person is called, as far as the machine knows
	// (git's user.name): what the app suggests when a team will see it.
	Person string `json:"person,omitempty"`
	Conflicts []ConflictRef `json:"conflicts"`
	History   []Event       `json:"history"` // newest first, across projects
}

// Machine is one device on the account.
type Machine struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Self     bool      `json:"self"`
	Kit      bool      `json:"kit,omitempty"`       // the paper recovery kit, not a machine
	LastSeen time.Time `json:"last_seen,omitempty"` // newest signed receipt
	// NewProjects: it gets every new project, rather than only those given.
	NewProjects bool `json:"new_projects"`
	// Version is the Portal version its newest receipt reports. Older: it
	// reports none, so it runs alpha.6 or earlier (known only once the
	// relay passes versions on).
	Version string `json:"version,omitempty"`
	Older   bool   `json:"older,omitempty"`
}

// Cell is one project on one machine in the sync map.
type Cell struct {
	State  string `json:"state"` // synced, behind, conflict, none
	Behind uint64 `json:"behind,omitempty"`
}

// Project is one vault.
type Project struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	VaultID string          `json:"vault_id"`
	Files   []ProjectFile   `json:"files"`
	Secrets int             `json:"secrets"`
	Sync    map[string]Cell `json:"sync"`   // by machine ID
	Access  []string        `json:"access"` // machines that can read it
	Policy  ProjectPolicy   `json:"policy"`
	// Team is set for a project shared with other accounts (T1).
	Team *ProjectTeam `json:"team,omitempty"`
	// Envs is the project's environments (not set on an environment's own
	// view).
	Envs      *ProjectEnvs `json:"envs,omitempty"`
	Checkouts []Checkout   `json:"checkouts"`
	History   []Event      `json:"history"` // newest first
}

// ProjectPolicy is who does what in a project (SYNC-RULES.md §4.8, A1), by
// machine ID.
type ProjectPolicy struct {
	Followers []string `json:"followers"`
	Settlers  []string `json:"settlers"` // empty: every machine that isn't a follower
	// Admin: this machine may change the policy and who reads the project.
	Admin bool      `json:"admin"`
	SetBy string    `json:"set_by,omitempty"` // machine name
	SetAt time.Time `json:"set_at,omitzero"`
	// Ignored counts changes followers wrote without the right to.
	Ignored int `json:"ignored,omitempty"`
}

func policyOf(e *engine.Engine, v *engine.Vault) ProjectPolicy {
	p := v.Policy()
	out := ProjectPolicy{Followers: p.Followers, Settlers: p.Settlers, Admin: !e.Follows(v), Ignored: len(v.IgnoredPolicy())}
	if e.Follows(v) && !p.Follower(e.Device.ID()) {
		out.Followers = append(out.Followers, e.Device.ID()) // its own setting, not recorded yet
	}
	if by, at := v.PolicySetBy(); by != "" {
		out.SetBy, out.SetAt = v.DeviceName(by), at
	}
	if out.Followers == nil {
		out.Followers = []string{}
	}
	if out.Settlers == nil {
		out.Settlers = []string{}
	}
	return out
}

// ProjectTeam is who a project is shared with.
type ProjectTeam struct {
	Owner     string `json:"owner"` // account ID
	OwnerName string `json:"owner_name"`
	Mine      bool   `json:"mine"` // this account owns it
	Role      string `json:"role"` // this account's: owner, admin, writer or reader
	// Manages: this account runs the team (owner or admin): it invites,
	// removes, and changes writers and readers.
	Manages bool            `json:"manages"`
	Me      string          `json:"me"` // this account's ID
	Members []engine.Member `json:"members"`
	// Unshared lists, per file, the keys this account's copy has that the
	// team's doesn't ("" for a whole file): `portal share` sends them.
	Unshared map[string][]string `json:"unshared,omitempty"`
	// Clashes lists keys a teammate changed while this account, or one of
	// its machines, had a value of its own (SYNC-RULES §4.9).
	Clashes []TeamClash `json:"clashes,omitempty"`
	// Requests are people asking to join, for those who run the team.
	Requests []TeamRequest `json:"requests,omitempty"`
	// Invite is an invite started from the app.
	Invite *TeamInvite `json:"invite,omitempty"`
	// Teams are the teams the project is given to (SYNC-RULES §4.11), and
	// Through the people who came with them.
	Teams   []engine.GivenTeam `json:"teams,omitempty"`
	Through []engine.Through   `json:"through,omitempty"`
	// Older names machines that run the project on a Portal from before
	// teams, when it's given to one.
	Older []string `json:"older,omitempty"`
}

// TeamRequest is someone asking for the project (`portal team ask`).
type TeamRequest struct {
	Account string    `json:"account"`
	Name    string    `json:"name"`
	At      time.Time `json:"at"`
}

// TeamClash is one key a teammate changed while this account had its own
// value: unshared (Machine empty), or kept by one of its machines.
type TeamClash struct {
	Path        string `json:"path"`
	Key         string `json:"key"` // "" for a whole file
	By          string `json:"by"`  // "Sara · sara-mbp"
	Machine     string `json:"machine,omitempty"`
	MachineName string `json:"machine_name,omitempty"`
}

func (d *Daemon) clashOf(shared *engine.Vault, c engine.Clash) TeamClash {
	out := TeamClash{Path: c.Path, Key: c.Key, By: shared.ChangedBy(c), Machine: c.Machine}
	if c.Machine != "" {
		out.MachineName = shared.DeviceName(c.Machine)
	}
	return out
}

func (d *Daemon) teamOf(ctx context.Context, v *engine.Vault) *ProjectTeam {
	asked := slices.ContainsFunc(d.requests, func(r home.AccessRequest) bool { return r.Vault == v.ID })
	if !v.Team() && v.Mine() && len(v.Members()) == 0 && !v.EverShared() && len(v.TeamGrants()) == 0 && !asked && d.inviteOf(v.ID) == nil {
		return nil
	}
	t := &ProjectTeam{Owner: v.OwnerAccount(), OwnerName: v.OwnerName(), Mine: v.Mine(), Role: v.MyRole(), Manages: v.Manages(), Me: d.e.Config.AccountID, Members: v.Members()}
	if t.Members == nil {
		t.Members = []engine.Member{}
	}
	if u, err := d.e.Unshared(ctx, v); err == nil && len(u) > 0 {
		t.Unshared = u
	}
	t.Invite = d.inviteOf(v.ID)
	if !v.IsEnvironment() {
		t.Teams, t.Through = v.GivenTo(), v.Through()
		if len(t.Teams) > 0 {
			for _, id := range v.OlderForTeams() {
				t.Older = append(t.Older, v.Person(id))
			}
		}
	}
	for _, r := range d.requests {
		if r.Vault == v.ID && v.Manages() {
			t.Requests = append(t.Requests, TeamRequest{Account: r.Account, Name: r.Name, At: r.At})
		}
	}
	if cs, err := d.e.ClashesOf(ctx, v); err == nil {
		for _, c := range cs {
			t.Clashes = append(t.Clashes, d.clashOf(v, c))
		}
	}
	return t
}

// ProjectFile is one file in a project, at its latest version.
type ProjectFile struct {
	Path    string           `json:"path"`
	Version int              `json:"version"`
	By      string           `json:"by"`
	At      time.Time        `json:"at"`
	Keys    []engine.KeyInfo `json:"keys,omitempty"`
}

// ConflictRef points at a conflicted file on this machine.
type ConflictRef struct {
	Root    string   `json:"root"`
	Path    string   `json:"path"`
	Project string   `json:"project"`
	Keys    []string `json:"keys"`
}

// Event is one change to a project's files.
type Event struct {
	engine.FileChange
	Project string `json:"project"`
	VaultID string `json:"vault_id"` // for undo
	// Env is the environment changed, other than development.
	Env string `json:"env,omitempty"`
}

const historyLimit = 50

// buildModel opens every readable vault and combines it with the local
// checkouts' state. Runs on the sync loop.
func (d *Daemon) buildModel(ctx context.Context, cos []Checkout, o *engine.Opened) (*Model, error) {
	if err := o.Err(); err != nil {
		return nil, err
	}
	vs := o.Projects()
	me := d.e.Device.ID()
	m := &Model{Built: time.Now(), Me: me}
	seen := map[string]time.Time{}
	news, err := d.e.GetsNewProjects(ctx)
	if err != nil {
		return nil, err
	}
	for _, dev := range d.e.Chain.Devices() {
		m.Machines = append(m.Machines, Machine{ID: dev.ID, Name: dev.Name, Self: dev.ID == me, Kit: engine.IsRecoveryKit(dev), NewProjects: news[dev.ID]})
	}
	byProject := map[string][]Checkout{}
	for _, co := range cos {
		byProject[co.Project] = append(byProject[co.Project], co)
		for _, f := range co.Files {
			if f.State == engine.Conflict {
				m.Conflicts = append(m.Conflicts, ConflictRef{Root: co.Root, Path: f.Path, Project: co.Project, Keys: f.Keys})
			}
		}
	}
	for _, v := range vs {
		p := d.projectOf(ctx, v, m, byProject[v.ProjectID], seen, "")
		p.Envs = d.envsOf(ctx, v, m, byProject[v.ProjectID], seen)
		m.History = append(m.History, p.History...)
		m.Projects = append(m.Projects, p)
	}
	machineVersions(m, vs)
	for i := range m.Machines {
		m.Machines[i].LastSeen = seen[m.Machines[i].ID]
		if m.Machines[i].Self {
			m.Machines[i].LastSeen = time.Now()
			m.Machines[i].Version, m.Machines[i].Older = version.Version, false
		}
	}
	sort.Slice(m.Projects, func(i, j int) bool { return m.Projects[i].Name < m.Projects[j].Name })
	sort.SliceStable(m.History, func(i, j int) bool { return m.History[i].At.After(m.History[j].At) })
	if len(m.History) > historyLimit {
		m.History = m.History[:historyLimit]
	}
	return m, nil
}

// machineVersions sets each machine's version from its newest receipt
// across the projects.
func machineVersions(m *Model, vs []*engine.Vault) {
	newest := map[string]int64{}
	served := false
	for _, v := range vs {
		vers, ok := v.MachineVersions()
		served = served || ok
		for id, r := range v.Receipts() {
			if r.IssuedAt < newest[id] {
				continue
			}
			newest[id] = r.IssuedAt
			for i := range m.Machines {
				if m.Machines[i].ID == id {
					m.Machines[i].Version = vers[id]
				}
			}
		}
	}
	for i := range m.Machines {
		_, synced := newest[m.Machines[i].ID]
		m.Machines[i].Older = served && synced && m.Machines[i].Version == ""
	}
}

// projectOf is vault v (a project, or one of its environments, env) as the
// app shows it: its files, who has synced it, its rules and team, and its
// history. cos are the project's checkouts here; those on env are kept.
func (d *Daemon) projectOf(ctx context.Context, v *engine.Vault, m *Model, cos []Checkout, seen map[string]time.Time, env string) Project {
	me := d.e.Device.ID()
	var here []Checkout
	for _, co := range cos {
		if co.Env == env || (env == "" || env == engine.DefaultEnv) && (co.Env == "" || co.Env == engine.DefaultEnv) {
			here = append(here, co)
		}
	}
	p := Project{ID: v.ProjectID, Name: path.Base(v.ProjectID), VaultID: v.ID, Sync: map[string]Cell{}, Checkouts: here, Access: v.Access(), Policy: policyOf(d.e, v), Team: d.teamOf(ctx, v)}
	if p.ID == "" {
		p.Name = v.ID[:8]
	}
	if env == "" {
		p.Checkouts = cos // the project page lists every checkout, whatever its environment
	}
	for _, f := range v.Paths() {
		l := v.Latest(f)
		pf := ProjectFile{Path: f, Version: v.FileVersion(f, l.Seq), By: v.Person(l.Author), At: l.At, Keys: v.Keys(f)}
		p.Secrets += len(pf.Keys)
		p.Files = append(p.Files, pf)
	}
	hist := v.History()
	for i := len(hist) - 1; i >= 0 && len(p.History) < historyLimit; i-- {
		p.History = append(p.History, Event{FileChange: hist[i], Project: p.Name, VaultID: v.ID, Env: env})
	}
	rs := v.Receipts()
	for _, mc := range m.Machines {
		r, ok := rs[mc.ID]
		switch {
		case !ok, len(p.Access) > 0 && !contains(p.Access, mc.ID):
			// Never there, or its access was taken away: its last
			// receipt may still say it saw the head.
			p.Sync[mc.ID] = Cell{State: "none"}
		case r.Seq >= v.Head():
			p.Sync[mc.ID] = Cell{State: "synced"}
		default:
			p.Sync[mc.ID] = Cell{State: "behind", Behind: v.Head() - r.Seq}
		}
		if ok {
			if t := time.Unix(r.IssuedAt, 0); t.After(seen[mc.ID]) {
				seen[mc.ID] = t
			}
		}
	}
	for _, co := range here {
		for _, f := range co.Files {
			if f.State == engine.Conflict {
				p.Sync[me] = Cell{State: "conflict"}
			}
		}
	}
	return p
}

// ProjectEnvs is a project's environments (SYNC-RULES §4.10).
type ProjectEnvs struct {
	// List is every environment, development first.
	List     []EnvView           `json:"list"`
	Branches []engine.BranchRule `json:"branches"`
	// Runs: this machine may map branches, restrict, open, grant and
	// revoke (the owner's or an admin's, not following).
	Runs bool `json:"runs"`
	// Adds: this machine may add and remove environments (the owner's).
	Adds bool `json:"adds"`
	// DefaultBranch is the repository's default branch, from a checkout
	// here: the branch suggested for production.
	DefaultBranch string `json:"default_branch,omitempty"`
	// Older names the project's machines that run Portal from before
	// environments: a revocation from one of them leaves the other
	// environments on their old key until a newer machine syncs.
	Older []string `json:"older,omitempty"`
	// Mirrors are files every checkout also writes at other paths.
	Mirrors []engine.Mirror `json:"mirrors"`
}

// EnvView is one environment of a project.
type EnvView struct {
	Name       string `json:"name"`
	VaultID    string `json:"vault_id"`
	From       string `json:"from,omitempty"`
	Restricted bool   `json:"restricted,omitempty"`
	// Locked says why this machine can't read it: "not let in" (a
	// restricted environment this account isn't in, or one its teams don't
	// reach) or "not on this machine".
	Locked string `json:"locked,omitempty"`
	// Copied lists the keys that still have the values they were copied
	// with from From. Names only.
	Copied []string `json:"copied,omitempty"`
	// Readers, for a restricted environment of a shared project, is who
	// reads it, the owner first.
	Readers []engine.Member `json:"readers,omitempty"`
	// View is the environment as the project page shows it (not set for
	// development, which is the project itself, nor when Locked).
	View *Project `json:"view,omitempty"`
}

// envsOf lists dev's environments, each with its own view.
func (d *Daemon) envsOf(ctx context.Context, dev *engine.Vault, m *Model, cos []Checkout, seen map[string]time.Time) *ProjectEnvs {
	l := dev.Environments()
	out := &ProjectEnvs{
		List:     []EnvView{{Name: engine.DefaultEnv, VaultID: dev.ID}},
		Branches: l.Branches,
		Runs:     d.e.MayChangeEnvs(dev),
	}
	out.Adds = out.Runs && dev.Mine()
	out.Mirrors = l.Mirrors
	if out.Mirrors == nil {
		out.Mirrors = []engine.Mirror{}
	}
	if len(l.Envs) > 0 {
		for _, id := range dev.OlderMachines() {
			out.Older = append(out.Older, dev.DeviceName(id))
		}
	}
	if out.Branches == nil {
		out.Branches = []engine.BranchRule{}
	}
	for _, co := range cos {
		if !out.Adds {
			break
		}
		b, ok := d.branches[co.Root]
		if !ok {
			b = project.DefaultBranch(co.Root)
			d.branches[co.Root] = b
		}
		if b != "" {
			out.DefaultBranch = b
			break
		}
	}
	for _, en := range l.Envs {
		ev := EnvView{Name: en.Name, VaultID: en.Vault, From: en.From, Restricted: en.Restricted}
		v, err := d.e.EnvVaultHere(ctx, dev, en.Name)
		switch {
		case errors.Is(err, engine.ErrNoAccess):
			ev.Locked = "not on this machine"
			if !dev.Manages() {
				ev.Locked = "not let in" // restricted, or their teams don't reach it
			}
		case err != nil:
			ev.Locked = err.Error()
		default:
			view := d.projectOf(ctx, v, m, cos, seen, en.Name)
			ev.View = &view
			m.History = append(m.History, view.History...)
			ev.Copied = d.e.StillCopied(ctx, dev, v)
			if en.Restricted && dev.EverShared() {
				ev.Readers = v.EnvReaders()
			}
		}
		out.List = append(out.List, ev)
	}
	return out
}
