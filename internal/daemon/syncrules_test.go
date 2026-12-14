package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
)

// joinMachine adds a files-mode machine with its own synced clone.
func joinMachine(t *testing.T, ctx context.Context, r *rig, name, role string) (h *home.Home, root string) {
	t.Helper()
	h = home.At(filepath.Join(t.TempDir(), "portal"))
	_, card, err := engine.Join(ctx, h, r.relayURL, r.e.Config.AccountID, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.e.AddDevice(ctx, card); err != nil {
		t.Fatal(err)
	}
	if role != "" {
		cfg, _ := h.LoadConfig()
		cfg.Role = role
		h.SaveConfig(cfg)
	}
	root = repo(t, t.TempDir(), "storefront-api", "https://github.com/acme/storefront-api")
	e, err := engine.Load(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := project.Detect(root, "")
	s, err := e.OpenProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	return h, root
}

func read(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// stays checks that path keeps its content for a while (a few sync rounds).
func stays(t *testing.T, path, want, what string) {
	t.Helper()
	deadline := time.Now().Add(3 * fast.Sync / 2)
	for time.Now().Before(deadline) {
		if got := read(path); got != want {
			t.Fatalf("%s: changed to\n%s", what, got)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// S1 (SYNC-RULES.md): with two source machines and a follower, a follower's
// conflict never stops it syncing, and an edit in a worktree or on the
// follower stays where it was made until it is pushed.
func TestSourcesAndFollower(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	deskHome, desk := joinMachine(t, ctx, r, "desk", "")
	vpsHome, vps := joinMachine(t, ctx, r, "hetzner-agents-1", home.RoleFollower)
	laptopEnv := filepath.Join(r.root, ".env")
	deskEnv, vpsEnv := filepath.Join(desk, ".env"), filepath.Join(vps, ".env")

	start(t, r.laptop)
	start(t, deskHome)
	vd := start(t, vpsHome)
	eventually(t, "the follower to go live", func() bool { return vd.Snapshot().Live })
	if st := vd.Snapshot(); st.Role != home.RoleFollower {
		t.Fatalf("follower reports role %q", st.Role)
	}

	// Sources send: an edit on the desk reaches the laptop and the follower.
	env2 := strings.Replace(env1, "sk_test_1", "sk_test_2", 1)
	os.WriteFile(deskEnv, []byte(env2), 0o600)
	eventually(t, "the desk's edit on the laptop", fileIs(laptopEnv, env2))
	eventually(t, "the desk's edit on the follower", fileIs(vpsEnv, env2))

	// The follower's own edit stays on the follower.
	vpsEdit := strings.Replace(env2, "PORT=3000", "PORT=8080", 1)
	os.WriteFile(vpsEnv, []byte(vpsEdit), 0o600)
	stays(t, laptopEnv, env2, "the follower's edit reached the laptop")
	eventually(t, "the follower to show its unsent edit", func() bool {
		for _, co := range vd.Snapshot().Checkouts {
			if co.Root == vps && !co.Sends && len(co.Files) == 1 && co.Files[0].Unsent {
				return true
			}
		}
		return false
	})

	// The laptop changes PORT too, and another key. The follower doesn't
	// freeze: it takes the other key, and keeps its PORT as its own (S2).
	env3 := strings.Replace(strings.Replace(env2, "PORT=3000", "PORT=4000", 1), "sk_test_2", "sk_test_3", 1)
	os.WriteFile(laptopEnv, []byte(env3), 0o600)
	eventually(t, "the laptop's edit on the desk", fileIs(deskEnv, env3))
	eventually(t, "the follower to take the rest and keep its PORT",
		fileIs(vpsEnv, strings.Replace(vpsEdit, "sk_test_2", "sk_test_3", 1)))
	eventually(t, "the follower to report PORT as its own", func() bool {
		for _, co := range vd.Snapshot().Checkouts {
			if f := co.Files; co.Root == vps && len(f) == 1 && !f[0].Held && f[0].State == engine.Synced && strings.Join(f[0].Kept, ",") == "PORT" {
				return true
			}
		}
		return false
	})
	// And it keeps syncing after that.
	env4 := env3 + "NEW_FLAG=1\n"
	os.WriteFile(laptopEnv, []byte(env4), 0o600)
	eventually(t, "a later edit on the follower", func() bool {
		got := read(vpsEnv)
		return strings.Contains(got, "NEW_FLAG=1") && strings.Contains(got, "PORT=8080")
	})

	// A worktree on the laptop receives, and keeps an agent's edit to itself
	// until it is pushed.
	wt := filepath.Join(r.code, "storefront-api-agent")
	git(t, r.root, "worktree", "add", "-q", "-b", "agent", wt)
	wtEnv := filepath.Join(wt, ".env")
	eventually(t, "the worktree's .env", fileIs(wtEnv, env4))
	agentEdit := env4 + "AGENT_ONLY=1\n"
	os.WriteFile(wtEnv, []byte(agentEdit), 0o600)
	stays(t, laptopEnv, env4, "the worktree's edit reached the main checkout")
	stays(t, deskEnv, env4, "the worktree's edit reached the desk")

	le, err := engine.Load(ctx, r.laptop)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := project.Detect(wt, "")
	s, err := le.OpenProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if s.Sends() {
		t.Fatal("a filled worktree sends")
	}
	if cs, err := s.Push(ctx); err != nil || len(cs) != 1 || cs[0].Action != "pushed" {
		t.Fatalf("push from the worktree: %+v %v", cs, err)
	}
	eventually(t, "the pushed edit on the desk", fileIs(deskEnv, agentEdit))
	eventually(t, "the pushed edit in the laptop's main checkout", fileIs(laptopEnv, agentEdit))
}
