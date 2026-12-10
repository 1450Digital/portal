package update

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
)

// ReleaseKey is the public key releases must be signed with.
func ReleaseKey() (ed25519.PublicKey, error) {
	if releaseKey == "" {
		return nil, ErrNoKey
	}
	return ParseKey(releaseKey)
}

// ParseKey reads a base64 public key.
func ParseKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("bad release key")
	}
	return ed25519.PublicKey(b), nil
}

// KeySource renders key.go for a public key.
func KeySource(pub ed25519.PublicKey) string {
	return `package update

// releaseKey is Portal's release signing public key (base64). It is written
// by ` + "`go run ./cmd/portal-release keygen`" + `; the private half lives only in the
// release pipeline's secrets. Empty: this build can't verify updates.
const releaseKey = "` + base64.StdEncoding.EncodeToString(pub) + `"
`
}
