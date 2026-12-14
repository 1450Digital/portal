package vault

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/devicechain"
)

type setup struct {
	mac, vps *pcrypto.DeviceKeys
	chain    *devicechain.State
	links    []devicechain.Link
	account  string
	key      *Key
}

func dev(t *testing.T, name string) *pcrypto.DeviceKeys {
	t.Helper()
	k, err := pcrypto.GenerateDevice(name)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func newSetup(t *testing.T) *setup {
	t.Helper()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	s := &setup{mac: dev(t, "macbook-pro"), vps: dev(t, "hetzner-agents-1")}
	g := devicechain.Genesis(s.mac, now)
	s.account = devicechain.AccountIDOf(&g)
	st, err := devicechain.Verify([]devicechain.Link{g}, s.account)
	if err != nil {
		t.Fatal(err)
	}
	add, err := st.NewAdd(s.mac, s.vps.Public(), now)
	if err != nil {
		t.Fatal(err)
	}
	s.links = []devicechain.Link{g, add}
	if s.chain, err = devicechain.Verify(s.links, s.account); err != nil {
		t.Fatal(err)
	}
	id, err := NewVaultID()
	if err != nil {
		t.Fatal(err)
	}
	if s.key, err = NewKey(id, 1); err != nil {
		t.Fatal(err)
	}
	return s
}

func wantErr(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got %v, want %v", err, target)
	}
}

func TestGrantAndFileRoundTrip(t *testing.T) {
	s := newSetup(t)
	g, err := s.key.GrantTo(s.mac, s.vps.Public())
	if err != nil {
		t.Fatal(err)
	}
	got, err := Accept(g, s.vps, s.chain, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.key, s.key.key) || got.Epoch != 1 || got.VaultID != s.key.VaultID {
		t.Fatal("accepted key differs from granted key")
	}

	env := []byte("STRIPE_KEY=sk_test_123\nDATABASE_URL=postgres://localhost/dev\n")
	ct, err := s.key.SealFile(7, ".env", env)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte(".env")) {
		t.Fatal("path visible in ciphertext")
	}
	path, pt, err := got.OpenFile(7, ct)
	if err != nil || path != ".env" || !bytes.Equal(pt, env) {
		t.Fatalf("open file: %q %q, %v", path, pt, err)
	}
}

func TestFileBindings(t *testing.T) {
	s := newSetup(t)
	ct, _ := s.key.SealFile(7, ".env", []byte("A=1"))

	// The relay can't move a file to another log position, epoch or vault.
	if _, _, err := s.key.OpenFile(8, ct); err == nil {
		t.Error("opened as a different version")
	}
	next, _ := s.key.Rotate()
	next.key = s.key.key // same bytes, different epoch in the AAD
	if _, _, err := next.OpenFile(7, ct); err == nil {
		t.Error("opened under a different epoch")
	}
	other := &Key{VaultID: "othervault", Epoch: 1, key: s.key.key}
	if _, _, err := other.OpenFile(7, ct); err == nil {
		t.Error("opened under a different vault")
	}
}

func TestValidatePath(t *testing.T) {
	for _, ok := range []string{".env", ".env.local", "apps/api/.env", "terraform/prod.tfvars", ".dev.vars"} {
		if err := ValidatePath(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/etc/passwd", "../.ssh/id_ed25519", "a/../../b", "a//b", "./.env",
		"a/.", "dir/", "a\\b", "nul\x00byte", strings.Repeat("a", MaxPathLen+1)} {
		if err := ValidatePath(bad); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("%q accepted", bad)
		}
	}
	s := newSetup(t)
	if _, err := s.key.SealFile(1, "../escape", []byte("x")); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("SealFile accepted a traversal path: %v", err)
	}
}

func TestGrantRejections(t *testing.T) {
	s := newSetup(t)
	g, _ := s.key.GrantTo(s.mac, s.vps.Public())

	t.Run("wrong recipient", func(t *testing.T) {
		_, err := Accept(g, s.mac, s.chain, 0)
		wantErr(t, err, ErrWrongRecipient)
	})
	t.Run("stale epoch", func(t *testing.T) {
		_, err := Accept(g, s.vps, s.chain, 2)
		wantErr(t, err, ErrStaleEpoch)
	})
	t.Run("tampered epoch", func(t *testing.T) {
		bad := g
		bad.Epoch = 5
		_, err := Accept(bad, s.vps, s.chain, 0)
		wantErr(t, err, ErrBadGrantSig)
	})
	t.Run("tampered sealed key", func(t *testing.T) {
		bad := g
		bad.Sealed = bytes.Clone(g.Sealed)
		bad.Sealed[len(bad.Sealed)-1] ^= 1
		_, err := Accept(bad, s.vps, s.chain, 0)
		wantErr(t, err, ErrBadGrantSig)
	})
}

// The relay knows a key of its own, seals it to the device and signs as
// itself. If the device accepted it, new secrets would be readable by the relay.
func TestRelayCannotPlantAVaultKey(t *testing.T) {
	s := newSetup(t)
	relay := dev(t, "relay")
	planted, _ := NewKey(s.key.VaultID, 2)

	g, err := planted.GrantTo(relay, s.vps.Public())
	if err != nil {
		t.Fatal(err)
	}
	_, err = Accept(g, s.vps, s.chain, 1)
	wantErr(t, err, ErrUnknownGranter)

	// Claiming to be the Mac without the Mac's key fails on the signature.
	g.GranterID = s.mac.ID()
	g.Sig = relay.Sign(grantSigCtx, g.message())
	_, err = Accept(g, s.vps, s.chain, 1)
	wantErr(t, err, ErrBadGrantSig)
}

// Keys a device granted before it was revoked stay valid (or revoking it
// would lock out every machine it approved); keys for epochs that began after
// it was revoked can't have come from it.
func TestRevokedGranter(t *testing.T) {
	s := newSetup(t)
	g, _ := s.key.GrantTo(s.mac, s.vps.Public())
	before := s.chain.Seq

	rev, err := s.chain.NewRevoke(s.vps, s.mac.ID(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	after, err := devicechain.Verify(append(s.links, rev), s.account)
	if err != nil {
		t.Fatal(err)
	}
	k, err := Accept(g, s.vps, after, 0)
	if err != nil {
		t.Fatalf("grant from a since-revoked device refused: %v", err)
	}
	if !k.GranterValidFor(after, func(string) uint64 { return before }) {
		t.Fatal("epoch that began while the granter was active refused")
	}
	if k.GranterValidFor(after, func(string) uint64 { return after.Seq }) {
		t.Fatal("epoch that began after the granter was revoked accepted")
	}
}

func TestEpochs(t *testing.T) {
	if _, err := NewKey("v", 0); !errors.Is(err, ErrZeroEpoch) {
		t.Fatalf("epoch 0 accepted: %v", err)
	}
	s := newSetup(t)
	next, err := s.key.Rotate()
	if err != nil {
		t.Fatal(err)
	}
	if next.Epoch != 2 || next.VaultID != s.key.VaultID || bytes.Equal(next.key, s.key.key) {
		t.Fatal("rotation must keep the vault, bump the epoch and change the key")
	}
}
