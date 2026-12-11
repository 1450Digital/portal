package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// downloads serves what a release would: the binary for this machine,
// SHA256SUMS and nothing else. sums lets a test lie about the checksum.

// utf8Locale runs the installer the way a Mac runs it: macOS /bin/sh is
// bash 3.2, which under a UTF-8 locale reads a non-ASCII byte right after
// $var as part of the name (so "$name…" broke with set -u).
const utf8Locale = "LC_ALL=en_US.UTF-8"

func downloads(t *testing.T, bin string, sums func(name, sum string) string) string {
	t.Helper()
	dir := t.TempDir()
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("portal_%s_%s", runtime.GOOS, runtime.GOARCH)
	os.WriteFile(filepath.Join(dir, name), data, 0o644)
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums(name, sum)), 0o644)
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	t.Cleanup(srv.Close)
	return srv.URL
}

func installer(t *testing.T) string {
	p, err := filepath.Abs("../../scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// M4 exit criterion: a fresh machine goes from nothing to `portal run`
// with secrets in under 60 seconds: one install line that ends in
// `portal join`, one `portal approve` on the laptop, then run. It is
// inject-only, so its .env never exists on disk.
func TestFreshMachineInUnderAMinute(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary and runs a relay")
	}
	tmp, bin, url := startCLIRelay(t)
	laptop := newCLIMachine(t, bin, tmp, "laptop", "git@github.com:acme/storefront-api.git")
	laptop.ok("login", "--relay", url, "--name", "macbook-pro")
	laptop.write(".env", "DATABASE_URL=postgres://localhost/dev\nSTRIPE_KEY=sk_test_1\nPORT=3000\n")
	laptop.ok("init")

	dl := downloads(t, bin, func(name, sum string) string { return sum + "  " + name + "\n" })
	vps := newCLIMachine(t, filepath.Join(tmp, "vps-bin", "portal"), tmp, "vps", "https://github.com/acme/storefront-api")

	start := time.Now()
	// curl -fsSL …/install.sh | sh -s -- --relay … --inject-only
	script, _ := os.ReadFile(installer(t))
	install := exec.Command("sh", "-s", "--", "--relay", url, "--inject-only", "--name", "hetzner-agents-1")
	install.Dir = vps.repo
	install.Stdin = bytes.NewReader(script)
	install.Env = append(vps.env(), utf8Locale, "PORTAL_DOWNLOAD_URL="+dl, "PORTAL_INSTALL_DIR="+filepath.Join(tmp, "vps-bin"))
	var stderr bytes.Buffer
	install.Stderr = &stderr
	pipe, _ := install.StdoutPipe()
	if err := install.Start(); err != nil {
		t.Fatal(err)
	}
	var joinOut strings.Builder
	codeRe := regexp.MustCompile(`portal approve (\d+-[a-z]+-[a-z]+)`)
	sc := bufio.NewScanner(pipe)
	code := ""
	for code == "" && sc.Scan() {
		joinOut.WriteString(sc.Text() + "\n")
		if m := codeRe.FindStringSubmatch(sc.Text()); m != nil {
			code = m[1]
		}
	}
	if code == "" {
		install.Wait()
		t.Fatalf("no pairing code shown:\n%s\n%s", joinOut.String(), stderr.String())
	}

	out := laptop.ok("approve", code, "--yes")
	if !strings.Contains(out, "hetzner-agents-1") || !strings.Contains(out, "inject-only") || !strings.Contains(out, "Approved hetzner-agents-1") {
		t.Fatalf("approve:\n%s", out)
	}
	rest, _ := io.ReadAll(pipe)
	joinOut.Write(rest)
	if err := install.Wait(); err != nil {
		t.Fatalf("install+join: %v\n%s\n%s", err, joinOut.String(), stderr.String())
	}
	if !strings.Contains(joinOut.String(), "Approved by macbook-pro") || !strings.Contains(stderr.String(), "Installed") {
		t.Fatalf("join output:\n%s\n%s", joinOut.String(), stderr.String())
	}

	stdout, runErr, err := vps.run("run", "--", "sh", "-c", `printf %s "$STRIPE_KEY:$PORT"`)
	elapsed := time.Since(start)
	if err != nil || stdout != "sk_test_1:3000" {
		t.Fatalf("run: %q %q %v", stdout, runErr, err)
	}
	if elapsed > time.Minute {
		t.Fatalf("fresh machine took %v", elapsed)
	}
	t.Logf("fresh machine: install → join → approve → run in %v", elapsed.Round(time.Millisecond))

	// Inject-only: nothing on disk, and commands that would write refuse.
	if _, err := os.Stat(filepath.Join(vps.repo, ".env")); !os.IsNotExist(err) {
		t.Fatalf(".env exists on an inject-only machine: %v", err)
	}
	if _, se, err := vps.run("pull"); err == nil || !strings.Contains(se, "inject-only") {
		t.Fatalf("inject-only pull: %v %s", err, se)
	}
	if out = vps.ok("status"); !strings.Contains(out, "in vault") || !strings.Contains(out, "Inject-only") {
		t.Fatalf("inject-only status:\n%s", out)
	}

	// The code was single-use.
	if _, se, err := laptop.run("approve", code, "--yes"); err == nil || !strings.Contains(se, "already answered") {
		t.Fatalf("code reused: %v %s", err, se)
	}
	if _, se, err := laptop.run("approve", "999-guitar-ocean", "--yes"); err == nil || !strings.Contains(se, "no machine is waiting") {
		t.Fatalf("unknown code: %v %s", err, se)
	}
}

func TestInstallerRefusesBadChecksum(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "portal")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	for name, sums := range map[string]func(string, string) string{
		"wrong sum":  func(n, _ string) string { return strings.Repeat("0", 64) + "  " + n + "\n" },
		"no entry":   func(_, s string) string { return s + "  portal_plan9_mips\n" },
		"empty file": func(string, string) string { return "" },
	} {
		dest := filepath.Join(tmp, strings.ReplaceAll(name, " ", "-"))
		cmd := exec.Command("sh", installer(t))
		cmd.Env = append(os.Environ(), utf8Locale, "PORTAL_DOWNLOAD_URL="+downloads(t, bin, sums), "PORTAL_INSTALL_DIR="+dest)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Errorf("%s: installer succeeded:\n%s", name, out)
		}
		if _, err := os.Stat(filepath.Join(dest, "portal")); !os.IsNotExist(err) {
			t.Errorf("%s: binary was installed anyway", name)
		}
	}
}
