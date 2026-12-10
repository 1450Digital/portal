package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// M3 exit criterion, end to end: the real binary, a real `portal relay`,
// and two machines (separate PORTAL_HOMEs and keys) driven by the commands
// a person would type.
func TestCLILaptopAndVPS(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary and runs a relay")
	}
	tmp, bin, url := startCLIRelay(t)

	laptop := newCLIMachine(t, bin, tmp, "laptop", "git@github.com:acme/storefront-api.git")
	vps := newCLIMachine(t, bin, tmp, "vps", "https://github.com/acme/storefront-api")

	// Laptop creates the account and puts the project on Portal.
	out := laptop.ok("login", "--relay", url, "--name", "macbook-pro")
	account := regexp.MustCompile(`account\s+([a-z2-7]{52})`).FindStringSubmatch(out)
	if account == nil {
		t.Fatalf("no account id in:\n%s", out)
	}
	laptop.write(".env", "DATABASE_URL=postgres://localhost/dev\nSTRIPE_KEY=sk_test_1\nPORT=3000\n")
	laptop.write(".env.example", "STRIPE_KEY=\n")
	out = laptop.ok("init")
	if !strings.Contains(out, ".env") || !strings.Contains(out, "added   v1") || strings.Contains(out, ".env.example") {
		t.Fatalf("init:\n%s", out)
	}

	// The VPS joins and is approved from the laptop with its device card.
	out = vps.ok("login", "--relay", url, "--account", account[1], "--name", "hetzner-agents-1", "--no-wait")
	card := regexp.MustCompile(`portal-device:[a-z2-7]+`).FindString(out)
	if card == "" {
		t.Fatalf("no device card in:\n%s", out)
	}
	if _, stderr, err := vps.run("pull"); err == nil || !strings.Contains(stderr, "waiting for approval") {
		t.Fatalf("unapproved pull should fail clearly: %v %s", err, stderr)
	}
	if out = laptop.ok("device", "add", card); !strings.Contains(out, "Approved hetzner-agents-1") {
		t.Fatalf("device add:\n%s", out)
	}
	if out = vps.ok("login"); !strings.Contains(out, "approved") {
		t.Fatalf("finish login:\n%s", out)
	}
	if out = laptop.ok("device", "ls"); !strings.Contains(out, "macbook-pro") || !strings.Contains(out, "hetzner-agents-1") {
		t.Fatalf("device ls:\n%s", out)
	}

	// The VPS pulls, and `portal run` injects without touching the disk.
	vps.ok("pull")
	if vps.read(".env") != laptop.read(".env") {
		t.Fatal(".env differs after pull")
	}
	stdout, stderr, err := vps.run("run", "--", "sh", "-c", `printf %s "$STRIPE_KEY:$PORT"`)
	if err != nil || stdout != "sk_test_1:3000" || !strings.Contains(stderr, "3 variables from .env") {
		t.Fatalf("run: %q %q %v", stdout, stderr, err)
	}
	if _, _, err := vps.run("run", "--", "sh", "-c", "exit 7"); exitCode(err) != 7 {
		t.Fatalf("exit code not passed through: %v", err)
	}

	// Both change PORT: the VPS gets a conflict, sees it, and resolves it.
	laptop.write(".env", strings.Replace(laptop.read(".env"), "PORT=3000", "PORT=4000", 1))
	vps.write(".env", strings.Replace(vps.read(".env"), "PORT=3000", "PORT=8080", 1)+"OPENAI_API_KEY=sk-agent\n")
	laptop.ok("push")
	if out = vps.ok("push"); !strings.Contains(out, "behind") {
		t.Fatalf("push while behind:\n%s", out)
	}
	if out = vps.ok("pull"); !strings.Contains(out, "conflict") || !strings.Contains(out, "PORT") {
		t.Fatalf("pull should report the PORT conflict:\n%s", out)
	}
	if out = vps.ok("status"); !strings.Contains(out, "conflict") || !strings.Contains(out, "portal resolve .env") {
		t.Fatalf("status:\n%s", out)
	}
	out = vps.ok("resolve", ".env")
	if !strings.Contains(out, "PORT") || strings.Contains(out, "8080") || strings.Contains(out, "4000") {
		t.Fatalf("resolve preview must list the key and mask values:\n%s", out)
	}
	if out = vps.ok("resolve", ".env", "--show"); !strings.Contains(out, `"8080"`) || !strings.Contains(out, `"4000"`) {
		t.Fatalf("resolve --show should reveal both values:\n%s", out)
	}
	vps.ok("resolve", ".env", "--keep", "PORT=theirs")
	vps.ok("push")
	laptop.ok("pull")

	final := laptop.read(".env")
	if !strings.Contains(final, "PORT=4000") || !strings.Contains(final, "OPENAI_API_KEY=sk-agent") {
		t.Fatalf("final laptop .env:\n%s", final)
	}
	if vps.read(".env") != final {
		t.Fatal("machines disagree at the end")
	}
	for _, m := range []*cliMachine{laptop, vps} {
		if out := m.ok("status"); !strings.Contains(out, "synced   v3") || strings.Contains(out, "conflict") {
			t.Fatalf("%s status:\n%s", m.name, out)
		}
	}
}

// startCLIRelay builds the binary and runs `portal relay --dev` on a free
// loopback port for the life of the test.
func startCLIRelay(t *testing.T) (tmp, bin, url string) {
	t.Helper()
	tmp = t.TempDir()
	bin = filepath.Join(tmp, "portal")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	relay := exec.CommandContext(ctx, bin, "relay", "--dev", "--addr", addr, "--data", filepath.Join(tmp, "relay"))
	var relayLog bytes.Buffer
	relay.Stdout, relay.Stderr = &relayLog, &relayLog
	if err := relay.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		relay.Wait()
		if t.Failed() {
			t.Logf("relay log:\n%s", relayLog.String())
		}
	})
	url = "http://" + addr
	waitHealthy(t, url)
	return tmp, bin, url
}

type cliMachine struct {
	t          *testing.T
	bin, name  string
	home, repo string
}

func newCLIMachine(t *testing.T, bin, tmp, name, remote string) *cliMachine {
	t.Helper()
	m := &cliMachine{t: t, bin: bin, name: name, home: filepath.Join(tmp, name+"-home"), repo: filepath.Join(tmp, name+"-repo")}
	os.MkdirAll(m.repo, 0o755)
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", remote}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = m.repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s", out)
		}
	}
	m.write(".gitignore", ".env\n")
	return m
}

func (m *cliMachine) env() []string {
	return append(os.Environ(), "PORTAL_HOME="+m.home, "PORTAL_KEYSTORE=file", "PORTAL_RELAY=")
}

func (m *cliMachine) run(args ...string) (stdout, stderr string, err error) {
	cmd := exec.Command(m.bin, args...)
	cmd.Dir = m.repo
	cmd.Env = m.env()
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err = cmd.Run()
	return o.String(), e.String(), err
}

func (m *cliMachine) ok(args ...string) string {
	m.t.Helper()
	out, stderr, err := m.run(args...)
	if err != nil {
		m.t.Fatalf("%s: portal %s: %v\n%s%s", m.name, strings.Join(args, " "), err, out, stderr)
	}
	return out
}

func (m *cliMachine) write(rel, content string) {
	m.t.Helper()
	if err := os.WriteFile(filepath.Join(m.repo, rel), []byte(content), 0o600); err != nil {
		m.t.Fatal(err)
	}
}

func (m *cliMachine) read(rel string) string {
	m.t.Helper()
	b, err := os.ReadFile(filepath.Join(m.repo, rel))
	if err != nil {
		m.t.Fatal(err)
	}
	return string(b)
}

func waitHealthy(t *testing.T, url string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if resp, err := http.Get(url + "/healthz"); err == nil {
			resp.Body.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("relay did not start")
}

func exitCode(err error) int {
	if e, ok := err.(*exec.ExitError); ok {
		return e.ExitCode()
	}
	return -1
}
