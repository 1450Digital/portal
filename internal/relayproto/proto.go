// Package relayproto is the relay wire protocol shared by the relay and its
// clients: request signing (PROTOCOL.md §7.1) and JSON message types (§7.2).
package relayproto

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/devicechain"
	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

// Request headers.
const (
	HeaderAccount   = "Portal-Account"
	HeaderDevice    = "Portal-Device"
	HeaderTimestamp = "Portal-Timestamp"
	HeaderNonce     = "Portal-Nonce"
	HeaderSignature = "Portal-Signature"
	// HeaderPairingToken authorises one side of a pairing session.
	HeaderPairingToken = "Portal-Pairing-Token"

	requestLabel  = "portal/v1/request"
	requestSigCtx = "request"
	nonceBytes    = 16

	// MaxSkew is how far a request timestamp may be from the relay's clock.
	MaxSkew = 5 * time.Minute
	// MaxBody is the largest request body the relay reads.
	MaxBody = 8 << 20
)

// Errors from VerifyRequest.
var (
	ErrMissingAuth = errors.New("relayproto: missing authentication headers")
	ErrStale       = errors.New("relayproto: request timestamp outside the allowed window")
	ErrBadRequest  = errors.New("relayproto: bad request signature")
)

func requestMessage(method, requestURI string, ts int64, nonce string, body []byte, account, device string) []byte {
	h := sha256.Sum256(body)
	return pcrypto.Enc(requestLabel, method, requestURI, uint64(ts), nonce, h[:], account, device)
}

// NewNonce returns a fresh request nonce.
func NewNonce() string {
	b := make([]byte, nonceBytes)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("relayproto: reading random nonce: %v", err))
	}
	return pcrypto.EncodeID(b)
}

// Sign sets the authentication headers on h for a request.
func Sign(h http.Header, dev *pcrypto.DeviceKeys, account, method, requestURI string, body []byte, now time.Time, nonce string) {
	ts := now.Unix()
	sig := dev.Sign(requestSigCtx, requestMessage(method, requestURI, ts, nonce, body, account, dev.ID()))
	h.Set(HeaderAccount, account)
	h.Set(HeaderDevice, dev.ID())
	h.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	h.Set(HeaderNonce, nonce)
	h.Set(HeaderSignature, base64.StdEncoding.EncodeToString(sig))
}

// Claims are the unverified identity headers of a request.
type Claims struct {
	Account, Device, Nonce string
	Timestamp              int64
	sig                    []byte
}

// ParseClaims reads the authentication headers without verifying them.
func ParseClaims(h http.Header) (Claims, error) {
	c := Claims{Account: h.Get(HeaderAccount), Device: h.Get(HeaderDevice), Nonce: h.Get(HeaderNonce)}
	ts, err := strconv.ParseInt(h.Get(HeaderTimestamp), 10, 64)
	if c.Account == "" || c.Device == "" || c.Nonce == "" || len(c.Nonce) > 64 || err != nil {
		return Claims{}, ErrMissingAuth
	}
	c.Timestamp = ts
	if c.sig, err = base64.StdEncoding.DecodeString(h.Get(HeaderSignature)); err != nil {
		return Claims{}, ErrMissingAuth
	}
	return c, nil
}

// Verify checks the timestamp window and signature against the device's
// public key. The caller is responsible for the nonce replay check and for
// confirming the device is active in the account's chain.
func (c Claims) Verify(signPub []byte, method, requestURI string, body []byte, now time.Time) error {
	d := now.Sub(time.Unix(c.Timestamp, 0))
	if d > MaxSkew || d < -MaxSkew {
		return ErrStale
	}
	if !pcrypto.Verify(signPub, requestSigCtx, requestMessage(method, requestURI, c.Timestamp, c.Nonce, body, c.Account, c.Device), c.sig) {
		return ErrBadRequest
	}
	return nil
}

// Error codes (PROTOCOL.md §7.2).
const (
	CodeUnauthorized = "unauthorized"
	// Refusals (401) that say why. Relays from before 0.1.0-alpha.9 answer
	// "unauthorized" to all of them.
	CodeRemoved   = "removed"  // the device isn't active on the account
	CodeStale     = "stale"    // the timestamp is outside the window
	CodeReplayed  = "replayed" // the nonce was seen before
	CodeForbidden = "forbidden"
	CodeNotFound  = "not_found"
	CodeConflict  = "conflict"
	CodeInvalid   = "invalid"
	CodeTooLarge  = "too_large"
)

// Error is the JSON error body. Head is set on conflicts.
type Error struct {
	Code    string  `json:"error"`
	Message string  `json:"message"`
	Head    *uint64 `json:"head,omitempty"`
}

// Messages.
type (
	CreateAccountRequest struct {
		Genesis devicechain.Link `json:"genesis"`
	}
	CreateAccountResponse struct {
		AccountID string `json:"account_id"`
	}
	ChainResponse struct {
		Links []devicechain.Link `json:"links"`
	}
	AppendLinkRequest struct {
		Link devicechain.Link `json:"link"`
	}
	CreateVaultRequest struct {
		VaultID string `json:"vault_id"`
	}
	VaultInfo struct {
		VaultID string `json:"vault_id"`
		Head    uint64 `json:"head"`
		// Owner is the account the vault belongs to, when it is another
		// account's vault shared with the caller's (PROTOCOL.md §5.7).
		Owner string `json:"owner,omitempty"`
	}
	// MembersMessage lists the other accounts that may use a vault.
	// InboxItem is one sealed message for one device (PROTOCOL.md §8.4).
	InboxItem struct {
		ID     int64  `json:"id,omitempty"`
		Device string `json:"device_id,omitempty"` // recipient device, when sending
		From   string `json:"from,omitempty"`      // sender account, as the relay saw it
		Data   []byte `json:"data"`
	}
	InboxMessage struct {
		Items []InboxItem `json:"items"`
	}

	// TicketResponse carries a one-time invite ticket: the Bearer token
	// that lets one new account register (PROTOCOL.md §8.3).
	TicketResponse struct {
		Ticket string `json:"ticket"`
	}

	MembersMessage struct {
		Accounts []string `json:"accounts"`
		// Admins are the members who may also change this list (not its
		// admins) and the vault's key (PROTOCOL.md §5.7).
		Admins []string `json:"admins,omitempty"`
	}
	VaultsResponse struct {
		Vaults []VaultInfo `json:"vaults"`
	}
	GrantsMessage struct {
		Grants []vault.Grant `json:"grants"`
	}
	ReceiptsMessage struct {
		Receipts []vaultlog.Receipt `json:"receipts"`
	}
	AppendEntryRequest struct {
		Entry vaultlog.Entry `json:"entry"`
	}
	AppendResponse struct {
		Seq uint64 `json:"seq"`
	}
	LogResponse struct {
		Entries []vaultlog.Entry `json:"entries"`
	}
	// Event is pushed over the events WebSocket. It is a hint to pull.
	Event struct {
		Type    string `json:"type"` // "chain" or "log"
		VaultID string `json:"vault_id,omitempty"`
		Seq     uint64 `json:"seq"`
		// Account is set on a chain event for another account's chain (a
		// teammate's), and on a log event for a vault another account owns.
		Account string `json:"account,omitempty"`
	}
)

// Limits on list endpoints.
const (
	DefaultLogLimit = 100
	MaxLogLimit     = 500
	MaxGrantsPerPut = 256
)

// TicketPrefix marks an invite ticket, so the relay tells it from the
// operator's registration token.
const TicketPrefix = "inv_"

// TicketTTL is how long an invite ticket stays valid.
const TicketTTL = time.Hour

// Inbox limits: messages waiting per account, bytes per message, and how
// long one waits.
const (
	MaxInbox      = 200
	MaxInboxBytes = 16 << 10
	InboxTTL      = 7 * 24 * time.Hour
)
