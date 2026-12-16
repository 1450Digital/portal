// Package relayclient talks to a Portal relay. It signs every request with
// the device key and returns the relay's answers unverified: callers verify
// chains, grants and log entries themselves before trusting them.
package relayclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/devicechain"
	"github.com/1450digital/portal/internal/relayproto"
	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

// ErrInsecureURL is returned for a plain-http relay URL on a non-loopback host.
var ErrInsecureURL = errors.New("relayclient: refusing plain http to a non-loopback relay; use https")

// APIError is a non-2xx answer from the relay.
type APIError struct {
	Status  int
	Code    string
	Message string
	Head    *uint64 // set on conflicts
}

func (e *APIError) Error() string {
	return fmt.Sprintf("relay: %d %s: %s", e.Status, e.Code, e.Message)
}

// UnreachableError means the relay could not be reached at all (network
// down, DNS, refused, TLS failure), as opposed to the relay answering with
// an error. Clients fall back to their offline cache on it.
type UnreachableError struct {
	URL string
	Err error
}

func (e *UnreachableError) Error() string {
	return fmt.Sprintf("relay %s is unreachable: %v", e.URL, e.Err)
}

func (e *UnreachableError) Unwrap() error { return e.Err }

// IsUnreachable reports whether err means the relay could not be reached.
func IsUnreachable(err error) bool {
	var u *UnreachableError
	return errors.As(err, &u)
}

// IsConflict reports whether err is a sequence conflict, and the relay's head.
func IsConflict(err error) (head uint64, ok bool) {
	var api *APIError
	if errors.As(err, &api) && api.Code == relayproto.CodeConflict && api.Head != nil {
		return *api.Head, true
	}
	return 0, false
}

// IsRemoved reports whether the relay said this device isn't active on the
// account, as opposed to refusing one request.
func IsRemoved(err error) bool { return hasCode(err, relayproto.CodeRemoved) }

// IsStale reports whether the relay refused a request for its timestamp.
// Requests are signed again once, so this means the clocks disagree.
func IsStale(err error) bool { return hasCode(err, relayproto.CodeStale) }

func hasCode(err error, code string) bool {
	var api *APIError
	return errors.As(err, &api) && api.Code == code
}

// refusal is why a relay answered 401. Relays from before 0.1.0-alpha.9
// only say so in the message.
func refusal(code, message string) string {
	if code != relayproto.CodeUnauthorized {
		return code
	}
	switch message {
	case "unknown account", "device is not active on this account":
		return relayproto.CodeRemoved
	case relayproto.ErrStale.Error():
		return relayproto.CodeStale
	case "replayed request":
		return relayproto.CodeReplayed
	}
	return code
}

// Client is bound to one device on one account.
type Client struct {
	base    *url.URL
	http    *http.Client
	dev     *pcrypto.DeviceKeys
	account string
	now     func() time.Time

	mu     sync.Mutex
	owners map[string]string // vault ID → owning account, for vaults shared with this one
	// KnownOwner, if set, says which account a vault belongs to as far as
	// this machine knows, and whether that's settled: it opened the vault,
	// or accepted an invite to it.
	KnownOwner func(vaultID string) (owner string, sure bool)
}

// SetOwner records that a vault belongs to another account (a teammate's
// project shared with this one), so requests for it go to that account's
// path. Vaults does this for every vault it lists.
func (c *Client) SetOwner(vaultID, owner string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.owners == nil {
		c.owners = map[string]string{}
	}
	if owner == "" || owner == c.account {
		delete(c.owners, vaultID)
		return
	}
	c.owners[vaultID] = owner
}

// Lists reports whether the relay listed the vault under owner.
func (c *Client) Lists(vaultID, owner string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.owners[vaultID] == owner
}

// Owner returns the account a vault belongs to.
func (c *Client) Owner(vaultID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if o := c.owners[vaultID]; o != "" {
		return o
	}
	return c.account
}

// vaultPath is the path of a vault's resource, under its owner's account.
func (c *Client) vaultPath(vaultID, format string, args ...any) string {
	return "/v1/accounts/" + url.PathEscape(c.Owner(vaultID)) + "/vaults/" + url.PathEscape(vaultID) + fmt.Sprintf(format, args...)
}

// New returns a client for the relay at baseURL.
func New(baseURL string, dev *pcrypto.DeviceKeys, account string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil {
		return nil, fmt.Errorf("relayclient: %w", err)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return nil, ErrInsecureURL
		}
	default:
		return nil, fmt.Errorf("relayclient: unsupported scheme %q", u.Scheme)
	}
	return &Client{
		base:    u,
		http:    &http.Client{Timeout: 60 * time.Second},
		dev:     dev,
		account: account,
		now:     time.Now,
	}, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Account returns the account ID the client is bound to.
func (c *Client) Account() string { return c.account }

// CreateAccount registers a new account from a self-signed genesis link and
// binds the client to it. token may be empty on open-registration relays.
func (c *Client) CreateAccount(ctx context.Context, genesis devicechain.Link, token string) (string, error) {
	h := http.Header{}
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	var out relayproto.CreateAccountResponse
	if err := c.send(ctx, http.MethodPost, "/v1/accounts", relayproto.CreateAccountRequest{Genesis: genesis}, &out, h, false); err != nil {
		return "", err
	}
	if want := devicechain.AccountIDOf(&genesis); out.AccountID != want {
		return "", fmt.Errorf("relayclient: relay returned account %q, expected %q", out.AccountID, want)
	}
	c.account = out.AccountID
	return out.AccountID, nil
}

func (c *Client) accountPath(format string, args ...any) string {
	return "/v1/accounts/" + url.PathEscape(c.account) + fmt.Sprintf(format, args...)
}

// Chain fetches the account's device chain (unverified).
func (c *Client) Chain(ctx context.Context) ([]devicechain.Link, error) {
	var out relayproto.ChainResponse
	err := c.send(ctx, http.MethodGet, c.accountPath("/chain"), nil, &out, nil, true)
	return out.Links, err
}

// AppendLink appends a signed link to the device chain.
func (c *Client) AppendLink(ctx context.Context, l devicechain.Link) error {
	return c.send(ctx, http.MethodPost, c.accountPath("/chain"), relayproto.AppendLinkRequest{Link: l}, nil, nil, true)
}

// CreateVault registers a vault ID on the relay.
func (c *Client) CreateVault(ctx context.Context, vaultID string) error {
	return c.send(ctx, http.MethodPost, c.accountPath("/vaults"), relayproto.CreateVaultRequest{VaultID: vaultID}, nil, nil, true)
}

// Vaults lists the account's vaults and their log heads.
func (c *Client) Vaults(ctx context.Context) ([]relayproto.VaultInfo, error) {
	var out relayproto.VaultsResponse
	err := c.send(ctx, http.MethodGet, c.accountPath("/vaults"), nil, &out, nil, true)
	out.Vaults = c.oneOwner(out.Vaults)
	for _, v := range out.Vaults {
		c.SetOwner(v.VaultID, v.Owner)
	}
	return out.Vaults, err
}

// oneOwner keeps one listing of each vault. Anyone can ask a relay for a
// vault with an ID they know and share it with its owner, so a listing
// never says whose a vault is once KnownOwner does, and otherwise this
// account's own comes first.
func (c *Client) oneOwner(vs []relayproto.VaultInfo) []relayproto.VaultInfo {
	owner := func(v relayproto.VaultInfo) string {
		if v.Owner == "" {
			return c.account
		}
		return v.Owner
	}
	at := map[string]int{}
	var out []relayproto.VaultInfo
	for _, v := range vs {
		known, sure := "", false
		if c.KnownOwner != nil {
			known, sure = c.KnownOwner(v.VaultID)
		}
		if sure && owner(v) != known {
			continue
		}
		i, seen := at[v.VaultID]
		switch {
		case !seen:
			at[v.VaultID] = len(out)
			out = append(out, v)
		case owner(out[i]) == c.account:
		case owner(v) == c.account || owner(v) == known:
			out[i] = v
		}
	}
	return out
}

// ChainOf fetches another account's device chain (unverified): one that
// shares a vault with this one.
func (c *Client) ChainOf(ctx context.Context, account string) ([]devicechain.Link, error) {
	var out relayproto.ChainResponse
	err := c.send(ctx, http.MethodGet, "/v1/accounts/"+url.PathEscape(account)+"/chain", nil, &out, nil, true)
	return out.Links, err
}

// SendInbox leaves sealed messages for devices of another account.
func (c *Client) SendInbox(ctx context.Context, to string, items []relayproto.InboxItem) error {
	return c.send(ctx, http.MethodPost, "/v1/accounts/"+url.PathEscape(to)+"/inbox", relayproto.InboxMessage{Items: items}, nil, nil, true)
}

// Inbox lists the messages waiting for this device.
func (c *Client) Inbox(ctx context.Context) ([]relayproto.InboxItem, error) {
	var out relayproto.InboxMessage
	err := c.send(ctx, http.MethodGet, c.accountPath("/inbox"), nil, &out, nil, true)
	return out.Items, err
}

// DeleteInbox removes a message this device has handled.
func (c *Client) DeleteInbox(ctx context.Context, id int64) error {
	return c.send(ctx, http.MethodDelete, c.accountPath("/inbox/%d", id), nil, nil, nil, true)
}

// CreateTicket asks the relay for a one-time invite ticket: it lets the one
// teammate who gets it create an account here (PROTOCOL.md §8.3).
func (c *Client) CreateTicket(ctx context.Context) (string, error) {
	var out relayproto.TicketResponse
	err := c.send(ctx, http.MethodPost, c.accountPath("/tickets"), struct{}{}, &out, nil, true)
	return out.Ticket, err
}

// SetMembers sets which other accounts may use one of this account's vaults.
func (c *Client) SetMembers(ctx context.Context, vaultID string, accounts, admins []string) error {
	if accounts == nil {
		accounts = []string{}
	}
	return c.send(ctx, http.MethodPut, c.vaultPath(vaultID, "/members"), relayproto.MembersMessage{Accounts: accounts, Admins: admins}, nil, nil, true)
}

// Members lists the other accounts that may use a vault, as the relay has it.
func (c *Client) Members(ctx context.Context, vaultID string) ([]string, error) {
	var out relayproto.MembersMessage
	err := c.send(ctx, http.MethodGet, c.vaultPath(vaultID, "/members"), nil, &out, nil, true)
	return out.Accounts, err
}

// MemberList is Members with the admins among them.
func (c *Client) MemberList(ctx context.Context, vaultID string) (accounts, admins []string, err error) {
	var out relayproto.MembersMessage
	err = c.send(ctx, http.MethodGet, c.vaultPath(vaultID, "/members"), nil, &out, nil, true)
	return out.Accounts, out.Admins, err
}

// PutGrants uploads signed grants for a vault.
func (c *Client) PutGrants(ctx context.Context, vaultID string, grants []vault.Grant) error {
	for batch := range slices.Chunk(grants, relayproto.MaxGrantsPerPut) {
		if err := c.send(ctx, http.MethodPut, c.vaultPath(vaultID, "/grants"),
			relayproto.GrantsMessage{Grants: batch}, nil, nil, true); err != nil {
			return err
		}
	}
	return nil
}

// Grants fetches the grants addressed to this device for a vault (unverified).
func (c *Client) Grants(ctx context.Context, vaultID string) ([]vault.Grant, error) {
	var out relayproto.GrantsMessage
	err := c.send(ctx, http.MethodGet, c.vaultPath(vaultID, "/grants"), nil, &out, nil, true)
	return out.Grants, err
}

// Append appends a signed entry. On a sequence conflict the error satisfies
// IsConflict: pull, merge, re-seal at the new seq and try again.
func (c *Client) Append(ctx context.Context, e vaultlog.Entry) error {
	return c.send(ctx, http.MethodPost, c.vaultPath(e.VaultID, "/log"),
		relayproto.AppendEntryRequest{Entry: e}, nil, nil, true)
}

// Log fetches up to limit entries with seq > after (unverified). limit 0
// means the relay's default.
func (c *Client) Log(ctx context.Context, vaultID string, after uint64, limit int) ([]vaultlog.Entry, error) {
	q := url.Values{"after": {strconv.FormatUint(after, 10)}}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out relayproto.LogResponse
	err := c.send(ctx, http.MethodGet, c.vaultPath(vaultID, "/log")+"?"+q.Encode(), nil, &out, nil, true)
	return out.Entries, err
}

// Subscribe opens the events socket. Events are hints to pull; the channel
// closes when the connection ends, after which callers should resync and
// subscribe again.
func (c *Client) Subscribe(ctx context.Context) (<-chan relayproto.Event, error) {
	path := c.accountPath("/events")
	h := http.Header{}
	relayproto.Sign(h, c.dev, c.account, http.MethodGet, path, nil, c.now(), relayproto.NewNonce())
	ws := *c.base
	ws.Scheme = map[string]string{"https": "wss", "http": "ws"}[c.base.Scheme]
	conn, resp, err := websocket.Dial(ctx, ws.String()+path, &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		if resp != nil && resp.StatusCode >= 400 {
			return nil, &APIError{Status: resp.StatusCode, Code: relayproto.CodeUnauthorized, Message: err.Error()}
		}
		return nil, fmt.Errorf("relayclient: subscribing: %w", err)
	}
	conn.SetReadLimit(64 << 10)
	out := make(chan relayproto.Event, 16)
	go func() {
		defer close(out)
		defer conn.CloseNow()
		for {
			_, b, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var ev relayproto.Event
			if json.Unmarshal(b, &ev) != nil {
				continue
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

func (c *Client) send(ctx context.Context, method, path string, in, out any, extra http.Header, sign bool) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return fmt.Errorf("relayclient: %w", err)
		}
	}
	err := c.sendOnce(ctx, method, path, body, out, extra, sign)
	// A request can reach the relay long after it was signed (the machine
	// slept in between), and a read twice (net/http repeats one when a kept
	// connection breaks). Neither says anything about this device, so sign a
	// new one. A refused late request did nothing; a repeated write may have
	// been done, so that one isn't sent again.
	if sign && (IsStale(err) || method == http.MethodGet && hasCode(err, relayproto.CodeReplayed)) {
		err = c.sendOnce(ctx, method, path, body, out, extra, sign)
	}
	return err
}

func (c *Client) sendOnce(ctx context.Context, method, path string, body []byte, out any, extra http.Header, sign bool) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base.String()+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("relayclient: %w", err)
	}
	for k, v := range extra {
		req.Header[k] = v
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if sign {
		relayproto.Sign(req.Header, c.dev, c.account, method, path, body, c.now(), relayproto.NewNonce())
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &UnreachableError{URL: c.base.String(), Err: err}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, relayproto.MaxBody+1))
	if err != nil {
		return fmt.Errorf("relayclient: reading response: %w", err)
	}
	if resp.StatusCode >= 300 {
		var e relayproto.Error
		if json.Unmarshal(data, &e) != nil || e.Code == "" {
			e = relayproto.Error{Code: "http", Message: strings.TrimSpace(string(data))}
		}
		if resp.StatusCode == http.StatusUnauthorized {
			e.Code = refusal(e.Code, e.Message)
		}
		return &APIError{Status: resp.StatusCode, Code: e.Code, Message: e.Message, Head: e.Head}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("relayclient: decoding response: %w", err)
		}
	}
	return nil
}

// PutReceipt publishes this device's head receipt for a vault.
func (c *Client) PutReceipt(ctx context.Context, r vaultlog.Receipt) error {
	return c.send(ctx, http.MethodPut, c.vaultPath(r.VaultID, "/receipts"), r, nil, nil, true)
}

// Receipts lists every device's latest head receipt for a vault.
func (c *Client) Receipts(ctx context.Context, vaultID string) ([]vaultlog.Receipt, error) {
	var out relayproto.ReceiptsMessage
	err := c.send(ctx, http.MethodGet, c.vaultPath(vaultID, "/receipts"), nil, &out, nil, true)
	return out.Receipts, err
}

// --- pairing mailbox (PROTOCOL.md §8.2): unauthenticated, token per side ---

// PairingClaim is what the approver learns when it claims a pairing.
type PairingClaim struct {
	Session []byte `json:"session"`
	A1      []byte `json:"a1"`
	Token   string `json:"token"`
	PeerIP  string `json:"peer_ip"`
}

// OpenPairing registers a pairing session and returns its nameplate and the
// joiner's token.
func (c *Client) OpenPairing(ctx context.Context, session, a1 []byte) (int, string, error) {
	var out struct {
		Nameplate int    `json:"nameplate"`
		Token     string `json:"token"`
	}
	err := c.send(ctx, http.MethodPost, "/v1/pairings", map[string][]byte{"session": session, "a1": a1}, &out, nil, false)
	return out.Nameplate, out.Token, err
}

// ClaimPairing takes the approver side of a pairing.
func (c *Client) ClaimPairing(ctx context.Context, nameplate int) (PairingClaim, error) {
	var out PairingClaim
	err := c.send(ctx, http.MethodPost, fmt.Sprintf("/v1/pairings/%d/claim", nameplate), nil, &out, nil, false)
	return out, err
}

// PutPairing writes one slot.
func (c *Client) PutPairing(ctx context.Context, nameplate int, slot, token string, data []byte) error {
	h := http.Header{relayproto.HeaderPairingToken: {token}}
	return c.send(ctx, http.MethodPut, fmt.Sprintf("/v1/pairings/%d/%s", nameplate, slot), map[string][]byte{"data": data}, nil, h, false)
}

// AwaitPairing long-polls a slot until it is written or ctx ends.
func (c *Client) AwaitPairing(ctx context.Context, nameplate int, slot, token string) ([]byte, error) {
	h := http.Header{relayproto.HeaderPairingToken: {token}}
	for {
		var out struct {
			Data []byte `json:"data"`
		}
		err := c.send(ctx, http.MethodGet, fmt.Sprintf("/v1/pairings/%d/%s?wait=25", nameplate, slot), nil, &out, h, false)
		if err != nil {
			return nil, err
		}
		if out.Data != nil {
			return out.Data, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}
