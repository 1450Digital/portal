package vaultlog

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	pcrypto "github.com/mohamed-aalabou/portal/internal/crypto"
	"github.com/mohamed-aalabou/portal/internal/devicechain"
	"github.com/mohamed-aalabou/portal/internal/vault"
)

var now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

type world struct {
	t        *testing.T
	mac, vps *pcrypto.DeviceKeys
	links    []devicechain.Link
	account  string
	chain    *devicechain.State
	key      *vault.Key
	entries  []Entry
	head     Head
}

func dev(t *testing.T, name string) *pcrypto.DeviceKeys {
	t.Helper()
	k, err := pcrypto.GenerateDevice(name)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, mac: dev(t, "macbook-pro"), vps: dev(t, "hetzner-agents-1"), head: EmptyHead()}
	g := devicechain.Genesis(w.mac, now)
	w.account = devicechain.AccountIDOf(&g)
	w.links = []devicechain.Link{g}
	w.reverify()
	add, err := w.chain.NewAdd(w.mac, w.vps.Public(), now)
	if err != nil {
		t.Fatal(err)
	}
	w.links = append(w.links, add)
	w.reverify()
	id, _ := vault.NewVaultID()
	w.key, _ = vault.NewKey(id, 1)
	return w
}

func (w *world) reverify() {
	w.t.Helper()
	s, err := devicechain.Verify(w.links, w.account)
	if err != nil {
		w.t.Fatal(err)
	}
	w.chain = s
}

// draftPut seals a file at the next version.
func (w *world) draftPut(path, content string, base uint64) Draft {
	w.t.Helper()
	ct, err := w.key.SealFile(w.head.Seq+1, path, []byte(content))
	if err != nil {
		w.t.Fatal(err)
	}
	return Draft{Op: OpPut, Epoch: w.key.Epoch, BaseVersion: base, Ciphertext: ct}
}

// write signs d as author and appends it after verifying.
func (w *world) write(author *pcrypto.DeviceKeys, d Draft) Entry {
	w.t.Helper()
	e := Sign(author, w.key.VaultID, w.head, w.chain.Seq, d, now)
	h, err := Verify(&e, w.key.VaultID, w.head, w.chain)
	if err != nil {
		w.t.Fatalf("own entry rejected: %v", err)
	}
	w.entries, w.head = append(w.entries, e), h
	return e
}

func (w *world) rotate(author *pcrypto.DeviceKeys) {
	w.t.Helper()
	next, _ := w.key.Rotate()
	w.write(author, Draft{Op: OpRotate, Epoch: next.Epoch, Ciphertext: []byte(`{"grants":[]}`)})
	w.key = next
}

func clone(es []Entry) []Entry {
	out := make([]Entry, len(es))
	for i, e := range es {
		e.Ciphertext = bytes.Clone(e.Ciphertext)
		e.Sig = bytes.Clone(e.Sig)
		out[i] = e
	}
	return out
}

func wantErr(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got %v, want %v", err, target)
	}
}

func TestSyncRoundTrip(t *testing.T) {
	w := newWorld(t)
	w.write(w.mac, w.draftPut(".env", "A=1\n", 0))
	w.write(w.vps, w.draftPut(".env", "A=1\nB=2\n", 1))
	w.write(w.mac, w.draftPut("apps/api/.env", "PORT=3000\n", 0))

	// A fresh reader verifies the whole log and decrypts the latest .env.
	h, err := VerifyAll(w.entries, w.key.VaultID, w.chain)
	if err != nil {
		t.Fatal(err)
	}
	if h.Seq != 3 || !bytes.Equal(h.Hash, w.entries[2].Hash()) {
		t.Fatal("head mismatch")
	}
	path, content, err := w.key.OpenFile(2, w.entries[1].Ciphertext)
	if err != nil || path != ".env" || string(content) != "A=1\nB=2\n" {
		t.Fatalf("decrypt: %q %q %v", path, content, err)
	}

	// JSON is the wire format; it must round-trip.
	b, _ := json.Marshal(w.entries)
	var back []Entry
	json.Unmarshal(b, &back)
	if _, err := VerifyAll(back, w.key.VaultID, w.chain); err != nil {
		t.Fatalf("after JSON round trip: %v", err)
	}
}

func TestRelayCannotTamper(t *testing.T) {
	w := newWorld(t)
	w.write(w.mac, w.draftPut(".env", "A=1", 0))
	w.write(w.mac, w.draftPut(".env", "A=2", 1))
	w.write(w.mac, w.draftPut(".env", "A=3", 2))

	t.Run("flip a ciphertext byte", func(t *testing.T) {
		es := clone(w.entries)
		es[1].Ciphertext[40] ^= 1
		_, err := VerifyAll(es, w.key.VaultID, w.chain)
		wantErr(t, err, ErrSignature)
	})
	t.Run("swap ciphertexts between entries", func(t *testing.T) {
		es := clone(w.entries)
		es[1].Ciphertext = es[0].Ciphertext
		_, err := VerifyAll(es, w.key.VaultID, w.chain)
		wantErr(t, err, ErrSignature)
	})
	t.Run("drop an entry from the middle", func(t *testing.T) {
		es := clone(w.entries)
		_, err := VerifyAll([]Entry{es[0], es[2]}, w.key.VaultID, w.chain)
		wantErr(t, err, ErrLinkage)
	})
	t.Run("reorder", func(t *testing.T) {
		es := clone(w.entries)
		_, err := VerifyAll([]Entry{es[1], es[0], es[2]}, w.key.VaultID, w.chain)
		wantErr(t, err, ErrLinkage)
	})
	t.Run("serve another vault's log", func(t *testing.T) {
		_, err := VerifyAll(w.entries, "othervault", w.chain)
		wantErr(t, err, ErrLinkage)
	})
	t.Run("forge an entry as a device", func(t *testing.T) {
		relay := dev(t, "relay")
		e := Sign(relay, w.key.VaultID, w.head, w.chain.Seq, w.draftPut(".env", "EVIL=1", 3), now)
		e.AuthorID = w.mac.ID()
		_, err := Verify(&e, w.key.VaultID, w.head, w.chain)
		wantErr(t, err, ErrSignature)

		e = Sign(relay, w.key.VaultID, w.head, w.chain.Seq, w.draftPut(".env", "EVIL=1", 3), now)
		_, err = Verify(&e, w.key.VaultID, w.head, w.chain)
		wantErr(t, err, ErrAuthor)
	})
}

func TestRevocationClosesTheWindow(t *testing.T) {
	w := newWorld(t)
	w.write(w.vps, w.draftPut(".env", "A=1", 0))

	// Revoke the VPS on the chain.
	l, err := w.chain.NewRevoke(w.mac, w.vps.ID(), now)
	if err != nil {
		t.Fatal(err)
	}
	w.links = append(w.links, l)
	w.reverify()
	revokedAt := w.chain.Seq

	// Against the new chain head, the VPS can no longer write.
	e := Sign(w.vps, w.key.VaultID, w.head, revokedAt, w.draftPut(".env", "B=1", 1), now)
	_, err = Verify(&e, w.key.VaultID, w.head, w.chain)
	wantErr(t, err, ErrAuthor)

	// Before the rotate lands it can still write with a stale chain_seq:
	// the documented window while it still holds the key.
	stale := Sign(w.vps, w.key.VaultID, w.head, revokedAt-1, w.draftPut(".env", "B=1", 1), now)
	if _, err := Verify(&stale, w.key.VaultID, w.head, w.chain); err != nil {
		t.Fatalf("pre-rotate write should be accepted: %v", err)
	}

	// The honest rotate bumps chain_seq; the stale trick stops working.
	w.rotate(w.mac)
	stale = Sign(w.vps, w.key.VaultID, w.head, revokedAt-1, w.draftPut(".env", "C=1", 1), now)
	_, err = Verify(&stale, w.key.VaultID, w.head, w.chain)
	wantErr(t, err, ErrChainSeq)

	// And the Mac keeps writing at the new epoch.
	w.write(w.mac, w.draftPut(".env", "D=1", 1))
	if w.head.Epoch != 2 {
		t.Fatalf("epoch %d, want 2", w.head.Epoch)
	}
}

func TestShapeAndEpochRules(t *testing.T) {
	w := newWorld(t)
	sign := func(d Draft, chainSeq uint64) error {
		e := Sign(w.mac, w.key.VaultID, w.head, chainSeq, d, now)
		_, err := Verify(&e, w.key.VaultID, w.head, w.chain)
		return err
	}

	wantErr(t, sign(Draft{Op: OpRotate, Epoch: 2, Ciphertext: []byte{1}}, w.chain.Seq), ErrEpoch)              // can't start with rotate
	wantErr(t, sign(Draft{Op: OpPut, Epoch: 2, Ciphertext: []byte{1}}, w.chain.Seq), ErrEpoch)                 // first entry is epoch 1
	wantErr(t, sign(Draft{Op: OpPut, Epoch: 1}, w.chain.Seq), ErrShape)                                        // put needs data
	wantErr(t, sign(Draft{Op: "chmod", Epoch: 1, Ciphertext: []byte{1}}, w.chain.Seq), ErrShape)               // unknown op
	wantErr(t, sign(Draft{Op: OpPut, Epoch: 1, Ciphertext: []byte{1}, BaseVersion: 1}, w.chain.Seq), ErrShape) // base must be earlier
	wantErr(t, sign(Draft{Op: OpPut, Epoch: 1, Ciphertext: []byte{1}}, w.chain.Seq+1), ErrChainSeq)            // beyond our chain
	wantErr(t, sign(Draft{Op: OpPut, Epoch: 1, Ciphertext: make([]byte, MaxCiphertext+1)}, w.chain.Seq), ErrShape)

	w.write(w.mac, w.draftPut(".env", "A=1", 0))
	wantErr(t, sign(Draft{Op: OpRotate, Epoch: 3, Ciphertext: []byte{1}}, w.chain.Seq), ErrEpoch)                 // skips an epoch
	wantErr(t, sign(Draft{Op: OpRotate, Epoch: 2}, w.chain.Seq), ErrShape)                                        // rotate carries its grants
	wantErr(t, sign(Draft{Op: OpRotate, Epoch: 2, BaseVersion: 1, Ciphertext: []byte{1}}, w.chain.Seq), ErrShape) // and no base
	wantErr(t, sign(Draft{Op: OpPut, Epoch: 2, Ciphertext: []byte{1}}, w.chain.Seq), ErrEpoch)                    // put can't change epoch

	// Delete keeps the path secret too.
	ct, _ := w.key.SealFile(w.head.Seq+1, ".env", nil)
	w.write(w.mac, Draft{Op: OpDelete, Epoch: 1, BaseVersion: 1, Ciphertext: ct})
	if path, content, err := w.key.OpenFile(2, w.entries[1].Ciphertext); err != nil || path != ".env" || len(content) != 0 {
		t.Fatalf("delete payload: %q %q %v", path, content, err)
	}
}
