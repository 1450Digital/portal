package crypto

import (
	"bytes"
	"errors"
	"testing"
)

func mustDevice(t *testing.T, name string) *DeviceKeys {
	t.Helper()
	k, err := GenerateDevice(name)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestEncDecodeRoundTrip(t *testing.T) {
	b := Enc("portal/v1/test", []byte{1, 2, 3}, uint64(42), "")
	d := NewDecoder(b)
	if got := d.Text(); got != "portal/v1/test" {
		t.Fatalf("text: %q", got)
	}
	if got := d.Bytes(); !bytes.Equal(got, []byte{1, 2, 3}) {
		t.Fatalf("bytes: %x", got)
	}
	if got := d.Uint64(); got != 42 {
		t.Fatalf("uint64: %d", got)
	}
	if got := d.Text(); got != "" {
		t.Fatalf("empty: %q", got)
	}
	if err := d.Finish(); err != nil {
		t.Fatal(err)
	}
}

func TestEncIsUnambiguous(t *testing.T) {
	// Length prefixes mean ("ab","c") and ("a","bc") never collide.
	if bytes.Equal(Enc("ab", "c"), Enc("a", "bc")) {
		t.Fatal("encoding is ambiguous")
	}
}

func TestEncRejectsUntypedInts(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Enc(int) should panic: integers must be uint64")
		}
	}()
	Enc(1)
}

func TestDecoderRejectsMalformed(t *testing.T) {
	for name, b := range map[string][]byte{
		"short length":   {0, 0, 1},
		"length overrun": {0, 0, 0, 9, 'x'},
		"trailing bytes": append(Enc("a"), 0xff),
	} {
		d := NewDecoder(b)
		d.Bytes()
		if err := d.Finish(); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: got %v, want ErrMalformed", name, err)
		}
	}
}

func TestIDRoundTrip(t *testing.T) {
	raw := []byte{0xde, 0xad, 0xbe, 0xef, 0x01}
	s := EncodeID(raw)
	if s != "32w353yb" {
		t.Fatalf("EncodeID = %q", s)
	}
	back, err := DecodeID(s)
	if err != nil || !bytes.Equal(back, raw) {
		t.Fatalf("DecodeID = %x, %v", back, err)
	}
	if _, err := DecodeID("NOT-BASE32!"); err == nil {
		t.Fatal("expected error for invalid id")
	}
}

func TestAEAD(t *testing.T) {
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	box, err := SealAEAD(key, []byte("DATABASE_URL=postgres://x"), []byte("aad"))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := OpenAEAD(key, box, []byte("aad"))
	if err != nil || string(pt) != "DATABASE_URL=postgres://x" {
		t.Fatalf("open: %q, %v", pt, err)
	}

	otherKey, _ := NewKey()
	tampered := bytes.Clone(box)
	tampered[len(tampered)-1] ^= 1
	badVersion := bytes.Clone(box)
	badVersion[0] = 0x02

	for name, tc := range map[string]struct{ key, box, aad []byte }{
		"wrong aad":     {key, box, []byte("other")},
		"wrong key":     {otherKey, box, []byte("aad")},
		"tampered":      {key, tampered, []byte("aad")},
		"bad version":   {key, badVersion, []byte("aad")},
		"truncated":     {key, box[:20], []byte("aad")},
		"short key":     {key[:16], box, []byte("aad")},
		"empty":         {key, nil, []byte("aad")},
		"nonce swapped": {key, append(append([]byte{1}, make([]byte, 24)...), box[25:]...), []byte("aad")},
	} {
		if _, err := OpenAEAD(tc.key, tc.box, tc.aad); !errors.Is(err, ErrDecrypt) {
			t.Errorf("%s: got %v, want ErrDecrypt", name, err)
		}
	}
}

func TestAEADNoncesAreFresh(t *testing.T) {
	key, _ := NewKey()
	a, _ := SealAEAD(key, []byte("same"), nil)
	b, _ := SealAEAD(key, []byte("same"), nil)
	if bytes.Equal(a, b) {
		t.Fatal("two encryptions of the same plaintext must differ")
	}
}

func TestSealedBox(t *testing.T) {
	alice := mustDevice(t, "alice")
	mallory := mustDevice(t, "mallory")

	sealed, err := SealTo(alice.Public().BoxPub, []byte("vault-key"), []byte("ctx"))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := alice.Open(sealed, []byte("ctx"))
	if err != nil || string(pt) != "vault-key" {
		t.Fatalf("open: %q, %v", pt, err)
	}
	if _, err := mallory.Open(sealed, []byte("ctx")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("other device opened the box: %v", err)
	}
	if _, err := alice.Open(sealed, []byte("other ctx")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("box opened with wrong aad: %v", err)
	}

	// Swapping the ephemeral key (e.g. a relay re-targeting the box) must fail.
	swapped := bytes.Clone(sealed)
	copy(swapped[1:33], mallory.Public().BoxPub)
	if _, err := alice.Open(swapped, []byte("ctx")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("box opened with swapped ephemeral key: %v", err)
	}
}

func TestSealRejectsLowOrderRecipient(t *testing.T) {
	if _, err := SealTo(make([]byte, 32), []byte("x"), nil); err == nil {
		t.Fatal("sealing to the all-zero point must fail")
	}
	if _, err := SealTo([]byte("short"), []byte("x"), nil); err == nil {
		t.Fatal("sealing to a malformed key must fail")
	}
}

func TestDeviceIdentity(t *testing.T) {
	k := mustDevice(t, "macbook-pro")
	pub := k.Public()
	if err := pub.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(pub.ID) != 26 {
		t.Fatalf("device id %q should be 26 chars", pub.ID)
	}

	other := mustDevice(t, "other")
	forged := pub
	forged.BoxPub = other.Public().BoxPub // keep the ID, swap a key
	if err := forged.Validate(); !errors.Is(err, ErrInvalidDevice) {
		t.Fatalf("forged identity validated: %v", err)
	}

	// Public() must hand out copies, not aliases of internal state.
	p := k.Public()
	p.SignPub[0] ^= 0xff
	if !k.Public().Equal(pub) {
		t.Fatal("mutating Public() result changed the device")
	}
}

func TestDeviceSecretRoundTrip(t *testing.T) {
	k := mustDevice(t, "hetzner-agents-1")
	back, err := UnmarshalDeviceSecret(k.MarshalSecret())
	if err != nil {
		t.Fatal(err)
	}
	if !back.Public().Equal(k.Public()) {
		t.Fatal("restored device differs")
	}
	if _, err := UnmarshalDeviceSecret(Enc("portal/v1/other", make([]byte, 32), make([]byte, 32), "x")); err == nil {
		t.Fatal("wrong label must be rejected")
	}
	if _, err := UnmarshalDeviceSecret([]byte("garbage")); err == nil {
		t.Fatal("garbage must be rejected")
	}
}

func TestSignatures(t *testing.T) {
	k := mustDevice(t, "signer")
	other := mustDevice(t, "other")
	msg := []byte("add device")
	sig := k.Sign("link", msg)

	if !Verify(k.Public().SignPub, "link", msg, sig) {
		t.Fatal("valid signature rejected")
	}
	if Verify(k.Public().SignPub, "grant", msg, sig) {
		t.Fatal("signature accepted under another context (no domain separation)")
	}
	if Verify(k.Public().SignPub, "link", []byte("add devicE"), sig) {
		t.Fatal("signature accepted for another message")
	}
	if Verify(other.Public().SignPub, "link", msg, sig) {
		t.Fatal("signature accepted under another key")
	}
	if Verify([]byte("short"), "link", msg, sig) {
		t.Fatal("malformed key accepted")
	}
}
