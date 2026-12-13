package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
	Vault   *Vault
	// Remote, if set, is the project the checkout's git remote now names:
	// the repo moved and `portal move` hasn't followed it yet. The session
	// keeps using the project this checkout was synced with.
	Remote string
	co     *home.Checkout
	// replaces is the vault this checkout was on when the session was
	// opened on another one: the only state it may overwrite.
	replaces string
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
	return e.session(&project.Project{ID: co.ProjectID, Root: co.Root}, v)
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
		return e.session(p, v)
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
		if _, err := e.OpenVault(ctx, id); errors.Is(err, ErrNoAccess) {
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
	s, err := e.session(&project.Project{ID: id, Root: p.Root}, v)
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
	}
	s, err = e.session(p, v)
	return s, created, err
}

func (e *Engine) session(p *project.Project, v *Vault) (*Session, error) {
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
	return &Session{e: e, Project: p, Vault: v, co: co, replaces: replaces}, nil
}

func (s *Session) save() error {
	if s.Vault.ProjectID != "" {
		s.co.ProjectID = s.Vault.ProjectID // follows a move made elsewhere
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
}

type inspection struct {
	FileStatus
	disk   []byte
	onDisk bool
	base   []byte
	latest *Version
	st     *home.FileState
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
	}
	if in.st == nil {
		switch {
		case in.latest == nil || in.latest.Op == vaultlog.OpDelete:
			return nil, nil
		case !in.onDisk:
			in.State = New
		case bytes.Equal(in.disk, in.latest.Content):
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
	modified := !bytes.Equal(in.disk, in.base)
	behind := in.latest != nil && in.latest.Seq != in.st.Seq
	switch {
	case modified && behind:
		in.State = Diverged
	case modified:
		in.State = Modified
	case behind:
		in.State = Behind
	default:
		in.State = Synced
	}
	return in, nil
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
	case co.VaultID == s.Vault.ID:
		s.co, s.replaces = co, ""
	case co.VaultID != s.replaces:
		release()
		return nil, ErrSwitched
	}
	return release, nil
}

// Pull brings every file up to date (see pullOne).
func (s *Session) Pull(ctx context.Context) ([]Change, error) { return s.pull(ctx, false) }

// AutoPull is Pull for unattended use (the daemon): a file this checkout has
// never had is only written if git ignores it there, so the daemon never
// creates a secret file that `git add .` would pick up.
func (s *Session) AutoPull(ctx context.Context) ([]Change, error) { return s.pull(ctx, true) }

// Reload re-reads this checkout's state, which another process may have
// changed. Cheap: no network.
func (s *Session) Reload() error {
	co, err := s.e.Home.LoadCheckout(s.Project.Root)
	if err == nil && co != nil && co.VaultID == s.Vault.ID {
		s.co = co
	}
	return err
}

// Engine is the engine the session belongs to.
func (s *Session) Engine() *Engine { return s.e }

// Track records this checkout in local state without writing any file.
func (s *Session) Track() error { return s.save() }

// Refresh fetches new log entries and cross-checks receipts.
func (s *Session) Refresh(ctx context.Context) error { return s.Vault.refresh(ctx) }

func (s *Session) pull(ctx context.Context, unattended bool) ([]Change, error) {
	if s.e.Config.InjectOnly() {
		return nil, ErrInjectOnly
	}
	release, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := s.Vault.refresh(ctx); err != nil {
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
			if unattended && in.State == New && !project.Ignored(s.Project.Root, in.Path) {
				out = append(out, Change{Path: in.Path, Action: "skipped", Detail: "not in .gitignore here; `portal pull` writes it anyway"})
				break
			}
			c, err := s.pullOne(in)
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

func (s *Session) pullOne(in *inspection) (*Change, error) {
	l := in.latest
	switch in.State {
	case Synced:
		if in.st == nil {
			s.co.Files[in.Path] = &home.FileState{Seq: l.Seq}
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
		if err := s.write(in, l.Content); err != nil {
			return nil, err
		}
		s.co.Files[in.Path] = &home.FileState{Seq: l.Seq}
		return &Change{Path: in.Path, Action: "pulled", Detail: fmt.Sprintf("v%d by %s", s.Vault.FileVersion(in.Path, l.Seq), in.By)}, nil
	case Diverged:
		theirs := l.Content
		if l.Op == vaultlog.OpDelete {
			theirs = nil
		}
		merged, cs := merge(in.Path, in.base, in.disk, theirs, nil)
		st := s.co.Files[in.Path]
		if st == nil {
			st = &home.FileState{}
		}
		if cs != nil {
			st.Conflict = l.Seq
			s.co.Files[in.Path] = st
			return &Change{Path: in.Path, Action: "conflict", Keys: envfile.ConflictKeys(cs)}, nil
		}
		if err := s.write(in, merged); err != nil {
			return nil, err
		}
		st.Seq = l.Seq
		s.co.Files[in.Path] = st
		return &Change{Path: in.Path, Action: "merged", Detail: fmt.Sprintf("with v%d by %s; push to share", s.Vault.FileVersion(in.Path, l.Seq), in.By)}, nil
	case Conflict:
		return &Change{Path: in.Path, Action: "conflict", Keys: in.Keys}, nil
	}
	return nil, nil
}

// Push uploads local edits. A file with newer remote changes is not pushed:
// pull merges it first.
func (s *Session) Push(ctx context.Context) ([]Change, error) {
	release, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := s.Vault.refresh(ctx); err != nil {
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
			break
		}
	}
	return out, s.save()
}

func (s *Session) pushOne(ctx context.Context, in *inspection) (*Change, error) {
	switch in.State {
	case Modified:
		ver, err := s.Vault.write(ctx, vaultlog.OpPut, in.Path, in.disk, in.st.Seq)
		if err != nil {
			return nil, err
		}
		in.st.Seq = ver.Seq
		return &Change{Path: in.Path, Action: "pushed", Detail: fmt.Sprintf("v%d", s.Vault.FileVersion(in.Path, ver.Seq))}, nil
	case Diverged, Behind:
		if in.State == Behind {
			return nil, nil // nothing local to push
		}
		return &Change{Path: in.Path, Action: "behind", Detail: fmt.Sprintf("v%d by %s is newer; run `portal pull` to merge", s.Vault.FileVersion(in.Path, in.Remote), in.By)}, nil
	case Conflict:
		return &Change{Path: in.Path, Action: "conflict", Keys: in.Keys}, nil
	}
	return nil, nil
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
		disk, err := s.read(p)
		if err != nil {
			return out, fmt.Errorf("%s: %w", p, err)
		}
		if st := s.co.Files[p]; st != nil {
			out = append(out, Change{Path: p, Action: "skipped", Detail: "already synced"})
			continue
		}
		warn := ""
		if !project.Ignored(s.Project.Root, p) {
			warn = "; WARNING: not in .gitignore, add it before you commit"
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
func (s *Session) Resolve(path string, pick envfile.Resolver) (Change, error) {
	if s.e.Config.InjectOnly() {
		return Change{}, ErrInjectOnly
	}
	release, err := s.lock(context.Background())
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
	theirs := s.Vault.At(in.st.Conflict)
	merged, cs := merge(path, in.base, in.disk, theirs.Content, pick)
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
				content = l.Content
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
