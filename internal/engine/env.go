package engine

// Environments (SYNC-RULES §4.10). A project starts with one environment,
// development: its own vault. Each other environment is a vault of its own
// (kind "environment"), with its own key, access list and rules, so keeping
// production to fewer machines is the access list Portal already has.
//
// The project's vault lists its environments and the branch mapping in a
// signed record, envsPath, written by the machines that run the project and
// replayed like its rules. A checkout's environment is its pin, else the
// first pattern that matches its branch, else development; a machine that
// can't read the environment chosen gets development and says so.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/vaultlog"
)

const (
	envsPath        = ".portal/environments.json"
	kindEnvironment = "environment"
	// DefaultEnv is the project's own vault, which every project has.
	DefaultEnv = "development"
)

// EnvList is a project's environments other than development, and which
// branches get which.
type EnvList struct {
	Envs     []EnvEntry   `json:"environments,omitempty"`
	Branches []BranchRule `json:"branches,omitempty"`
	// Mirrors are files every checkout also writes at other paths
	// (mirror.go), whatever its environment.
	Mirrors []Mirror `json:"mirrors,omitempty"`
}

// EnvEntry is one environment: its name and vault.
type EnvEntry struct {
	Name  string `json:"name"`
	Vault string `json:"vault"`
	// From is the environment it was copied from when made ("" if empty).
	From string `json:"from,omitempty"`
	// Restricted: read by the owner, the admins and those granted, not by
	// everyone in the project (E1b).
	Restricted bool `json:"restricted,omitempty"`
	// Since is how far the environment's own log went when it was last
	// restricted: a member list from before then grants no one anything.
	Since uint64 `json:"since,omitempty"`
}

// BranchRule maps branches matching Pattern (a name, or a glob where *
// matches anything) to Env.
type BranchRule struct {
	Pattern string `json:"pattern"`
	Env     string `json:"env"`
}

type envState struct {
	list EnvList
}

func (l EnvList) entry(name string) *EnvEntry {
	for i := range l.Envs {
		if l.Envs[i].Name == name {
			return &l.Envs[i]
		}
	}
	return nil
}

func (l EnvList) clone() EnvList {
	ms := slices.Clone(l.Mirrors)
	for i := range ms {
		ms[i].Keys = slices.Clone(ms[i].Keys)
	}
	return EnvList{Envs: slices.Clone(l.Envs), Branches: slices.Clone(l.Branches), Mirrors: ms}
}

// Match returns the environment for branch and the pattern that chose it.
func (l EnvList) Match(branch string) (env, pattern string) {
	for _, r := range l.Branches {
		if globMatch(r.Pattern, branch) {
			return r.Env, r.Pattern
		}
	}
	return "", ""
}

func globMatch(pattern, s string) bool {
	if !strings.Contains(pattern, "*") {
		return pattern == s
	}
	re := "^" + strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*") + "$"
	ok, _ := regexp.MatchString(re, s)
	return ok
}

// applyEnvs replays a version of the environment list: it counts if an
// account that runs the project wrote it from a machine that may change the
// project's rules (not a follower).
// It reports whether it does.
func (v *Vault) applyEnvs(ver *Version, account string) bool {
	if !v.manages(account) || !v.pol.p.Admin(ver.Author) {
		return false
	}
	var l EnvList
	if ver.Op == vaultlog.OpPut && json.Unmarshal(ver.Content, &l) != nil {
		return false
	}
	v.envs = envState{list: l}
	return true
}

// Environments returns the project's environments other than development,
// and the branch mapping. Only a project's own vault has them.
func (v *Vault) Environments() EnvList { return v.envs.list.clone() }

// EnvName is the environment this vault holds: its name for an
// environment's vault, DefaultEnv for a project's own.
func (v *Vault) EnvName() string {
	if v.Kind == kindEnvironment {
		return v.Environment
	}
	return DefaultEnv
}

// IsEnvironment reports whether v is an environment's vault.
func (v *Vault) IsEnvironment() bool { return v.Kind == kindEnvironment }

var envNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

// mayChangeEnvs checks that this machine may change dev's environments:
// it belongs to the owner or an admin, and sends.
func (e *Engine) mayChangeEnvs(dev *Vault) error {
	if dev.Kind != "" || dev.Deleted {
		return errors.New("not a project")
	}
	return e.mayRun(dev)
}

// setEnvs writes dev's environment list as change(current) returns it.
func (e *Engine) setEnvs(ctx context.Context, dev *Vault, change func(EnvList) (EnvList, error)) error {
	for try := 0; ; try++ {
		next, err := change(dev.Environments())
		if err != nil {
			return err
		}
		var base uint64
		if l := dev.Latest(envsPath); l != nil {
			base = l.Seq
		}
		b, _ := json.Marshal(next)
		_, err = dev.write(ctx, vaultlog.OpPut, envsPath, b, base)
		if errors.Is(err, ErrMoved) && try < 3 {
			if err := dev.refresh(ctx); err != nil {
				return err
			}
			continue
		}
		return err
	}
}

// AddEnvOptions says how a new environment starts.
type AddEnvOptions struct {
	// From is the environment to copy (default development); Empty starts
	// it with no files.
	From  string
	Empty bool
	// Restricted: read by the owner, the admins and those granted, and
	// at first by this machine only of the owner's.
	Restricted bool
}

// AddEnv makes a new environment of dev's project: a vault read by the
// machines that read the project, with the project's followers, starting
// as a copy of another environment unless o.Empty.
func (e *Engine) AddEnv(ctx context.Context, dev *Vault, name string, o AddEnvOptions) (*Vault, error) {
	if err := e.mayChangeEnvs(dev); err != nil {
		return nil, err
	}
	if !dev.Mine() {
		// The relay files a vault under the account that makes it.
		return nil, fmt.Errorf("only %s adds environments: they're vaults %s's account holds", dev.accountName(dev.owner()), dev.accountName(dev.owner()))
	}
	if !envNamePattern.MatchString(name) {
		return nil, fmt.Errorf("%q isn't a usable environment name: lowercase letters, digits and dashes, starting with a letter", name)
	}
	if name == DefaultEnv || dev.Environments().entry(name) != nil {
		return nil, fmt.Errorf("%s already has an environment called %s", dev.ProjectID, name)
	}
	var src *Vault
	if !o.Empty {
		var err error
		if src, err = e.EnvVault(ctx, dev, cmp.Or(o.From, DefaultEnv)); err != nil {
			return nil, err
		}
	}
	// This account's machines that read the project, or for a restricted
	// one this machine; teammates' come with the member list.
	to := e.ownDevices(dev.Access())
	if o.Restricted {
		// This machine, and the recovery kit, which holds everything so
		// it can bring it all back.
		to = slices.DeleteFunc(to, func(id string) bool {
			d, _ := e.Chain.Device(id)
			return id != e.Device.ID() && !IsRecoveryKit(d)
		})
	}
	v, err := e.createVault(ctx, projectMeta{Kind: kindEnvironment, ProjectID: dev.ProjectID, Env: name, Of: dev.ID}, to)
	if err != nil {
		return nil, err
	}
	if p := dev.Policy(); len(p.Followers) > 0 || len(p.Settlers) > 0 {
		if err := e.setPolicy(ctx, v, func(Policy) Policy { return p }); err != nil {
			return nil, err
		}
	}
	if dev.everShared() {
		if err := e.applyEnv(ctx, dev, v, EnvEntry{Name: name, Vault: v.ID, Restricted: o.Restricted}, nil); err != nil {
			return nil, err
		}
	}
	if src != nil {
		for _, path := range src.Paths() {
			if _, err := v.write(ctx, vaultlog.OpPut, path, src.Latest(path).Content, 0); err != nil {
				return nil, err
			}
		}
	}
	from := ""
	if src != nil {
		from = src.EnvName()
	}
	// Listed last: a vault made by an attempt that failed before this is
	// never used.
	err = e.setEnvs(ctx, dev, func(l EnvList) (EnvList, error) {
		if l.entry(name) != nil {
			return l, fmt.Errorf("another machine just made an environment called %s", name)
		}
		l.Envs = append(l.Envs, EnvEntry{Name: name, Vault: v.ID, From: from, Restricted: o.Restricted})
		return l, nil
	})
	return v, err
}

// MapBranch makes branches matching pattern get env, ahead of the rules
// already there (a pattern already mapped is moved there).
func (e *Engine) MapBranch(ctx context.Context, dev *Vault, pattern, env string) error {
	if err := e.mayChangeEnvs(dev); err != nil {
		return err
	}
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || strings.ContainsAny(pattern, " \t\n") {
		return fmt.Errorf("%q isn't a branch name or pattern", pattern)
	}
	return e.setEnvs(ctx, dev, func(l EnvList) (EnvList, error) {
		if env != DefaultEnv && l.entry(env) == nil {
			return l, fmt.Errorf("%s has no environment called %s: `portal env add %s` makes it", dev.ProjectID, env, env)
		}
		l.Branches = slices.DeleteFunc(l.Branches, func(r BranchRule) bool { return r.Pattern == pattern })
		l.Branches = append([]BranchRule{{Pattern: pattern, Env: env}}, l.Branches...)
		return l, nil
	})
}

// UnmapBranch removes the rule for pattern.
func (e *Engine) UnmapBranch(ctx context.Context, dev *Vault, pattern string) error {
	if err := e.mayChangeEnvs(dev); err != nil {
		return err
	}
	return e.setEnvs(ctx, dev, func(l EnvList) (EnvList, error) {
		n := len(l.Branches)
		l.Branches = slices.DeleteFunc(l.Branches, func(r BranchRule) bool { return r.Pattern == pattern })
		if len(l.Branches) == n {
			return l, fmt.Errorf("no branch rule %q", pattern)
		}
		return l, nil
	})
}

// EnvVault opens the vault of dev's environment name.
func (e *Engine) EnvVault(ctx context.Context, dev *Vault, name string) (*Vault, error) {
	if name == "" || name == DefaultEnv {
		return dev, nil
	}
	en := dev.Environments().entry(name)
	if en == nil {
		return nil, fmt.Errorf("%s has no environment called %s", dev.ProjectID, name)
	}
	if err := e.noteEnvs(dev); err != nil {
		return nil, err
	}
	v, err := e.OpenVault(ctx, en.Vault)
	if isNotFound(err) || errors.Is(err, ErrOutOfTeam) {
		return nil, fmt.Errorf("%w: %s's %s environment", ErrNoAccess, dev.ProjectID, name) // not let in
	}
	if err != nil {
		return nil, err
	}
	if v.Kind != kindEnvironment || v.EnvOf != dev.ID || v.Environment != name {
		return nil, fmt.Errorf("%w: %s's environment %s points at a vault that isn't it", ErrLogInvalid, dev.ProjectID, name)
	}
	return v, nil
}

// EnvVaultHere is EnvVault for using the environment on this machine: one
// that this machine was taken off (not in its access list) is ErrNoAccess,
// even while it still holds the key to what was written before.
func (e *Engine) EnvVaultHere(ctx context.Context, dev *Vault, name string) (*Vault, error) {
	v, err := e.EnvVault(ctx, dev, name)
	if err == nil && v != dev && !slices.Contains(v.Access(), e.Device.ID()) {
		return nil, ErrNoAccess
	}
	return v, err
}

// projectOf returns the project's own vault for v: v itself, or for an
// environment's vault the project's.
func (e *Engine) projectOf(ctx context.Context, v *Vault) (*Vault, error) {
	if v.Kind != kindEnvironment {
		return v, nil
	}
	dev, err := e.OpenVault(ctx, v.EnvOf)
	if err != nil {
		return nil, err
	}
	if en := dev.Environments().entry(v.Environment); en == nil || en.Vault != v.ID {
		return nil, fmt.Errorf("the environment %s isn't one of %s's any more", v.Environment, dev.ProjectID)
	}
	return dev, nil
}

// EnvChoice is the environment a checkout should have, and why.
type EnvChoice struct {
	// Name is the environment chosen.
	Name string `json:"name"`
	// Branch is the checkout's branch ("" if detached or not git).
	Branch string `json:"branch,omitempty"`
	// Why: "pinned", "branch main", "detached HEAD", "no git", or "branch x,
	// not mapped".
	Why string `json:"why"`
	// Wanted, if set, is the environment the branch maps to that this
	// machine can't read: Name is then development.
	Wanted string `json:"wanted,omitempty"`
	// Err is set instead of falling back on a service machine, which never
	// gets development in place of the environment chosen.
	Err   string `json:"error,omitempty"`
	err   error
	vault *Vault
}

// ErrServiceEnv: a service machine can't read the environment chosen, and
// doesn't fall back to development.
var ErrServiceEnv = errors.New("this is a service machine, so it doesn't fall back to development")

func (c *EnvChoice) fallBack(service bool) {
	c.Wanted, c.Name = c.Name, DefaultEnv
	if service {
		c.err = fmt.Errorf("%w: %s → %s, which it can't read. Invite it to %s (`portal team invite --service --env %s`), or choose with `portal run --env`", ErrServiceEnv, c.Why, c.Wanted, c.Wanted, c.Wanted)
		c.Err = c.err.Error()
	}
}

// chooseEnv works out the environment for the checkout at root (pin from
// co, if any). opened caches environment vaults already open.
func (e *Engine) chooseEnv(ctx context.Context, dev *Vault, root string, co *home.Checkout, opened func(string) (*Vault, error)) (EnvChoice, error) {
	l := dev.Environments()
	c := EnvChoice{Name: DefaultEnv}
	branch, detached, isGit := project.Branch(root)
	c.Branch = branch
	service, invited := dev.serviceEnvs(e.Config.AccountID)
	switch {
	case co != nil && co.EnvPin != "":
		c.Name, c.Why = co.EnvPin, "pinned"
	case service && len(invited) == 1:
		// A service machine invited to one environment uses it, whatever
		// the branch.
		c.Name, c.Why = invited[0], "invited to "+invited[0]
	case !isGit:
		c.Why = "no git"
	case detached:
		c.Why = "detached HEAD"
	default:
		if env, _ := l.Match(branch); env != "" {
			c.Name, c.Why = env, "branch "+branch
		} else {
			c.Why = "branch " + branch + ", not mapped"
		}
	}
	if c.Name == DefaultEnv {
		c.vault = dev
		return c, nil
	}
	if l.entry(c.Name) == nil {
		// The pin or the rule names an environment since removed.
		c.fallBack(service)
		c.vault = dev
		return c, nil
	}
	v, err := opened(c.Name)
	if errors.Is(err, ErrNoAccess) {
		c.fallBack(service)
		c.vault = dev
		return c, nil
	}
	if err != nil {
		return c, err
	}
	c.vault = v
	return c, nil
}

// --- sessions --------------------------------------------------------------

// Env is the environment this checkout has now.
func (s *Session) EnvName() string { return s.Shared.EnvName() }

// Wants is the environment this checkout should have: different from
// EnvName until it switches (SwitchEnv).
func (s *Session) Wants() EnvChoice { return s.want }

// HasEnvs reports whether the project has environments besides development.
func (s *Session) HasEnvs() bool { return s.Dev != nil && len(s.Dev.Environments().Envs) > 0 }

// envOpener opens environment vaults of s's project, once per session
// refresh.
func (s *Session) envOpener(ctx context.Context) func(string) (*Vault, error) {
	return func(name string) (*Vault, error) {
		if name == s.Shared.EnvName() {
			if s.envLost {
				return nil, ErrNoAccess
			}
			return s.Shared, nil
		}
		if v, ok := s.envVaults[name]; ok {
			if v == nil {
				return nil, ErrNoAccess
			}
			return v, nil
		}
		v, err := s.e.EnvVaultHere(ctx, s.Dev, name)
		if errors.Is(err, ErrNoAccess) {
			s.envVaults[name] = nil
			return nil, err
		}
		if err != nil {
			return nil, err
		}
		s.envVaults[name] = v
		return v, nil
	}
}

// chooseEnv works out which environment the checkout should have now: the
// branch is read from disk each time, so it's cheap to call every second.
func (s *Session) chooseEnv(ctx context.Context) error {
	if s.Dev == nil {
		return nil
	}
	c, err := s.e.chooseEnv(ctx, s.Dev, s.Project.Root, s.co, s.envOpener(ctx))
	if err != nil {
		return err
	}
	s.want = c
	return nil
}

// EnvErr is why this checkout has no environment to use: a service
// machine that can't read the one chosen (ErrServiceEnv).
func (s *Session) EnvErr() error { return s.want.err }

// Rechoose reads the checkout's branch again.
func (s *Session) Rechoose(ctx context.Context) error { return s.chooseEnv(ctx) }

// EnvHeldError: the checkout should switch environment, but has edits the
// switch would lose.
type EnvHeldError struct {
	From, To string
	// Chosen says why To (EnvChoice.Why); Why, why not yet.
	Chosen string
	Files  []string
	Why    string
	// Foreign: the files are someone's own, not unsent edits.
	Foreign bool
}

func (e *EnvHeldError) Error() string {
	fix := "`portal push` or `portal undo` first, then it switches"
	if e.Foreign {
		fix = "move them out of the way, then it switches"
	}
	return fmt.Sprintf("this checkout should have %s values (%s), but %s %s: %s", e.To, e.Chosen, strings.Join(e.Files, ", "), e.Why, fix)
}

// NeedsSwitch reports whether the checkout should switch environment.
func (s *Session) NeedsSwitch() bool {
	return s.want.vault != nil && s.want.vault.ID != s.Shared.ID
}

// SwitchEnv gives the checkout the environment it should have (Wants):
// writes that environment's files in place of the current one's, unless a
// file has edits the switch would lose (*EnvHeldError), or git is in the
// middle of something (then nothing happens yet). unattended: like
// AutoPull, a file the checkout doesn't have yet is only written if git
// ignores it.
func (s *Session) SwitchEnv(ctx context.Context, unattended bool) (*Change, error) {
	if !s.NeedsSwitch() {
		return nil, nil
	}
	if project.GitBusy(s.Project.Root) {
		return nil, nil
	}
	release, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	from, want := s.EnvName(), s.want
	target := want.vault
	if err := target.refresh(ctx); err != nil {
		return nil, err
	}
	held := &EnvHeldError{From: from, To: want.Name, Chosen: want.Why}
	if !s.e.Config.InjectOnly() {
		files, err := s.Status()
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if f.Unsent || f.State == Conflict || f.Held {
				held.Files = append(held.Files, f.Path)
			}
		}
		if len(held.Files) > 0 {
			held.Why = verb(len(held.Files), "has", "have") + " " + from + " edits not sent yet"
			return nil, held
		}
	}
	// On a team project the checkout syncs with this account's own copy
	// of the environment (personal.go).
	src, personal := target, ""
	if target.everShared() {
		pv, err := s.e.personalVault(ctx, target, true)
		if err != nil {
			return nil, err
		}
		if err := s.e.syncPersonal(ctx, target, pv); err != nil {
			return nil, err
		}
		src, personal = pv, pv.ID
	}
	if !s.e.Config.InjectOnly() {
		// A file of the new environment that's on disk but not Portal's
		// here (someone's own) isn't written over.
		for _, p := range src.Paths() {
			if s.co.Files[p] != nil {
				continue
			}
			if b, err := s.read(p); err == nil && !bytes.Equal(b, render(src.Latest(p).Content, src.layer(p))) {
				held.Files = append(held.Files, p)
			}
		}
		if len(held.Files) > 0 {
			held.Why, held.Foreign = verb(len(held.Files), "is", "are")+" on disk but not from Portal", true
			return nil, held
		}
	}
	co := &home.Checkout{Root: s.co.Root, ProjectID: s.co.ProjectID, VaultID: target.ID, Personal: personal,
		Origin: s.co.Origin, EnvPin: s.co.EnvPin, Files: map[string]*home.FileState{}, Mirrors: s.co.Mirrors}
	if target.Kind == kindEnvironment {
		co.Env = target.Environment
	}
	var skipped []string
	if !s.e.Config.InjectOnly() {
		// The old environment's files the new one doesn't have go.
		for p := range s.co.Files {
			if l := src.Latest(p); l != nil && l.Op == vaultlog.OpPut {
				continue
			}
			in := s.onDisk(p)
			if in.onDisk {
				if err := s.remove(in); err != nil {
					return nil, err
				}
			}
		}
		for _, p := range src.Paths() {
			in := s.onDisk(p)
			if !in.onDisk && unattended && !project.Ignored(s.Project.Root, p) {
				skipped = append(skipped, p)
				continue
			}
			l := src.Latest(p)
			layer := src.layer(p)
			if err := s.write(in, render(l.Content, layer)); err != nil {
				return nil, err
			}
			co.Files[p] = &home.FileState{Seq: l.Seq, Machine: layerSeq(layer)}
		}
	}
	s.Vault, s.Shared, s.co, s.replaces, s.envLost = src, target, co, "", false
	s.mirror() // what it can't write, the next pull reports
	if err := s.save(); err != nil {
		return nil, err
	}
	c := &Change{Action: "switched", Detail: fmt.Sprintf("%s values (%s) instead of %s", want.Name, want.Why, from)}
	if len(skipped) > 0 {
		c.Detail += "; not written, as git doesn't ignore them here: " + strings.Join(skipped, ", ")
	}
	return c, nil
}

func verb(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// onDisk reads path into a fresh inspection, for writing or removing it.
func (s *Session) onDisk(path string) *inspection {
	in := &inspection{FileStatus: FileStatus{Path: path}}
	if b, err := s.read(path); err == nil {
		in.disk, in.onDisk = b, true
	}
	return in
}

// PinEnv pins the checkout to env ("" follows the branch again), and works
// out the environment it should have.
func (s *Session) PinEnv(ctx context.Context, env string) error {
	if env != "" && env != DefaultEnv && s.Dev.Environments().entry(env) == nil {
		return fmt.Errorf("%s has no environment called %s", s.Project.ID, env)
	}
	release, err := s.lock(ctx)
	if err != nil {
		return err
	}
	s.co.EnvPin = env
	err = s.save()
	release()
	if err != nil {
		return err
	}
	return s.chooseEnv(ctx)
}

// EnvValues returns the values an environment's .env files hold for this
// checkout (machine values included), without touching the disk: for
// `portal run --env`.
func (s *Session) EnvValues(ctx context.Context, name string, files []string) (map[string]string, []string, error) {
	v, err := s.EnvSource(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	if len(files) == 0 {
		files = DefaultEnvFiles
	}
	env := map[string]string{}
	var used []string
	for _, f := range files {
		l := v.Latest(f)
		if l == nil || l.Op != vaultlog.OpPut {
			continue
		}
		for k, val := range envfile.Parse(render(l.Content, v.layer(f))).Map() {
			env[k] = val
		}
		used = append(used, f)
	}
	return env, used, nil
}

// EnvSource is the vault this checkout reads environment name's values
// from: the environment's own, or on a team project this account's copy
// of it. An agent session made for another environment reads it.
func (s *Session) EnvSource(ctx context.Context, name string) (*Vault, error) {
	if name == "" || name == s.EnvName() {
		return s.Vault, nil
	}
	v, err := s.envOpener(ctx)(name)
	if errors.Is(err, ErrNoAccess) {
		return nil, fmt.Errorf("this machine can't read %s's %s environment", s.Project.ID, name)
	}
	if err != nil {
		return nil, err
	}
	if !v.everShared() {
		return v, nil
	}
	pv, err := s.e.personalVault(ctx, v, true)
	if err != nil {
		return nil, err
	}
	return pv, s.e.syncPersonal(ctx, v, pv)
}

// --- comparing environments --------------------------------------------------

// EnvDiff is how two environments' keys compare: names only.
type EnvDiff struct {
	Path string `json:"path"`
	// Differ are keys in both with different values; OnlyA and OnlyB keys
	// one has and the other doesn't; Same, keys with the same value.
	Differ, OnlyA, OnlyB, Same []string
}

// DiffEnvs compares environments a and b of s's project, key by key.
func (s *Session) DiffEnvs(ctx context.Context, a, b string) ([]EnvDiff, error) {
	open := s.envOpener(ctx)
	va, err := open(a)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", a, err)
	}
	vb, err := open(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b, err)
	}
	return diffVaults(va, vb), nil
}

func diffVaults(va, vb *Vault) []EnvDiff {
	paths := map[string]bool{}
	for _, p := range va.Paths() {
		paths[p] = true
	}
	for _, p := range vb.Paths() {
		paths[p] = true
	}
	var out []EnvDiff
	for _, p := range sortedKeys(paths) {
		d := EnvDiff{Path: p}
		ma, mb := envMap(va, p), envMap(vb, p)
		if !project.IsEnvFormat(p) {
			ca, cb := latestContent(va, p), latestContent(vb, p)
			switch {
			case ca == nil:
				d.OnlyB = []string{""}
			case cb == nil:
				d.OnlyA = []string{""}
			case bytes.Equal(ca, cb):
				d.Same = []string{""}
			default:
				d.Differ = []string{""}
			}
			out = append(out, d)
			continue
		}
		for k, x := range ma {
			y, ok := mb[k]
			switch {
			case !ok:
				d.OnlyA = append(d.OnlyA, k)
			case x == y:
				d.Same = append(d.Same, k)
			default:
				d.Differ = append(d.Differ, k)
			}
		}
		for k := range mb {
			if _, ok := ma[k]; !ok {
				d.OnlyB = append(d.OnlyB, k)
			}
		}
		for _, l := range [][]string{d.Differ, d.OnlyA, d.OnlyB, d.Same} {
			sort.Strings(l)
		}
		out = append(out, d)
	}
	return out
}

func latestContent(v *Vault, path string) []byte {
	if l := v.Latest(path); l != nil && l.Op == vaultlog.OpPut {
		return l.Content
	}
	return nil
}

func envMap(v *Vault, path string) map[string]string {
	c := latestContent(v, path)
	if c == nil {
		return map[string]string{}
	}
	return envfile.Parse(c).Map()
}
