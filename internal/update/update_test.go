package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

type release struct {
	files map[string][]byte
}

func newRelease(t *testing.T, priv ed25519.PrivateKey, ver string, bin []byte) *release {
	t.Helper()
	sum := sha256.Sum256(bin)
	m := Manifest{Version: ver, Files: map[string]string{Binary(): hex.EncodeToString(sum[:])}}
	body, _ := json.Marshal(m)
	return &release{files: map[string][]byte{
		"release.json":     body,
		"release.json.sig": Sign(priv, body),
		Binary():           bin,
	}}
}

func (r *release) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, ok := r.files[filepath.Base(req.URL.Path)]
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestUpdate(t *testing.T) {
	ctx := context.Background()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	rel := newRelease(t, priv, "v0.8.0", []byte("#!/bin/sh\necho new\n"))
	u := &Updater{BaseURL: rel.serve(t), Key: pub}

	exe := filepath.Join(t.TempDir(), "portal")
	os.WriteFile(exe, []byte("old"), 0o755)

	m, err := u.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for cur, want := range map[string]bool{"v0.7.0": true, "0.7.9": true, "v0.8.0": false, "v0.8.0-rc.1": true, "v0.9.0": false} {
		if got, err := Newer(m, cur); err != nil || got != want {
			t.Errorf("Newer(v0.8.0, %s) = %v %v", cur, got, err)
		}
	}
	for _, dev := range []string{"0.0.0-dev", "v0.7.0-3-gabc1234", "v0.7.0-dirty", "abc1234"} {
		if _, err := Newer(m, dev); !errors.Is(err, ErrDevBuild) {
			t.Errorf("%s: %v", dev, err)
		}
	}
	if err := u.Install(ctx, m, exe); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "#!/bin/sh\necho new\n" {
		t.Fatalf("installed %q", b)
	}
	if fi, _ := os.Stat(exe); fi.Mode().Perm()&0o111 == 0 {
		t.Fatal("not executable")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".portal-update-*")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

// Whoever serves the files can't swap the binary or sign their own release.
func TestUpdateRefusesTampering(t *testing.T) {
	ctx := context.Background()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, evil, _ := ed25519.GenerateKey(rand.Reader)
	exe := filepath.Join(t.TempDir(), "portal")
	os.WriteFile(exe, []byte("old"), 0o755)

	swapped := newRelease(t, priv, "v0.8.0", []byte("good"))
	swapped.files[Binary()] = []byte("evil")
	u := &Updater{BaseURL: swapped.serve(t), Key: pub}
	m, err := u.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := u.Install(ctx, m, exe); !errors.Is(err, ErrChecksum) {
		t.Fatalf("swapped binary: %v", err)
	}

	forged := newRelease(t, evil, "v9.9.9", []byte("evil"))
	u = &Updater{BaseURL: forged.serve(t), Key: pub}
	if _, err := u.Latest(ctx); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("forged manifest: %v", err)
	}

	edited := newRelease(t, priv, "v0.8.0", []byte("good"))
	edited.files["release.json"] = []byte(`{"version":"v9.0.0","files":{}}`)
	u = &Updater{BaseURL: edited.serve(t), Key: pub}
	if _, err := u.Latest(ctx); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("edited manifest: %v", err)
	}

	if b, _ := os.ReadFile(exe); string(b) != "old" {
		t.Fatalf("binary changed to %q", b)
	}
	if _, err := (&Updater{BaseURL: "http://x"}).Latest(ctx); releaseKey == "" && !errors.Is(err, ErrNoKey) {
		t.Fatalf("no key: %v", err)
	}
}

func TestKeySourceRoundTrips(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	m := regexp.MustCompile(`const releaseKey = "([^"]+)"`).FindStringSubmatch(KeySource(pub))
	if m == nil {
		t.Fatal("no key in source")
	}
	if got, err := ParseKey(m[1]); err != nil || !got.Equal(pub) {
		t.Fatalf("round trip: %v", err)
	}
}

func TestInApp(t *testing.T) {
	for exe, want := range map[string]string{
		"/Applications/Portal.app/Contents/MacOS/portal":          "/Applications/Portal.app",
		"/Users/me/Applications/Portal.app/Contents/MacOS/portal": "/Users/me/Applications/Portal.app",
		"/Users/me/.local/bin/portal":                             "",
		"/usr/local/bin/portal":                                   "",
	} {
		if got := InApp(exe); got != want {
			t.Errorf("InApp(%q) = %q, want %q", exe, got, want)
		}
	}
}

func TestPreReleaseOrder(t *testing.T) {
	// Each is older than the next, as semver orders them.
	order := []string{"v0.1.0-alpha", "v0.1.0-alpha.1", "v0.1.0-alpha.2", "v0.1.0-alpha.9", "v0.1.0-alpha.10",
		"v0.1.0-alpha.10.1", "v0.1.0-alpha.beta", "v0.1.0-beta", "v0.1.0-beta.2", "v0.1.0-beta.11", "v0.1.0-rc.1", "v0.1.0", "v0.1.1-alpha.1", "v0.2.0"}
	for i, a := range order {
		for j, b := range order {
			va, _ := parseVersion(a)
			vb, ok := parseVersion(b)
			if !ok {
				t.Fatalf("%s doesn't parse", b)
			}
			if got, want := compare(va, vb), cmpInt(i, j); got != want {
				t.Errorf("compare(%s, %s) = %d, want %d", a, b, got, want)
			}
		}
	}
}

func TestBefore(t *testing.T) {
	for _, c := range []struct {
		v    string
		want bool
	}{
		{"v0.1.0-alpha.9", true}, {"0.1.0-alpha.2", true}, {"v0.1.0-alpha.10", false}, {"v0.1.0-alpha.11", false},
		{"v0.1.0", false}, {"0.0.0-dev", false}, {"v0.1.0-alpha.9-3-gabc1234", false}, {"", false},
	} {
		if got := Before(c.v, "v0.1.0-alpha.10"); got != c.want {
			t.Errorf("Before(%q) = %v", c.v, got)
		}
	}
}
