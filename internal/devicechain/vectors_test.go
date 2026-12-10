package devicechain

import (
	"encoding/hex"
	"testing"
	"time"

	pcrypto "github.com/mohamed-aalabou/portal/internal/crypto"
)

// The genesis link for the device in internal/crypto/testdata/vectors.json
// (seed 00..1f, box key 20..3f, name "macbook-pro"), issued at
// 2026-12-10T12:00:00Z. Pins the link encoding, link hash and account ID.
const (
	goldenGenesisHash = "2c28ffab8ebcc8daea466fc610b933bb3731a9139b109e6ea9a2932698bb28be"
	goldenAccountID   = "fqup7k4oxtenv2sgn7dbbojtxm3tdkittmij43vjukjsngf3fc7a"
)

func detBytes(n int, start byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = start + byte(i)
	}
	return b
}

func goldenGenesis(t *testing.T) Link {
	t.Helper()
	secret := pcrypto.Enc("portal/v1/device-secret", detBytes(32, 0x00), detBytes(32, 0x20), "macbook-pro")
	dev, err := pcrypto.UnmarshalDeviceSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	return Genesis(dev, time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
}

func TestGoldenGenesis(t *testing.T) {
	g := goldenGenesis(t)
	h := g.Hash()
	if got := hex.EncodeToString(h[:]); got != goldenGenesisHash {
		t.Errorf("link_hash changed:\n got  %s\n want %s", got, goldenGenesisHash)
	}
	if got := AccountIDOf(&g); got != goldenAccountID {
		t.Errorf("account_id changed:\n got  %s\n want %s", got, goldenAccountID)
	}
	if _, err := Verify([]Link{g}, goldenAccountID); err != nil {
		t.Fatal(err)
	}
}
