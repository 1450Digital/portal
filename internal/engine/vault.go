package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/relayclient"
	"github.com/1450digital/portal/internal/relayproto"
	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

// Vault errors.
var (
	ErrNoAccess   = errors.New("this machine has no key for the vault")
	ErrMoved      = errors.New("the vault changed while writing")
	ErrLogInvalid = errors.New("SECURITY: the relay served a vault log that does not verify")
)

// ReservedPrefix holds Portal's own metadata inside a vault. Never written
// to disk.
const ReservedPrefix = ".portal/"

const projectMetaPath = ".portal/project.json"

type projectMeta struct {
	ProjectID string `json:"project_id,omitempty"`
	// Kind is "" for a project and "account" for the account vault (see
	// access.go), which holds no files and is never listed as a project.
	Kind string `json:"kind,omitempty"`
	// Deleted marks a project removed with `portal delete`: no machine syncs
	// it any more, and `portal init` there starts a new one.
	Deleted bool `json:"deleted,omitempty"`
	// Formerly lists the project's earlier IDs, newest last: its repo moved
	// to a new remote (`portal move`). Clones with an old remote still match.
	Formerly []string `json:"formerly,omitempty"`
}

// Version is one decrypted log entry. Content lives in memory only.
type Version struct {
	Seq     uint64
	Op      vaultlog.Op
	Path    string
	Content []byte
	Author  string
	At      time.Time
	Base    uint64
}

// Vault is a verified, decrypted view of one vault's log.
type Vault struct {
	ID        string
	ProjectID string
	Formerly  []string // the project's earlier IDs (see projectMeta)
	Kind      string   // "" (a project) or "account"
	Deleted   bool     // removed with `portal delete`
	// Withheld lists machines that have seen more of this vault than the
	// relay gave us. Empty when offline (nothing to compare against).
	Withheld []Lag

	e        *Engine
	keys     map[uint64]*vault.Key
	grants   []vault.Grant
	seen     map[string]uint64
	receipts map[string]vaultlog.Receipt
	entries  []vaultlog.Entry
	head     vaultlog.Head
	// epochStart is the chain seq at which the current epoch began: the first
	// entry's, or the newest rotate's.
	epochStart uint64
	versions   []*Version // versions[i].Seq == i+1
	latest     map[string]*Version
	pol        policyState
}

// Head returns the newest log seq.
func (v *Vault) Head() uint64 { return v.head.Seq }

// At returns the version at seq, or nil.
func (v *Vault) At(seq uint64) *Version {
	if seq == 0 || seq > uint64(len(v.versions)) {
		return nil
	}
	return v.versions[seq-1]
}

// FileVersion numbers versions per file: the first version of path is 1,
// whatever its position in the vault-wide log.
func (v *Vault) FileVersion(path string, seq uint64) int {
	n := 0
	for _, ver := range v.versions {
		if ver.Seq > seq {
			break
		}
		if ver.Path == path {
			n++
		}
	}
	return n
}

// Latest returns the newest version of path (possibly a delete), or nil.
func (v *Vault) Latest(path string) *Version { return v.latest[path] }

// Paths lists the user files in the vault, excluding deleted and reserved ones.
func (v *Vault) Paths() []string {
	var out []string
	for p, ver := range v.latest {
		if ver.Op == vaultlog.OpPut && !strings.HasPrefix(p, ReservedPrefix) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// DeviceName resolves an author ID for display.
func (v *Vault) DeviceName(id string) string {
	for _, d := range v.e.Chain.Devices() {
		if d.ID == id {
			return d.Name
		}
	}
	return id[:8]
}

func (v *Vault) currentKey() (*vault.Key, error) {
	epoch := v.head.Epoch
	if v.head.Seq == 0 {
		epoch = 1
	}
	k := v.keys[epoch]
	if k == nil {
		return nil, fmt.Errorf("%w (epoch %d)", ErrNoAccess, epoch)
	}
	return k, nil
}

// startEpoch runs when an entry begins an epoch (the first entry, or a
// rotate). A rotate carries the new key, sealed to every device still on the
// account; it is preferred over a separately served grant. A key from a
// device that was revoked before the epoch began is a forgery and dropped.
func (v *Vault) startEpoch(en *vaultlog.Entry) error {
	if en.Op == vaultlog.OpRotate {
		var p rotatePayload
		if err := json.Unmarshal(en.Ciphertext, &p); err != nil {
			return fmt.Errorf("%w: entry %d: unreadable rotate", ErrLogInvalid, en.Seq)
		}
		for _, g := range p.Grants {
			if g.RecipientID != v.e.Device.ID() {
				continue
			}
			if g.VaultID != v.ID || g.Epoch != en.Epoch || g.GranterID != en.AuthorID {
				return fmt.Errorf("%w: entry %d: rotate grant doesn't match the entry", ErrLogInvalid, en.Seq)
			}
			k, err := vault.Accept(g, v.e.Device, v.e.Chain, 0)
			if err != nil {
				return fmt.Errorf("%w: entry %d: %v", ErrLogInvalid, en.Seq, err)
			}
			v.keys[en.Epoch] = k
		}
	}
	if k := v.keys[en.Epoch]; k != nil && !k.GranterValidFor(v.e.Chain, en.ChainSeq) {
		delete(v.keys, en.Epoch)
	}
	v.epochStart = en.ChainSeq
	return nil
}

// OpenVault loads a vault: grants are checked against the verified chain,
// the cached log is re-verified, and new entries are fetched, verified and
// decrypted. A cached log the relay's new entries don't extend is a fork and
// is refused.
func (e *Engine) OpenVault(ctx context.Context, id string) (*Vault, error) {
	cache, err := e.Home.LoadVault(id)
	if err != nil {
		// It is only a cache of what the relay holds: rebuild it.
		cache = &home.VaultCache{}
	}
	grants, err := e.Client.Grants(ctx, id)
	offline := false
	if relayclient.IsUnreachable(err) && len(cache.Grants) > 0 {
		e.Offline = cmpOr(e.Offline, err)
		grants, offline, err = cache.Grants, true, nil
	}
	if err != nil {
		return nil, err
	}
	sort.Slice(grants, func(i, j int) bool { return grants[i].Epoch < grants[j].Epoch })
	v := &Vault{ID: id, e: e, keys: map[uint64]*vault.Key{}, head: vaultlog.EmptyHead(), latest: map[string]*Version{}}
	for _, g := range grants {
		k, err := vault.Accept(g, e.Device, e.Chain, 0)
		if err != nil {
			return nil, fmt.Errorf("SECURITY: refusing a vault key for %s: %w", id, err)
		}
		v.keys[g.Epoch] = k
	}
	if len(v.keys) == 0 {
		return nil, ErrNoAccess
	}

	for i := range cache.Entries {
		if err := v.apply(&cache.Entries[i]); err != nil {
			// The local cache no longer verifies (edited on disk, or written
			// by an older build). Start over from the relay.
			v = &Vault{ID: id, e: e, keys: v.keys, head: vaultlog.EmptyHead(), latest: map[string]*Version{}}
			break
		}
	}
	v.grants = grants
	v.seen = cache.Seen
	if !offline {
		if err := v.fetch(ctx); err != nil {
			return nil, err
		}
		if err := v.crossCheck(ctx); err != nil {
			return nil, err
		}
	}
	if err := v.saveCache(); err != nil {
		return nil, err
	}
	return v, nil
}

// fetch pulls and applies every entry after the current head.
func (v *Vault) fetch(ctx context.Context) error {
	for {
		page, err := v.e.Client.Log(ctx, v.ID, v.head.Seq, relayproto.MaxLogLimit)
		if err != nil {
			return err
		}
		for i := range page {
			if err := v.apply(&page[i]); err != nil {
				return err
			}
		}
		if len(page) < relayproto.MaxLogLimit {
			return nil
		}
	}
}

// apply verifies and decrypts one entry on top of the current head.
func (v *Vault) apply(en *vaultlog.Entry) error {
	h, err := vaultlog.Verify(en, v.ID, v.head, v.e.Chain)
	if err != nil {
		return fmt.Errorf("%w: entry %d: %v", ErrLogInvalid, en.Seq, err)
	}
	ver := &Version{Seq: en.Seq, Op: en.Op, Author: en.AuthorID, At: time.Unix(en.IssuedAt, 0), Base: en.BaseVersion}
	if en.Seq == 1 || en.Op == vaultlog.OpRotate {
		if err := v.startEpoch(en); err != nil {
			return err
		}
	}
	if en.Op != vaultlog.OpRotate {
		k := v.keys[en.Epoch]
		if k == nil {
			return fmt.Errorf("%w (epoch %d)", ErrNoAccess, en.Epoch)
		}
		if ver.Path, ver.Content, err = k.OpenFile(en.Seq, en.Ciphertext); err != nil {
			return fmt.Errorf("%w: entry %d does not decrypt: %v", ErrLogInvalid, en.Seq, err)
		}
		v.latest[ver.Path] = ver
		if ver.Path == policyPath {
			v.pol.apply(ver)
		}
		if ver.Path == projectMetaPath && ver.Op == vaultlog.OpPut {
			// The project's name, here rather than after opening so a
			// refresh picks up a move made on another machine.
			var m projectMeta
			if json.Unmarshal(ver.Content, &m) == nil && (m.ProjectID != "" || m.Kind != "") {
				v.ProjectID, v.Formerly, v.Kind, v.Deleted = m.ProjectID, m.Formerly, m.Kind, m.Deleted
			}
		}
	}
	v.entries = append(v.entries, *en)
	v.versions = append(v.versions, ver)
	v.head = h
	return nil
}

// write seals and appends one version. On a sequence race it returns ErrMoved;
// refresh the vault and decide again.
func (v *Vault) write(ctx context.Context, op vaultlog.Op, path string, content []byte, base uint64) (*Version, error) {
	k, err := v.currentKey()
	if err != nil {
		return nil, err
	}
	ct, err := k.SealFile(v.head.Seq+1, path, content)
	if err != nil {
		return nil, err
	}
	en := vaultlog.Sign(v.e.Device, v.ID, v.head, v.e.Chain.Seq,
		vaultlog.Draft{Op: op, Epoch: k.Epoch, BaseVersion: base, Ciphertext: ct}, v.e.Now())
	if err := v.e.Client.Append(ctx, en); err != nil {
		if _, ok := relayclient.IsConflict(err); ok {
			return nil, ErrMoved
		}
		return nil, err
	}
	if err := v.apply(&en); err != nil {
		return nil, err
	}
	// Best effort: the write has landed either way, and the next sync
	// publishes the receipt if this one fails.
	_ = v.publishReceipt(ctx)
	if err := v.saveCache(); err != nil {
		return nil, err
	}
	return v.versions[len(v.versions)-1], nil
}

// refresh pulls entries written since the vault was opened.
func (v *Vault) refresh(ctx context.Context) error {
	if err := v.fetch(ctx); err != nil {
		return err
	}
	if err := v.crossCheck(ctx); err != nil {
		return err
	}
	return v.saveCache()
}

func (v *Vault) saveCache() error {
	return v.e.Home.SaveVault(v.ID, &home.VaultCache{Entries: v.entries, Grants: v.grants, Seen: v.seen})
}

// CreateVault makes a vault for a project and grants it to the machines that
// get new projects (see NewProjectMachines).
func (e *Engine) CreateVault(ctx context.Context, projectID string) (*Vault, error) {
	to, err := e.NewProjectMachines(ctx)
	if err != nil {
		return nil, err
	}
	return e.createVault(ctx, projectMeta{ProjectID: projectID}, to)
}

// createVault makes a vault, grants its key to the devices to, and records
// them as its access list.
func (e *Engine) createVault(ctx context.Context, meta projectMeta, to []string) (*Vault, error) {
	id, err := vault.NewVaultID()
	if err != nil {
		return nil, err
	}
	if err := e.Client.CreateVault(ctx, id); err != nil {
		return nil, err
	}
	k, err := vault.NewKey(id, 1)
	if err != nil {
		return nil, err
	}
	var grants []vault.Grant
	for _, d := range e.devices(to) {
		g, err := k.GrantTo(e.Device, d)
		if err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	if err := e.Client.PutGrants(ctx, id, grants); err != nil {
		return nil, err
	}
	v := &Vault{ID: id, e: e, keys: map[uint64]*vault.Key{1: k}, head: vaultlog.EmptyHead(), latest: map[string]*Version{}}
	b, _ := json.Marshal(meta)
	if _, err := v.write(ctx, vaultlog.OpPut, projectMetaPath, b, 0); err != nil {
		return nil, err
	}
	if err := v.setAccess(ctx, func([]string) []string { return to }); err != nil {
		return nil, err
	}
	return v, e.remember(v)
}

// FindVault returns the vault for a project, or nil if none exists yet. The
// project of each vault is learned once, by decrypting its metadata, and
// remembered in the config.
func (e *Engine) FindVault(ctx context.Context, projectID string) (*Vault, error) {
	vs, err := e.Client.Vaults(ctx)
	if relayclient.IsUnreachable(err) {
		// Offline: only vaults this machine already knows, from its cache.
		e.Offline = cmpOr(e.Offline, err)
		vs = nil
		for id, pid := range e.Config.Vaults {
			if pid == projectID || e.Config.Aliases[projectID] == id {
				vs = append(vs, relayproto.VaultInfo{VaultID: id})
			}
		}
		err = nil
	}
	if err != nil {
		return nil, err
	}
	for _, info := range vs {
		if known, ok := e.Config.Vaults[info.VaultID]; ok && known != projectID && e.Config.Aliases[projectID] != info.VaultID {
			continue
		}
		v, err := e.OpenVault(ctx, info.VaultID)
		if errors.Is(err, ErrNoAccess) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := e.remember(v); err != nil {
			return nil, err
		}
		if v.Answers(projectID) {
			return v, nil
		}
	}
	return nil, nil
}

// Answers reports whether projectID names this vault's project, now or
// before its repo moved.
func (v *Vault) Answers(projectID string) bool {
	return projectID != "" && !v.Deleted && v.Kind == "" && (v.ProjectID == projectID || slices.Contains(v.Formerly, projectID))
}

// remember notes a vault's project and former names in the config, so later
// lookups (and offline ones) go straight to it.
func (e *Engine) remember(v *Vault) error {
	changed := false
	if v.Deleted || v.Kind != "" {
		if _, ok := e.Config.Vaults[v.ID]; ok {
			delete(e.Config.Vaults, v.ID)
			return e.Home.SaveConfig(e.Config)
		}
		return nil
	}
	if v.ProjectID != "" && e.Config.Vaults[v.ID] != v.ProjectID {
		e.Config.Vaults[v.ID] = v.ProjectID
		changed = true
	}
	for _, old := range v.Formerly {
		if e.Config.Aliases[old] != v.ID {
			if e.Config.Aliases == nil {
				e.Config.Aliases = map[string]string{}
			}
			e.Config.Aliases[old] = v.ID
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return e.Home.SaveConfig(e.Config)
}

// ErrDeleted: the project was removed from Portal (`portal delete`).
var ErrDeleted = errors.New("this project was deleted from Portal")

// DeleteProject removes a project from Portal for every machine: none syncs
// it from now on, and `portal init` in its repo starts a new project. Files
// on disk stay as they are, and so does the encrypted history on the relay.
func (e *Engine) DeleteProject(ctx context.Context, v *Vault) error {
	if v.Kind != "" {
		return errors.New("not a project")
	}
	if err := e.mayAdmin(v); err != nil {
		return err
	}
	for try := 0; !v.Deleted; try++ {
		var base uint64
		if l := v.Latest(projectMetaPath); l != nil {
			base = l.Seq
		}
		b, _ := json.Marshal(projectMeta{ProjectID: v.ProjectID, Formerly: v.Formerly, Deleted: true})
		_, err := v.write(ctx, vaultlog.OpPut, projectMetaPath, b, base)
		if errors.Is(err, ErrMoved) && try < 3 {
			if err := v.refresh(ctx); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
	}
	if err := e.remember(v); err != nil {
		return err
	}
	return e.ForgetCheckouts(v.ID)
}

// ForgetCheckouts stops tracking this machine's checkouts of a vault.
func (e *Engine) ForgetCheckouts(vaultID string) error {
	cos, err := e.Home.Checkouts()
	if err != nil {
		return err
	}
	for _, co := range cos {
		if co.VaultID == vaultID {
			if err := e.Home.RemoveCheckout(co.Root); err != nil {
				return err
			}
		}
	}
	return nil
}

// ErrProjectExists: a move's new name already belongs to another project.
var ErrProjectExists = errors.New("already a separate project on Portal")

// MoveProject renames s's project to to (its repo's new remote) for every
// machine. The old name is kept as an alias, so clones that still use the
// old remote keep working.
func (e *Engine) MoveProject(ctx context.Context, s *Session, to string) error {
	if other, err := e.FindVault(ctx, to); err != nil {
		return err
	} else if other != nil && other.ID != s.Vault.ID {
		return fmt.Errorf("%s is %w; its files and this checkout's stay apart", to, ErrProjectExists)
	}
	release, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	v := s.Vault
	for try := 0; ; try++ {
		from := v.ProjectID
		if from == "" {
			from = s.co.ProjectID
		}
		m := projectMeta{ProjectID: to}
		for _, old := range append(slices.Clone(v.Formerly), from) {
			if old != to && old != "" && !slices.Contains(m.Formerly, old) {
				m.Formerly = append(m.Formerly, old)
			}
		}
		b, _ := json.Marshal(m)
		var base uint64
		if l := v.Latest(projectMetaPath); l != nil {
			base = l.Seq
		}
		_, err := v.write(ctx, vaultlog.OpPut, projectMetaPath, b, base)
		if errors.Is(err, ErrMoved) && try < 3 {
			if err := v.refresh(ctx); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	if err := e.remember(v); err != nil {
		return err
	}
	s.Project = &project.Project{ID: to, Root: s.Project.Root}
	s.Remote = ""
	return s.save()
}
