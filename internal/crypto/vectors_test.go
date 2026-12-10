package crypto

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// Golden vectors pin the wire format. Any change to them is a protocol
// change. Regenerate deliberately with:
//
//	go test ./internal/crypto -run TestGoldenVectors -update
var update = flag.Bool("update", false, "rewrite testdata/vectors.json")

const vectorsPath = "testdata/vectors.json"

// det returns n bytes counting up from start (mod 256). Every "random" input
// in the vectors comes from this, so other implementations can rebuild them.
func det(n int, start byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = start + byte(i)
	}
	return b
}

type vectors struct {
	Note   string            `json:"note"`
	Inputs map[string]string `json:"inputs"`
	Output map[string]string `json:"outputs"`
}

func computeVectors(t *testing.T) vectors {
	t.Helper()
	in := map[string]string{}
	out := map[string]string{}
	hx := hex.EncodeToString

	// Canonical encoding.
	out["enc"] = hx(Enc("portal/v1/test", []byte{1, 2, 3}, uint64(42), ""))

	// Device keys.
	seed, boxRaw := det(32, 0x00), det(32, 0x20)
	in["device.seed_sign"], in["device.sk_box"], in["device.name"] = hx(seed), hx(boxRaw), "macbook-pro"
	dev, err := deviceFromParts(seed, boxRaw, "macbook-pro")
	if err != nil {
		t.Fatal(err)
	}
	pub := dev.Public()
	out["device.pk_sign"], out["device.pk_box"], out["device.id"] = hx(pub.SignPub), hx(pub.BoxPub), pub.ID
	out["device.secret"] = hx(dev.MarshalSecret())

	// Domain-separated signature (Ed25519 is deterministic).
	in["sig.ctx"], in["sig.msg"] = "link", "hello portal"
	out["sig"] = hx(dev.Sign("link", []byte("hello portal")))

	// AEAD envelope.
	key, nonce := det(32, 0x40), det(24, 0x60)
	pt := []byte("DATABASE_URL=postgres://localhost/dev")
	aad := Enc("portal/v1/file", "vault", uint64(1), ".env", uint64(1))
	in["aead.key"], in["aead.nonce"], in["aead.plaintext"], in["aead.aad"] = hx(key), hx(nonce), string(pt), hx(aad)
	box, err := sealAEAD(bytes.NewReader(nonce), key, pt, aad)
	if err != nil {
		t.Fatal(err)
	}
	out["aead.box"] = hx(box)

	// Sealed box to the device above.
	eph, sealNonce := det(32, 0x80), det(24, 0xa0)
	in["seal.ephemeral_sk"], in["seal.nonce"], in["seal.message"], in["seal.aad"] = hx(eph), hx(sealNonce), hx(key), "ctx"
	sealed, err := sealTo(bytes.NewReader(append(bytes.Clone(eph), sealNonce...)), pub.BoxPub, key, []byte("ctx"))
	if err != nil {
		t.Fatal(err)
	}
	out["seal.sealed"] = hx(sealed)

	return vectors{
		Note:   "Portal protocol v1 golden vectors. See docs/PROTOCOL.md. Byte strings are hex.",
		Inputs: in,
		Output: out,
	}
}

func TestGoldenVectors(t *testing.T) {
	got := computeVectors(t)

	if *update {
		b, _ := json.MarshalIndent(got, "", "  ")
		if err := os.MkdirAll(filepath.Dir(vectorsPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(vectorsPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", vectorsPath)
		return
	}

	b, err := os.ReadFile(vectorsPath)
	if err != nil {
		t.Fatalf("%v (generate with -update)", err)
	}
	var want vectors
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	for k, w := range want.Output {
		if got.Output[k] != w {
			t.Errorf("%s changed:\n got  %s\n want %s", k, got.Output[k], w)
		}
	}
	if len(got.Output) != len(want.Output) {
		t.Errorf("vector set changed: %d outputs, file has %d", len(got.Output), len(want.Output))
	}

	// The pinned outputs must also decrypt and verify.
	dev, _ := deviceFromParts(det(32, 0x00), det(32, 0x20), "macbook-pro")
	sealed, _ := hex.DecodeString(want.Output["seal.sealed"])
	if m, err := dev.Open(sealed, []byte("ctx")); err != nil || !bytes.Equal(m, det(32, 0x40)) {
		t.Errorf("pinned sealed box does not open: %v", err)
	}
	box, _ := hex.DecodeString(want.Output["aead.box"])
	aad, _ := hex.DecodeString(want.Inputs["aead.aad"])
	if pt, err := OpenAEAD(det(32, 0x40), box, aad); err != nil || string(pt) != want.Inputs["aead.plaintext"] {
		t.Errorf("pinned aead box does not open: %v", err)
	}
	sig, _ := hex.DecodeString(want.Output["sig"])
	if !Verify(dev.Public().SignPub, "link", []byte("hello portal"), sig) {
		t.Error("pinned signature does not verify")
	}
}
