package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

// ErrNotInitialized means no vault exists for the project yet.
var ErrNotInitialized = errors.New("this project is not on Portal yet: run `portal init`")

// notShared is ErrNotInitialized with a better explanation.
type notShared string

func (e notShared) Error() string        { return string(e) }
func (e notShared) Is(target error) bool { return target == ErrNotInitialized }

// Session is one project checkout bound to its vault.
type Session struct {
	e       *Engine
	Project *project.Project
	// Vault is what the checkout syncs with: the project's vault, or on a
	// team project this account's personal copy of it (personal.go).
	Vault *Vault
	// Shared is the project's vault.
	Shared *Vault
	// Remote, if set, is the project the checkout's git remote now names:
	// the repo moved and `portal move` hasn't followed it yet. The session
	// keeps using the project this checkout was synced with.
	Remote string
	co     *home.Checkout
	// replaces is the vault this checkout was on when the session was
	// opened on another one: the only state it may overwrite.
	replaces string
	// origin, if set, is written as the checkout's origin on the next save
	// (which reloads the rest of the state first).
	origin string
	// Dev is the project's own vault, which lists its environments: Shared
	// itself, or the project's when the checkout is on another environment
	// (env.go). Nil for a personal copy's own session.
	Dev *Vault
	// want is the environment the checkout should have; envVaults caches
	// environment vaults opened for it (nil: this machine can't read it).
	want      EnvChoice
	envVaults map[string]*Vault
	// envLost: this account was taken out of the environment the checkout
	// is on (Session.refresh).
	envLost bool
}

// ErrSwitched: another process moved this checkout to a different project
// while the session was open. Reopen it.
var ErrSwitched = errors.New("this checkout now belongs to another project")

// MovedError: init in a checkout synced as one project whose remote now
// names another that isn't on Portal.
type MovedError struct{ From, To string }

func (m *MovedError) Error() string {
	return fmt.Sprintf("this checkout is on Portal as %s, and its git remote is now %s. "+
		"If the repo moved, run `portal move` to rename the project for all your machines; "+
		"to put %s on Portal as a separate project, run `portal init --separate`", m.From, m.To, m.To)
}

// OpenCheckout reopens a checkout this machine has synced before, from its
// saved state (no git needed).
func (e *Engine) OpenCheckout(ctx context.Context, co *home.Checkout) (*Session, error) {
	v, err := e.OpenVault(ctx, co.VaultID)
	if err != nil {
		return nil, err
	}
	if v.Deleted {
		return nil, ErrDeleted
	}
	return e.session(ctx, &project.Project{ID: co.ProjectID, Root: co.Root}, v)
}

// KnowsProject reports whether any vault this machine can read belongs to
// projectID (from local state only).
func (e *Engine) KnowsProject(projectID string) bool {
	for _, p := range e.Config.Vaults {
		if p == projectID {
			return true
		}
	}
	_, ok := e.Config.Aliases[projectID]
	return ok
}

// OpenProject binds a checkout to its existing vault.
func (e *Engine) OpenProject(ctx context.Context, p *project.Project) (*Session, error) {
	v, err := e.FindVault(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	if v != nil {
		if v.ProjectID != "" && v.ProjectID != p.ID {
			// Found by a former name: the repo moved, this clone's remote didn't.
			p = &project.Project{ID: v.ProjectID, Root: p.Root}
		}
		if v, err = e.checkoutEnv(ctx, v, p.Root); err != nil {
			return nil, err
		}
		return e.session(ctx, p, v)
	}
	s, err := e.movedCheckout(ctx, p)
	if s == nil && err == nil {
		err = e.notFound(ctx, p.ID)
	}
	return s, err
}

// notFound explains why no vault answers projectID: it isn't on Portal, or
// it is but this machine wasn't given it, or no longer has it.
func (e *Engine) notFound(ctx context.Context, projectID string) error {
	me := e.Device.Public().Name
	for id, pid := range e.Config.Vaults {
		if pid != projectID {
			continue
		}
		_, err := e.OpenVault(ctx, id)
		if errors.Is(err, ErrOutOfTeam) {
			return err
		}
		if errors.Is(err, ErrNoAccess) {
			return notShared(fmt.Sprintf("this machine can no longer read %s on Portal. To give it back, run `portal access add %s` in the project on a machine that has it", projectID, me))
		}
	}
	if infos, err := e.Client.Vaults(ctx); err == nil {
		for _, info := range infos {
			if _, err := e.OpenVault(ctx, info.VaultID); errors.Is(err, ErrNoAccess) {
				return notShared(fmt.Sprintf("this project isn't on Portal, or this machine wasn't given it. If another machine has it, run `portal access add %s` in the project there; if it's new, run `portal init` here", me))
			}
		}
	}
	if peers, _ := e.Home.Peers(); len(peers) > 0 {
		return notShared("this project isn't on Portal for you. If a teammate has it, `portal team ask` asks them for it; if it's new, run `portal init` here")
	}
	return ErrNotInitialized
}

// movedCheckout reopens a checkout synced before as another project, when
// its remote now names one that isn't on Portal: the repo moved. Nil if not.
func (e *Engine) movedCheckout(ctx context.Context, p *project.Project) (*Session, error) {
	co, err := e.Home.LoadCheckout(p.Root)
	if err != nil || co == nil || co.ProjectID == p.ID {
		return nil, err
	}
	v, err := e.OpenVault(ctx, co.VaultID)
	if errors.Is(err, ErrNoAccess) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	id := v.ProjectID
	if id == "" {
		id = co.ProjectID
	}
	s, err := e.session(ctx, &project.Project{ID: id, Root: p.Root}, v)
	if s != nil {
		s.Remote = p.ID
	}
	return s, err
}

// InitProject finds or creates the project's vault. created reports whether
// this call made it.
func (e *Engine) InitProject(ctx context.Context, p *project.Project) (s *Session, created bool, err error) {
	return e.initProject(ctx, p, false)
}

// InitSeparate is InitProject for a checkout whose repo moved, when the new
// remote is meant as a project of its own rather than a rename.
func (e *Engine) InitSeparate(ctx context.Context, p *project.Project) (s *Session, created bool, err error) {
	return e.initProject(ctx, p, true)
}

func (e *Engine) initProject(ctx context.Context, p *project.Project, separate bool) (s *Session, created bool, err error) {
	v, err := e.FindVault(ctx, p.ID)
	if err != nil {
		return nil, false, err
	}
	if v == nil && !separate {
		if m, err := e.movedCheckout(ctx, p); err != nil {
			return nil, false, err
		} else if m != nil {
			return nil, false, &MovedError{From: m.Project.ID, To: p.ID}
		}
	}
	if v == nil {
		if v, err = e.CreateVault(ctx, p.ID); err != nil {
			return nil, false, err
		}
		created = true
		if err := e.inheritFollowers(ctx, v, ""); err != nil {
			return nil, false, err
		}
	}
	if v, err = e.checkoutEnv(ctx, v, p.Root); err != nil {
		return nil, false, err
	}
	if s, err = e.session(ctx, p, v); s != nil {
		s.origin = home.OriginAdded // you added it: it sends its edits
	}
	return s, created, err
}

// checkoutEnv returns the vault the checkout at root uses in dev's project:
// the environment it's on, or for a checkout new to this machine the one it
// should have (env.go).
func (e *Engine) checkoutEnv(ctx context.Context, dev *Vault, root string) (*Vault, error) {
	if len(dev.Environments().Envs) == 0 {
		return dev, nil
	}
	co, err := e.Home.LoadCheckout(root)
	if err != nil {
		return nil, err
	}
	if co != nil && co.VaultID == dev.ID {
		return dev, nil
	}
	if co != nil {
		for _, en := range dev.Environments().Envs {
			if en.Vault != co.VaultID {
				continue
			}
			v, err := e.EnvVaultHere(ctx, dev, en.Name)
			if errors.Is(err, ErrNoAccess) {
				// No longer readable here: the checkout starts over on
				// development (its files are merged, not overwritten).
				return dev, nil
			}
			return v, err
		}
		if co.ProjectID != dev.ProjectID {
			return dev, nil // another project's checkout before
		}
	}
	c, err := e.chooseEnv(ctx, dev, root, co, func(name string) (*Vault, error) { return e.EnvVaultHere(ctx, dev, name) })
	if err != nil {
		return nil, err
	}
	return c.vault, nil
}

func (e *Engine) session(ctx context.Context, p *project.Project, v *Vault) (*Session, error) {
	co, err := e.Home.LoadCheckout(p.Root)
	if err != nil {
		return nil, err
	}
	replaces := ""
	if co == nil || co.VaultID != v.ID {
		if co != nil {
			replaces = co.VaultID
		}
		co = &home.Checkout{Root: p.Root, ProjectID: p.ID, VaultID: v.ID, Files: map[string]*home.FileState{}}
	}
	if co.VaultID == v.ID && v.Kind == kindEnvironment {
		co.Env = v.Environment
	}
	s := &Session{e: e, Project: p, Vault: v, Shared: v, co: co, replaces: replaces, envVaults: map[string]*Vault{}}
	if s.Dev, err = e.projectOf(ctx, v); err != nil {
		return nil, err
	}
	if err := s.enterTeam(ctx); err != nil {
		return nil, err
	}
	if err := s.chooseEnv(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Session) save() error {
	if s.Shared.ProjectID != "" {
		s.co.ProjectID = s.Shared.ProjectID // follows a move made elsewhere
	}
	if s.origin != "" {
		s.co.Origin, s.origin = s.origin, ""
	}
	return s.e.Home.SaveCheckout(s.co)
}

// State of a file in a checkout.
type State string

const (
	Synced   State = "synced"
	Modified State = "modified"   // local edits to push
	Behind   State = "behind"     // newer version on the relay
	Diverged State = "diverged"   // both changed; pull will merge
	Conflict State = "conflict"   // merge needs a decision: portal resolve
	New      State = "not pulled" // on the relay, not on this machine
	Missing  State = "missing"    // synced before, deleted locally
)

// FileStatus describes one file.
type FileStatus struct {
	Path   string `json:"path"`
	State  State  `json:"state"`
	Local  uint64 `json:"local"`  // log seq of the version on disk (0: none)
	Remote uint64 `json:"remote"` // log seq of the newest version on the relay
	// LocalVersion and RemoteVersion number versions per file, for display.
	LocalVersion  int      `json:"local_version"`
	RemoteVersion int      `json:"remote_version"`
	By            string   `json:"by"`             // device that wrote the newest version
	Keys          []string `json:"keys,omitempty"` // conflicting keys; "" means the whole file
	// Held: the conflicting keys keep this machine's value while the rest
	// of the file goes on syncing (SYNC-RULES.md R3). Otherwise a conflict
	// stops the whole file until resolved.
	Held bool `json:"held,omitempty"`
	// Unsent: local edits not on the relay yet.
	Unsent bool `json:"unsent,omitempty"`
	// Kept: keys this machine keeps its own values for (R4).
	Kept []string `json:"kept,omitempty"`
}

type inspection struct {
	FileStatus
	disk   []byte
	onDisk bool
	base   []byte
	latest *Version
	st     *home.FileState
	// flow is the state that decides what pull and push do: State, except
	// that a file with held keys shows Conflict but syncs as usual.
	flow State
	// held are the keys still held at this machine's value, and send is the
	// disk content without them: what push sends.
	held []string
	send []byte
	// layer is this machine's newest machine layer for the file, kept its
	// keys, and layerEdits the kept keys edited here since the file was
	// last synced: what push writes to the layer.
	layer      *Version
	kept       []string
	layerEdits []string
}

// layerSynced records that the file on disk now has layer ver's values,
// unless the layer had moved on before this checkout caught up with it: the
// next pull renders those changes.
func (in *inspection) layerSynced(ver *Version) {
	if in.st != nil && layerSeq(in.layer) == in.st.Machine {
		in.st.Machine = layerSeq(ver)
	}
}

func (s *Session) inspect(path string) (*inspection, error) {
	in := &inspection{FileStatus: FileStatus{Path: path}, st: s.co.Files[path], latest: s.Vault.Latest(path)}
	disk, err := s.read(path)
	switch {
	case err == nil:
		in.disk, in.onDisk = disk, true
	case errors.Is(err, fs.ErrNotExist):
	default:
		return nil, err
	}
	if in.latest != nil {
		in.Remote, in.By = in.latest.Seq, s.Vault.DeviceName(in.latest.Author)
		// On a team project the copy has the team's version: say whose.
		if sl := s.Shared.Latest(path); s.Team() && sl != nil && bytes.Equal(contentOf(sl), contentOf(in.latest)) {
			in.By = s.Shared.Person(sl.Author)
		}
	}
	if project.IsEnvFormat(path) {
		in.layer = s.Vault.layer(path)
		in.kept = layerKeys(in.layer)
		in.Kept = in.kept
	}
	defer func() {
		if in != nil {
			in.flow = in.State
			in.Unsent = in.flow == Modified || in.flow == Missing
			if len(in.held) > 0 {
				in.State, in.Keys, in.Held = Conflict, in.held, true
			}
		}
	}()
	if in.st == nil {
		switch {
		case in.latest == nil || in.latest.Op == vaultlog.OpDelete:
			return nil, nil
		case !in.onDisk:
			in.State = New
		case bytes.Equal(in.disk, render(in.latest.Content, in.layer)):
			in.State, in.Local = Synced, in.latest.Seq
		default:
			in.State = Diverged // an existing local copy that differs
		}
		return in, nil
	}
	in.Local = in.st.Seq
	if b := s.Vault.At(in.st.Seq); b != nil {
		in.base = b.Content
	}
	if in.st.Conflict != 0 {
		in.State = Conflict
		in.Keys = s.conflictKeys(in, nil)
		return in, nil
	}
	if !in.onDisk {
		in.State = Missing
		return in, nil
	}
	in.send = in.disk
	if project.IsEnvFormat(path) {
		in.send = s.unrender(in)
	}
	modified := !bytes.Equal(in.send, in.base) || len(in.layerEdits) > 0
	behind := in.latest != nil && (in.latest.Seq != in.st.Seq || layerSeq(in.layer) != in.st.Machine)
	switch {
	case behind && (modified || len(in.held) > 0):
		in.State = Diverged // merge, so held keys keep this machine's value
	case modified:
		in.State = Modified
	case behind:
		in.State = Behind
	default:
		in.State = Synced
	}
	return in, nil
}

// unrender works out what of an .env file on disk is shared: the file with
// held and kept keys set back to their shared values. It also finds held
// keys that have settled, and kept keys edited here (in.layerEdits).
func (s *Session) unrender(in *inspection) []byte {
	kept := keptSet(in.kept)
	revert := slices.Clone(in.kept)
	if len(in.st.Held) > 0 {
		var held []string
		for k := range in.st.Held {
			if !kept[k] {
				held = append(held, k)
			}
		}
		sort.Strings(held)
		// A held key that now has the same value on both sides is settled.
		in.held = envfile.Differ(in.disk, in.base, held)
		revert = append(revert, in.held...)
	}
	if l0 := s.Vault.layerAt(s.e.Device.ID(), in.Path, in.st.Machine); l0 != nil {
		disk := envfile.Parse(in.disk).Map()
		for k, v0 := range envfile.Parse(l0.Content).Map() {
			v, ok := disk[k]
			switch {
			case kept[k] && (!ok || v != v0):
				in.layerEdits = append(in.layerEdits, k)
			case !kept[k] && ok && v == v0:
				// Given back to the shared value by another checkout on
				// this machine: not an edit here.
				revert = append(revert, k)
			}
		}
		sort.Strings(in.layerEdits)
	}
	return envfile.Revert(in.disk, in.base, revert)
}

// prune forgets held keys that have been settled.
func (in *inspection) prune() {
	if in.st == nil || len(in.st.Held) == 0 {
		return
	}
	for k := range in.st.Held {
		if !slices.Contains(in.held, k) {
			delete(in.st.Held, k)
		}
	}
	if len(in.st.Held) == 0 {
		in.st.Held = nil
	}
}

func (s *Session) paths() []string {
	seen := map[string]bool{}
	for _, p := range s.Vault.Paths() {
		seen[p] = true
	}
	for p := range s.co.Files {
		seen[p] = true
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (s *Session) numberVersions(f *FileStatus) {
	f.LocalVersion = s.Vault.FileVersion(f.Path, f.Local)
	f.RemoteVersion = s.Vault.FileVersion(f.Path, f.Remote)
}

// Status reports every file in the project.
func (s *Session) Status() ([]FileStatus, error) {
	var out []FileStatus
	for _, p := range s.paths() {
		in, err := s.inspect(p)
		if err != nil {
			return nil, err
		}
		if in != nil {
			s.numberVersions(&in.FileStatus)
			out = append(out, in.FileStatus)
		}
	}
	return out, nil
}

// Change is something pull, push, add or resolve did (or refused to do).
type Change struct {
	Path   string   `json:"path"`
	Action string   `json:"action"` // pulled, merged, conflict, pushed, behind, skipped, added
	Detail string   `json:"detail,omitempty"`
	Keys   []string `json:"keys,omitempty"`
}

func merge(path string, base, mine, theirs []byte, r envfile.Resolver) ([]byte, []envfile.Conflict) {
	if project.IsEnvFormat(path) {
		return envfile.Merge(base, mine, theirs, r)
	}
	return envfile.MergeWhole(base, mine, theirs, r)
}

func (s *Session) conflictKeys(in *inspection, theirs *Version) []string {
	if theirs == nil {
		theirs = s.Vault.At(in.st.Conflict)
	}
	if theirs == nil {
		return nil
	}
	_, cs := merge(in.Path, in.base, in.disk, theirs.Content, nil)
	return envfile.ConflictKeys(cs)
}

// Pull brings every file up to date: fast-forwards untouched files, merges
// local edits with remote ones key by key, and records conflicts without
// touching the file on disk.
// InjectOnly reports whether this machine keeps secrets off disk.
func (s *Session) InjectOnly() bool { return s.e.Config.InjectOnly() }

// ErrInjectOnly refuses commands that would write secrets to disk.
var ErrInjectOnly = errors.New("this machine is inject-only: secrets never touch its disk. Use `portal run -- <command>`")

// lock takes the machine-wide lock and reloads this checkout's state, which
// another process may have changed since the session was opened.
func (s *Session) lock(ctx context.Context) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	release, err := s.e.Home.Lock(ctx)
	if err != nil {
		return nil, err
	}
	co, err := s.e.Home.LoadCheckout(s.Project.Root)
	if err != nil {
		release()
		return nil, err
	}
	switch {
	case co == nil:
	case co.VaultID == s.Shared.ID:
		s.co, s.replaces = co, ""
	case co.VaultID != s.replaces:
		release()
		return nil, ErrSwitched
	}
	return release, nil
}

// Pull gives the checkout the environment it should have, if it can
// (SwitchEnv), then brings every file up to date (see pullOne).
func (s *Session) Pull(ctx context.Context) ([]Change, error) {
	// What the project's environments and this account's place in them
	// are now, and the branch: then which environment, then the files.
	if s.HasEnvs() || s.Shared.IsEnvironment() {
		if err := s.refresh(ctx); err != nil {
			return nil, err
		}
	}
	if err := s.Rechoose(ctx); err != nil {
		return nil, err
	}
	if err := s.EnvErr(); err != nil {
		return nil, err
	}
	if s.e.Config.InjectOnly() {
		return s.pull(ctx, false)
	}
	var out []Change
	c, err := s.SwitchEnv(ctx, false)
	var held *EnvHeldError
	switch {
	case errors.As(err, &held):
		out = append(out, Change{Action: "held", Detail: held.Error()})
	case err != nil:
		return nil, err
	case c != nil:
		out = append(out, *c)
	}
	more, err := s.pull(ctx, false)
	return append(out, more...), err
}

// AutoPull is Pull for unattended use (the daemon): a file this checkout has
// never had is only written if git ignores it there, so the daemon never
// creates a secret file that `git add .` would pick up.
func (s *Session) AutoPull(ctx context.Context) ([]Change, error) { return s.pull(ctx, true) }

// Reload re-reads this checkout's state, which another process may have
// changed. Cheap: no network.
func (s *Session) Reload() error {
	co, err := s.e.Home.LoadCheckout(s.Project.Root)
	if err == nil && co != nil && co.VaultID == s.Shared.ID {
		s.co = co
	}
	return err
}

// Engine is the engine the session belongs to.
func (s *Session) Engine() *Engine { return s.e }

// Track records this checkout in local state without writing any file.
func (s *Session) Track() error { return s.save() }

// Refresh fetches new log entries and cross-checks receipts.
func (s *Session) Refresh(ctx context.Context) error { return s.refresh(ctx) }

func (s *Session) pull(ctx context.Context, unattended bool) ([]Change, error) {
	if s.e.Config.InjectOnly() {
		return nil, ErrInjectOnly
	}
	release, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := s.refresh(ctx); err != nil {
		return nil, err
	}
	var out []Change
	for _, p := range s.paths() {
		for attempt := 0; ; attempt++ {
			in, err := s.inspect(p)
			if err != nil {
				return out, err
			}
			if in == nil {
				break
			}
			if in.State == New && !project.Ignored(s.Project.Root, in.Path) {
				if unattended {
					out = append(out, Change{Path: in.Path, Action: "skipped", Detail: "not in .gitignore here; `portal pull` adds it there and writes it"})
					break
				}
				// Asked for: write it, and keep it out of commits.
				if added, err := project.Ignore(s.Project.Root, in.Path); err != nil {
					out = append(out, Change{Path: in.Path, Action: "warning", Detail: "not in .gitignore, add it before you commit (" + err.Error() + ")"})
				} else if added {
					out = append(out, Change{Path: in.Path, Action: "gitignore", Detail: "added to .gitignore, so it isn't committed"})
				}
			}
			in.prune()
			c, err := s.pullOne(ctx, in)
			if errors.Is(err, errEdited) {
				if attempt < 3 {
					// Look again, now with the edit: it gets merged. The pause
					// lets a save that is still being written finish.
					select {
					case <-ctx.Done():
						return out, ctx.Err()
					case <-time.After(settle):
					}
					continue
				}
				c, err = &Change{Path: in.Path, Action: "skipped", Detail: "it keeps changing here; the next pull tries again"}, nil
			}
			if err != nil {
				return out, err
			}
			if c != nil {
				out = append(out, *c)
			}
			break
		}
	}
	out = append(out, s.mirror()...)
	return out, s.save()
}

// errEdited means a file changed on disk after it was inspected, so what we
// were about to write doesn't account for that edit.
var errEdited = errors.New("the file was just edited")

// testHookReplacing runs when a file's new content is written and about to
// replace it.
var testHookReplacing func()

// settle is how long pull waits before looking at a file edited under it.
const settle = 100 * time.Millisecond

func (s *Session) pullOne(ctx context.Context, in *inspection) (*Change, error) {
	l := in.latest
	switch in.flow {
	case Synced:
		if in.st == nil {
			s.co.Files[in.Path] = &home.FileState{Seq: l.Seq, Machine: layerSeq(in.layer)}
		}
		return nil, nil
	case New, Behind, Missing:
		if l.Op == vaultlog.OpDelete {
			if in.onDisk {
				if err := s.remove(in); err != nil {
					return nil, err
				}
			}
			delete(s.co.Files, in.Path)
			return &Change{Path: in.Path, Action: "deleted", Detail: "by " + in.By}, nil
		}
		if err := s.write(in, render(l.Content, in.layer)); err != nil {
			return nil, err
		}
		layerOnly := in.st != nil && in.st.Seq == l.Seq && in.flow == Behind
		s.co.Files[in.Path] = &home.FileState{Seq: l.Seq, Machine: layerSeq(in.layer)}
		if layerOnly {
			return &Change{Path: in.Path, Action: "pulled", Keys: in.kept, Detail: "this machine's own values, set in another checkout here"}, nil
		}
		return &Change{Path: in.Path, Action: "pulled", Detail: fmt.Sprintf("v%d by %s", s.Vault.FileVersion(in.Path, l.Seq), in.By)}, nil
	case Diverged:
		return s.pullDiverged(ctx, in)
	case Conflict:
		return &Change{Path: in.Path, Action: "conflict", Keys: in.Keys}, nil
	}
	return nil, nil
}

// pullDiverged merges a remote version into a file edited here.
func (s *Session) pullDiverged(ctx context.Context, in *inspection) (*Change, error) {
	l := in.latest
	st := in.st
	if st == nil {
		st = &home.FileState{}
	}
	version := fmt.Sprintf("v%d by %s", s.Vault.FileVersion(in.Path, l.Seq), in.By)
	if l.Op == vaultlog.OpDelete {
		// Deleted there, edited here: the edit wins (R5). The file stays,
		// and a source machine pushes it back.
		st.Seq, st.Held, st.Conflict = l.Seq, nil, 0
		s.co.Files[in.Path] = st
		return &Change{Path: in.Path, Action: "kept", Detail: "deleted by " + in.By + ", but edited here: the edit wins"}, nil
	}
	if !project.IsEnvFormat(in.Path) {
		merged, cs := envfile.MergeWhole(in.base, in.disk, l.Content, nil)
		switch {
		case cs == nil:
		case s.e.Follows(s.Shared):
			// A follower never stops on a conflict: it takes the new
			// version and keeps its own copy aside.
			saved, err := s.setAside(in)
			if err != nil {
				return nil, err
			}
			if err := s.write(in, l.Content); err != nil {
				return nil, err
			}
			st.Seq = l.Seq
			s.co.Files[in.Path] = st
			return &Change{Path: in.Path, Action: "replaced", Detail: fmt.Sprintf("took %s; this machine's copy is in %s", version, saved)}, nil
		default:
			st.Conflict = l.Seq
			s.co.Files[in.Path] = st
			return &Change{Path: in.Path, Action: "conflict", Keys: envfile.ConflictKeys(cs)}, nil
		}
		if err := s.write(in, merged); err != nil {
			return nil, err
		}
		st.Seq = l.Seq
		s.co.Files[in.Path] = st
		return &Change{Path: in.Path, Action: "merged", Detail: "with " + version + "; push to share"}, nil
	}

	// .env: merge key by key, as rendered with this machine's own values.
	// A key both sides changed keeps this machine's value: if it is one of
	// its own, that's that; on a follower it becomes one of its own (R1);
	// elsewhere it is held (R3). Everything else syncs.
	base := render(in.base, s.Vault.layerAt(s.e.Device.ID(), in.Path, st.Machine))
	theirs := render(l.Content, in.layer)
	own := keptSet(in.kept)
	var clash, adopt []string
	merged, _ := envfile.Merge(base, in.disk, theirs, func(k string) envfile.Side {
		switch {
		case own[k]:
		case s.e.Follows(s.Shared):
			adopt = append(adopt, k)
		default:
			clash = append(clash, k)
		}
		return envfile.Mine
	})
	kept := envfile.EditsOverDeletes(base, in.disk, theirs)
	if err := s.write(in, merged); err != nil {
		return nil, err
	}
	machine := layerSeq(in.layer)
	if len(adopt) > 0 {
		ver, err := s.writeLayer(ctx, in.Path, setLayer(in.layer, merged, adopt, nil))
		if err != nil {
			return nil, err
		}
		machine = layerSeq(ver)
	}
	for _, k := range clash {
		if st.Held == nil {
			st.Held = map[string]uint64{}
		}
		if _, ok := st.Held[k]; !ok {
			st.Held[k] = st.Seq // the version both sides started from
		}
	}
	st.Seq, st.Machine = l.Seq, machine
	s.co.Files[in.Path] = st
	held := slices.Sorted(maps.Keys(st.Held))
	c := &Change{Path: in.Path, Action: "pulled", Detail: version}
	if !bytes.Equal(envfile.Revert(merged, theirs, append(held, adopt...)), theirs) {
		c.Action, c.Detail = "merged", "with "+version+"; push to share"
	}
	if len(kept) > 0 {
		c.Detail += fmt.Sprintf("; kept %s: edited on one side, deleted on the other", strings.Join(kept, ", "))
	}
	if len(adopt) > 0 {
		sort.Strings(adopt)
		c.Action, c.Keys = "kept", adopt
		c.Detail = "changed elsewhere, but this follower had its own value: it keeps it as its own (`portal unkeep` takes the shared one); the rest pulled " + version
	}
	if len(clash) > 0 {
		sort.Strings(clash)
		c.Action, c.Keys = "conflict", clash
		c.Detail = "kept this machine's value; the rest merged with " + version
	}
	return c, nil
}

// setAside copies this machine's version of a file into Portal's home
// before a follower replaces it, and returns where.
func (s *Session) setAside(in *inspection) (string, error) {
	sum := sha256.Sum256([]byte(s.Project.Root))
	dir := filepath.Join(s.e.Home.Dir, "set-aside", hex.EncodeToString(sum[:6]))
	name := strings.ReplaceAll(in.Path, string(filepath.Separator), "__") + "." + time.Now().UTC().Format("20060102T150405Z")
	full := filepath.Join(dir, name)
	return full, home.WriteFileAtomic(full, in.disk, 0o600, 0o700)
}

// Push uploads local edits. A file with newer remote changes is not pushed:
// pull merges it first.
func (s *Session) Push(ctx context.Context) ([]Change, error) {
	release, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := s.refresh(ctx); err != nil {
		return nil, err
	}
	var out []Change
	for _, p := range s.paths() {
		for attempt := 0; ; attempt++ {
			in, err := s.inspect(p)
			if err != nil {
				return out, err
			}
			if in == nil {
				break
			}
			in.prune()
			c, err := s.pushOne(ctx, in)
			if errors.Is(err, ErrMoved) && attempt < 3 {
				if err := s.Vault.refresh(ctx); err != nil {
					return out, err
				}
				continue
			}
			if err != nil {
				return out, err
			}
			if c != nil {
				out = append(out, *c)
			}
			if in.Held {
				out = append(out, Change{Path: in.Path, Action: "conflict", Keys: in.Keys, Detail: "kept at this machine's value, not pushed"})
			}
			break
		}
	}
	out = append(out, s.mirror()...)
	return out, s.save()
}

func (s *Session) pushOne(ctx context.Context, in *inspection) (*Change, error) {
	switch in.flow {
	case Modified:
		var c *Change
		if !bytes.Equal(in.send, in.base) {
			ver, err := s.Vault.write(ctx, vaultlog.OpPut, in.Path, in.send, in.st.Seq)
			if err != nil {
				return nil, err
			}
			in.st.Seq = ver.Seq
			c = &Change{Path: in.Path, Action: "pushed", Detail: fmt.Sprintf("v%d", s.Vault.FileVersion(in.Path, ver.Seq))}
		}
		if len(in.layerEdits) > 0 {
			lc, err := s.pushLayer(ctx, in)
			if err != nil {
				return c, err
			}
			if c == nil {
				return lc, nil
			}
			c.Detail += "; " + lc.Detail
		}
		return c, nil
	case Diverged, Behind:
		if in.flow == Behind {
			return nil, nil // nothing local to push
		}
		return &Change{Path: in.Path, Action: "behind", Detail: fmt.Sprintf("v%d by %s is newer; run `portal pull` to merge", s.Vault.FileVersion(in.Path, in.Remote), in.By)}, nil
	case Conflict:
		return &Change{Path: in.Path, Action: "conflict", Keys: in.Keys}, nil
	}
	return nil, nil
}

// pushLayer saves kept keys edited here as this machine's own values. A kept
// key deleted here is given back to the shared value: deleting it
// everywhere is a shared edit, made after unkeeping it.
func (s *Session) pushLayer(ctx context.Context, in *inspection) (*Change, error) {
	ver, err := s.writeLayer(ctx, in.Path, setLayer(in.layer, in.disk, in.layerEdits, nil))
	if err != nil {
		return nil, err
	}
	in.layerSynced(ver)
	disk := envfile.Parse(in.disk)
	var gone, set []string
	for _, k := range in.layerEdits {
		if _, ok := disk.Get(k); ok {
			set = append(set, k)
		} else {
			gone = append(gone, k)
		}
	}
	var parts []string
	if len(set) > 0 {
		parts = append(parts, "this machine's own "+strings.Join(set, ", ")+" saved")
	}
	if len(gone) > 0 {
		if err := s.write(in, envfile.Revert(in.disk, in.base, gone)); err != nil && !errors.Is(err, errEdited) {
			return nil, err
		}
		parts = append(parts, strings.Join(gone, ", ")+" no longer kept here: back to the shared value")
	}
	return &Change{Path: in.Path, Action: "kept", Keys: in.layerEdits, Detail: strings.Join(parts, "; ")}, nil
}

// Add starts syncing files. Paths are relative to the project root. Files
// tracked by git are refused; files git doesn't ignore are synced with a
// warning so they don't get committed by accident.
func (s *Session) Add(ctx context.Context, paths []string) ([]Change, error) {
	release, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	s.origin = home.OriginAdded // adding files here makes it yours
	if err := s.Vault.refresh(ctx); err != nil {
		return nil, err
	}
	tracked := project.Tracked(s.Project.Root, paths)
	var out []Change
	for _, p := range paths {
		p = filepath.ToSlash(filepath.Clean(p))
		if err := vault.ValidatePath(p); err != nil || strings.HasPrefix(p, ReservedPrefix) {
			return out, fmt.Errorf("%s: not a path inside the project", p)
		}
		if tracked[p] {
			out = append(out, Change{Path: p, Action: "skipped", Detail: "tracked by git, so it is already shared"})
			continue
		}
		if i := slices.IndexFunc(s.mirrorRules(), func(m Mirror) bool { return m.To == p }); i >= 0 {
			out = append(out, Change{Path: p, Action: "skipped", Detail: "a mirror of " + s.mirrorRules()[i].From + ": Portal writes it from that file"})
			continue
		}
		disk, err := s.read(p)
		if err != nil {
			return out, fmt.Errorf("%s: %w", p, err)
		}
		if st := s.co.Files[p]; st != nil {
			out = append(out, Change{Path: p, Action: "skipped", Detail: "already synced"})
			continue
		}
		warn := ""
		if added, err := project.Ignore(s.Project.Root, p); err != nil {
			warn = "; WARNING: not in .gitignore, add it before you commit"
		} else if added {
			warn = "; added to .gitignore"
		}
		if l := s.Vault.Latest(p); l != nil && l.Op == vaultlog.OpPut {
			// Another machine already shares this file.
			if bytes.Equal(l.Content, disk) {
				s.co.Files[p] = &home.FileState{Seq: l.Seq}
				out = append(out, Change{Path: p, Action: "added", Detail: "already identical on the relay" + warn})
			} else {
				s.co.Files[p] = &home.FileState{}
				out = append(out, Change{Path: p, Action: "behind", Detail: "another machine shares a different version; run `portal pull` to merge" + warn})
			}
			continue
		}
		var ver *Version
		for attempt := 0; ; attempt++ {
			ver, err = s.Vault.write(ctx, vaultlog.OpPut, p, disk, 0)
			if errors.Is(err, ErrMoved) && attempt < 3 {
				if err := s.Vault.refresh(ctx); err != nil {
					return out, err
				}
				continue
			}
			break
		}
		if err != nil {
			return out, err
		}
		s.co.Files[p] = &home.FileState{Seq: ver.Seq}
		out = append(out, Change{Path: p, Action: "added", Detail: fmt.Sprintf("v%d", s.Vault.FileVersion(p, ver.Seq)) + warn})
	}
	return out, s.save()
}

// Resolve settles a conflicted file. pick chooses a side per conflicting
// key ("" is the whole file for non-.env files). The result is written to
// disk; push it to share.
func (s *Session) Resolve(ctx context.Context, path string, pick envfile.Resolver) (Change, error) {
	if s.e.Config.InjectOnly() {
		return Change{}, ErrInjectOnly
	}
	release, err := s.lock(ctx)
	if err != nil {
		return Change{}, err
	}
	defer release()
	in, err := s.inspect(path)
	if err != nil {
		return Change{}, err
	}
	if in == nil || in.State != Conflict {
		return Change{}, fmt.Errorf("%s has no conflict to resolve", path)
	}
	// A machine that may not settle can take the shared value or keep its
	// own here, but not push its own over the shared one (§4.8).
	settles := s.e.MaySettle(s.Shared)
	refused := false
	if !settles {
		orig := pick
		pick = func(k string) envfile.Side {
			side := orig(k)
			if side == envfile.Mine {
				refused = true
				return envfile.Unresolved
			}
			return side
		}
	}
	if in.Held {
		for _, k := range in.held {
			pick(k)
		}
		if refused {
			return Change{}, ErrSettle
		}
		return s.resolveHeld(ctx, in, pick)
	}
	theirs := s.Vault.At(in.st.Conflict)
	merged, cs := merge(path, in.base, in.disk, theirs.Content, func(k string) envfile.Side {
		if side := pick(k); side != envfile.Own {
			return side
		}
		return envfile.Unresolved // only held .env keys can be kept apart
	})
	if refused {
		return Change{}, ErrSettle
	}
	if cs != nil {
		return Change{Path: path, Action: "conflict", Keys: envfile.ConflictKeys(cs)},
			fmt.Errorf("%s: still unresolved: %s", path, strings.Join(envfile.ConflictKeys(cs), ", "))
	}
	if err := s.write(in, merged); err != nil {
		if errors.Is(err, errEdited) {
			err = fmt.Errorf("%s was edited while it was being resolved, so nothing was changed: look at it and resolve again", path)
		}
		return Change{}, err
	}
	in.st.Seq, in.st.Conflict = theirs.Seq, 0
	if err := s.save(); err != nil {
		return Change{}, err
	}
	return Change{Path: path, Action: "resolved", Detail: "run `portal push` to share"}, nil
}

// resolveHeld settles held keys: mine is pushed with the next push, theirs
// is written here, own becomes this machine's own value while the others
// keep the shared one. All of them, or nothing.
func (s *Session) resolveHeld(ctx context.Context, in *inspection, pick envfile.Resolver) (Change, error) {
	var theirs, own, open []string
	for _, k := range in.held {
		switch pick(k) {
		case envfile.Mine:
		case envfile.Theirs:
			theirs = append(theirs, k)
		case envfile.Own:
			own = append(own, k)
		default:
			open = append(open, k)
		}
	}
	if len(open) > 0 {
		return Change{Path: in.Path, Action: "conflict", Keys: open},
			fmt.Errorf("%s: still unresolved: %s", in.Path, strings.Join(open, ", "))
	}
	if len(theirs) > 0 {
		if err := s.write(in, envfile.Revert(in.disk, in.base, theirs)); err != nil {
			if errors.Is(err, errEdited) {
				err = fmt.Errorf("%s was edited while it was being resolved, so nothing was changed: look at it and resolve again", in.Path)
			}
			return Change{}, err
		}
	}
	if len(own) > 0 {
		ver, err := s.writeLayer(ctx, in.Path, setLayer(in.layer, in.disk, own, nil))
		if err != nil {
			return Change{}, err
		}
		in.layerSynced(ver)
	}
	in.st.Held = nil
	if err := s.save(); err != nil {
		return Change{}, err
	}
	c := Change{Path: in.Path, Action: "resolved"}
	if len(own) > 0 {
		c.Keys = own
		c.Detail = "this machine keeps its own " + strings.Join(own, ", ") + "; other machines keep theirs"
	}
	if len(theirs)+len(own) < len(in.held) {
		c.Detail = "run `portal push` to share"
		if s.Sends() {
			c.Detail = "this machine's values go out with the next sync"
		}
	}
	return c, nil
}

// heldConflicts describes held keys: the value both sides started from,
// this machine's, and the one everywhere else has.
func (s *Session) heldConflicts(in *inspection) []envfile.Conflict {
	mine, theirs := envfile.Parse(in.disk).Map(), envfile.Parse(in.base).Map()
	val := func(m map[string]string, k string) *string {
		if v, ok := m[k]; ok {
			return &v
		}
		return nil
	}
	var out []envfile.Conflict
	for _, k := range in.held {
		var base map[string]string
		if v := s.Vault.At(in.st.Held[k]); v != nil {
			base = envfile.Parse(v.Content).Map()
		}
		out = append(out, envfile.Conflict{Key: k, Base: val(base, k), Mine: val(mine, k), Theirs: val(theirs, k)})
	}
	return out
}

// ConflictDetail is one conflicting key with its three values.
type ConflictDetail = envfile.Conflict

// Conflicts returns the full detail of a conflicted file, for display.
func (s *Session) Conflicts(path string) ([]ConflictDetail, error) {
	in, err := s.inspect(path)
	if err != nil {
		return nil, err
	}
	if in == nil || in.State != Conflict {
		return nil, nil
	}
	if in.Held {
		return s.heldConflicts(in), nil
	}
	_, cs := merge(path, in.base, in.disk, s.Vault.At(in.st.Conflict).Content, nil)
	return cs, nil
}

// DefaultEnvFiles are injected by `portal run` when none are named.
var DefaultEnvFiles = []string{".env", ".env.local"}

// Env builds the environment for `portal run` from env files, later files
// overriding earlier ones. A file synced into this checkout is read from disk
// (so local edits apply); otherwise it comes straight from the vault and
// never touches the disk.
func (s *Session) Env(files []string) (map[string]string, []string, error) {
	explicit := len(files) > 0
	if !explicit {
		files = DefaultEnvFiles
	}
	env := map[string]string{}
	var used []string
	for _, f := range files {
		f = filepath.ToSlash(filepath.Clean(f))
		var content []byte
		// On inject-only machines the vault is the only source: a stray
		// file on disk never shadows it.
		if s.co.Files[f] != nil && !s.e.Config.InjectOnly() {
			if b, err := s.read(f); err == nil {
				content = b
			}
		}
		if content == nil {
			if l := s.Vault.Latest(f); l != nil && l.Op == vaultlog.OpPut {
				content = render(l.Content, s.Vault.layer(f))
			}
		}
		if content == nil {
			if explicit {
				return nil, nil, fmt.Errorf("%s is not in this project's vault", f)
			}
			continue
		}
		for k, v := range envfile.Parse(content).Map() {
			env[k] = v
		}
		used = append(used, f)
	}
	if len(used) == 0 {
		have := s.Vault.Paths()
		if len(have) == 0 {
			return nil, nil, fmt.Errorf("%s has no files on Portal yet: add some with `portal add <file>` on a machine that has them", s.Project.Name())
		}
		return nil, nil, fmt.Errorf("no %s in this project's vault. It has %s: pick with --file (paths from the repo root), e.g. `portal run --file %s -- <command>`",
			strings.Join(files, " or "), strings.Join(have, ", "), have[0])
	}
	return env, used, nil
}

// --- disk access, confined to the project root ----------------------------

func (s *Session) abs(rel string) (string, error) {
	if err := vault.ValidatePath(rel); err != nil {
		return "", err
	}
	full := filepath.Join(s.Project.Root, filepath.FromSlash(rel))
	// Refuse to follow symlinked directories out of the project.
	dir := filepath.Dir(full)
	for {
		if _, err := os.Lstat(dir); err == nil {
			break
		}
		dir = filepath.Dir(dir)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	if real != s.Project.Root && !strings.HasPrefix(real, s.Project.Root+string(filepath.Separator)) {
		return "", fmt.Errorf("%s resolves outside the project; refusing", rel)
	}
	if fi, err := os.Lstat(full); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		return "", fmt.Errorf("%s is a symlink; refusing", rel)
	}
	return full, nil
}

func (s *Session) read(rel string) ([]byte, error) {
	full, err := s.abs(rel)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(full)
}

// unchanged returns errEdited if the file is no longer what in saw.
func (in *inspection) unchanged(full string) error {
	b, err := os.ReadFile(full)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !in.onDisk {
			return nil
		}
	case err != nil:
		return err
	case in.onDisk && bytes.Equal(b, in.disk):
		return nil
	}
	return errEdited
}

// write replaces an inspected file, unless it was edited since: errEdited.
func (s *Session) write(in *inspection, content []byte) error {
	full, err := s.abs(in.Path)
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o600)
	if fi, err := os.Stat(full); err == nil {
		mode = fi.Mode().Perm()
	}
	return home.ReplaceFile(full, content, mode, 0o755, func() error {
		if testHookReplacing != nil {
			testHookReplacing()
		}
		return in.unchanged(full)
	})
}

// remove deletes an inspected file, unless it was edited since: errEdited.
func (s *Session) remove(in *inspection) error {
	full, err := s.abs(in.Path)
	if err != nil {
		return err
	}
	if err := in.unchanged(full); err != nil {
		return err
	}
	return os.Remove(full)
}

// Sends reports whether the daemon pushes this checkout's edits by itself:
// on a source machine, in a checkout that was added rather than filled in
// (SYNC-RULES.md R1, R2). Elsewhere edits stay here until `portal push`.
func (s *Session) Sends() bool {
	if s.e.Follows(s.Shared) {
		return false
	}
	origin := s.co.Origin
	if s.origin != "" {
		origin = s.origin
	}
	switch origin {
	case home.OriginFilled:
		return false
	case home.OriginAdded:
		return true
	}
	return !project.IsLinkedWorktree(s.Project.Root)
}

// Filled marks this checkout as one the daemon filled in, from its next save.
func (s *Session) Filled() { s.origin = home.OriginFilled }

// Origin is how this checkout started: home.OriginAdded, OriginFilled or "".
func (s *Session) Origin() string { return s.co.Origin }
