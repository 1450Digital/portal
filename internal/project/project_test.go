package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeRemote(t *testing.T) {
	same := []string{
		"git@github.com:Acme/Storefront-API.git",
		"https://github.com/acme/storefront-api.git",
		"https://github.com/acme/storefront-api",
		"https://x-access-token:ghp_SECRET@github.com/acme/storefront-api.git",
		"ssh://git@github.com:22/acme/storefront-api.git",
		"ssh://git@GitHub.com/acme/storefront-api/",
	}
	for _, r := range same {
		got, err := NormalizeRemote(r)
		if err != nil || got != "github.com/acme/storefront-api" {
			t.Errorf("%s → %q, %v", r, got, err)
		}
	}
	// Self-hosted: keep path case.
	if got, _ := NormalizeRemote("git@git.example.com:Team/Repo.git"); got != "git.example.com/Team/Repo" {
		t.Errorf("self-hosted: %q", got)
	}
	if got, _ := NormalizeRemote("https://gitlab.com/group/sub/repo.git"); got != "gitlab.com/group/sub/repo" {
		t.Errorf("subgroups: %q", got)
	}
	for _, bad := range []string{"/srv/git/repo.git", "./repo", "file:///srv/repo.git", ""} {
		if _, err := NormalizeRemote(bad); err == nil {
			t.Errorf("%q should need --name", bad)
		}
	}
	// Credentials must never end up in an ID.
	got, _ := NormalizeRemote("https://user:hunter2@github.com/a/b")
	if strings.Contains(got, "hunter2") {
		t.Fatal("credentials leaked into the project id")
	}
}

func TestEnvFormatAndTemplates(t *testing.T) {
	for p, want := range map[string]bool{".env": true, ".env.local": true, "apps/api/.env.production": true, "prod.env": true,
		".dev.vars": true, "config.json": false, "envoy.yaml": false, ".envrc": false} {
		if IsEnvFormat(p) != want {
			t.Errorf("IsEnvFormat(%q) != %v", p, want)
		}
	}
	if !isTemplate(".env.example") || isTemplate(".env.local") {
		t.Error("template detection")
	}
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"remote", "add", "origin", "git@github.com:acme/storefront-api.git"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDetectAndCandidates(t *testing.T) {
	root := t.TempDir()
	gitInit(t, root)
	write(t, root, ".gitignore", ".env\n.env.local\napps/api/.env\n")
	write(t, root, ".env", "A=1\n")
	write(t, root, ".env.local", "B=1\n")
	write(t, root, ".env.example", "A=\n")
	write(t, root, ".env.test", "T=1\n") // committed below, so not a candidate
	write(t, root, "apps/api/.env", "C=1\n")
	write(t, root, "node_modules/pkg/.env", "NO=1\n")
	write(t, root, "a/b/c/d/e/.env", "TOO_DEEP=1\n")
	cmd := exec.Command("git", "add", ".env.test", ".env.example", ".gitignore")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}

	sub := filepath.Join(root, "apps", "api")
	p, err := Detect(sub, "")
	if err != nil {
		t.Fatal(err)
	}
	realRoot, _ := filepath.EvalSymlinks(root)
	if p.ID != "github.com/acme/storefront-api" || p.Root != realRoot || p.Name() != "storefront-api" {
		t.Fatalf("detect: %+v", p)
	}

	got, err := Candidates(p.Root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != ".env,.env.local,apps/api/.env" {
		t.Errorf("candidates: %v", got)
	}

	if !Ignored(p.Root, ".env") || Ignored(p.Root, ".env.test") {
		t.Error("ignore check")
	}
	if tr := Tracked(p.Root, []string{".env", ".env.test"}); tr[".env"] || !tr[".env.test"] {
		t.Errorf("tracked: %v", tr)
	}
}

func TestDetectWithoutGit(t *testing.T) {
	dir := t.TempDir()
	if _, err := Detect(dir, ""); err != ErrNoIdentity {
		t.Fatalf("got %v", err)
	}
	p, err := Detect(dir, "acme/scratch")
	if err != nil || p.ID != "acme/scratch" {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := Detect(dir, "../evil"); err == nil {
		t.Fatal("bad name accepted")
	}
	if !Ignored(dir, ".env") {
		t.Error("outside git, nothing can be committed by accident")
	}
}

func TestWorktreesShareTheProject(t *testing.T) {
	root := t.TempDir()
	gitInit(t, root)
	for _, args := range [][]string{
		{"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"worktree", "add", "-q", filepath.Join(root, "..", filepath.Base(root)+"-wt"), "-b", "agent-1"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	wt := filepath.Join(root, "..", filepath.Base(root)+"-wt")
	t.Cleanup(func() { os.RemoveAll(wt) })
	a, _ := Detect(root, "")
	b, err := Detect(wt, "")
	if err != nil || a.ID != b.ID || a.Root == b.Root {
		t.Fatalf("worktree: %+v vs %+v (%v)", a, b, err)
	}
}

func TestIgnore(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	os.WriteFile(filepath.Join(root, ".gitignore"), []byte("node_modules"), 0o644)
	os.MkdirAll(filepath.Join(root, "apps", "web"), 0o755)
	for _, f := range []string{"apps/web/.env", ".env.tracked"} {
		os.WriteFile(filepath.Join(root, f), []byte("A=1\n"), 0o600)
	}
	if added, err := Ignore(root, "apps/web/.env"); err != nil || !added || !Ignored(root, "apps/web/.env") {
		t.Fatalf("first: %v %v", added, err)
	}
	if added, err := Ignore(root, "apps/web/.env"); err != nil || added {
		t.Fatalf("again: %v %v", added, err)
	}
	// A tracked file stays unignored: listed once, not on every call.
	run("add", "-f", ".env.tracked")
	for range 2 {
		if _, err := Ignore(root, ".env.tracked"); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(root, ".gitignore"))
	if want := "node_modules\n# Secrets synced by Portal: never commit them\n/apps/web/.env\n/.env.tracked\n"; string(b) != want {
		t.Fatalf(".gitignore:\n%s", b)
	}
	// Outside git there's nothing to do.
	if added, err := Ignore(t.TempDir(), ".env"); err != nil || added {
		t.Fatalf("outside git: %v %v", added, err)
	}
}
