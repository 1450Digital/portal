package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/keystore"
)

var acceptCode = regexp.MustCompile(`accept (\S+)`)

// upInvite runs an invite command on from and accepts it on who.
func upInvite(t *testing.T, url string, from, who *cliMachine, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(from.bin, args...)
	cmd.Dir, cmd.Env = from.repo, from.env()
	pipe, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	in := bufio.NewReader(pipe)
	code := ""
	for code == "" {
		line, err := in.ReadString('\n')
		if err != nil {
			t.Fatalf("no code: %v", err)
		}
		if m := acceptCode.FindStringSubmatch(line); m != nil {
			code = m[1]
		}
	}
	who.ok("team", "accept", code, "--relay", url, "--name", strings.ToLower(name)+"-mbp", "--as", name, "--yes")
	_, _ = io.ReadAll(in)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
}

// upHeads loads m's engine, runs a daemon's pass over it if settle,
// and describes every vault it reads.
func upHeads(t *testing.T, m *cliMachine, settle bool) string {
	t.Helper()
	ctx := context.Background()
	t.Setenv(keystore.EnvBackend, "file")
	e, err := engine.Load(ctx, home.At(m.home))
	if err != nil {
		t.Fatal(err)
	}
	o, err := e.OpenAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Failed) > 0 {
		t.Fatalf("%s can't open: %v", m.name, o.Failed)
	}
	if settle {
		if f := e.SettleTeams(ctx, o); len(f) > 0 {
			t.Fatalf("%s: %v", m.name, f)
		}
	}
	var out []string
	for _, v := range o.Vaults {
		var ms []string
		for _, x := range v.Members() {
			ms = append(ms, fmt.Sprintf("%s:%s%v", x.Name, x.Role, x.Envs))
		}
		sort.Strings(ms)
		out = append(out, fmt.Sprintf("%s/%s%s head=%d epochs=%d %v", v.ProjectID, v.Kind, v.Environment, v.Head(), len(v.EpochKeys()), ms))
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

// Vaults written by alpha.9: a pass of the new version changes nothing in
// them, and both versions' daemons running at once settle.
func TestUpgrade(t *testing.T) {
	old := os.Getenv("PORTAL_OLD_BIN")
	if old == "" {
		t.Skip("PORTAL_OLD_BIN")
	}
	tmp, bin, url := startCLIRelay(t)
	const remote = "git@github.com:acme/storefront-api.git"
	mk := func(name string) *cliMachine { return newCLIMachine(t, old, tmp, name, remote) }
	mo, sara, lin, dan, ci := mk("mo"), mk("sara"), mk("lin"), mk("dan"), mk("ci")
	mo.ok("login", "--relay", url, "--name", "macbook-pro")
	mo.write(".env", "STRIPE_KEY=sk_test_1\n")
	mo.ok("init")
	mo.ok("env", "add", "staging")
	mo.ok("env", "add", "production", "--restricted")
	upInvite(t, url, mo, sara, "Sara", "team", "invite", "--role", "writer", "--as", "Mo")
	mo.ok("team", "role", "Sara", "admin")
	upInvite(t, url, mo, lin, "Lin", "team", "invite", "--role", "writer", "--as", "Mo")
	mo.ok("env", "grant", "production", "Lin", "--role", "reader")
	upInvite(t, url, mo, dan, "Dan", "team", "invite", "--role", "reader", "--as", "Mo")
	upInvite(t, url, mo, ci, "ci", "team", "invite", "--service", "--env", "staging", "--as", "Mo")
	mo.ok("team", "remove", "Dan")
	mo.ok("env", "add", "qa")
	lin.ok("pull")
	lin.write(".env", "STRIPE_KEY=sk_test_lin\n")
	lin.ok("push")
	lin.ok("share")

	before := upHeads(t, mo, false)
	t.Logf("written by alpha.9:\n%s", before)
	if after := upHeads(t, mo, true); after != before {
		t.Errorf("the owner's new version changed an untouched project:\n%s", after)
	}
	if after := upHeads(t, sara, true); after != upHeads(t, sara, false) || upHeads(t, mo, false) != before {
		t.Errorf("the admin's new version changed an untouched project:\n%s", after)
	}

	// Mo updates and makes a team. Sara's daemon is still alpha.9.
	mo.bin = bin
	mo.ok("teams", "create", "Design", "--as", "Mo")
	zoe := newCLIMachine(t, bin, tmp, "zoe", remote)
	upInvite(t, url, mo, zoe, "Zoe", "teams", "invite", "Design", "--as", "Mo")
	mo.ok("teams", "give", "Design", "--role", "writer", "--env", "staging")
	var ds []*exec.Cmd
	for _, m := range []*cliMachine{mo, sara} {
		d := exec.Command(m.bin, "daemon", "run")
		d.Dir, d.Env = m.repo, m.env()
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		ds = append(ds, d)
	}
	defer func() {
		for _, d := range ds {
			_ = d.Process.Kill()
			_ = d.Wait()
		}
	}()
	time.Sleep(4 * time.Second)
	a := upHeads(t, mo, false)
	time.Sleep(6 * time.Second)
	b := upHeads(t, mo, false)
	t.Logf("with both running:\n%s", b)
	if a != b {
		t.Errorf("still moving:\n%s\n---\n%s", a, b)
	}
	// The old admin changes things: an environment opened, a role changed.
	sara.ok("env", "open", "production")
	sara.ok("team", "role", "Lin", "reader")
	time.Sleep(4 * time.Second)
	a = upHeads(t, mo, false)
	time.Sleep(6 * time.Second)
	if b = upHeads(t, mo, false); a != b {
		t.Errorf("after the old admin's changes, still moving:\n%s\n---\n%s", a, b)
	}
	t.Logf("after the old admin's changes:\n%s", b)
	if z := upHeads(t, zoe, false); strings.Contains(z, "production") || strings.Contains(z, "environmentqa") {
		t.Errorf("Zoe reads more than staging:\n%s", z)
	}
}
