package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	// Shared is, for Kind "personal", the shared vault whose values this
	// one keeps for its account (personal.go).
	Shared string `json:"shared,omitempty"`
	// Env and Of are, for Kind "environment", its name and the project's
	// own vault, which lists the project's environments (env.go).
	Env string `json:"env,omitempty"`
	Of  string `json:"of,omitempty"`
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
	// Ignored: written by a member with no right to change this path
	// (team.go). It is in the log but changes nothing.
	Ignored bool
}

// Vault is a verified, decrypted view of one vault's log.
type Vault struct {
	ID        string
	ProjectID string
	Formerly  []string // the project's earlier IDs (see projectMeta)
	Kind      string   // "" (a project), "account" or "personal"
	Deleted   bool     // removed with `portal delete`
	// Owner is the account the vault belongs to: this machine's, or a
	// teammate's that shared the project (team.go).
	Owner string
	// Shared is, for a personal vault, the shared project vault it holds
	// this account's own values for (personal.go).
	Shared string
	// Env and EnvOf are, for an environment's vault, its name and the
	// project's own vault (env.go).
	Environment, EnvOf string
	// Withheld lists machines that have seen more of this vault than the
	// relay gave us. Empty when offline (nothing to compare against).
	Withheld []Lag

	e        *Engine
	keys     map[uint64]*vault.Key
	grants   []vault.Grant
	seen     map[string]uint64
	receipts map[string]vaultlog.Receipt
	// machineVersions are the Portal versions machines' receipts report, verified;
	// versionsServed says the relay passes them on at all (one from before
	// alpha.7 drops them).
	machineVersions map[string]string
	versionsServed  bool
	entries         []vaultlog.Entry
	head            vaultlog.Head
	// epochStart is the chain seq at which the current epoch began: the first
	// entry's, or the newest rotate's. epochStarts has it per account: the
	// newest chain seq of each account the log had seen by then.
	epochStart  uint64
	epochStarts map[string]uint64
	// unconfirmed marks keys a teammate's machine served, which count only
	// once their epoch's rotate carries them (startEpoch).
	unconfirmed map[uint64]bool
	// vouched is the admin who invited this account to a teammate's
	// project (see Vault.vouchedFor).
	vouched string
	// vouchers, for an environment's vault, are the project's admins when
	// this machine opened it: they run the environment until its own
	// member list is in force, as vouched does for a project (envteam.go).
	vouchers []string
	// from is the first epoch this machine reads from, if it was out of
	// the vault for a while: it holds older keys, but not all since.
	from uint64
	// noKey is the epoch apply last met that this machine has no key to.
	noKey    uint64
	versions []*Version // versions[i].Seq == i+1
	latest   map[string]*Version
	pol      policyState
	mem      memberState
	teams    teamState // which teams reach it (teamaccess.go)
	envs     envState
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

// before reports whether en is in an epoch older than the first this
// machine holds a key for (team.go: members read from when they joined), or
// from before it was last let back in.
func (v *Vault) before(en *vaultlog.Entry) bool {
	if en.Epoch < v.from {
		return true
	}
	first := uint64(0)
	for e := range v.keys {
		if first == 0 || e < first {
			first = e
		}
	}
	return first > 1 && en.Epoch < first
}

// DeviceName resolves an author ID for display.
func (v *Vault) DeviceName(id string) string {
	if st, ok := v.e.chains().ChainOf(id); ok {
		if d, _, ok := st.Ever(id); ok {
			return d.Name
		}
	}
	return short(id)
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
			k, err := vault.Accept(g, v.e.Device, v.e.chains(), 0)
			if err != nil {
				return fmt.Errorf("%w: entry %d: %v", ErrLogInvalid, en.Seq, err)
			}
			v.keys[en.Epoch] = k
			delete(v.unconfirmed, en.Epoch)
		}
	}
	if v.unconfirmed[en.Epoch] {
		// A teammate served this key, and the epoch's rotate doesn't carry it.
		delete(v.keys, en.Epoch)
		delete(v.unconfirmed, en.Epoch)
	}
	// Where each account's chain stood when the epoch began: what the log
	// had seen, what the rotating machine had verified, and the entry's own.
	starts := map[string]uint64{}
	for a, n := range v.head.ChainSeqs {
		starts[a] = n
	}
	if en.Op == vaultlog.OpRotate {
		var p rotatePayload
		_ = json.Unmarshal(en.Ciphertext, &p)
		for a, n := range p.Chains {
			starts[a] = max(starts[a], n)
		}
	}
	if acct := v.accountOf(en.AuthorID); acct != "" {
		starts[acct] = max(starts[acct], en.ChainSeq)
	}
	v.epochStarts = starts
	if k := v.keys[en.Epoch]; k != nil && !k.GranterValidFor(v.e.chains(), func(a string) uint64 { return starts[a] }) {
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
	if o, sure := e.knownOwner(id); sure {
		e.Client.SetOwner(id, o) // whatever the relay lists, or before it does
	}
	grants, err := e.Client.Grants(ctx, id)
	err = e.outOfTeam(id, err)
	offline := false
	if relayclient.IsUnreachable(err) && len(cache.Grants) > 0 {
		e.Offline = cmpOr(e.Offline, err)
		grants, offline, err = cache.Grants, true, nil
	}
	if err != nil {
		return nil, err
	}
	sort.Slice(grants, func(i, j int) bool { return grants[i].Epoch < grants[j].Epoch })
	owner := e.Client.Owner(id)
	if !e.trustsOwner(owner) && e.Config.TeamProjects[id].Owner != owner {
		return nil, ErrNotTrusted
	}
	if owner != e.Config.AccountID {
		if _, err := e.loadPeer(ctx, owner); err != nil {
			return nil, err
		}
	}
	keys := map[uint64]*vault.Key{}
	var unconfirmed map[uint64]bool
	learned := false
	for _, g := range grants {
		k, err := vault.Accept(g, e.Device, e.chains(), 0)
		if errors.Is(err, vault.ErrUnknownGranter) && !learned && !offline {
			// A teammate's machine (an admin who changed the key): fetch
			// the chains of the vault's accounts, and check again.
			learned = true
			if err := e.learnAccounts(ctx, id); err != nil {
				return nil, err
			}
			k, err = vault.Accept(g, e.Device, e.chains(), 0)
		}
		if err != nil {
			return nil, fmt.Errorf("SECURITY: refusing a vault key for %s: %w", id, err)
		}
		// A key served on its own from this account's machines or the
		// owner's counts. One from a teammate's (an admin who changed the
		// key) counts only once the epoch's rotate, signed by an admin and
		// carrying this machine's grant, confirms it (startEpoch).
		if a := k.GranterAccount(e.chains()); a != "" && a != e.Config.AccountID && a != owner {
			if g.Epoch < 2 {
				continue
			}
			if unconfirmed == nil {
				unconfirmed = map[uint64]bool{}
			}
			unconfirmed[g.Epoch] = true
		}
		keys[g.Epoch] = k
	}
	if len(keys) == 0 {
		return nil, ErrNoAccess
	}

	var from uint64
	empty := func() *Vault {
		return &Vault{ID: id, Owner: owner, vouched: e.Config.InvitedBy[id], vouchers: e.vouchersFor(id), from: from, e: e,
			keys: maps.Clone(keys), unconfirmed: maps.Clone(unconfirmed), head: vaultlog.EmptyHead(), latest: map[string]*Version{}}
	}
	load := func() (*Vault, error) {
		v := empty()
		for i := range cache.Entries {
			if err := v.applyOrLearn(ctx, &cache.Entries[i], offline); err != nil {
				if errors.Is(err, ErrNoAccess) {
					return v, err
				}
				// The local cache no longer verifies (edited on disk, or written
				// by an older build). Start over from the relay.
				v = empty()
				break
			}
		}
		v.grants, v.seen = grants, cache.Seen
		if offline {
			return v, nil
		}
		return v, v.fetch(ctx)
	}
	v, err := load()
	for errors.Is(err, ErrNoAccess) {
		// This machine was out of the vault for a while and let back in:
		// it reads from the key it got then, like someone who just joined.
		next := uint64(0)
		for n := range keys {
			if n > v.noKey && v.noKey > 0 && (next == 0 || n < next) {
				next = n
			}
		}
		if next == 0 {
			break
		}
		from = next
		v, err = load()
	}
	if err != nil {
		return nil, err
	}
	if !offline {
		if err := v.crossCheck(ctx); err != nil {
			return nil, err
		}
		// Forbidden: in the list, but whoever wrote it stopped before telling
		// the relay. The next machine that runs the vault does (finishList).
		if err := e.learnMembers(ctx, v, false); err != nil && !relayclient.IsUnreachable(err) && !isForbidden(err) {
			return nil, err
		}
	}
	if err := v.saveCache(); err != nil {
		return nil, err
	}
	if v.joinedLate() && v.Latest(projectMetaPath) == nil {
		// Let in a moment ago: what the vault is hasn't been written again
		// under the new key yet, so nothing can be said of it.
		return nil, ErrNoAccess
	}
	if err := e.keepOwner(v); err != nil {
		return nil, err
	}
	if err := e.noteEnvs(v); err != nil {
		return nil, err
	}
	if err := e.noteTrust(v); err != nil {
		return nil, err
	}
	return v, e.noteTeam(v)
}

// fetch pulls and applies every entry after the current head. It asks
// for the head entry too: a relay that no longer has it, or has another
// one in its place, lost history this machine has seen (ErrRelayBehind).
func (v *Vault) fetch(ctx context.Context) error {
	after, check := v.head.Seq, v.head.Seq > 0
	if check {
		after--
	}
	for {
		page, err := v.e.Client.Log(ctx, v.ID, after, relayproto.MaxLogLimit)
		if err != nil {
			return err
		}
		n := len(page)
		if check {
			check = false
			if len(page) == 0 || page[0].Seq != v.head.Seq || !bytes.Equal(page[0].Hash(), v.head.Hash) {
				return v.relayBehind(len(page) > 0 && page[0].Seq == v.head.Seq)
			}
			page = page[1:]
		}
		for i := range page {
			if err := v.applyOrLearn(ctx, &page[i], false); err != nil {
				return err
			}
		}
		if n < relayproto.MaxLogLimit {
			return nil
		}
		after = v.head.Seq
	}
}

// ErrRelayBehind: the relay is missing changes this machine has already
// seen, or shows other ones in their place: it was restored from an older
// backup, or something is wrong with it. Syncing the vault stops rather
// than build on a history that drops them.
var ErrRelayBehind = errors.New("the relay has lost changes")

func (v *Vault) relayBehind(differs bool) error {
	what := fmt.Sprintf("it no longer has entry %d of this project's history, which this machine has", v.head.Seq)
	if differs {
		what = fmt.Sprintf("its entry %d of this project's history isn't the one this machine has", v.head.Seq)
	}
	return fmt.Errorf("%w: %s. It may have been restored from an older backup. Portal stops syncing this project here rather than lose changes; nothing on disk was touched. Tell whoever runs the relay", ErrRelayBehind, what)
}

// apply verifies and decrypts one entry on top of the current head.
// applyOrLearn applies an entry; if it is signed by a machine this one
// doesn't know, or against a newer chain than it has seen, it first fetches
// the chains of the accounts that use the vault (a teammate added a
// machine, or joined) and tries again. Whether that account may write is
// apply's question.
func (v *Vault) applyOrLearn(ctx context.Context, en *vaultlog.Entry, offline bool) error {
	err := v.apply(en)
	if err == nil || offline || !(errors.Is(err, vaultlog.ErrAuthor) || errors.Is(err, vaultlog.ErrChainSeq)) {
		return err
	}
	accounts, lerr := v.e.Client.Members(ctx, v.ID)
	if lerr != nil {
		return err
	}
	for _, a := range append(accounts, v.owner()) {
		if a == v.e.Config.AccountID {
			continue
		}
		if _, lerr := v.e.loadPeer(ctx, a); lerr != nil {
			return lerr
		}
	}
	return v.apply(en)
}

func (v *Vault) apply(en *vaultlog.Entry) error {
	if v.before(en) {
		// A member reads a team project from the epoch they joined it: what
		// came before is sealed to keys they never got. The first entry
		// they can read is signed by the owner and names the hash of
		// everything before it, so these are only linked, not verified.
		if en.Seq != v.head.Seq+1 || string(en.Prev) != string(v.head.Hash) {
			return fmt.Errorf("%w: entry %d", ErrLogInvalid, en.Seq)
		}
		ver := &Version{Seq: en.Seq, Op: en.Op, Author: en.AuthorID, At: time.Unix(en.IssuedAt, 0), Ignored: true}
		if k := v.keys[en.Epoch]; k != nil && !v.unconfirmed[en.Epoch] && en.Op != vaultlog.OpRotate {
			// Let back in after a while: what it read before still says what
			// this account's copy started from (personal.go), nothing more.
			if path, content, err := k.OpenFile(en.Seq, en.Ciphertext); err == nil && !strings.HasPrefix(path, ReservedPrefix) {
				ver.Path, ver.Content = path, content
			}
		}
		v.entries = append(v.entries, *en)
		v.versions = append(v.versions, ver)
		v.head = vaultlog.HeadOf(en)
		v.head.ChainSeqs = map[string]uint64{}
		return nil
	}
	h, err := vaultlog.Verify(en, v.ID, v.head, v.chains())
	if err != nil {
		return fmt.Errorf("%w: entry %d: %w", ErrLogInvalid, en.Seq, err)
	}
	// Only the owner and the members at this point of the log write.
	if en.Seq > 1 && !slices.Contains(v.accounts(), h.Account) {
		if v.mem.by == "" && v.joinedLate() && en.Op != vaultlog.OpRotate {
			// Written between the key this machine joined at and the member
			// list that goes with it, so it can't tell whether the author may
			// write. It's written again after the list (needsReseal).
			v.entries = append(v.entries, *en)
			v.versions = append(v.versions, &Version{Seq: en.Seq, Op: en.Op, Author: en.AuthorID, At: time.Unix(en.IssuedAt, 0), Ignored: true})
			v.head = h
			return nil
		}
		return fmt.Errorf("%w: entry %d is by an account that isn't a member", ErrLogInvalid, en.Seq)
	}
	if en.Seq == 1 && h.Account != v.owner() {
		return fmt.Errorf("%w: entry 1: only the owner's machines start a vault", ErrLogInvalid)
	}
	if en.Op == vaultlog.OpRotate && !v.manages(h.Account) {
		return fmt.Errorf("%w: entry %d: only the owner's and admins' machines change a vault's key", ErrLogInvalid, en.Seq)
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
			v.noKey = en.Epoch
			return fmt.Errorf("%w (epoch %d)", ErrNoAccess, en.Epoch)
		}
		if ver.Path, ver.Content, err = k.OpenFile(en.Seq, en.Ciphertext); err != nil {
			return fmt.Errorf("%w: entry %d does not decrypt: %v", ErrLogInvalid, en.Seq, err)
		}
		if !v.counts(h.Account, ver) {
			ver.Ignored = true
			v.entries = append(v.entries, *en)
			v.versions = append(v.versions, ver)
			v.head = h
			return nil
		}
		// A record that doesn't count isn't the latest one either: written
		// again under a new key, by a machine that may, it would count.
		ok := true
		switch ver.Path {
		case policyPath:
			ok = v.pol.apply(ver, v.manages(h.Account))
		case membersPath:
			ok = v.applyMembers(ver, h.Account)
		case teamsPath:
			v.applyTeamRecord(ver)
		case envsPath:
			ok = v.applyEnvs(ver, h.Account)
		}
		if !ok && ver.Path != policyPath {
			ver.Ignored = true // a policy is kept for the history (IgnoredPolicy)
		}
		if ok {
			v.latest[ver.Path] = ver
		}
		if ver.Path == projectMetaPath && ver.Op == vaultlog.OpPut {
			// The project's name, here rather than after opening so a
			// refresh picks up a move made on another machine.
			var m projectMeta
			if json.Unmarshal(ver.Content, &m) == nil && (m.ProjectID != "" || m.Kind != "") {
				v.ProjectID, v.Formerly, v.Kind, v.Deleted, v.Shared = m.ProjectID, m.Formerly, m.Kind, m.Deleted, m.Shared
				v.Environment, v.EnvOf = m.Env, m.Of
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
		if head, ok := relayclient.IsConflict(err); ok && head < v.head.Seq {
			return nil, v.relayBehind(false)
		} else if ok {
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
	var failed []string
	var firstErr error
	for i := 0; i < len(vs); i++ {
		info := vs[i]
		if known, ok := e.Config.Vaults[info.VaultID]; ok && known != projectID && e.Config.Aliases[projectID] != info.VaultID {
			continue
		}
		v, err := e.OpenVault(ctx, info.VaultID)
		if errors.Is(err, ErrNoAccess) {
			continue
		}
		if err != nil {
			if !slices.Contains(failed, info.VaultID) {
				// Maybe an environment of a project not read yet, whose
				// admins it needs (noteEnvs): once more, after the rest.
				failed = append(failed, info.VaultID)
				vs = append(vs, info)
				continue
			}
			firstErr = cmpOr(firstErr, err)
			continue
		}
		if err := e.remember(v); err != nil {
			return nil, err
		}
		if v.Answers(projectID) {
			return v, nil
		}
	}
	if errors.Is(firstErr, ErrNotTrusted) && e.Offline == nil {
		// Another of this account's machines may have accepted it, or a
		// team may bring it: what says so is in a vault skipped above.
		o, err := e.OpenAll(ctx)
		if err != nil {
			return nil, err
		}
		for _, v := range o.Vaults {
			if v.Answers(projectID) {
				return v, nil
			}
		}
	}
	return nil, firstErr
}

// Answers reports whether projectID names this vault's project, now or
// before its repo moved.
func (v *Vault) Answers(projectID string) bool {
	return projectID != "" && !v.Deleted && v.Kind == "" && (v.ProjectID == projectID || slices.Contains(v.Formerly, projectID))
}

// remember notes a vault's project and former names in the config, so later
// lookups (and offline ones) go straight to it.
func (e *Engine) remember(v *Vault) error {
	if err := e.keepOwner(v); err != nil {
		return err
	}
	changed := false
	if v.IsTeam() && v.TeamSetUp() && e.Config.Teams[v.ID] != v.TeamName() {
		if e.Config.Teams == nil {
			e.Config.Teams = map[string]string{}
		}
		e.Config.Teams[v.ID] = v.TeamName()
		changed = true
	}
	if v.Deleted || v.Kind != "" {
		if _, ok := e.Config.Vaults[v.ID]; ok {
			delete(e.Config.Vaults, v.ID)
			changed = true
		}
		if !changed {
			return nil
		}
		return e.Home.SaveConfig(e.Config)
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
	} else if other != nil && other.ID != s.Shared.ID {
		return fmt.Errorf("%s is %w; its files and this checkout's stay apart", to, ErrProjectExists)
	}
	release, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	v := s.Shared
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
