package main

import (
	"bufio"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// The desktop app's first run, as the app drives the CLI it carries: make an
// account and get its kit, then have a second machine join by code.
func TestAppSetsUpMachines(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary and runs a relay")
	}
	tmp, bin, url := startCLIRelay(t)
	remote := "https://github.com/acme/storefront-api"
	type line struct {
		Machine, Account, Relay, Kit, Code, Approver string
		KitError                                     string `json:"kit_error"`
		Projects                                     *int
	}
	parse := func(s string) line {
		t.Helper()
		var l line
		if err := json.Unmarshal([]byte(s), &l); err != nil || strings.Count(strings.TrimSpace(s), "\n") != 0 {
			t.Fatalf("not one JSON line: %v\n%s", err, s)
		}
		return l
	}

	laptop := newCLIMachine(t, bin, tmp, "laptop", remote)
	made := parse(laptop.ok("login", "--json", "--relay", url, "--name", "macbook-pro"))
	if made.Machine != "macbook-pro" || made.Relay != url || made.KitError != "" || !strings.Contains(made.Kit, "account  "+made.Account) {
		t.Fatalf("account: %+v", made)
	}
	if _, stderr, err := laptop.run("login", "--json", "--relay", url); err == nil || !strings.Contains(stderr, "already") {
		t.Fatalf("a second account on one machine: %v %s", err, stderr)
	}
	// The app closed before the kit was saved: it makes another.
	again := parse(laptop.ok("recovery-kit", "new", "--json"))
	if again.Kit == "" || again.Kit == made.Kit || again.Account != made.Account {
		t.Fatalf("new kit: %+v", again)
	}

	mac := newCLIMachine(t, bin, tmp, "mac", remote)
	join := exec.Command(bin, "join", "--json", "--relay", url, "--name", "mac-mini")
	join.Dir, join.Env = mac.repo, mac.env()
	pipe, _ := join.StdoutPipe()
	if err := join.Start(); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(pipe)
	if !sc.Scan() {
		t.Fatal("join said nothing")
	}
	code := parse(sc.Text()).Code
	laptop.ok("approve", code, "--yes")
	if !sc.Scan() {
		t.Fatal("join didn't say it was approved")
	}
	in := parse(sc.Text())
	if in.Machine != "mac-mini" || in.Account != made.Account || in.Approver != "macbook-pro" || in.Projects == nil || *in.Projects != 0 {
		t.Fatalf("joined: %+v", in)
	}
	if err := join.Wait(); err != nil {
		t.Fatal(err)
	}
}
