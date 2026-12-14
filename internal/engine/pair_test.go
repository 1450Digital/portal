package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/pairing"
)

type joinResult struct {
	e     *Engine
	reply pairing.Reply
	err   error
}

// startJoin runs PairJoin in the background and returns the code it shows.
func startJoin(t *testing.T, ctx context.Context, h *home.Home, relayURL, mode string) (string, <-chan joinResult) {
	t.Helper()
	codes := make(chan string, 1)
	done := make(chan joinResult, 1)
	go func() {
		e, r, err := PairJoin(ctx, h, JoinOptions{Relay: relayURL, Name: "hetzner-agents-1", Mode: mode, ShowCode: func(c string) { codes <- c }})
		done <- joinResult{e, r, err}
	}()
	select {
	case c := <-codes:
		return c, done
	case r := <-done:
		t.Fatalf("join failed before showing a code: %v", r.err)
	case <-ctx.Done():
		t.Fatal("no code shown")
	}
	return "", nil
}

// M4 at the engine level: a new machine joins by code, inject-only, and its
// programs get secrets without anything written to its disk.
func TestJoinByCodeInjectOnly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, relayURL := newLaptop(t, ctx)
	vps := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal")), root: repo(t, "https://github.com/acme/storefront-api")}

	code, done := startJoin(t, ctx, vps.h, relayURL, ModeInject)
	if _, err := pairing.ParseCode(code); err != nil {
		t.Fatalf("shown code %q: %v", code, err)
	}
	var seen JoinRequest
	d, n, err := laptop.e.ApprovePairing(ctx, code, func(r JoinRequest) bool { seen = r; return true })
	if err != nil || n != 1 || d.Name != "hetzner-agents-1" {
		t.Fatalf("approve: %+v %d %v", d, n, err)
	}
	if seen.Mode != ModeInject || seen.OS == "" || seen.PeerIP == "" {
		t.Fatalf("approver saw %+v", seen)
	}
	r := <-done
	if r.err != nil || r.reply.Approver != "macbook-pro" || r.reply.Projects != 1 {
		t.Fatalf("join: %+v %v", r.reply, r.err)
	}
	if r.e.Config.AccountID != laptop.e.Config.AccountID || !r.e.Config.Approved || !r.e.Config.InjectOnly() {
		t.Fatalf("joined config %+v", r.e.Config)
	}
	vps.e = r.e

	s := vps.session(ctx)
	if _, err := s.Pull(ctx); !errors.Is(err, ErrInjectOnly) {
		t.Fatalf("inject-only pull: %v", err)
	}
	if _, err := s.Resolve(context.Background(), ".env", nil); !errors.Is(err, ErrInjectOnly) {
		t.Fatalf("inject-only resolve: %v", err)
	}
	writeFile(t, vps.root, ".env", "PORT=6666\n") // a stray file never shadows the vault
	env, used, err := s.Env(nil)
	if err != nil || env["STRIPE_KEY"] != "sk_test_1" || env["PORT"] != "3000" || strings.Join(used, ",") != ".env" {
		t.Fatalf("env: %v %v %v", env, used, err)
	}
}

func TestJoinWithWrongWordsFailsOnBothSides(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, relayURL := newLaptop(t, ctx)
	h := home.At(filepath.Join(t.TempDir(), "portal"))

	code, done := startJoin(t, ctx, h, relayURL, ModeFiles)
	c, _ := pairing.ParseCode(code)
	other := "acorn"
	if c.Words[1] == other {
		other = "zebra"
	}
	typo := pairing.Code{Nameplate: c.Nameplate, Words: [2]string{c.Words[0], other}}.String()
	asked := false
	if _, _, err := laptop.e.ApprovePairing(ctx, typo, func(JoinRequest) bool { asked = true; return true }); !errors.Is(err, pairing.ErrWrongCode) {
		t.Fatalf("approver: %v", err)
	}
	if asked {
		t.Fatal("approver was asked to confirm an unauthenticated request")
	}
	if r := <-done; !errors.Is(r.err, pairing.ErrWrongCode) {
		t.Fatalf("joiner: %v", r.err)
	}
	if laptop.e.SyncChain(ctx); laptop.e.Chain.Active() != 1 {
		t.Fatal("a machine was added despite the wrong code")
	}
}

func TestDeclinedJoin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, relayURL := newLaptop(t, ctx)
	h := home.At(filepath.Join(t.TempDir(), "portal"))

	code, done := startJoin(t, ctx, h, relayURL, ModeFiles)
	if _, _, err := laptop.e.ApprovePairing(ctx, code, func(JoinRequest) bool { return false }); !errors.Is(err, ErrDeclined) {
		t.Fatalf("approver: %v", err)
	}
	if r := <-done; !errors.Is(r.err, ErrDeclined) {
		t.Fatalf("joiner: %v", r.err)
	}
	if _, err := Load(ctx, h); err == nil {
		t.Fatal("declined machine can load")
	}
	// A code is single-use: answering it again fails.
	if _, _, err := laptop.e.ApprovePairing(ctx, code, func(JoinRequest) bool { return true }); err == nil {
		t.Fatal("code reused")
	}
}
