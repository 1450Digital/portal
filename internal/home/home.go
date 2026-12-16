// Package home is Portal's per-machine state directory: config, the device
// key's keystore, the cache of verified (still encrypted) vault logs, and
// per-checkout sync state. Nothing here is plaintext secret material.
//
// The directory is $PORTAL_HOME, else ~/.config/portal. Setting PORTAL_HOME
// gives an independent "machine", which is how two devices run on one Mac in
// tests and demos.
package home

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/1450digital/portal/internal/devicechain"
	"github.com/1450digital/portal/internal/keystore"
	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

// EnvHome overrides the state directory.
const EnvHome = "PORTAL_HOME"

// ErrNotLoggedIn means there is no config yet.
var ErrNotLoggedIn = errors.New("not logged in: run `portal login --relay <url>`")

// Home is the state directory.
type Home struct {
	Dir    string
	custom bool // set via PORTAL_HOME
}

// Open resolves the state directory without creating it.
func Open() (*Home, error) {
	if d := os.Getenv(EnvHome); d != "" {
		abs, err := filepath.Abs(d)
		if err != nil {
			return nil, err
		}
		return &Home{Dir: abs, custom: true}, nil
	}
	d, err := keystore.DefaultConfigDir()
	if err != nil {
		return nil, err
	}
	return &Home{Dir: d}, nil
}

// At returns a custom home at dir, as if PORTAL_HOME were set.
func At(dir string) *Home { return &Home{Dir: dir, custom: true} }

// Keystore returns where this home's device key lives. Custom homes get
// their own keychain entry so they never share a key.
func (h *Home) Keystore() (keystore.Store, error) {
	if !h.custom {
		return keystore.Open(h.Dir)
	}
	sum := sha256.Sum256([]byte(h.Dir))
	return keystore.OpenAccount(h.Dir, "device-"+hex.EncodeToString(sum[:6]))
}

// Config is the machine's account binding and trust state.
type Config struct {
	Relay      string `json:"relay"`
	AccountID  string `json:"account_id"` // pinned genesis: every chain must start here
	DeviceName string `json:"device_name"`
	// Approved is false between `portal login --account` and approval.
	Approved bool `json:"approved"`
	// Checkpoint is the last verified chain head (rollback/fork protection).
	Checkpoint *devicechain.Checkpoint `json:"checkpoint,omitempty"`
	// Mode is "inject" for machines that never write secret files to disk
	// ("" or "files" otherwise).
	Mode string `json:"mode,omitempty"`
	// Roots are extra directories the daemon watches for new clones of
	// known projects (it always watches the parents of known checkouts).
	Roots []string `json:"roots,omitempty"`
	// Vaults maps vault IDs to the project each belongs to.
	Vaults map[string]string `json:"vaults,omitempty"`
	// Owners maps each vault this machine opened, or accepted an invite to,
	// to the account it belongs to. The first word stands: nothing the relay
	// or a team says later changes it.
	Owners map[string]string `json:"owners,omitempty"`
	// InvitedBy maps a teammate's vault to the admin who invited this
	// account to it, when that wasn't the owner: their entries count until
	// the vault's member list says who runs it.
	InvitedBy map[string]string `json:"invited_by,omitempty"`
	// TeamProjects is, per project (and environment) vault, what this
	// account's teams say of it: whose it is. That account is trusted for
	// that vault only (PROTOCOL.md §5.9).
	TeamProjects map[string]TeamProject `json:"team_projects,omitempty"`
	// Teams maps the vaults of this account's teams to their names.
	Teams map[string]string `json:"teams,omitempty"`
	// Personal maps a team project's vault to this account's personal
	// copy of it.
	Personal map[string]string `json:"personal,omitempty"`
	// Aliases maps a project's former IDs (its repo moved: `portal move`)
	// to its vault, so clones with the old remote still find it.
	Aliases map[string]string `json:"aliases,omitempty"`
	// NoAutoUpdate stops the daemon installing signed releases by itself.
	NoAutoUpdate bool `json:"no_auto_update,omitempty"`
	// Role is "follower" for machines that receive but keep their own edits
	// until `portal push` (VPSs, agent boxes; SYNC-RULES.md R1). "" or
	// "source": edits are pushed as soon as they settle.
	Role string `json:"role,omitempty"`
}

// TeamProject is what a team says of a project it was given.
type TeamProject struct {
	Owner string `json:"owner"`
}

// Machine roles.
const (
	RoleSource   = "source"
	RoleFollower = "follower"
)

// Follower reports whether this machine keeps its edits until pushed. An
// inject-only machine has no files to edit, so it follows too.
func (c *Config) Follower() bool { return c.Role == RoleFollower || c.InjectOnly() }

// InjectOnly reports whether this machine keeps secrets off disk.
func (c *Config) InjectOnly() bool { return c.Mode == "inject" }

// SocketPath is where the daemon serves its LocalAPI: in the home dir, or,
// when that path is too long for a unix socket (about 104 bytes on macOS),
// in a per-home 0700 directory under the system temp dir.
func (h *Home) SocketPath() string {
	p := filepath.Join(h.Dir, "daemon.sock")
	if len(p) < 100 {
		return p
	}
	sum := sha256.Sum256([]byte(h.Dir))
	return filepath.Join(os.TempDir(), "portal-"+hex.EncodeToString(sum[:6]), "d.sock")
}

func (h *Home) configPath() string { return filepath.Join(h.Dir, "config.json") }

// LoadConfig reads the config, or ErrNotLoggedIn.
func (h *Home) LoadConfig() (*Config, error) {
	var c Config
	if err := readJSON(h.configPath(), &c); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotLoggedIn
		}
		return nil, err
	}
	if c.Vaults == nil {
		c.Vaults = map[string]string{}
	}
	return &c, nil
}

// SaveConfig writes the config atomically.
func (h *Home) SaveConfig(c *Config) error { return writeJSON(h.configPath(), c) }

// VaultCache is a vault's verified log and its key grants, still encrypted,
// so the machine can work offline.
type VaultCache struct {
	Entries []vaultlog.Entry `json:"entries"`
	Grants  []vault.Grant    `json:"grants,omitempty"`
	// Seen is the highest head each device has signed for, as this machine
	// has observed (receipts never go backwards).
	Seen map[string]uint64 `json:"seen,omitempty"`
}

func (h *Home) chainPath() string { return filepath.Join(h.Dir, "chain.json") }

// LoadChain returns the cached device chain (nil if none). Callers verify it
// against the pinned account and checkpoint.
func (h *Home) LoadChain() ([]devicechain.Link, error) {
	var links []devicechain.Link
	if err := readJSON(h.chainPath(), &links); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return links, nil
}

// SaveChain caches the verified device chain.
func (h *Home) SaveChain(links []devicechain.Link) error { return writeJSON(h.chainPath(), links) }

func (h *Home) vaultPath(id string) string { return filepath.Join(h.Dir, "vaults", id+".json") }

// LoadVault returns the cached log, empty if none. Callers re-verify it.
func (h *Home) LoadVault(id string) (*VaultCache, error) {
	var v VaultCache
	if err := readJSON(h.vaultPath(id), &v); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return &v, nil
}

// SaveVault writes the cached log.
func (h *Home) SaveVault(id string, v *VaultCache) error { return writeJSON(h.vaultPath(id), v) }

// FileState is what this checkout knows about one synced file.
type FileState struct {
	// Seq is the log version the file on disk was last synced to.
	Seq uint64 `json:"seq"`
	// Conflict, if set, is the remote version that conflicts with local edits
	// (whole-file conflicts: files that aren't .env).
	Conflict uint64 `json:"conflict,omitempty"`
	// Held are .env keys both sides changed (SYNC-RULES.md R3): the file
	// syncs, but these keep this machine's value and are left out of what
	// is pushed until resolved. Each maps to the version both sides started
	// from. Key names only, never values.
	Held map[string]uint64 `json:"held,omitempty"`
	// Machine is the version of this machine's own values for the file (its
	// machine layer, SYNC-RULES.md R4) that the file on disk was rendered
	// with. 0: none.
	Machine uint64 `json:"machine,omitempty"`
}

// Checkout is the sync state of one project checkout on this machine.
type Checkout struct {
	Root      string `json:"root"`
	ProjectID string `json:"project_id"`
	VaultID   string `json:"vault_id"`
	// Personal, on a team project, is the account's personal copy the
	// checkout syncs with: Files are versions of that vault.
	Personal string                `json:"personal,omitempty"`
	Files    map[string]*FileState `json:"files"`
	// Origin is how this checkout started: "added" (portal init or add, or
	// an import in the app) or "filled" (the daemon found a new worktree or
	// clone). A filled checkout receives but keeps its own edits until
	// `portal push` (SYNC-RULES.md R2). Empty: from before origins were
	// kept; a linked git worktree counts as filled.
	Origin string `json:"origin,omitempty"`
	// Env is the environment this checkout has (SYNC-RULES §4.10): VaultID
	// is that environment's vault. "" for development, the project's own.
	Env string `json:"env,omitempty"`
	// EnvPin, if set, is the environment this checkout keeps whatever its
	// branch (`portal env use`).
	EnvPin string `json:"env_pin,omitempty"`
	// Mirrors are the files Portal wrote as mirrors of others (engine
	// mirror.go), each with the hash of what it wrote: a mirror that no
	// longer has that was edited here, and Portal leaves it alone.
	Mirrors map[string]string `json:"mirrors,omitempty"`
}

// Checkout origins.
const (
	OriginAdded  = "added"
	OriginFilled = "filled"
)

func (h *Home) checkoutPath(root string) string {
	sum := sha256.Sum256([]byte(root))
	return filepath.Join(h.Dir, "checkouts", hex.EncodeToString(sum[:10])+".json")
}

// LoadCheckout returns the state for root, or nil if it was never synced.
func (h *Home) LoadCheckout(root string) (*Checkout, error) {
	var c Checkout
	if err := readJSON(h.checkoutPath(root), &c); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if c.Root != root {
		return nil, fmt.Errorf("home: checkout state for %s belongs to %s", root, c.Root)
	}
	if c.Files == nil {
		c.Files = map[string]*FileState{}
	}
	return &c, nil
}

// Checkouts lists every checkout this machine has synced.
func (h *Home) Checkouts() ([]*Checkout, error) {
	ents, err := os.ReadDir(filepath.Join(h.Dir, "checkouts"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Checkout
	for _, ent := range ents {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		var c Checkout
		if err := readJSON(filepath.Join(h.Dir, "checkouts", ent.Name()), &c); err != nil || c.Root == "" {
			continue
		}
		if c.Files == nil {
			c.Files = map[string]*FileState{}
		}
		out = append(out, &c)
	}
	return out, nil
}

// RemoveCheckout forgets a checkout. Its files stay where they are.
func (h *Home) RemoveCheckout(root string) error {
	err := os.Remove(h.checkoutPath(root))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// SaveCheckout writes a checkout's state.
func (h *Home) SaveCheckout(c *Checkout) error { return writeJSON(h.checkoutPath(c.Root), c) }

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("home: %s is corrupt: %w", path, err)
	}
	return nil
}

// writeJSON writes atomically, 0600, in a 0700 directory.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, append(b, '\n'), 0o600, 0o700)
}

// WriteFileAtomic writes via a temp file and rename, so readers never see a
// half-written file. New directories get dirMode.
func WriteFileAtomic(path string, data []byte, mode, dirMode fs.FileMode) error {
	return ReplaceFile(path, data, mode, dirMode, nil)
}

// ReplaceFile is WriteFileAtomic with a last look: check (if not nil) runs
// once the new content is safely on disk, right before it takes path's place,
// and an error from it leaves path as it was. Getting the content to disk
// takes milliseconds, long enough for someone to save the file.
func ReplaceFile(path string, data []byte, mode, dirMode fs.FileMode, check func() error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".portal-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	return os.Rename(tmp.Name(), path)
}
