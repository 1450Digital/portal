package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/update"
	"github.com/1450digital/portal/internal/version"
)

// Settings is what the app's Settings screen shows: this machine, the
// account, updates and the background service. Names, IDs and versions
// only.
type Settings struct {
	Machine SettingsMachine `json:"machine"`
	Account SettingsAccount `json:"account"`
	Update  SettingsUpdate  `json:"update"`
	Service SettingsService `json:"service"`
	// Roots are the folders watched for new clones besides the parents of
	// known checkouts; Home is Portal's own folder on this machine.
	Roots []string `json:"roots"`
	Home  string   `json:"home"`
}

// SettingsMachine is this machine.
type SettingsMachine struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Mode is "files" or "inject" (inject-only: secrets never on disk).
	Mode string `json:"mode"`
	// Role is its role for projects whose rules don't name it: source or
	// follower. Follows lists the projects where it follows now, of
	// Projects it reads.
	Role     string   `json:"role"`
	Follows  []string `json:"follows"`
	Projects int      `json:"projects"`
	// NewProjects: it gets every new project.
	NewProjects bool   `json:"new_projects"`
	Keystore    string `json:"keystore"`
}

// SettingsAccount is the account this machine is on.
type SettingsAccount struct {
	ID      string `json:"id"`
	Relay   string `json:"relay"`
	Live    bool   `json:"live"`
	Offline string `json:"offline,omitempty"`
	// Machines counts the account's machines, the recovery kit aside.
	Machines int `json:"machines"`
	// RecoveryKit is the kit's ID, "" if the account has none.
	RecoveryKit string `json:"recovery_kit,omitempty"`
}

// SettingsUpdate is the running version and the newest release.
type SettingsUpdate struct {
	Version string `json:"version"`
	// Latest is the newest signed release, once checked; Newer says it's
	// newer than this one.
	Latest  string    `json:"latest,omitempty"`
	Newer   bool      `json:"newer,omitempty"`
	Checked time.Time `json:"checked,omitzero"`
	Error   string    `json:"error,omitempty"`
	// Auto: automatic updates are on (`portal update --auto`).
	Auto bool `json:"auto"`
	// Managed says who updates this portal when the daemon can't: "app"
	// (it came with the Portal app), "dev" (a build with no release key),
	// "readonly" (a package manager's), "foreground" (the daemon isn't
	// running as a service, so it doesn't update itself). "": the daemon
	// installs releases, and Install works.
	Managed string `json:"managed,omitempty"`
}

// SettingsService is the daemon itself.
type SettingsService struct {
	// Service: started by launchd or systemd (`portal daemon install`).
	Service bool      `json:"service"`
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
	Exe     string    `json:"exe"`
	// HookSeen is when the shell hook last asked, since the daemon started.
	HookSeen time.Time `json:"hook_seen,omitzero"`
}

// updateInfo is the last release check.
type updateInfo struct {
	latest  string
	newer   bool
	checked time.Time
	err     string
}

// managed says why the daemon can't install releases itself ("" if it can).
func managed() string {
	exe, err := update.Executable()
	switch {
	case err != nil:
		return "readonly"
	case update.InApp(exe) != "":
		return "app"
	}
	if _, err := update.ReleaseKey(); err != nil || !update.IsRelease(version.Version) {
		return "dev"
	}
	if !update.Writable(exe) {
		return "readonly"
	}
	if os.Getenv("PORTAL_SERVICE") != "1" {
		return "foreground"
	}
	return ""
}

// Settings returns what the Settings screen shows, as of the last sync and
// the changes made here since. It asks the relay nothing and doesn't wait
// for the sync loop, so an open Settings screen never holds up a sync; only
// before the first sync, or when none gets through, does it look for itself.
func (d *Daemon) Settings(ctx context.Context) (Settings, error) {
	s, ok := d.settingsNow()
	if !ok {
		if err := d.do(ctx, func(ctx context.Context) error {
			vs, err := d.e.ReadableVaults(ctx)
			if err != nil && len(vs) == 0 {
				d.Log.Warn("settings", "err", err)
			}
			news, _ := d.e.GetsNewProjects(ctx)
			s = d.settingsOf(vs, news[d.e.Device.ID()])
			return nil
		}); err != nil {
			return s, err
		}
	}
	s.Update.Managed = managed()
	d.mu.Lock()
	defer d.mu.Unlock()
	s.Account.Live, s.Account.Offline = d.status.Live, d.status.Offline
	s.Service = SettingsService{Service: os.Getenv("PORTAL_SERVICE") == "1", PID: d.status.PID, Started: d.status.Started, Exe: d.status.Exe, HookSeen: d.hookSeen}
	u := d.update
	s.Update.Latest, s.Update.Newer, s.Update.Checked, s.Update.Error = u.latest, u.newer, u.checked, u.err
	return s, nil
}

// settingsNow returns the settings last noted, if any.
func (d *Daemon) settingsNow() (Settings, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.settings == nil {
		return Settings{}, false
	}
	return *d.settings, true
}

// settingsOf is the part of Settings that comes from the engine: vs are the
// projects this machine reads. Runs on the sync loop.
func (d *Daemon) settingsOf(vs []*engine.Vault, newProjects bool) Settings {
	e := d.e
	me := e.Device.ID()
	var s Settings
	s.Machine = SettingsMachine{ID: me, Name: e.Device.Public().Name, Mode: "files", NewProjects: newProjects}
	if e.Config.InjectOnly() {
		s.Machine.Mode = "inject"
	}
	if ks, err := e.Home.Keystore(); err == nil {
		s.Machine.Keystore = ks.Name()
	}
	s.Machine.Projects, s.Machine.Follows = d.reads(vs)
	s.Account = SettingsAccount{ID: e.Config.AccountID, Relay: e.Config.Relay}
	for _, dev := range e.Chain.Devices() {
		if engine.IsRecoveryKit(dev) {
			s.Account.RecoveryKit = dev.ID
		} else {
			s.Account.Machines++
		}
	}
	s.Update.Version = version.Version
	s.Home = e.Home.Dir
	d.configOf(&s)
	return s
}

// configOf sets what Settings shows of this machine's config.
func (d *Daemon) configOf(s *Settings) {
	c := d.e.Config
	s.Machine.Role, s.Update.Auto, s.Roots = roleOf(c), !c.NoAutoUpdate, append([]string{}, c.Roots...)
}

// reads counts the projects this machine is given among vs, and names those
// it follows in.
func (d *Daemon) reads(vs []*engine.Vault) (n int, follows []string) {
	follows = []string{}
	for _, v := range vs {
		if !slices.Contains(v.Access(), d.e.Device.ID()) {
			continue
		}
		n++
		if d.e.Follows(v) {
			follows = append(follows, path.Base(v.ProjectID))
		}
	}
	return n, follows
}

// noteSettings changes what Settings shows, the config with it, until the
// next sync works it out again. Runs on the sync loop.
func (d *Daemon) noteSettings(change func(*Settings)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.settings == nil {
		return
	}
	s := *d.settings
	d.configOf(&s)
	if change != nil {
		change(&s)
	}
	d.settings = &s
}

// SettingsRequest changes a setting; unset fields stay as they are.
type SettingsRequest struct {
	// AutoUpdate turns automatic updates on or off.
	AutoUpdate *bool `json:"auto_update,omitempty"`
	// Role makes this machine a source or a follower in every project it
	// reads, and for projects it gets later.
	Role string `json:"role,omitempty"`
}

// ChangeSettings applies a SettingsRequest. Each change is written to the
// config on disk as it is now, so a change the CLI made meanwhile stays.
func (d *Daemon) ChangeSettings(ctx context.Context, r SettingsRequest) error {
	return d.do(ctx, func(ctx context.Context) error {
		e := d.e
		save := func(change func(*home.Config)) error {
			cfg, err := e.Home.LoadConfig()
			if err != nil {
				return err
			}
			change(cfg)
			change(e.Config)
			return e.Home.SaveConfig(cfg)
		}
		if r.AutoUpdate != nil {
			if err := save(func(c *home.Config) { c.NoAutoUpdate = !*r.AutoUpdate }); err != nil {
				return err
			}
			d.noteSettings(nil)
		}
		if r.Role == "" {
			return nil
		}
		if r.Role != home.RoleSource && r.Role != home.RoleFollower {
			return fmt.Errorf("a role is source or follower, not %q", r.Role)
		}
		follower := r.Role == home.RoleFollower
		if !follower && e.Config.InjectOnly() {
			return errors.New("this machine is inject-only: it has no files to send edits from")
		}
		me := e.Device.ID()
		vs, err := e.ReadableVaults(ctx)
		if err != nil {
			return err
		}
		var mine []*engine.Vault
		var follows []string
		for _, v := range vs {
			if slices.Contains(v.Access(), me) {
				mine = append(mine, v)
				if e.Follows(v) {
					follows = append(follows, path.Base(v.ProjectID))
				}
			}
		}
		if !follower && len(follows) > 0 {
			// A follower never steps up by itself (SYNC-RULES §4.8).
			return fmt.Errorf("this machine follows in %s, and a follower can't make itself a source: make it one from a machine that sends (its Fleet page)", joinNames(follows))
		}
		// Checked everywhere first, so a refusal changes nothing anywhere.
		for _, v := range mine {
			if err := e.MaySetFollower(v, me, follower); err != nil {
				return fmt.Errorf("%s: %w. Nothing was changed", path.Base(v.ProjectID), err)
			}
		}
		for _, v := range mine {
			if err := e.SetFollower(ctx, v, me, follower); err != nil {
				return fmt.Errorf("%s: %w", path.Base(v.ProjectID), err)
			}
		}
		if err := save(func(c *home.Config) { c.Role = r.Role }); err != nil {
			return err
		}
		d.mu.Lock()
		d.status.Role = roleOf(e.Config)
		d.mu.Unlock()
		n, follows := d.reads(vs)
		d.noteSettings(func(s *Settings) { s.Machine.Projects, s.Machine.Follows = n, follows })
		d.Kick()
		return nil
	})
}

func joinNames(ns []string) string {
	switch len(ns) {
	case 0:
		return ""
	case 1:
		return ns[0]
	}
	out := ns[0]
	for _, n := range ns[1 : len(ns)-1] {
		out += ", " + n
	}
	return out + " and " + ns[len(ns)-1]
}

// CheckUpdate asks for the newest signed release and, with install, puts
// it in place of this binary and restarts the daemon (only when it runs as
// a service and owns its binary: Managed is "").
func (d *Daemon) CheckUpdate(ctx context.Context, install bool) (SettingsUpdate, error) {
	out := SettingsUpdate{Version: version.Version, Managed: managed()}
	if out.Managed == "dev" {
		return out, errors.New("this is a development build: it has no release key to check releases with")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	u := update.New()
	m, err := u.Latest(ctx)
	info := updateInfo{checked: time.Now()}
	if err == nil {
		info.latest = m.Version
		info.newer, err = update.Newer(m, version.Version)
	}
	if err != nil {
		info.err = err.Error()
	}
	d.mu.Lock()
	d.update = info
	d.mu.Unlock()
	out.Latest, out.Newer, out.Checked, out.Error = info.latest, info.newer, info.checked, info.err
	if err != nil || !install {
		return out, err
	}
	switch {
	case !info.newer:
		return out, fmt.Errorf("portal %s is the newest release", version.Version)
	case out.Managed == "app":
		return out, errors.New("this portal came with the Portal app: it updates with the app (Settings → Updates there)")
	case out.Managed == "readonly":
		return out, errors.New("this portal can't replace its own binary (a package manager's?): update it the way it was installed")
	case out.Managed == "foreground" || d.Restart == nil:
		return out, errors.New("the daemon isn't running as a service, so it can't restart itself: run `portal update` in a terminal")
	}
	exe, err := update.Executable()
	if err != nil {
		return out, err
	}
	if err := u.Install(ctx, m, exe); err != nil {
		return out, err
	}
	d.Log.Info("updated from the app; restarting", "from", version.Version, "to", m.Version)
	go func() {
		time.Sleep(500 * time.Millisecond) // let the reply go out
		d.Restart()
	}()
	return out, nil
}

// RemoveRoot stops watching a folder for new clones. Checkouts already
// found there stay.
func (d *Daemon) RemoveRoot(ctx context.Context, dir string) error {
	return d.do(ctx, func(context.Context) error {
		cfg, err := d.e.Home.LoadConfig()
		if err != nil {
			return err
		}
		if !slices.Contains(cfg.Roots, dir) && !slices.Contains(d.e.Config.Roots, dir) {
			return fmt.Errorf("%s isn't a watched folder", dir)
		}
		drop := func(c *home.Config) { c.Roots = slices.DeleteFunc(c.Roots, func(r string) bool { return r == dir }) }
		drop(cfg)
		drop(d.e.Config)
		d.noteSettings(nil)
		return d.e.Home.SaveConfig(cfg)
	})
}
