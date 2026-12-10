package crypto

import (
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
)

const (
	sealInfo        = "portal/v1/seal"
	x25519KeySize   = 32
	sealedHeaderLen = 1 + x25519KeySize
)

// SealTo encrypts m to the holder of the X25519 private key matching
// recipient (PROTOCOL.md §2.2). Only that holder can open it, and only with
// the same aad.
func SealTo(recipient, m, aad []byte) ([]byte, error) {
	return sealTo(rand.Reader, recipient, m, aad)
}

func sealTo(r io.Reader, recipient, m, aad []byte) ([]byte, error) {
	rpub, err := ecdh.X25519().NewPublicKey(recipient)
	if err != nil {
		return nil, fmt.Errorf("crypto: invalid recipient key: %w", err)
	}
	// Derive the ephemeral key from raw bytes (not GenerateKey) so the reader
	// fully determines it; this keeps golden test vectors reproducible.
	raw := make([]byte, x25519KeySize)
	if _, err := io.ReadFull(r, raw); err != nil {
		return nil, fmt.Errorf("crypto: reading ephemeral key: %w", err)
	}
	eph, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("crypto: ephemeral key: %w", err)
	}
	ephPub := eph.PublicKey().Bytes()
	k, err := sealKey(eph, rpub, ephPub, recipient)
	if err != nil {
		return nil, err
	}
	box, err := sealAEAD(r, k, m, aad)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, sealedHeaderLen+len(box))
	out = append(out, formatV1)
	out = append(out, ephPub...)
	return append(out, box...), nil
}

// openSealed reverses sealTo with the recipient's private key.
func openSealed(priv *ecdh.PrivateKey, sealed, aad []byte) ([]byte, error) {
	if len(sealed) < sealedHeaderLen || sealed[0] != formatV1 {
		return nil, ErrDecrypt
	}
	ephPub := sealed[1:sealedHeaderLen]
	epub, err := ecdh.X25519().NewPublicKey(ephPub)
	if err != nil {
		return nil, ErrDecrypt
	}
	k, err := sealKey(priv, epub, ephPub, priv.PublicKey().Bytes())
	if err != nil {
		return nil, ErrDecrypt
	}
	return OpenAEAD(k, sealed[sealedHeaderLen:], aad)
}

// sealKey derives the box key:
//
//	k = HKDF-SHA-256(ikm = X25519(priv, peer), salt = E || R, info = "portal/v1/seal")
//
// where E is the ephemeral public key and R the recipient public key. Both
// sides pass the same E and R, so they derive the same key.
func sealKey(priv *ecdh.PrivateKey, peer *ecdh.PublicKey, ephPub, recipientPub []byte) ([]byte, error) {
	// crypto/ecdh rejects low-order peers (all-zero shared secret).
	shared, err := priv.ECDH(peer)
	if err != nil {
		return nil, fmt.Errorf("crypto: key agreement: %w", err)
	}
	salt := make([]byte, 0, 2*x25519KeySize)
	salt = append(append(salt, ephPub...), recipientPub...)
	return hkdf.Key(sha256.New, shared, salt, sealInfo, KeySize)
}
