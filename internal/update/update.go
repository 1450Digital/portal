// Package update installs new portal releases, but only ones signed with the
// release key compiled into this binary.
//
// A release publishes, next to its binaries:
//
//	release.json      {"version":"v0.7.0","files":{"portal_linux_amd64":"<sha256>",…}}
//	release.json.sig  base64 ed25519 signature of "portal-release-v1\n" + release.json
//
// The signature binds the version to the binaries' hashes, so whoever serves
// the files (GitHub, a mirror, an attacker in between) can't swap a binary or
// pass off an older release as newer: an update only ever moves forward.
package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is where releases are fetched from unless
// $PORTAL_DOWNLOAD_URL says otherwise (it is also the installer's default).
const DefaultBaseURL = "https://github.com/1450Digital/portal/releases/latest/download"

// EnvBaseURL overrides DefaultBaseURL.
const EnvBaseURL = "PORTAL_DOWNLOAD_URL"

const (
	manifestName = "release.json"
	sigContext   = "portal-release-v1\n"
	maxManifest  = 1 << 20
	maxBinary    = 256 << 20
)

var (
	// ErrNoKey means this build was made without a release key (a local or
	// CI build), so it can't verify releases and won't update itself.
	ErrNoKey = errors.New("this build has no release key, so it can't verify updates: install a release build")
	// ErrBadSignature means release.json isn't signed by the release key.
	ErrBadSignature = errors.New("release.json is not signed by Portal's release key: not installing")
	// ErrChecksum means a downloaded binary doesn't match the signed manifest.
	ErrChecksum = errors.New("download doesn't match the signed checksum: not installing")
	// ErrDevBuild means the running version isn't a release, so "newer" is
	// meaningless; `portal update --force` installs the latest anyway.
	ErrDevBuild = errors.New("this is a development build")
)

// Manifest is a signed release description.
type Manifest struct {
	Version string            `json:"version"`
	Date    string            `json:"date,omitempty"`
	Files   map[string]string `json:"files"` // file name → hex sha256
}

// Binary is the release file name for this platform.
func Binary() string { return "portal_" + runtime.GOOS + "_" + runtime.GOARCH }

// Updater checks for and installs releases.
type Updater struct {
	BaseURL string
	Key     ed25519.PublicKey // nil: ReleaseKey()
	Client  *http.Client
}

// New returns an updater for the configured release location.
func New() *Updater {
	base := os.Getenv(EnvBaseURL)
	if base == "" {
		base = DefaultBaseURL
	}
	return &Updater{BaseURL: strings.TrimRight(base, "/")}
}

func (u *Updater) key() (ed25519.PublicKey, error) {
	if u.Key != nil {
		return u.Key, nil
	}
	return ReleaseKey()
}

func (u *Updater) client() *http.Client {
	if u.Client != nil {
		return u.Client
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

// Latest fetches and verifies the newest release's manifest.
func (u *Updater) Latest(ctx context.Context) (*Manifest, error) {
	key, err := u.key()
	if err != nil {
		return nil, err
	}
	body, err := u.get(ctx, manifestName, maxManifest)
	if err != nil {
		return nil, err
	}
	sig, err := u.get(ctx, manifestName+".sig", 1024)
	if err != nil {
		return nil, err
	}
	return Verify(key, body, sig)
}

// Verify checks a manifest's signature and shape.
func Verify(key ed25519.PublicKey, body, sig []byte) (*Manifest, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || !ed25519.Verify(key, append([]byte(sigContext), body...), raw) {
		return nil, ErrBadSignature
	}
	var m Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("release.json: %w", err)
	}
	if _, ok := parseVersion(m.Version); !ok {
		return nil, fmt.Errorf("release.json: bad version %q", m.Version)
	}
	return &m, nil
}

// Sign signs a manifest body (the release pipeline's side of Verify).
func Sign(priv ed25519.PrivateKey, body []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, append([]byte(sigContext), body...))) + "\n")
}

// Newer reports whether m is newer than current. A current version that
// isn't a release (a dev build) is ErrDevBuild.
func Newer(m *Manifest, current string) (bool, error) {
	cur, ok := parseVersion(current)
	if !ok {
		return false, fmt.Errorf("%w (%s)", ErrDevBuild, current)
	}
	next, _ := parseVersion(m.Version)
	return compare(next, cur) > 0, nil
}

// Install downloads this platform's binary from m, checks it against the
// signed hash, and atomically replaces the file at exe with it.
func (u *Updater) Install(ctx context.Context, m *Manifest, exe string) error {
	name := Binary()
	want, ok := m.Files[name]
	if !ok {
		return fmt.Errorf("release %s has no build for %s", m.Version, name)
	}
	body, err := u.get(ctx, name, maxBinary)
	if err != nil {
		return err
	}
	if got := sha256.Sum256(body); hex.EncodeToString(got[:]) != strings.ToLower(want) {
		return ErrChecksum
	}
	return replace(exe, body)
}

// Executable is the running binary's real path (symlinks resolved, so an
// update replaces the file, not the link).
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// InApp returns the app bundle exe came in (like /Applications/Portal.app),
// or "" if it didn't. A portal inside the macOS app is part of the app's
// signed bundle: replacing it would break the signature, so it updates
// with the app instead of by itself.
func InApp(exe string) string {
	i := strings.Index(exe, ".app/Contents/MacOS/")
	if i < 0 {
		return ""
	}
	return exe[:i+len(".app")]
}

// Writable reports whether this process could replace exe.
func Writable(exe string) bool {
	f, err := os.CreateTemp(filepath.Dir(exe), ".portal-update-*")
	if err != nil {
		return false
	}
	f.Close()
	os.Remove(f.Name())
	return true
}

// replace writes body next to exe and renames it over exe, so a crash
// leaves either the old binary or the new one, never half of one. A running
// process keeps its (old) file open, so this is safe while portal runs.
func replace(exe string, body []byte) error {
	info, err := os.Stat(exe)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(exe), ".portal-update-*")
	if err != nil {
		return fmt.Errorf("can't write next to %s (installed by root or a package manager?): %w", exe, err)
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op once renamed
	if _, err := f.Write(body); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, info.Mode().Perm()|0o111); err != nil {
		return err
	}
	return os.Rename(tmp, exe)
}

func (u *Updater) get(ctx context.Context, name string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.BaseURL+"/"+name, nil)
	if err != nil {
		return nil, err
	}
	res, err := u.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("checking for updates: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching %s: %s", name, res.Status)
	}
	var buf bytes.Buffer
	n, err := io.Copy(&buf, io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %w", name, err)
	}
	if n > limit {
		return nil, fmt.Errorf("fetching %s: too large", name)
	}
	return buf.Bytes(), nil
}

// IsRelease reports whether v is a release version (not a dev build).
func IsRelease(v string) bool {
	_, ok := parseVersion(v)
	return ok
}

// Before reports whether v is a release older than release than. A dev build
// is never older.
func Before(v, than string) bool {
	a, ok := parseVersion(v)
	b, ok2 := parseVersion(than)
	return ok && ok2 && compare(a, b) < 0
}

// version is MAJOR.MINOR.PATCH with an optional pre-release; a "v" prefix is
// allowed. `git describe` output past a tag ("v0.7.0-3-gabc123") and dirty
// trees are not releases.
type version struct {
	n   [3]int
	pre string
}

func parseVersion(s string) (version, bool) {
	s = strings.TrimPrefix(s, "v")
	core, pre, _ := strings.Cut(s, "-")
	if strings.Contains(s, "dirty") || strings.Contains(pre, "-g") || strings.Contains(s, "+") {
		return version{}, false
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return version{}, false
	}
	var v version
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return version{}, false
		}
		v.n[i] = n
	}
	v.pre = pre
	if v.n == [3]int{} {
		return version{}, false // 0.0.0-dev
	}
	return v, true
}

func compare(a, b version) int {
	for i := range a.n {
		if a.n[i] != b.n[i] {
			if a.n[i] > b.n[i] {
				return 1
			}
			return -1
		}
	}
	switch {
	case a.pre == b.pre:
		return 0
	case a.pre == "":
		return 1 // a release beats its pre-releases
	case b.pre == "":
		return -1
	}
	return comparePre(a.pre, b.pre)
}

// comparePre orders pre-release labels as semver does: dot-separated parts
// left to right, numbers by value (alpha.10 is after alpha.9), numbers before
// words, and a label that runs out first comes first (alpha before alpha.1).
func comparePre(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		x, xerr := strconv.Atoi(as[i])
		y, yerr := strconv.Atoi(bs[i])
		switch {
		case xerr == nil && yerr == nil:
			if x != y {
				return cmpInt(x, y)
			}
		case xerr == nil:
			return -1
		case yerr == nil:
			return 1
		case as[i] != bs[i]:
			return strings.Compare(as[i], bs[i])
		}
	}
	return cmpInt(len(as), len(bs))
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
