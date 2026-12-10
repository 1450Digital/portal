package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohamed-aalabou/portal/internal/update"
)

// The release pipeline signs, and a release build updates itself to it.
func TestCLIUpdate(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries")
	}
	tmp := t.TempDir()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	keyFile := filepath.Join(tmp, "key.go")
	if err := os.WriteFile(keyFile, []byte(update.KeySource(pub)), 0o644); err != nil {
		t.Fatal(err)
	}

	// Two release builds with the test key: v0.7.0 installed, v0.8.0 released.
	build := func(ver, out string) {
		t.Helper()
		cmd := exec.Command("go", "build", "-overlay", overlay(t, tmp, keyFile),
			"-ldflags", "-X github.com/mohamed-aalabou/portal/internal/version.Version="+ver, "-o", out, ".")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", ver, err, b)
		}
	}
	dist := filepath.Join(tmp, "dist")
	os.MkdirAll(dist, 0o755)
	installed := filepath.Join(tmp, "bin", "portal")
	build("v0.7.0", installed)
	build("v0.8.0", filepath.Join(dist, update.Binary()))

	sign := exec.Command("go", "run", "-overlay", overlay(t, tmp, keyFile), "../portal-release", "sign", "--version", "v0.8.0", dist)
	sign.Env = append(os.Environ(), "PORTAL_RELEASE_KEY="+base64.StdEncoding.EncodeToString(priv.Seed()))
	if b, err := sign.CombinedOutput(); err != nil {
		t.Fatalf("sign: %v\n%s", err, b)
	}
	srv := httptest.NewServer(http.FileServer(http.Dir(dist)))
	defer srv.Close()

	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(installed, args...)
		cmd.Env = append(os.Environ(), "PORTAL_HOME="+filepath.Join(tmp, "home"), "PORTAL_DOWNLOAD_URL="+srv.URL)
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("portal %s: %v\n%s", strings.Join(args, " "), err, b)
		}
		return string(b)
	}
	if out := run("update", "--check"); !strings.Contains(out, "v0.8.0 is out") {
		t.Fatalf("check:\n%s", out)
	}
	if out := run("update"); !strings.Contains(out, "v0.7.0 → v0.8.0") {
		t.Fatalf("update:\n%s", out)
	}
	if out := run("version"); !strings.Contains(out, "v0.8.0") {
		t.Fatalf("after update: %s", out)
	}
	if out := run("update"); !strings.Contains(out, "newest release") {
		t.Fatalf("second update:\n%s", out)
	}
}

// overlay swaps internal/update/key.go for a test key, without touching the tree.
func overlay(t *testing.T, tmp, keyFile string) string {
	t.Helper()
	abs, err := filepath.Abs("../../internal/update/key.go")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(tmp, "overlay.json")
	j := `{"Replace":{` + quote(abs) + `:` + quote(keyFile) + `}}`
	if err := os.WriteFile(p, []byte(j), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `\`, `\\`) + `"` }
