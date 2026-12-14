package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/1450digital/portal/internal/project"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.email=t@example.com", "-c", "user.name=t"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
}

// onMain puts a test repo on a main branch with one commit, so it can have
// worktrees and other branches.
func onMain(t *testing.T, dir string) {
	t.Helper()
	git(t, dir, "symbolic-ref", "HEAD", "refs/heads/main")
	git(t, dir, "commit", "-q", "--allow-empty", "-m", "start")
}

const prodEnv = `# storefront-api
DATABASE_URL=postgres://db.internal/prod
STRIPE_KEY=sk_live_1
PORT=3000
`

// E1a (SYNC-RULES §4.10): the branch picks the environment, and a switch
// never loses an edit.
func TestBranchPicksEnvironment(t *testing.T) {
	ctx := context.Background()
	laptop, vps := newPair(t, ctx)
	onMain(t, laptop.root)
	onMain(t, vps.root)

	s := laptop.session(ctx)
	if s.HasEnvs() || s.EnvName() != DefaultEnv {
		t.Fatalf("a new project has environments: %v %s", s.HasEnvs(), s.EnvName())
	}
	if _, err := laptop.e.AddEnv(ctx, s.Dev, "production", AddEnvOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := laptop.e.AddEnv(ctx, s.Dev, "production", AddEnvOptions{}); err == nil {
		t.Fatal("made production twice")
	}
	if _, err := laptop.e.AddEnv(ctx, s.Dev, "Prod Env", AddEnvOptions{}); err == nil {
		t.Fatal("took a name with spaces")
	}
	// Not mapped yet: still development everywhere.
	if err := s.Rechoose(ctx); err != nil || s.NeedsSwitch() || s.Wants().Why != "branch main, not mapped" {
		t.Fatalf("before mapping: %+v %v", s.Wants(), err)
	}
	if err := laptop.e.MapBranch(ctx, s.Dev, "main", "production"); err != nil {
		t.Fatal(err)
	}
	if err := laptop.e.MapBranch(ctx, s.Dev, "main", "nowhere"); err == nil {
		t.Fatal("mapped a branch to an environment that doesn't exist")
	}
	if err := s.Rechoose(ctx); err != nil || !s.NeedsSwitch() || s.Wants().Name != "production" {
		t.Fatalf("after mapping: %+v %v", s.Wants(), err)
	}
	ch, err := s.Pull(ctx)
	if err != nil || !strings.Contains(actions(ch), ":switched") || s.EnvName() != "production" {
		t.Fatalf("switch: %s %v (%s)", actions(ch), err, s.EnvName())
	}
	// Production starts as a copy; its own values go to production only.
	writeFile(t, laptop.root, ".env", prodEnv)
	if ch, err := s.Push(ctx); err != nil || actions(ch) != ".env:pushed" {
		t.Fatalf("push to production: %s %v", actions(ch), err)
	}
	diff, err := s.DiffEnvs(ctx, DefaultEnv, "production")
	if err != nil || len(diff) != 1 || strings.Join(diff[0].Differ, ",") != "DATABASE_URL,STRIPE_KEY" || strings.Join(diff[0].Same, ",") != "PORT" {
		t.Fatalf("diff: %+v %v", diff, err)
	}

	// A worktree on a feature branch: development, with no mapping needed.
	wt := filepath.Join(t.TempDir(), "feature")
	git(t, laptop.root, "worktree", "add", "-q", "-b", "feature", wt)
	ws := openAt(t, ctx, laptop, wt)
	if ws.EnvName() != DefaultEnv || ws.NeedsSwitch() {
		t.Fatalf("worktree on feature: %s %+v", ws.EnvName(), ws.Wants())
	}
	if _, err := ws.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, wt, ".env"); got != laptopEnv {
		t.Fatalf("feature worktree has:\n%s", got)
	}
	if got := readFile(t, laptop.root, ".env"); got != prodEnv {
		t.Fatalf("main has:\n%s", got)
	}

	// The VPS, on main, gets production as a new checkout.
	vs := vps.session(ctx)
	if vs.EnvName() != "production" {
		t.Fatalf("vps on main: %s", vs.EnvName())
	}
	if _, err := vs.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, vps.root, ".env"); got != prodEnv {
		t.Fatalf("vps on main has:\n%s", got)
	}

	// It moves to a feature branch: development.
	git(t, vps.root, "checkout", "-q", "-b", "fix")
	if err := vs.Rechoose(ctx); err != nil || vs.Wants().Name != DefaultEnv {
		t.Fatalf("vps on fix: %+v %v", vs.Wants(), err)
	}
	if ch, err := vs.Pull(ctx); err != nil || !strings.Contains(actions(ch), "switched") {
		t.Fatalf("vps to development: %s %v", actions(ch), err)
	}
	if got := readFile(t, vps.root, ".env"); got != laptopEnv {
		t.Fatalf("vps on fix has:\n%s", got)
	}

	// An edit not sent yet holds the switch back to main.
	writeFile(t, vps.root, ".env", laptopEnv+"DEBUG=1\n")
	git(t, vps.root, "checkout", "-q", "main")
	if err := vs.Rechoose(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = vs.SwitchEnv(ctx, false)
	var held *EnvHeldError
	if !errors.As(err, &held) || held.To != "production" || held.Files[0] != ".env" {
		t.Fatalf("switch over an unsent edit: %v", err)
	}
	if ch, err := vs.Pull(ctx); err != nil || !strings.Contains(actions(ch), ":held") {
		t.Fatalf("pull with the switch held: %s %v", actions(ch), err)
	}
	if !strings.Contains(readFile(t, vps.root, ".env"), "DEBUG=1") {
		t.Fatal("the held switch lost the edit")
	}
	// Sent (to development, where it was made), it switches.
	if _, err := vs.Push(ctx); err != nil {
		t.Fatal(err)
	}
	// Not while git is busy.
	gitDir := project.GitDir(vps.root)
	writeFile(t, gitDir, "MERGE_HEAD", "x\n")
	if c, err := vs.SwitchEnv(ctx, false); c != nil || err != nil || vs.EnvName() != DefaultEnv {
		t.Fatalf("switched during a merge: %v %v", c, err)
	}
	os.Remove(filepath.Join(gitDir, "MERGE_HEAD"))
	if c, err := vs.SwitchEnv(ctx, false); c == nil || err != nil {
		t.Fatalf("switch after the push: %v %v", c, err)
	}
	if got := readFile(t, vps.root, ".env"); got != prodEnv {
		t.Fatalf("vps back on main has:\n%s", got)
	}

	// A pin wins over the branch.
	if err := vs.PinEnv(ctx, "staging"); err == nil {
		t.Fatal("pinned to an environment that doesn't exist")
	}
	if err := vs.PinEnv(ctx, DefaultEnv); err != nil || vs.Wants().Name != DefaultEnv || vs.Wants().Why != "pinned" {
		t.Fatalf("pin: %+v %v", vs.Wants(), err)
	}
	if _, err := vs.Pull(ctx); err != nil || !strings.Contains(readFile(t, vps.root, ".env"), "DEBUG=1") {
		t.Fatalf("pinned to development: %v\n%s", err, readFile(t, vps.root, ".env"))
	}

	// Older clients see one project: environments aren't projects.
	vs2, err := laptop.e.ReadableVaults(ctx)
	if err != nil || len(vs2) != 1 {
		t.Fatalf("readable projects: %d %v", len(vs2), err)
	}
}

// E1a: a machine that can't read the environment its branch maps to gets
// development, and says so.
func TestEnvironmentNotOnThisMachine(t *testing.T) {
	ctx := context.Background()
	laptop, vps := newPair(t, ctx)
	onMain(t, laptop.root)
	onMain(t, vps.root)
	s := laptop.session(ctx)
	pv, err := laptop.e.AddEnv(ctx, s.Dev, "production", AddEnvOptions{Empty: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := laptop.e.MapBranch(ctx, s.Dev, "main", "production"); err != nil {
		t.Fatal(err)
	}
	// The VPS is taken off production only.
	d, _ := laptop.e.Chain.Device(vps.e.Device.ID())
	if err := laptop.e.RemoveAccess(ctx, pv, d); err != nil {
		t.Fatal(err)
	}
	vs := vps.session(ctx)
	if w := vs.Wants(); vs.EnvName() != DefaultEnv || w.Wanted != "production" || vs.NeedsSwitch() {
		t.Fatalf("vps: %s %+v", vs.EnvName(), w)
	}
	// Taking the VPS off the project takes it off every environment.
	if err := laptop.e.GiveAccess(ctx, pv, d); err != nil {
		t.Fatal(err)
	}
	if err := laptop.e.RemoveAccess(ctx, s.Dev, d); err != nil {
		t.Fatal(err)
	}
	if pv.refresh(ctx) != nil || strings.Contains(strings.Join(pv.Access(), ","), d.ID) {
		t.Fatalf("still on production after leaving the project: %v", pv.Access())
	}
}

func openAt(t *testing.T, ctx context.Context, m *machine, root string) *Session {
	t.Helper()
	p, err := project.Detect(root, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.e.OpenProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
