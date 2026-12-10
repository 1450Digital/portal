package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mohamed-aalabou/portal/internal/home"
)

func TestRecoveryKeyFormat(t *testing.T) {
	k := &RecoveryKit{Secret: make([]byte, 32)}
	for i := range k.Secret {
		k.Secret[i] = byte(i * 7)
	}
	key := k.Key()
	if len(strings.Split(key, "-")) != 11 {
		t.Fatalf("key %q: want 11 groups", key)
	}
	// Written down by hand: lowercase, spaces, O read as 0.
	sloppy := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "-", " "), "O", "0"))
	got, err := ParseRecoveryKey(sloppy)
	if err != nil || string(got) != string(k.Secret) {
		t.Fatalf("parse %q: %v", sloppy, err)
	}
	typo := []byte(key)
	typo[3] = map[bool]byte{true: 'B', false: 'C'}[typo[3] != 'B']
	if _, err := ParseRecoveryKey(string(typo)); !errors.Is(err, ErrKitInvalid) {
		t.Fatalf("typo accepted: %v", err)
	}
	if !strings.Contains(k.String(), key) {
		t.Fatal("printed kit lacks the key")
	}
}

// Every machine is lost; the paper kit gets the projects back.
func TestRecoverWithKit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, _ := newPair(t, ctx)
	kit, err := laptop.e.NewRecoveryKit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	relay := laptop.e.Config.Relay

	fresh := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal")), root: repo(t, "git@github.com:acme/storefront-api.git")}
	if _, _, err := Recover(ctx, fresh.h, relay, kit.AccountID, "not-a-key", "new-mac"); !errors.Is(err, ErrKitInvalid) {
		t.Fatalf("bad key: %v", err)
	}
	if _, _, err := Recover(ctx, fresh.h, relay, kit.AccountID, kit.Key(), RecoveryKitName); err == nil {
		t.Fatal("machine named like a kit")
	}
	e, n, err := Recover(ctx, fresh.h, relay, kit.AccountID, strings.ToLower(kit.Key()), "new-mac")
	if err != nil || n != 1 {
		t.Fatalf("recover: %d %v", n, err)
	}
	fresh.e = e
	if _, err := fresh.session(ctx).Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, fresh.root, ".env"); got != laptopEnv {
		t.Fatalf("recovered .env = %q", got)
	}

	// The recovered machine replaces the kit; the old paper stops working.
	next, err := e.NewRecoveryKit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kits := 0
	for _, d := range e.Chain.Devices() {
		if IsRecoveryKit(d) {
			kits++
		}
	}
	if kits != 1 || next.Key() == kit.Key() {
		t.Fatalf("%d kits on the chain", kits)
	}
	again := home.At(filepath.Join(t.TempDir(), "portal"))
	if _, _, err := Recover(ctx, again, relay, kit.AccountID, kit.Key(), "thief"); !errors.Is(err, ErrKitRevoked) {
		t.Fatalf("replaced kit still works: %v", err)
	}
	if v := fresh.session(ctx).Vault; v.head.Epoch != 2 {
		t.Fatalf("replacing the kit didn't rotate: epoch %d", v.head.Epoch)
	}
}
