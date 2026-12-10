package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mohamed-aalabou/portal/internal/relayclient"
)

// cutOff points a machine at a relay address nothing listens on.
func cutOff(t *testing.T, ctx context.Context, m *machine) {
	t.Helper()
	cfg, err := m.h.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Relay = "http://127.0.0.1:1"
	if err := m.h.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if m.e, err = Load(ctx, m.h); err != nil {
		t.Fatalf("offline load: %v", err)
	}
	if m.e.Offline == nil {
		t.Fatal("engine doesn't know it is offline")
	}
}

func TestWorksOfflineFromVerifiedCache(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, vps := newPair(t, ctx)
	if _, err := vps.session(ctx).Pull(ctx); err != nil {
		t.Fatal(err)
	}
	cutOff(t, ctx, vps)

	s := vps.session(ctx)
	if f := status(t, s, ".env"); f.State != Synced {
		t.Fatalf("offline status: %+v", f)
	}
	env, _, err := s.Env(nil)
	if err != nil || env["STRIPE_KEY"] != "sk_test_1" {
		t.Fatalf("offline env: %v %v", env, err)
	}
	writeFile(t, vps.root, ".env", laptopEnv+"NEW=1\n")
	if _, err := s.Push(ctx); !relayclient.IsUnreachable(err) {
		t.Fatalf("offline push should say the relay is unreachable: %v", err)
	}
}

func TestTamperedChainCacheIsNotTrustedOffline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, vps := newPair(t, ctx)
	path := filepath.Join(vps.h.Dir, "chain.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Drop the last link: a cache that stops short of the checkpoint.
	links, _ := vps.h.LoadChain()
	if err := vps.h.SaveChain(links[:len(links)-1]); err != nil {
		t.Fatal(err)
	}
	cfg, _ := vps.h.LoadConfig()
	cfg.Relay = "http://127.0.0.1:1"
	vps.h.SaveConfig(cfg)
	if _, err := Load(ctx, vps.h); !relayclient.IsUnreachable(err) {
		t.Fatalf("short cached chain was trusted: %v", err)
	}
	os.WriteFile(path, b, 0o600)
	if _, err := Load(ctx, vps.h); err != nil {
		t.Fatalf("intact cache refused: %v", err)
	}
	if _, err := Load(ctx, vps.h); errors.Is(err, ErrChainInvalid) {
		t.Fatal(err)
	}
}
