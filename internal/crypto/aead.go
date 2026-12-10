package crypto

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	// KeySize is the size of every symmetric key (vault keys, derived keys).
	KeySize = chacha20poly1305.KeySize

	formatV1   byte = 0x01
	nonceSize       = chacha20poly1305.NonceSizeX
	aeadHeader      = 1 + nonceSize
)

// ErrDecrypt is returned for any authentication or format failure. Callers
// never learn which check failed.
var ErrDecrypt = errors.New("crypto: decryption failed")

// NewKey returns a fresh random 32-byte symmetric key.
func NewKey() ([]byte, error) {
	k := make([]byte, KeySize)
	if _, err := io.ReadFull(rand.Reader, k); err != nil {
		return nil, fmt.Errorf("crypto: reading random key: %w", err)
	}
	return k, nil
}

// SealAEAD encrypts plaintext under key with associated data aad:
//
//	box = 0x01 || nonce[24] || XChaCha20-Poly1305(key, nonce, plaintext, aad)
func SealAEAD(key, plaintext, aad []byte) ([]byte, error) {
	return sealAEAD(rand.Reader, key, plaintext, aad)
}

func sealAEAD(r io.Reader, key, plaintext, aad []byte) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, fmt.Errorf("crypto: %w", err)
	}
	out := make([]byte, aeadHeader, aeadHeader+len(plaintext)+aead.Overhead())
	out[0] = formatV1
	if _, err := io.ReadFull(r, out[1:aeadHeader]); err != nil {
		return nil, fmt.Errorf("crypto: reading nonce: %w", err)
	}
	return aead.Seal(out, out[1:aeadHeader], plaintext, aad), nil
}

// OpenAEAD decrypts a box produced by SealAEAD.
func OpenAEAD(key, box, aad []byte) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, ErrDecrypt
	}
	if len(box) < aeadHeader+aead.Overhead() || box[0] != formatV1 {
		return nil, ErrDecrypt
	}
	pt, err := aead.Open(nil, box[1:aeadHeader], box[aeadHeader:], aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return pt, nil
}
