package crypto

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	deviceIDLabel     = "portal/v1/device-id"
	deviceSecretLabel = "portal/v1/device-secret"
	sigLabel          = "portal/v1/sig"
	deviceIDBytes     = 16
)

// ErrInvalidDevice is returned when a DevicePublic is malformed or its ID does
// not match its keys.
var ErrInvalidDevice = errors.New("crypto: invalid device")

// DevicePublic is the public identity of a device (PROTOCOL.md §3).
type DevicePublic struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	SignPub []byte `json:"sign_pub"`
	BoxPub  []byte `json:"box_pub"`
}

// DeviceIDFor computes the DeviceID bound to a pair of public keys.
func DeviceIDFor(signPub, boxPub []byte) string {
	h := sha256.New()
	h.Write([]byte(deviceIDLabel))
	h.Write(signPub)
	h.Write(boxPub)
	return EncodeID(h.Sum(nil)[:deviceIDBytes])
}

// Validate checks key sizes and that ID is derived from the keys.
func (d DevicePublic) Validate() error {
	if len(d.SignPub) != ed25519.PublicKeySize || len(d.BoxPub) != x25519KeySize {
		return fmt.Errorf("%w: wrong key size", ErrInvalidDevice)
	}
	if d.ID != DeviceIDFor(d.SignPub, d.BoxPub) {
		return fmt.Errorf("%w: id does not match keys", ErrInvalidDevice)
	}
	return nil
}

// Encode returns enc_device(d) from PROTOCOL.md §3.
func (d DevicePublic) Encode() []byte {
	return Enc(d.ID, d.Name, d.SignPub, d.BoxPub)
}

// Equal reports whether two public identities are identical.
func (d DevicePublic) Equal(o DevicePublic) bool {
	return d.ID == o.ID && d.Name == o.Name &&
		bytes.Equal(d.SignPub, o.SignPub) && bytes.Equal(d.BoxPub, o.BoxPub)
}

// DeviceKeys holds a device's private keys. It never leaves the device except
// as MarshalSecret output written to the OS keystore.
type DeviceKeys struct {
	sign ed25519.PrivateKey
	box  *ecdh.PrivateKey
	pub  DevicePublic
}

// GenerateDevice creates fresh device keys from the OS CSPRNG.
func GenerateDevice(name string) (*DeviceKeys, error) {
	return newDevice(rand.Reader, name)
}

// DeriveDevice makes device keys deterministically from a 32-byte secret, for
// identities that live on paper (the recovery kit). label separates uses.
func DeriveDevice(secret []byte, label, name string) (*DeviceKeys, error) {
	if len(secret) != KeySize {
		return nil, fmt.Errorf("%w: secret must be %d bytes", ErrInvalidDevice, KeySize)
	}
	seed, err := hkdf.Expand(sha256.New, secret, label+"/sign", ed25519.SeedSize)
	if err != nil {
		return nil, err
	}
	box, err := hkdf.Expand(sha256.New, secret, label+"/box", x25519KeySize)
	if err != nil {
		return nil, err
	}
	return deviceFromParts(seed, box, name)
}

func newDevice(r io.Reader, name string) (*DeviceKeys, error) {
	seed := make([]byte, ed25519.SeedSize)
	boxRaw := make([]byte, x25519KeySize)
	if _, err := io.ReadFull(r, seed); err != nil {
		return nil, fmt.Errorf("crypto: reading signing seed: %w", err)
	}
	if _, err := io.ReadFull(r, boxRaw); err != nil {
		return nil, fmt.Errorf("crypto: reading box key: %w", err)
	}
	return deviceFromParts(seed, boxRaw, name)
}

func deviceFromParts(seed, boxRaw []byte, name string) (*DeviceKeys, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%w: signing seed must be %d bytes", ErrInvalidDevice, ed25519.SeedSize)
	}
	box, err := ecdh.X25519().NewPrivateKey(boxRaw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidDevice, err)
	}
	sign := ed25519.NewKeyFromSeed(seed)
	signPub := sign.Public().(ed25519.PublicKey)
	boxPub := box.PublicKey().Bytes()
	return &DeviceKeys{
		sign: sign,
		box:  box,
		pub: DevicePublic{
			ID:      DeviceIDFor(signPub, boxPub),
			Name:    name,
			SignPub: bytes.Clone(signPub),
			BoxPub:  bytes.Clone(boxPub),
		},
	}, nil
}

// ID returns the device's DeviceID.
func (k *DeviceKeys) ID() string { return k.pub.ID }

// Public returns a copy of the device's public identity.
func (k *DeviceKeys) Public() DevicePublic {
	p := k.pub
	p.SignPub = bytes.Clone(p.SignPub)
	p.BoxPub = bytes.Clone(p.BoxPub)
	return p
}

// Sign produces a domain-separated signature (PROTOCOL.md §1).
func (k *DeviceKeys) Sign(ctx string, msg []byte) []byte {
	return ed25519.Sign(k.sign, signedMessage(ctx, msg))
}

// Open decrypts a sealed box addressed to this device.
func (k *DeviceKeys) Open(sealed, aad []byte) ([]byte, error) {
	return openSealed(k.box, sealed, aad)
}

// Renamed returns the same keys under another name: for a machine whose
// keys were made but never registered, so no signed record names it yet.
func (d *DeviceKeys) Renamed(name string) (*DeviceKeys, error) {
	return deviceFromParts(d.sign.Seed(), d.box.Bytes(), name)
}

// MarshalSecret serialises the private keys as device_secret (PROTOCOL.md §6).
// Store the result only in the OS keystore.
func (k *DeviceKeys) MarshalSecret() []byte {
	return Enc(deviceSecretLabel, k.sign.Seed(), k.box.Bytes(), k.pub.Name)
}

// UnmarshalDeviceSecret restores keys written by MarshalSecret.
func UnmarshalDeviceSecret(b []byte) (*DeviceKeys, error) {
	d := NewDecoder(b)
	label := d.Text()
	seed := d.Bytes()
	boxRaw := d.Bytes()
	name := d.Text()
	if err := d.Finish(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidDevice, err)
	}
	if label != deviceSecretLabel {
		return nil, fmt.Errorf("%w: unexpected secret label", ErrInvalidDevice)
	}
	return deviceFromParts(seed, boxRaw, name)
}

// Verify checks a domain-separated signature made by DeviceKeys.Sign.
func Verify(signPub []byte, ctx string, msg, sig []byte) bool {
	if len(signPub) != ed25519.PublicKeySize {
		return false
	}
	return ed25519.Verify(signPub, signedMessage(ctx, msg), sig)
}

func signedMessage(ctx string, msg []byte) []byte {
	if strings.IndexByte(ctx, 0) >= 0 {
		panic("crypto: signature context must not contain NUL")
	}
	out := make([]byte, 0, len(sigLabel)+len(ctx)+len(msg)+2)
	out = append(out, sigLabel...)
	out = append(out, 0)
	out = append(out, ctx...)
	out = append(out, 0)
	return append(out, msg...)
}
