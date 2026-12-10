// Package vault implements per-project vault keys, signed grants that hand a
// vault key to a device, and file envelopes (docs/PROTOCOL.md §5).
package vault

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"

	pcrypto "github.com/mohamed-aalabou/portal/internal/crypto"
	"github.com/mohamed-aalabou/portal/internal/devicechain"
)

const (
	grantLabel    = "portal/v1/grant"
	grantSigLabel = "portal/v1/grant-sig"
	grantSigCtx   = "grant"
	fileLabel     = "portal/v1/file"
	vaultIDBytes  = 16
)

// Grant errors. Every rejection wraps one of these.
var (
	ErrWrongRecipient = errors.New("vault: grant is addressed to another device")
	ErrUnknownGranter = errors.New("vault: granter is not an active device")
	ErrBadGrantSig    = errors.New("vault: bad grant signature")
	ErrStaleEpoch     = errors.New("vault: grant epoch is older than one already accepted")
	ErrZeroEpoch      = errors.New("vault: epochs start at 1")
)

// NewVaultID returns a fresh random vault ID.
func NewVaultID() (string, error) {
	b := make([]byte, vaultIDBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("vault: reading random id: %w", err)
	}
	return pcrypto.EncodeID(b), nil
}

// Key is one epoch of a vault's symmetric key.
type Key struct {
	VaultID string
	Epoch   uint64
	key     []byte
}

// NewKey creates a fresh key for the given vault and epoch.
func NewKey(vaultID string, epoch uint64) (*Key, error) {
	if epoch == 0 {
		return nil, ErrZeroEpoch
	}
	k, err := pcrypto.NewKey()
	if err != nil {
		return nil, err
	}
	return &Key{VaultID: vaultID, Epoch: epoch, key: k}, nil
}

// Rotate returns a fresh key for the next epoch (PROTOCOL.md §5.3).
func (k *Key) Rotate() (*Key, error) { return NewKey(k.VaultID, k.Epoch+1) }

// Grant hands a vault key to one device (PROTOCOL.md §5.1).
type Grant struct {
	VaultID     string `json:"vault_id"`
	Epoch       uint64 `json:"epoch"`
	RecipientID string `json:"recipient_id"`
	Sealed      []byte `json:"sealed"`
	GranterID   string `json:"granter_id"`
	Sig         []byte `json:"sig"`
}

func grantAAD(vaultID string, epoch uint64, recipientID string) []byte {
	return pcrypto.Enc(grantLabel, vaultID, epoch, recipientID)
}

func (g *Grant) message() []byte {
	h := sha256.Sum256(g.Sealed)
	return pcrypto.Enc(grantSigLabel, g.VaultID, g.Epoch, g.RecipientID, h[:], g.GranterID)
}

// GrantTo seals k to recipient and signs the grant as granter.
func (k *Key) GrantTo(granter *pcrypto.DeviceKeys, recipient pcrypto.DevicePublic) (Grant, error) {
	if err := recipient.Validate(); err != nil {
		return Grant{}, err
	}
	sealed, err := pcrypto.SealTo(recipient.BoxPub, k.key, grantAAD(k.VaultID, k.Epoch, recipient.ID))
	if err != nil {
		return Grant{}, err
	}
	g := Grant{
		VaultID:     k.VaultID,
		Epoch:       k.Epoch,
		RecipientID: recipient.ID,
		Sealed:      sealed,
		GranterID:   granter.ID(),
	}
	g.Sig = granter.Sign(grantSigCtx, g.message())
	return g, nil
}

// Accept opens a grant addressed to self, after checking the granter against
// the verified device chain and refusing epochs below minEpoch (the highest
// epoch already accepted for this vault, or 0 for none).
func Accept(g Grant, self *pcrypto.DeviceKeys, chain *devicechain.State, minEpoch uint64) (*Key, error) {
	if g.RecipientID != self.ID() {
		return nil, ErrWrongRecipient
	}
	if g.Epoch == 0 {
		return nil, ErrZeroEpoch
	}
	if g.Epoch < minEpoch {
		return nil, ErrStaleEpoch
	}
	granter, ok := chain.Device(g.GranterID)
	if !ok {
		return nil, ErrUnknownGranter
	}
	if !pcrypto.Verify(granter.SignPub, grantSigCtx, g.message(), g.Sig) {
		return nil, ErrBadGrantSig
	}
	raw, err := self.Open(g.Sealed, grantAAD(g.VaultID, g.Epoch, g.RecipientID))
	if err != nil {
		return nil, err
	}
	if len(raw) != pcrypto.KeySize {
		return nil, pcrypto.ErrDecrypt
	}
	return &Key{VaultID: g.VaultID, Epoch: g.Epoch, key: raw}, nil
}

func fileAAD(vaultID string, epoch uint64, path string, version uint64) []byte {
	return pcrypto.Enc(fileLabel, vaultID, epoch, path, version)
}

// SealFile encrypts one version of one file (PROTOCOL.md §5.2).
func (k *Key) SealFile(path string, version uint64, plaintext []byte) ([]byte, error) {
	return pcrypto.SealAEAD(k.key, plaintext, fileAAD(k.VaultID, k.Epoch, path, version))
}

// OpenFile decrypts a file sealed with SealFile. The path and version must
// match the ones it was sealed under.
func (k *Key) OpenFile(path string, version uint64, ciphertext []byte) ([]byte, error) {
	return pcrypto.OpenAEAD(k.key, ciphertext, fileAAD(k.VaultID, k.Epoch, path, version))
}
