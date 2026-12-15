package vaultlog

import (
	"errors"
	"time"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/devicechain"
)

const (
	receiptSigCtx        = "portal/v1/receipt"
	receiptVersionSigCtx = "portal/v1/receipt-version"
)

// ErrReceipt marks a head receipt that does not verify.
var ErrReceipt = errors.New("vaultlog: bad head receipt")

// Receipt is a device's signed statement "I have verified this vault's log
// up to Seq, and entry Seq hashes to Hash" (PROTOCOL.md §5.6). Devices
// publish them through the relay and check each other's: a relay that shows
// two devices different logs, or holds entries back from one, gets caught
// by the next device that compares.
type Receipt struct {
	VaultID  string `json:"vault_id"`
	DeviceID string `json:"device_id"`
	Seq      uint64 `json:"seq"`
	Hash     []byte `json:"hash"`
	IssuedAt int64  `json:"issued_at"`
	Sig      []byte `json:"sig"`
	// Version is the Portal version the device runs, signed apart
	// (VersionSig) so that older clients still verify the receipt itself.
	// Devices before 0.1.0-alpha.7 leave it out.
	Version    string `json:"version,omitempty"`
	VersionSig []byte `json:"version_sig,omitempty"`
}

func (r *Receipt) versionBody() []byte {
	return pcrypto.Enc(receiptVersionSigCtx, r.VaultID, r.DeviceID, r.Seq, uint64(r.IssuedAt), r.Version)
}

// SignVersion adds the version dev runs to a receipt dev signed.
func (r *Receipt) SignVersion(dev *pcrypto.DeviceKeys, version string) {
	r.Version = version
	r.VersionSig = dev.Sign(receiptVersionSigCtx, r.versionBody())
}

// VerifiedVersion is the version a receipt reports, "" if it reports none
// or its signature doesn't verify. Call it on a receipt VerifyReceipt took.
func (r *Receipt) VerifiedVersion(chains devicechain.Chains) string {
	if r.Version == "" {
		return ""
	}
	chain, ok := chains.ChainOf(r.DeviceID)
	if !ok {
		return ""
	}
	d, ok := chain.Device(r.DeviceID)
	if !ok || !pcrypto.Verify(d.SignPub, receiptVersionSigCtx, r.versionBody(), r.VersionSig) {
		return ""
	}
	return r.Version
}

// Body is the signed encoding.
func (r *Receipt) Body() []byte {
	return pcrypto.Enc(receiptSigCtx, r.VaultID, r.DeviceID, r.Seq, r.Hash, uint64(r.IssuedAt))
}

// SignReceipt states that dev has verified vaultID up to head.
func SignReceipt(dev *pcrypto.DeviceKeys, vaultID string, head Head, now time.Time) Receipt {
	r := Receipt{VaultID: vaultID, DeviceID: dev.ID(), Seq: head.Seq, Hash: head.Hash, IssuedAt: now.Unix()}
	r.Sig = dev.Sign(receiptSigCtx, r.Body())
	return r
}

// VerifyReceipt checks the signature against an active device on the chain.
func VerifyReceipt(r *Receipt, vaultID string, chains devicechain.Chains) error {
	if r.VaultID != vaultID || len(r.Hash) != 32 {
		return ErrReceipt
	}
	chain, ok := chains.ChainOf(r.DeviceID)
	if !ok {
		return ErrReceipt
	}
	d, ok := chain.Device(r.DeviceID)
	if !ok || !pcrypto.Verify(d.SignPub, receiptSigCtx, r.Body(), r.Sig) {
		return ErrReceipt
	}
	return nil
}
