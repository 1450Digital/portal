package main

import (
	"bufio"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// A team with the real binary: made, given a project with a limit, joined by
// someone with no account, shown, and left.
func TestCLITeams(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary and runs a relay")
	}
	tmp, bin, url := startCLIRelay(t)
	mo := newCLIMachine(t, bin, tmp, "mo", "git@github.com:acme/storefront-api.git")
	sara := newCLIMachine(t, bin, tmp, "sara", "git@github.com:acme/storefront-api.git")
	mo.ok("login", "--relay", url, "--name", "macbook-pro")
	mo.write(".env", "STRIPE_KEY=sk_test_1\n")
	mo.ok("init")
	mo.ok("env", "add", "staging")
	mo.ok("env", "add", "production", "--restricted")

	if out := mo.ok("teams"); !strings.Contains(out, "portal teams create") {
		t.Fatalf("no teams:\n%s", out)
	}
	if out := mo.ok("teams", "create", "Design crew", "--as", "Mo"); !strings.Contains(out, "portal teams invite 'Design crew'") {
		t.Fatalf("create:\n%s", out)
	}
	if out := mo.ok("teams", "give", "design crew", "--role", "reader", "--env", "staging"); !strings.Contains(out, "Design crew has storefront-api as a reader. It reads development and staging only.") {
		t.Fatalf("give:\n%s", out)
	}
	if _, stderr, err := mo.run("teams", "give", "Design crew", "nope"); err == nil || !strings.Contains(stderr, "no project called nope") {
		t.Fatalf("give a project that isn't there: %v %s", err, stderr)
	}

	cmd := exec.Command(bin, "teams", "invite", "Design crew", "--as", "Mo")
	cmd.Dir, cmd.Env = mo.repo, mo.env()
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	in := bufio.NewReader(pipe)
	var code string
	for code == "" {
		line, err := in.ReadString('\n')
		if err != nil {
			t.Fatalf("no code: %v", err)
		}
		if m := regexp.MustCompile(`accept (\S+)`).FindStringSubmatch(line); m != nil {
			code = m[1]
		}
	}
	out := sara.ok("team", "accept", code, "--relay", url, "--name", "sara-mbp", "--as", "Sara", "--yes")
	for _, want := range []string{"team      Design crew", "from      Mo", "github.com/acme/storefront-api · reader · development and staging only", "You're in Design crew.", "PORTAL RECOVERY KIT"} {
		if !strings.Contains(out, want) {
			t.Fatalf("accept doesn't say %q:\n%s", want, out)
		}
	}
	rest, _ := io.ReadAll(in)
	if err := cmd.Wait(); err != nil || !strings.Contains(string(rest), "Sara joined Design crew") || strings.Contains(string(rest), "Not done yet") {
		t.Fatalf("invite: %v\n%s", err, rest)
	}

	sara.ok("pull")
	if sara.read(".env") != "STRIPE_KEY=sk_test_1\n" {
		t.Fatal("the team's project didn't reach her")
	}
	if out := mo.ok("team"); !strings.Contains(out, "reader · development, staging") || !strings.Contains(out, "through Design crew") || !strings.Contains(out, "Teams that have it:") {
		t.Fatalf("team:\n%s", out)
	}
	if out := sara.ok("teams", "show", "Design crew"); !strings.Contains(out, "Sara (you)   member") || !strings.Contains(out, "development and staging only") {
		t.Fatalf("show:\n%s", out)
	}
	if _, stderr, err := sara.run("teams", "remove", "Design crew", "Mo"); err == nil || !strings.Contains(stderr, "Mo runs the team") {
		t.Fatalf("a member took someone out: %v %s", err, stderr)
	}

	// Out of the project by hand, and back.
	if out := mo.ok("team", "remove", "Sara"); !strings.Contains(out, "portal teams let-in Sara") {
		t.Fatalf("remove:\n%s", out)
	}
	if _, _, err := sara.run("pull"); err == nil {
		t.Fatal("still in the project")
	}
	if out := mo.ok("teams", "let-in", "Sara"); !strings.Contains(out, "Sara is back in storefront-api through Design crew.") {
		t.Fatalf("let-in:\n%s", out)
	}
	sara.ok("pull")

	out = mo.ok("teams", "remove", "Design crew", "sara")
	if !strings.Contains(out, "Sara is out of Design crew.") || !strings.Contains(out, "On a new key: storefront-api and storefront-api · staging.") || !strings.Contains(out, "STRIPE_KEY") {
		t.Fatalf("teams remove:\n%s", out)
	}
	if _, _, err := sara.run("pull"); err == nil {
		t.Fatal("out of the team and still in the project")
	}
	if out := mo.ok("teams", "take", "Design crew"); !strings.Contains(out, "Design crew no longer has storefront-api.") {
		t.Fatalf("take:\n%s", out)
	}
	mo.ok("teams", "rename", "Design crew", "Design")
	if out := mo.ok("teams", "delete", "Design", "--yes"); !strings.Contains(out, "Design is gone.") {
		t.Fatalf("delete:\n%s", out)
	}
}
