// Package vault implements per-project vault keys, signed grants that hand a
// vault key to a device, and file envelopes (docs/PROTOCOL.md §5).
package vault

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/devicechain"
)

const (
	grantLabel    = "portal/v1/grant"
	grantSigLabel = "portal/v1/grant-sig"
	grantSigCtx   = "grant"
	fileLabel     = "portal/v1/file"
	payloadLabel  = "portal/v1/payload"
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

// Key is one epoch of a vault's symmetric key. The raw key never leaves the
// package; use SealFile and OpenFile.
type Key struct {
	VaultID string
	Epoch   uint64
	key     []byte
	// GrantedBy is the device whose grant this key came from ("" if it was
	// made on this machine).
	GrantedBy string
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

// Verify checks that the grant was signed by a device that is active in the
// verified chain. It does not open the grant; the relay uses it to refuse
// forged grants without being able to read them.
func (g *Grant) Verify(chains devicechain.Chains) error {
	if g.Epoch == 0 {
		return ErrZeroEpoch
	}
	chain, ok := chains.ChainOf(g.GranterID)
	if !ok {
		return ErrUnknownGranter
	}
	granter, ok := chain.Device(g.GranterID)
	if !ok {
		return ErrUnknownGranter
	}
	if !pcrypto.Verify(granter.SignPub, grantSigCtx, g.message(), g.Sig) {
		return ErrBadGrantSig
	}
	return nil
}

// Accept opens a grant addressed to self, after checking its signature
// against the verified device chain and refusing epochs below minEpoch (the
// highest epoch already accepted for this vault, or 0 for none).
//
// The granter may since have been revoked: the keys it handed out before that
// stay valid, or revoking one machine would lock out every machine it ever
// approved. Whether the granter could legitimately know this epoch's key is
// the caller's check, against when the epoch began (GranterValidFor).
func Accept(g Grant, self *pcrypto.DeviceKeys, chains devicechain.Chains, minEpoch uint64) (*Key, error) {
	if g.RecipientID != self.ID() {
		return nil, ErrWrongRecipient
	}
	if g.Epoch == 0 {
		return nil, ErrZeroEpoch
	}
	if g.Epoch < minEpoch {
		return nil, ErrStaleEpoch
	}
	chain, ok := chains.ChainOf(g.GranterID)
	if !ok {
		return nil, ErrUnknownGranter
	}
	granter, _, ok := chain.Ever(g.GranterID)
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
	return &Key{VaultID: g.VaultID, Epoch: g.Epoch, key: raw, GrantedBy: g.GranterID}, nil
}

// GranterValidFor reports whether the device that granted k was still on its
// account when k's epoch began: start returns, per account, the chain seq on
// that account's chain at which the epoch began. A device revoked before
// then never held this key, so a grant from it is a forgery, whatever relay
// served it (PROTOCOL.md §5.3, §5.7).
func (k *Key) GranterValidFor(chains devicechain.Chains, start func(account string) uint64) bool {
	if k.GrantedBy == "" {
		return true // made on this machine
	}
	chain, ok := chains.ChainOf(k.GrantedBy)
	if !ok {
		return false
	}
	_, revokedAt, ok := chain.Ever(k.GrantedBy)
	return ok && (revokedAt == 0 || revokedAt > start(chain.AccountID))
}

// GranterAccount returns the account of the device that granted k ("" if k
// was made on this machine or the granter is unknown).
func (k *Key) GranterAccount(chains devicechain.Chains) string {
	if chain, ok := chains.ChainOf(k.GrantedBy); ok && k.GrantedBy != "" {
		return chain.AccountID
	}
	return ""
}

func fileAAD(vaultID string, epoch uint64, version uint64) []byte {
	return pcrypto.Enc(fileLabel, vaultID, epoch, version)
}

// SealFile encrypts one version of one file (PROTOCOL.md §5.2). The path is
// encrypted along with the content; version is the log seq that carries it.
func (k *Key) SealFile(version uint64, path string, content []byte) ([]byte, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	return pcrypto.SealAEAD(k.key, pcrypto.Enc(payloadLabel, path, content), fileAAD(k.VaultID, k.Epoch, version))
}

// OpenFile decrypts a file sealed with SealFile at the same version.
func (k *Key) OpenFile(version uint64, ciphertext []byte) (path string, content []byte, err error) {
	pt, err := pcrypto.OpenAEAD(k.key, ciphertext, fileAAD(k.VaultID, k.Epoch, version))
	if err != nil {
		return "", nil, err
	}
	d := pcrypto.NewDecoder(pt)
	label, path, content := d.Text(), d.Text(), d.Bytes()
	if err := d.Finish(); err != nil || label != payloadLabel {
		return "", nil, pcrypto.ErrDecrypt
	}
	if err := ValidatePath(path); err != nil {
		return "", nil, err
	}
	return path, content, nil
}

// ErrInvalidPath is returned for paths that break the rules in PROTOCOL.md §5.2.
var ErrInvalidPath = errors.New("vault: invalid path")

// MaxPathLen is the longest allowed file path in bytes.
const MaxPathLen = 512

// ValidatePath enforces relative, slash-separated, traversal-free paths, so a
// decrypted path can never escape the project directory when written.
func ValidatePath(p string) error {
	if p == "" || len(p) > MaxPathLen {
		return fmt.Errorf("%w: %q: must be 1-%d bytes", ErrInvalidPath, p, MaxPathLen)
	}
	if strings.ContainsAny(p, "\x00\\") || strings.HasPrefix(p, "/") {
		return fmt.Errorf("%w: %q", ErrInvalidPath, p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: %q", ErrInvalidPath, p)
		}
	}
	return nil
}
