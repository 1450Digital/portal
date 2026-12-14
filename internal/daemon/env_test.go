package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/project"
)

// E1a exit test (SYNC-RULES §4.10): checkouts of one repo on different
// branches get different environments' values with no command run, and a
// branch change switches them, never over an edit.
func TestBranchSwitchesEnvironment(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	p, _ := project.Detect(r.root, "")
	s, err := r.e.OpenProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.AddEnv(ctx, s.Dev, "production", engine.AddEnvOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.e.MapBranch(ctx, s.Dev, "main", "production"); err != nil {
		t.Fatal(err)
	}
	if err := r.e.MapBranch(ctx, s.Dev, "release/*", "production"); err != nil {
		t.Fatal(err)
	}
	if err := s.Rechoose(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pull(ctx); err != nil || s.EnvName() != "production" {
		t.Fatalf("main to production: %v %s", err, s.EnvName())
	}
	prod := strings.Replace(env1, "sk_test_1", "sk_live_1", 1)
	mainEnv := filepath.Join(r.root, ".env")
	os.WriteFile(mainEnv, []byte(prod), 0o600)
	if _, err := s.Push(ctx); err != nil {
		t.Fatal(err)
	}

	d := start(t, r.laptop)
	wt := filepath.Join(r.code, "storefront-api-feature")
	git(t, r.root, "worktree", "add", "-q", "-b", "feature", wt)
	wt, _ = filepath.EvalSymlinks(wt)
	wtEnv := filepath.Join(wt, ".env")
	eventually(t, "the feature worktree's development .env", fileIs(wtEnv, env1))
	stays(t, mainEnv, prod, "main lost its production values")

	// The worktree moves to a release branch: production, with no command.
	git(t, wt, "checkout", "-q", "-b", "release/1")
	eventually(t, "the release branch's production .env", fileIs(wtEnv, prod))
	checkout := func() Checkout {
		for _, co := range d.Snapshot().Checkouts {
			if co.Root == wt {
				return co
			}
		}
		return Checkout{}
	}
	eventually(t, "the switch in status and the hook", func() bool {
		co := checkout()
		lines := strings.Join(Attention(d.Snapshot(), wt), "\n")
		return co.Env == "production" && co.EnvWhy == "branch release/1" && strings.Contains(lines, "now has production values")
	})

	// An edit here (a filled worktree keeps it) holds the switch back.
	edited := prod + "DEBUG=1\n"
	os.WriteFile(wtEnv, []byte(edited), 0o600)
	git(t, wt, "checkout", "-q", "feature")
	eventually(t, "the held switch in status", func() bool {
		return strings.Contains(checkout().EnvHeld, "not sent yet")
	})
	stays(t, wtEnv, edited, "the switch wrote over an edit")
	if lines := strings.Join(Attention(d.Snapshot(), wt), "\n"); !strings.Contains(lines, "should have development values") {
		t.Fatalf("hook: %s", lines)
	}

	// Dropped, it switches.
	os.WriteFile(wtEnv, []byte(prod), 0o600)
	eventually(t, "the feature branch's development .env again", fileIs(wtEnv, env1))
	stays(t, mainEnv, prod, "main lost its production values")
}
