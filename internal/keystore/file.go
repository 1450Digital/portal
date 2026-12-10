package keystore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ErrInsecurePermissions means the key file or its directory is readable or
// writable by someone other than the owner. Portal refuses to use it.
var ErrInsecurePermissions = errors.New("keystore: insecure permissions")

// File stores the secret at Dir/device.key: mode 0600 in a 0700 directory,
// written atomically. For headless machines without an OS keychain.
type File struct{ Dir string }

func (f *File) path() string { return filepath.Join(f.Dir, fileName) }

func (f *File) Name() string { return "file " + f.path() }

func (f *File) Load() ([]byte, error) {
	if err := checkPrivate(f.Dir, true); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if err := checkPrivate(f.path(), false); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	b, err := os.ReadFile(f.path())
	if err != nil {
		return nil, fmt.Errorf("keystore: %w", err)
	}
	return b, nil
}

func (f *File) Save(secret []byte) error {
	if err := os.MkdirAll(f.Dir, 0o700); err != nil {
		return fmt.Errorf("keystore: %w", err)
	}
	// MkdirAll keeps an existing directory's mode; refuse a loose one rather
	// than silently writing a key into it.
	if err := checkPrivate(f.Dir, true); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(f.Dir, ".device.key.*")
	if err != nil {
		return fmt.Errorf("keystore: %w", err)
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("keystore: %w", err)
	}
	if _, err := tmp.Write(secret); err != nil {
		tmp.Close()
		return fmt.Errorf("keystore: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("keystore: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("keystore: %w", err)
	}
	if err := os.Rename(tmp.Name(), f.path()); err != nil {
		return fmt.Errorf("keystore: %w", err)
	}
	return syncDir(f.Dir)
}

func (f *File) Delete() error {
	err := os.Remove(f.path())
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("keystore: %w", err)
	}
	return nil
}

// checkPrivate refuses a path that is a symlink, has the wrong type, has any
// group/other permission bits, or is owned by another user.
func checkPrivate(path string, wantDir bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symlink", ErrInsecurePermissions, path)
	}
	if fi.IsDir() != wantDir {
		return fmt.Errorf("%w: %s has the wrong file type", ErrInsecurePermissions, path)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		want := "0600"
		if wantDir {
			want = "0700"
		}
		return fmt.Errorf("%w: %s is %#o, want %s (fix: chmod %s %s)",
			ErrInsecurePermissions, path, perm, want, want[1:], path)
	}
	return checkOwner(path, fi)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("keystore: %w", err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("keystore: %w", err)
	}
	return nil
}
