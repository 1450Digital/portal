package engine

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mohamed-aalabou/portal/internal/home"
)

// addMachine joins a new machine and has approver approve it.
func addMachine(t *testing.T, ctx context.Context, approver *machine, name string) *machine {
	t.Helper()
	m := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal")), root: repo(t, "git@github.com:acme/storefront-api.git")}
	_, card, err := Join(ctx, m.h, approver.e.Config.Relay, approver.e.Config.AccountID, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := approver.e.AddDevice(ctx, card); err != nil {
		t.Fatal(err)
	}
	if m.e, err = Load(ctx, m.h); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRevokeRotatesAndLocksOut(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	// The VPS approved a third machine: its key for the vault came from the
	// VPS, which is about to be removed.
	ci := addMachine(t, ctx, vps, "ci-runner")
	if _, err := ci.session(ctx).Pull(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err := laptop.e.RevokeDevice(ctx, laptop.e.Device.ID()); !errors.Is(err, ErrSelf) {
		t.Fatalf("revoking self: %v", err)
	}
	res, err := laptop.e.RevokeDevice(ctx, vps.e.Device.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rotated) != 1 || !slices.Contains(res.Exposed["github.com/acme/storefront-api"], "STRIPE_KEY") {
		t.Fatalf("result: %+v", res)
	}

	// The VPS is out: the relay refuses it and the chain no longer lists it.
	if _, err := Load(ctx, vps.h); !errors.Is(err, ErrRemoved) {
		t.Fatalf("revoked machine still loads: %v", err)
	}

	// The vault moved to epoch 2, and nobody else lost access.
	writeFile(t, laptop.root, ".env", laptopEnv+"AFTER=1\n")
	ls := laptop.session(ctx)
	if ls.Vault.head.Epoch != 2 || ls.Vault.NeedsRotation() {
		t.Fatalf("epoch %d, needs rotation %v", ls.Vault.head.Epoch, ls.Vault.NeedsRotation())
	}
	if cs, err := ls.Push(ctx); err != nil || actions(cs) != ".env:pushed" {
		t.Fatalf("push after rotation: %v %v", actions(cs), err)
	}
	ce, err := Load(ctx, ci.h)
	if err != nil {
		t.Fatal(err)
	}
	ci.e = ce
	if _, err := ci.session(ctx).Pull(ctx); err != nil {
		t.Fatalf("machine approved by the revoked one lost access: %v", err)
	}
	if got := readFile(t, ci.root, ".env"); got != laptopEnv+"AFTER=1\n" {
		t.Fatalf("ci .env = %q", got)
	}

	// A machine added after the rotation can read the whole history.
	late := addMachine(t, ctx, laptop, "late")
	if _, err := late.session(ctx).Pull(ctx); err != nil {
		t.Fatalf("new machine can't read older epochs: %v", err)
	}
}

// When the revoking machine can't open a vault, the next machine that can
// rotates it.
func TestRotationHealsFromAnotherMachine(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	// ci is approved with no projects at all.
	ci := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal"))}
	_, card, err := Join(ctx, ci.h, laptop.e.Config.Relay, laptop.e.Config.AccountID, "ci-runner")
	if err != nil {
		t.Fatal(err)
	}
	d, _ := ParseCard(card)
	if _, err := laptop.e.addDeviceTo(ctx, d, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if ci.e, err = Load(ctx, ci.h); err != nil {
		t.Fatal(err)
	}
	v := laptop.session(ctx).Vault
	res, err := ci.e.RevokeDevice(ctx, vps.e.Device.ID())
	if err != nil || len(res.Rotated) != 0 {
		t.Fatalf("revoke from a machine with no vaults: %+v %v", res, err)
	}
	if err := laptop.e.SyncChain(ctx); err != nil {
		t.Fatal(err)
	}
	lv, err := laptop.e.OpenVault(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	racer, err := laptop.e.OpenVault(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !lv.NeedsRotation() || !racer.NeedsRotation() {
		t.Fatal("vault the revoker couldn't open isn't flagged for rotation")
	}
	if ok, err := lv.RotateIfNeeded(ctx); !ok || err != nil {
		t.Fatalf("heal: %v %v", ok, err)
	}
	// A second healer that saw the same old head loses the append, sees the
	// rotate, and backs off without publishing a competing key.
	if ok, err := racer.RotateIfNeeded(ctx); ok || err != nil {
		t.Fatalf("racer: rotated=%v %v", ok, err)
	}
	writeFile(t, laptop.root, ".env", laptopEnv+"HEALED=1\n")
	if cs, err := laptop.session(ctx).Push(ctx); err != nil || actions(cs) != ".env:pushed" {
		t.Fatalf("push at epoch 2: %v %v", actions(cs), err)
	}
	again, err := laptop.e.OpenVault(ctx, v.ID)
	if err != nil || again.head.Epoch != 2 || string(again.Latest(".env").Content) != laptopEnv+"HEALED=1\n" {
		t.Fatalf("reopen after race: %v", err)
	}
}
