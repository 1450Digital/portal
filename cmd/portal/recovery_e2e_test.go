package main

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// The whole lost-everything story with the real binary: sign up and keep the
// printed kit, lose every machine, recover on a new one, remove the lost one.
func TestCLIRecoverAndRevoke(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary and runs a relay")
	}
	tmp, bin, url := startCLIRelay(t)
	laptop := newCLIMachine(t, bin, tmp, "laptop", "git@github.com:acme/storefront-api.git")
	out := laptop.ok("login", "--relay", url, "--name", "macbook-pro")
	key := regexp.MustCompile(`key\s+((?:[A-Z2-7]{5}-){10}[A-Z2-7]{1,5})`).FindStringSubmatch(out)
	account := regexp.MustCompile(`account\s+([a-z2-7]{52})`).FindStringSubmatch(out)
	if key == nil || account == nil || !strings.Contains(out, "PORTAL RECOVERY KIT") {
		t.Fatalf("no recovery kit in signup output:\n%s", out)
	}
	laptop.write(".env", "STRIPE_KEY=sk_live_123456789\n")
	laptop.ok("init")
	if out = laptop.ok("device", "ls"); !strings.Contains(out, "recovery-kit") || !strings.Contains(out, "paper key") {
		t.Fatalf("device ls:\n%s", out)
	}

	// The laptop is gone. A new machine recovers with the kit.
	fresh := newCLIMachine(t, bin, tmp, "fresh", "git@github.com:acme/storefront-api.git")
	cmd := exec.Command(bin, "recover", "--relay", url, "--account", account[1], "--name", "new-mac")
	cmd.Dir, cmd.Env = fresh.repo, append(fresh.env(), "PORTAL_RECOVERY_KEY="+strings.ToLower(key[1]))
	b, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(b), "can read 1 project") || !strings.Contains(string(b), "portal device revoke macbook-pro") {
		t.Fatalf("recover: %v\n%s", err, b)
	}
	fresh.ok("init")
	if got := fresh.read(".env"); got != "STRIPE_KEY=sk_live_123456789\n" {
		t.Fatalf("recovered .env = %q", got)
	}
	// The doctor's report is for pasting: no secret values, no kit key.
	out, _, _ = fresh.run("doctor")
	if !strings.Contains(out, "1 project readable") || strings.Contains(out, "sk_live") || strings.Contains(out, key[1][:11]) {
		t.Fatalf("doctor:\n%s", out)
	}

	// Remove the lost laptop: it's locked out, and the secrets it saw are listed.
	if _, _, err := fresh.run("device", "revoke", "macbook-pro"); err == nil {
		t.Fatal("revoke without confirmation went ahead")
	}
	out = fresh.ok("device", "revoke", "macbook-pro", "--yes")
	if !strings.Contains(out, "Removed macbook-pro. 1 project moved to a new key") || !strings.Contains(out, "STRIPE_KEY") {
		t.Fatalf("revoke:\n%s", out)
	}
	if _, stderr, err := laptop.run("pull"); err == nil || !strings.Contains(stderr, "no longer on the account") {
		t.Fatalf("revoked laptop still works: %v %s", err, stderr)
	}
	if out, _, err := laptop.run("doctor"); err == nil || !strings.Contains(out, "removed from the account") || strings.Contains(out, "daemon") {
		t.Fatalf("doctor on the removed laptop: %v\n%s", err, out)
	}
	if out = fresh.ok("device", "ls"); !strings.Contains(out, "removed") {
		t.Fatalf("device ls after revoke:\n%s", out)
	}

	// The used kit is replaced; the new one is printed.
	out = fresh.ok("recovery-kit", "new")
	if next := regexp.MustCompile(`key\s+(\S+)`).FindStringSubmatch(out); next == nil || next[1] == key[1] {
		t.Fatalf("recovery-kit new:\n%s", out)
	}
}
