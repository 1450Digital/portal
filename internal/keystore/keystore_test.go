package keystore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zalando/go-keyring"

	pcrypto "github.com/mohamed-aalabou/portal/internal/crypto"
)

func secret(t *testing.T) []byte {
	t.Helper()
	k, err := pcrypto.GenerateDevice("test")
	if err != nil {
		t.Fatal(err)
	}
	return k.MarshalSecret()
}

func TestFileRoundTrip(t *testing.T) {
	f := &File{Dir: filepath.Join(t.TempDir(), "portal")}
	if _, err := f.Load(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty store: %v", err)
	}
	s := secret(t)
	if err := f.Save(s); err != nil {
		t.Fatal(err)
	}
	got, err := f.Load()
	if err != nil || !bytes.Equal(got, s) {
		t.Fatalf("load: %v", err)
	}
	if _, err := pcrypto.UnmarshalDeviceSecret(got); err != nil {
		t.Fatal(err)
	}

	// Modes, and no temp files left behind.
	if fi, _ := os.Stat(f.Dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %#o", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(f.path()); fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode %#o", fi.Mode().Perm())
	}
	entries, _ := os.ReadDir(f.Dir)
	if len(entries) != 1 {
		t.Errorf("want only device.key in the dir, got %d entries", len(entries))
	}

	// Overwrite is atomic and replaces the content.
	s2 := secret(t)
	if err := f.Save(s2); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Load(); !bytes.Equal(got, s2) {
		t.Fatal("overwrite did not take")
	}

	if err := f.Delete(); err != nil {
		t.Fatal(err)
	}
	if err := f.Delete(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestFileRefusesLoosePermissions(t *testing.T) {
	f := &File{Dir: filepath.Join(t.TempDir(), "portal")}
	if err := f.Save(secret(t)); err != nil {
		t.Fatal(err)
	}

	os.Chmod(f.path(), 0o644)
	if _, err := f.Load(); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("world-readable key loaded: %v", err)
	}
	os.Chmod(f.path(), 0o600)

	os.Chmod(f.Dir, 0o755)
	if _, err := f.Load(); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("key in a world-readable dir loaded: %v", err)
	}
	if err := f.Save(secret(t)); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("saved into a world-readable dir: %v", err)
	}
}

func TestFileRefusesSymlink(t *testing.T) {
	tmp := t.TempDir()
	f := &File{Dir: filepath.Join(tmp, "portal")}
	if err := f.Save(secret(t)); err != nil {
		t.Fatal(err)
	}
	// An attacker swaps device.key for a symlink to a file they control.
	target := filepath.Join(tmp, "attacker.key")
	os.WriteFile(target, []byte("x"), 0o600)
	os.Remove(f.path())
	os.Symlink(target, f.path())
	if _, err := f.Load(); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("symlinked key loaded: %v", err)
	}
}

func TestKeychainRoundTrip(t *testing.T) {
	keyring.MockInit()
	var k Keychain
	if _, err := k.Load(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty keychain: %v", err)
	}
	s := secret(t)
	if err := k.Save(s); err != nil {
		t.Fatal(err)
	}
	got, err := k.Load()
	if err != nil || !bytes.Equal(got, s) {
		t.Fatalf("load: %v", err)
	}
	if err := k.Delete(); err != nil {
		t.Fatal(err)
	}
	if err := k.Delete(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestOpenBackendSelection(t *testing.T) {
	dir := t.TempDir()

	t.Setenv(EnvBackend, "file")
	if s, _ := Open(dir); s.Name() != "file "+filepath.Join(dir, fileName) {
		t.Errorf("forced file: got %q", s.Name())
	}
	t.Setenv(EnvBackend, "keychain")
	if s, _ := Open(dir); s.Name() != "os keychain" {
		t.Errorf("forced keychain: got %q", s.Name())
	}
	t.Setenv(EnvBackend, "bogus")
	if _, err := Open(dir); err == nil {
		t.Error("unknown backend accepted")
	}

	// macOS always uses the Keychain.
	t.Setenv(EnvBackend, "")
	keyring.MockInitWithError(errors.New("no dbus session"))
	if s, _ := open(dir, "", "darwin"); s.Name() != "os keychain" {
		t.Errorf("darwin: got %q", s.Name())
	}
	// Headless Linux (no Secret Service reachable) falls back to the file.
	if s, _ := open(dir, "", "linux"); s.Name() != "file "+filepath.Join(dir, fileName) {
		t.Errorf("headless linux: got %q", s.Name())
	}
	// Linux desktop with a working Secret Service uses it.
	keyring.MockInit()
	if s, _ := open(dir, "", "linux"); s.Name() != "os keychain" {
		t.Errorf("linux desktop: got %q", s.Name())
	}
}

func TestKeychainAccountsAreSeparate(t *testing.T) {
	keyring.MockInit()
	a, b := Keychain{Account: "device-a"}, Keychain{Account: "device-b"}
	a.Save([]byte("a"))
	if _, err := b.Load(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("accounts share an entry: %v", err)
	}
	if got, _ := a.Load(); string(got) != "a" {
		t.Fatal("named account lost its secret")
	}
}
