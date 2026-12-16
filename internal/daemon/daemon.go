// Package daemon is `portal daemon`: it keeps every checkout on this machine
// in sync without commands. It listens to the relay for changes (polling as
// a fallback), pushes local edits once they settle, fills new worktrees and
// clones of known projects, and serves its state on a LocalAPI socket for
// the CLI, the shell hook and the desktop app.
//
// It watches by polling (files every second, worktrees every two, clone
// roots every thirty): a handful of small files and `git worktree list`
// cost less than a portable file-watching dependency, and never miss
// events on network filesystems.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/version"
)

// Intervals. Exported for tests.
type Intervals struct {
	Files     time.Duration // check tracked files for edits
	Worktrees time.Duration // look for new worktrees of known checkouts
	Roots     time.Duration // look for new clones under the roots
	Sync      time.Duration // full sync when no relay events arrive
}

// DefaultIntervals are used when Daemon.Every is zero.
var DefaultIntervals = Intervals{Files: time.Second, Worktrees: 2 * time.Second, Roots: 30 * time.Second, Sync: time.Minute}

// Daemon keeps one machine's checkouts in sync.
type Daemon struct {
	Home  *home.Home
	Log   *slog.Logger
	Every Intervals
	// ScanHome is where the onboarding import looks (default: the user's
	// home directory).
	ScanHome string
	// Restart, if set, stops the daemon so its service manager starts it
	// again: after the app installs an update.
	Restart func()

	e        *engine.Engine
	sessions map[string]*engine.Session // by checkout root
	synced   map[string]string          // checkout root -> vault ID of the last sync attempt
	// requests are teammates asking for projects this account runs.
	requests []home.AccessRequest
	// invites are invites started from the app, by vault (under mu).
	invites map[string]*TeamInvite
	// For branch watching (watchBranches), by checkout root: the
	// environment wanted at the last tick, why a switch is held, and when
	// each checkout last switched.
	wantSeen    map[string]string
	envHeld     map[string]string
	envSwitched map[string]time.Time
	// teamErrs is, per vault, why it couldn't be brought in line with its
	// teams at the last sync, to log each reason once.
	teamErrs map[string]string
	// branches caches each checkout's default branch (git's origin/HEAD).
	branches map[string]string
	// hookSeen is when the shell hook last asked; update, the last release
	// check from the app. Both under mu.
	hookSeen time.Time
	update   updateInfo
	pending  map[string]string // root/path -> content hash seen last tick
	last     map[string]string // root/path -> last recorded action, to skip repeats
	kick     chan struct{}
	ops      chan func(context.Context)

	// rotatedThrough is the newest revoke this daemon has rotated every
	// vault it holds for.
	rotatedThrough uint64

	pairMu   sync.Mutex
	pairings map[string]*pendingPairing
	joins    map[string]*pendingJoin // invites typed into the app, not answered yet

	mu     sync.Mutex
	status Status
	model  *Model
	// settings is what Settings shows of this machine and the account, as
	// of the last sync. Replaced, never changed in place.
	settings *Settings
}

// Status is the daemon's state, served on the LocalAPI.
type Status struct {
	PID       int        `json:"pid"`
	Version   string     `json:"version"`
	Exe       string     `json:"exe"` // the binary running, symlinks resolved
	Started   time.Time  `json:"started"`
	Machine   string     `json:"machine"`
	Account   string     `json:"account"`
	Relay     string     `json:"relay"`
	Mode      string     `json:"mode"`
	Role      string     `json:"role"` // source or follower (SYNC-RULES.md R1)
	Offline   string     `json:"offline,omitempty"`
	Live      bool       `json:"live"` // subscribed to relay events
	LastSync  time.Time  `json:"last_sync"`
	Checkouts []Checkout `json:"checkouts"`
	Activity  []Activity `json:"activity"`
}

// Checkout is one synced directory.
type Checkout struct {
	Root    string              `json:"root"`
	Project string              `json:"project"`
	Files   []engine.FileStatus `json:"files"`
	// Sends: the daemon pushes this checkout's edits by itself. Otherwise
	// they stay here until `portal push` (a follower, or a filled checkout).
	Sends    bool     `json:"sends"`
	Warnings []string `json:"warnings,omitempty"`
	// Clashes: keys a teammate changed while this account (unshared) or
	// this machine (kept) had its own value.
	Clashes []TeamClash `json:"clashes,omitempty"`
	Error   string      `json:"error,omitempty"`
	// Env is the checkout's environment, on a project with more than one
	// (SYNC-RULES §4.10); EnvWhy, why ("branch main"). EnvWanted is the
	// environment its branch maps to when this machine can't read it.
	// EnvHeld says why it hasn't switched to the one it should have yet;
	// EnvSwitched is when it last switched.
	Env         string    `json:"env,omitempty"`
	EnvWhy      string    `json:"env_why,omitempty"`
	EnvWanted   string    `json:"env_wanted,omitempty"`
	EnvHeld     string    `json:"env_held,omitempty"`
	EnvSwitched time.Time `json:"env_switched,omitzero"`
	// Branch is the checkout's git branch, on a project with environments
	// ("" if detached or not git); EnvPinned, that it keeps Env whatever
	// the branch (`portal env use`).
	Branch    string `json:"branch,omitempty"`
	EnvPinned bool   `json:"env_pinned,omitempty"`
	// Mirrors are the project's mirrors and how each stands here.
	Mirrors []engine.MirrorStatus `json:"mirrors,omitempty"`
}

// Activity is one thing the daemon did.
type Activity struct {
	At     time.Time `json:"at"`
	Root   string    `json:"root"`
	Path   string    `json:"path"`
	Action string    `json:"action"`
	Detail string    `json:"detail,omitempty"`
}

const maxActivity = 100

// Snapshot returns a copy of the current status.
func (d *Daemon) Snapshot() Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.status
	s.Checkouts = append([]Checkout(nil), s.Checkouts...)
	s.Activity = append([]Activity(nil), s.Activity...)
	return s
}

// Kick asks for a full sync soon.
func (d *Daemon) Kick() {
	select {
	case d.kick <- struct{}{}:
	default:
	}
}

func (d *Daemon) record(root string, cs []engine.Change) {
	if len(cs) == 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range cs {
		key, what := root+"\x00"+c.Path, c.Action+"\x00"+c.Detail
		if (c.Action == "skipped" || c.Action == "conflict") && d.last[key] == what {
			continue // reported already; don't repeat it every sync
		}
		d.last[key] = what
		d.Log.Info(c.Action, "root", root, "path", c.Path, "detail", c.Detail)
		d.status.Activity = append(d.status.Activity, Activity{At: time.Now(), Root: root, Path: c.Path, Action: c.Action, Detail: c.Detail})
	}
	if n := len(d.status.Activity); n > maxActivity {
		d.status.Activity = d.status.Activity[n-maxActivity:]
	}
}

// Start claims the LocalAPI socket, then syncs and serves until ctx ends.
// This is `portal daemon run`.
func (d *Daemon) Start(ctx context.Context) error {
	ln, err := Listen(d.Home)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- d.Serve(ctx, ln) }()
	err = d.Run(ctx)
	cancel()
	if serr := <-served; err == nil {
		err = serr
	}
	return err
}

// Run syncs until ctx ends.
func (d *Daemon) Run(ctx context.Context) error {
	if d.Log == nil {
		d.Log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	if d.Every == (Intervals{}) {
		d.Every = DefaultIntervals
	}
	d.synced = map[string]string{}
	d.invites = map[string]*TeamInvite{}
	d.wantSeen, d.envHeld, d.envSwitched = map[string]string{}, map[string]string{}, map[string]time.Time{}
	d.teamErrs = map[string]string{}
	d.branches = map[string]string{}
	d.sessions, d.pending, d.last, d.kick = map[string]*engine.Session{}, map[string]string{}, map[string]string{}, make(chan struct{}, 1)
	d.init()

	e, err := engine.Load(ctx, d.Home)
	if err != nil {
		return err
	}
	d.e = e
	d.mu.Lock()
	exe, _ := os.Executable()
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	d.status = Status{PID: os.Getpid(), Version: version.Version, Exe: exe, Started: time.Now(), Machine: e.Device.Public().Name, Account: e.Config.AccountID, Relay: e.Config.Relay, Mode: e.Config.Mode, Role: roleOf(e.Config)}
	if d.status.Mode == "" {
		d.status.Mode = engine.ModeFiles
	}
	d.mu.Unlock()
	d.Log.Info("portal daemon started", "machine", d.status.Machine, "mode", d.status.Mode)

	go d.listen(ctx)
	d.syncAll(ctx)
	d.scanWorktrees(ctx)
	d.scanRoots(ctx)

	files := time.NewTicker(d.Every.Files)
	wts := time.NewTicker(d.Every.Worktrees)
	roots := time.NewTicker(d.Every.Roots)
	full := time.NewTicker(d.Every.Sync)
	defer files.Stop()
	defer wts.Stop()
	defer roots.Stop()
	defer full.Stop()
	for {
		select {
		case <-ctx.Done():
			d.Log.Info("portal daemon stopped")
			return nil
		case <-d.kick:
			d.syncAll(ctx)
		case op := <-d.ops:
			op(ctx)
		case <-full.C:
			d.syncAll(ctx)
		case <-files.C:
			d.noticeCheckouts(ctx)
			d.watchBranches(ctx)
			d.pushEdits(ctx)
		case <-wts.C:
			d.scanWorktrees(ctx)
		case <-roots.C:
			d.scanRoots(ctx)
		}
	}
}

// listen subscribes to relay events and kicks a sync on each, reconnecting
// with backoff. While disconnected the Sync interval is the fallback.
func (d *Daemon) listen(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		events, err := d.e.Client.Subscribe(ctx)
		if err == nil {
			d.setLive(true)
			backoff = time.Second
			d.Kick() // catch up on anything missed while disconnected
			for range events {
				d.Kick()
			}
			d.setLive(false)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func (d *Daemon) setLive(v bool) {
	d.mu.Lock()
	d.status.Live = v
	d.mu.Unlock()
}

// session returns the open session for a known checkout, opening it if needed.
func (d *Daemon) session(ctx context.Context, co *home.Checkout) (*engine.Session, error) {
	// A checkout can change projects (`portal init --separate`, a new
	// remote): a session on the old vault would write its state back.
	if s := d.sessions[co.Root]; s != nil && s.Shared.ID == co.VaultID {
		return s, s.Reload()
	}
	s, err := d.e.OpenCheckout(ctx, co)
	if err != nil {
		return nil, err
	}
	d.sessions[co.Root] = s
	return s, nil
}

// syncAll refreshes the chain, then pulls (unattended) and pushes every
// known checkout, and republishes status.
func (d *Daemon) syncAll(ctx context.Context) {
	d.readSettings()
	if err := d.e.SyncChain(ctx); err != nil {
		d.Log.Warn("device list", "err", err)
		if errors.Is(err, engine.ErrRemoved) || errors.Is(err, engine.ErrClock) || errors.Is(err, engine.ErrChainInvalid) {
			d.setCheckouts(nil, err)
			return
		}
	}
	d.rotateAfterRevoke(ctx)
	if reqs, err := d.e.CheckRequests(ctx); err != nil {
		d.Log.Warn("access requests", "err", err)
	} else {
		d.requests = reqs
	}
	cos, err := d.Home.Checkouts()
	if err != nil {
		d.Log.Error("listing checkouts", "err", err)
		return
	}
	var out []Checkout
	for _, co := range cos {
		if _, err := os.Stat(co.Root); err != nil {
			continue // moved or deleted; its state stays for if it comes back
		}
		d.synced[co.Root] = co.VaultID
		out = append(out, d.syncOne(ctx, co))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Root < out[j].Root })
	d.setCheckouts(out, nil)
	o, failed := d.settleTeams(ctx)
	if o == nil {
		return
	}
	teams, person := d.teamsOf(ctx, o, failed), gitUserName()
	m, err := d.buildModel(ctx, out, o)
	before, known := d.settingsNow()
	news := before.Machine.NewProjects
	if err == nil {
		for _, mc := range m.Machines {
			if mc.Self {
				news, known = mc.NewProjects, true
			}
		}
	}
	settings := d.settingsOf(o.Projects(), news)
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		// Something couldn't be read: the app keeps what it last had, but
		// for what isn't done yet in the teams.
		d.Log.Warn("building app model", "err", err)
		m = &Model{Built: time.Now()}
		if d.model != nil {
			*m = *d.model
		}
	}
	m.Teams, m.Person = teams, person
	d.model = m
	if known {
		d.settings = &settings
	}
}

func (d *Daemon) syncOne(ctx context.Context, co *home.Checkout) (st Checkout) {
	st = Checkout{Root: co.Root, Project: co.ProjectID}
	s, err := d.session(ctx, co)
	if errors.Is(err, engine.ErrDeleted) {
		return d.deleted(co)
	}
	if errors.Is(err, engine.ErrOutOfTeam) {
		return d.outOfTeam(co, err)
	}
	if err != nil {
		st.Error = err.Error()
		return st
	}
	defer func() {
		if s.Shared.ProjectID != "" {
			st.Project = s.Shared.ProjectID // renamed by a move, maybe on another machine
		}
	}()
	if d.e.Config.InjectOnly() {
		err = s.Refresh(ctx) // keep the offline cache warm
	} else {
		var cs []engine.Change
		if cs, err = s.AutoPull(ctx); err == nil && s.Shared.Deleted {
			return d.deleted(co) // deleted on another machine: don't push to it
		} else if err == nil {
			d.record(co.Root, cs)
			// A machine that joined as a follower says so in the project's
			// policy once, so the app shows it and an admin can change it.
			if rerr := d.e.RecordRole(ctx, s.Shared); rerr != nil {
				d.Log.Warn("recording role", "root", co.Root, "err", rerr)
			}
			if s.Sends() {
				cs, err = s.Push(ctx)
				d.record(co.Root, cs)
			}
		} else {
			d.record(co.Root, cs)
		}
	}
	if errors.Is(err, engine.ErrSwitched) {
		return st // noticeCheckouts reopens it on the next tick
	}
	if errors.Is(err, engine.ErrOutOfTeam) {
		return d.outOfTeam(co, err)
	}
	if s.Shared.Deleted {
		return d.deleted(co)
	}
	if err != nil {
		st.Error = err.Error()
		d.Log.Warn("sync", "root", co.Root, "err", err)
	}
	if files, serr := s.Status(); serr == nil {
		st.Files = files
	}
	if eerr := s.EnvErr(); eerr != nil && st.Error == "" {
		st.Error = eerr.Error()
	}
	st.Sends = s.Sends()
	st.Mirrors = s.Mirrors()
	if s.HasEnvs() {
		w := s.Wants()
		st.Env, st.EnvWhy, st.EnvWanted = s.EnvName(), w.Why, w.Wanted
		st.Branch, st.EnvPinned = w.Branch, w.Why == "pinned"
		st.EnvHeld, st.EnvSwitched = d.envHeld[co.Root], d.envSwitched[co.Root]
		if s.NeedsSwitch() && st.EnvHeld == "" {
			st.EnvHeld = "switching to " + w.Name + " values (" + w.Why + ")"
		}
	}
	for _, l := range s.Vault.Withheld {
		st.Warnings = append(st.Warnings, l.String())
	}
	for _, c := range s.Clashes() {
		if c.Machine == "" || c.Machine == d.e.Device.ID() {
			st.Clashes = append(st.Clashes, d.clashOf(s.Shared, c))
		}
	}
	return st
}

// watchBranches switches a checkout's files to the environment its branch
// now maps to (SYNC-RULES §4.10), once the choice has held for two ticks and
// git is idle, and never over edits not sent yet.
func (d *Daemon) watchBranches(ctx context.Context) {
	switched := false
	for root, s := range d.sessions {
		if !s.HasEnvs() {
			continue
		}
		if s.Reload() != nil || s.Rechoose(ctx) != nil {
			continue
		}
		if !s.NeedsSwitch() {
			delete(d.wantSeen, root)
			delete(d.envHeld, root)
			continue
		}
		want := s.Wants().Name
		if d.wantSeen[root] != want {
			d.wantSeen[root] = want // switch if it's still so next tick
			continue
		}
		c, err := s.SwitchEnv(ctx, true)
		var held *engine.EnvHeldError
		switch {
		case errors.As(err, &held):
			if msg := held.Error(); d.envHeld[root] != msg {
				d.envHeld[root] = msg
				d.record(root, []engine.Change{{Action: "held", Detail: msg}})
				switched = true // republish status
			}
		case errors.Is(err, engine.ErrSwitched):
			delete(d.sessions, root) // another process moved it: reopen
		case err != nil:
			d.Log.Warn("switching environment", "root", root, "err", err)
		case c != nil:
			delete(d.wantSeen, root)
			delete(d.envHeld, root)
			d.envSwitched[root] = time.Now()
			d.synced[root] = s.Shared.ID
			d.record(root, []engine.Change{*c})
			switched = true
		}
	}
	if switched {
		d.syncAll(ctx)
	}
}

// deleted forgets a checkout whose project was deleted from Portal. Its
// files stay where they are.
func (d *Daemon) deleted(co *home.Checkout) Checkout {
	if err := d.e.ForgetCheckouts(co.VaultID); err != nil {
		d.Log.Warn("forgetting a deleted project", "root", co.Root, "err", err)
	}
	delete(d.sessions, co.Root)
	delete(d.synced, co.Root)
	d.record(co.Root, []engine.Change{{Action: "deleted", Detail: co.ProjectID + " was deleted from Portal; its files here stay as they are"}})
	return Checkout{Root: co.Root, Project: co.ProjectID, Error: engine.ErrDeleted.Error()}
}

// outOfTeam forgets a checkout of a teammate's project this account was
// taken out of. Its files stay.
func (d *Daemon) outOfTeam(co *home.Checkout, err error) Checkout {
	if ferr := d.e.ForgetCheckouts(co.VaultID); ferr != nil {
		d.Log.Warn("forgetting a project we left", "root", co.Root, "err", ferr)
	}
	delete(d.sessions, co.Root)
	delete(d.synced, co.Root)
	d.record(co.Root, []engine.Change{{Action: "left", Detail: err.Error()}})
	return Checkout{Root: co.Root, Project: co.ProjectID, Error: err.Error()}
}

// readSettings picks up settings changed from the command line while the
// daemon runs (`portal device role`, `portal update auto`), before the
// daemon next saves its config and would write over them.
func (d *Daemon) readSettings() {
	cfg, err := d.Home.LoadConfig()
	if err != nil {
		return
	}
	d.e.Config.Role, d.e.Config.NoAutoUpdate = cfg.Role, cfg.NoAutoUpdate
	adoptTrust(d.e.Config, cfg)
	d.mu.Lock()
	d.status.Role = roleOf(d.e.Config)
	d.mu.Unlock()
	d.noteSettings(nil)
}

func roleOf(c *home.Config) string {
	if c.Follower() {
		return home.RoleFollower
	}
	return home.RoleSource
}

func (d *Daemon) setCheckouts(cs []Checkout, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.Checkouts = cs
	d.status.LastSync = time.Now()
	d.status.Offline = ""
	if d.e.Offline != nil {
		d.status.Offline = d.e.Offline.Error()
	}
	if err != nil {
		d.status.Offline = err.Error()
	}
}

// noticeCheckouts syncs as soon as a command adds a checkout, or points one
// at another project, instead of at the next full sync: until then its edits
// aren't watched.
func (d *Daemon) noticeCheckouts(ctx context.Context) {
	cos, _ := d.Home.Checkouts()
	found := false
	for _, co := range cos {
		if d.synced[co.Root] == co.VaultID {
			continue
		}
		if _, err := os.Stat(co.Root); err != nil {
			continue
		}
		// Marked before syncing, so one that can't sync isn't retried every tick.
		d.synced[co.Root] = co.VaultID
		found = true
	}
	if found {
		d.syncAll(ctx)
	}
}

// pushEdits pushes files edited locally once their content has been stable
// for one tick, so a half-saved file is never shared.
func (d *Daemon) pushEdits(ctx context.Context) {
	if d.e.Config.InjectOnly() {
		return
	}
	seen := map[string]string{}
	push := false
	for root, s := range d.sessions {
		if s.Reload() != nil {
			continue
		}
		if !s.Sends() {
			// A follower or a filled checkout keeps its edits: show them
			// as soon as they're saved, not at the next full sync.
			d.refreshKept(root, s)
			continue
		}
		files, err := s.Status()
		if err != nil {
			continue
		}
		for _, f := range files {
			if !f.Unsent {
				continue
			}
			key := root + "\x00" + f.Path
			h := fingerprint(filepath.Join(root, f.Path))
			seen[key] = h
			if d.pending[key] == h {
				push = true
			}
		}
	}
	d.pending = seen
	if push {
		d.syncAll(ctx)
	}
}

// refreshKept updates the status shown for a checkout that doesn't send,
// when a file in it was edited, or an edit undone, since it was last read.
func (d *Daemon) refreshKept(root string, s *engine.Session) {
	files, err := s.Status()
	if err != nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, c := range d.status.Checkouts {
		if c.Root != root || sameFiles(c.Files, files) {
			continue
		}
		cs := slices.Clone(d.status.Checkouts) // the old slice may be in a response being written
		cs[i].Files = files
		d.status.Checkouts = cs
	}
}

func sameFiles(a, b []engine.FileStatus) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Path != b[i].Path || a[i].State != b[i].State || a[i].Unsent != b[i].Unsent {
			return false
		}
	}
	return true
}

func fingerprint(p string) string {
	fi, err := os.Stat(p)
	if err != nil {
		return "missing"
	}
	return fmt.Sprintf("%d/%d", fi.Size(), fi.ModTime().UnixNano())
}

// scanWorktrees fills worktrees of known checkouts that have no state yet.
func (d *Daemon) scanWorktrees(ctx context.Context) {
	cos, _ := d.Home.Checkouts()
	done := map[string]bool{}
	for _, co := range cos {
		done[co.Root] = true
	}
	for _, co := range cos {
		for _, wt := range project.Worktrees(co.Root) {
			if !done[wt] {
				done[wt] = true
				d.fill(ctx, wt)
			}
		}
	}
}

// scanRoots looks for new clones of known projects next to known checkouts
// and under the configured roots.
func (d *Daemon) scanRoots(ctx context.Context) {
	cos, _ := d.Home.Checkouts()
	done := map[string]bool{}
	roots := map[string]bool{}
	for _, co := range cos {
		done[co.Root] = true
		roots[filepath.Dir(co.Root)] = true
	}
	for _, r := range d.e.Config.Roots {
		roots[r] = true
	}
	for r := range roots {
		for _, repo := range project.FindRepos(r, 2) {
			if !done[repo] {
				done[repo] = true
				d.fill(ctx, repo)
			}
		}
	}
}

// fill gives a new checkout of a known project its files.
func (d *Daemon) fill(ctx context.Context, root string) {
	if co, err := d.Home.LoadCheckout(root); err != nil || co != nil {
		return
	}
	p, err := project.Detect(root, "")
	if err != nil || !d.e.KnowsProject(p.ID) {
		return
	}
	s, err := d.e.OpenProject(ctx, p)
	if err != nil {
		d.Log.Warn("new checkout", "root", root, "err", err)
		return
	}
	s.Filled() // it receives; its edits stay here until pushed (R2)
	d.Log.Info("new checkout", "root", root, "project", p.ID)
	d.record(root, []engine.Change{{Action: "filled", Detail: "new checkout of " + p.ID}})
	if d.e.Config.InjectOnly() {
		// Nothing to write; remember it so `portal status` and the app see it.
		s.Track()
		d.Kick()
		return
	}
	cs, err := s.AutoPull(ctx)
	d.record(root, cs)
	if err != nil {
		d.Log.Warn("filling new checkout", "root", root, "err", err)
	}
	d.sessions[root] = s
	d.Kick() // publish it in the status soon
}
