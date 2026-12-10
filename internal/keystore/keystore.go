// Package keystore persists a device's private keys (docs/PROTOCOL.md §6):
// the OS keychain where one exists, otherwise a strictly permissioned file.
package keystore

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/zalando/go-keyring"
)

const (
	keychainService = "dev.portal"
	keychainAccount = "device"
	fileName        = "device.key"

	// EnvBackend forces a backend: "keychain" or "file".
	EnvBackend = "PORTAL_KEYSTORE"
)

// ErrNotFound means no device key has been stored yet.
var ErrNotFound = errors.New("keystore: no device key stored")

// Store holds one secret blob: the device_secret.
type Store interface {
	Load() ([]byte, error)
	Save(secret []byte) error
	Delete() error
	// Name describes the backend for `portal status` and logs.
	Name() string
}

// Open picks the best available backend. configDir is Portal's config
// directory (e.g. ~/.config/portal) and is used only by the file backend.
func Open(configDir string) (Store, error) { return open(configDir, "", runtime.GOOS) }

// OpenAccount is Open with a named keychain entry, so several Portal homes on
// one machine (PORTAL_HOME) keep separate device keys.
func OpenAccount(configDir, account string) (Store, error) {
	return open(configDir, account, runtime.GOOS)
}

func open(configDir, account, goos string) (Store, error) {
	switch b := os.Getenv(EnvBackend); b {
	case "keychain":
		return Keychain{Account: account}, nil
	case "file":
		return &File{Dir: configDir}, nil
	case "":
	default:
		return nil, fmt.Errorf("keystore: %s=%q: want keychain or file", EnvBackend, b)
	}
	if goos == "darwin" || keychainAvailable() {
		return Keychain{Account: account}, nil
	}
	// Headless Linux (a VPS): no Secret Service on the session bus.
	return &File{Dir: configDir}, nil
}

// keychainAvailable probes the OS keychain with a read that can't change it.
func keychainAvailable() bool {
	_, err := keyring.Get(keychainService, keychainAccount)
	return err == nil || errors.Is(err, keyring.ErrNotFound)
}

// DefaultConfigDir returns $XDG_CONFIG_HOME/portal or ~/.config/portal on
// every platform, so VPS and laptop layouts match.
func DefaultConfigDir() (string, error) {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "portal"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("keystore: %w", err)
	}
	return filepath.Join(home, ".config", "portal"), nil
}

// Keychain stores the secret in the OS keychain (macOS Keychain, or Secret
// Service on Linux desktops). Account defaults to "device".
type Keychain struct{ Account string }

func (k Keychain) account() string {
	if k.Account == "" {
		return keychainAccount
	}
	return k.Account
}

func (Keychain) Name() string { return "os keychain" }

func (k Keychain) Load() ([]byte, error) {
	s, err := keyring.Get(keychainService, k.account())
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("keystore: reading keychain: %w", err)
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("keystore: keychain entry is corrupt: %w", err)
	}
	return b, nil
}

func (k Keychain) Save(secret []byte) error {
	if err := keyring.Set(keychainService, k.account(), base64.StdEncoding.EncodeToString(secret)); err != nil {
		return fmt.Errorf("keystore: writing keychain: %w", err)
	}
	return nil
}

func (k Keychain) Delete() error {
	err := keyring.Delete(keychainService, k.account())
	if errors.Is(err, keyring.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("keystore: deleting keychain entry: %w", err)
	}
	return nil
}
