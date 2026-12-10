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

	"github.com/mohamed-aalabou/portal/internal/devicechain"
	"github.com/mohamed-aalabou/portal/internal/keystore"
	"github.com/mohamed-aalabou/portal/internal/vaultlog"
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
	// Vaults maps vault IDs to the project each belongs to.
	Vaults map[string]string `json:"vaults,omitempty"`
}

// InjectOnly reports whether this machine keeps secrets off disk.
func (c *Config) InjectOnly() bool { return c.Mode == "inject" }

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

// VaultCache is a vault's verified log, still encrypted.
type VaultCache struct {
	Entries []vaultlog.Entry `json:"entries"`
}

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
	// Conflict, if set, is the remote version that conflicts with local edits.
	Conflict uint64 `json:"conflict,omitempty"`
}

// Checkout is the sync state of one project checkout on this machine.
type Checkout struct {
	Root      string                `json:"root"`
	ProjectID string                `json:"project_id"`
	VaultID   string                `json:"vault_id"`
	Files     map[string]*FileState `json:"files"`
}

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
	return os.Rename(tmp.Name(), path)
}
