// Package relay is Portal's relay server (docs/PROTOCOL.md §7): a verifying
// store for device chains, vault grants and vault logs, plus push hints over
// WebSocket. It only ever handles ciphertext and public keys.
package relay

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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

// Config controls who may create accounts.
type Config struct {
	// RegistrationToken, if set, must be presented as a Bearer token to
	// create an account.
	RegistrationToken string
	// OpenRegistration lets anyone create an account. For dev and private
	// networks only.
	OpenRegistration bool
	// TrustProxy takes a client's address from X-Forwarded-For. Only for a
	// relay that nothing but its reverse proxy can reach: anyone else could
	// claim any address.
	TrustProxy bool
	Logger     *slog.Logger
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Server is the relay HTTP handler.
type Server struct {
	store  Store
	cfg    Config
	hub    *hub
	nonces *nonceCache
	pairs  *pairings
	log    *slog.Logger
	mux    *http.ServeMux

	proxied sync.Once // warned about a proxy that isn't trusted
}

// NewServer returns a relay serving from store.
func NewServer(store Store, cfg Config) *Server {
	s := &Server{store: store, cfg: cfg, hub: newHub(), nonces: newNonceCache(), pairs: newPairings(), log: cfg.Logger}
	if s.log == nil {
		s.log = slog.Default()
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", s.healthz)
	m.HandleFunc("POST /v1/accounts", s.createAccount)
	m.HandleFunc("GET /v1/accounts/{account}/chain", s.authenticated(s.getChain))
	m.HandleFunc("POST /v1/accounts/{account}/chain", s.authenticated(s.appendLink))
	m.HandleFunc("GET /v1/accounts/{account}/vaults", s.authenticated(s.listVaults))
	m.HandleFunc("POST /v1/accounts/{account}/vaults", s.authenticated(s.createVault))
	m.HandleFunc("PUT /v1/accounts/{account}/vaults/{vault}/grants", s.authenticated(s.putGrants))
	m.HandleFunc("GET /v1/accounts/{account}/vaults/{vault}/grants", s.authenticated(s.getGrants))
	m.HandleFunc("POST /v1/accounts/{account}/vaults/{vault}/log", s.authenticated(s.appendEntry))
	m.HandleFunc("GET /v1/accounts/{account}/vaults/{vault}/log", s.authenticated(s.getLog))
	m.HandleFunc("PUT /v1/accounts/{account}/vaults/{vault}/receipts", s.authenticated(s.putReceipt))
	m.HandleFunc("GET /v1/accounts/{account}/vaults/{vault}/receipts", s.authenticated(s.getReceipts))
	m.HandleFunc("PUT /v1/accounts/{account}/vaults/{vault}/members", s.authenticated(s.putMembers))
	m.HandleFunc("GET /v1/accounts/{account}/vaults/{vault}/members", s.authenticated(s.getMembers))
	m.HandleFunc("GET /v1/accounts/{account}/events", s.authenticated(s.events))
	m.HandleFunc("POST /v1/accounts/{account}/tickets", s.authenticated(s.createTicket))
	m.HandleFunc("POST /v1/accounts/{account}/inbox", s.authenticated(s.putInbox))
	m.HandleFunc("GET /v1/accounts/{account}/inbox", s.authenticated(s.getInbox))
	m.HandleFunc("DELETE /v1/accounts/{account}/inbox/{id}", s.authenticated(s.deleteInbox))
	m.HandleFunc("POST /v1/pairings", s.openPairing)
	m.HandleFunc("POST /v1/pairings/{nameplate}/claim", s.claimPairing)
	m.HandleFunc("PUT /v1/pairings/{nameplate}/{slot}", s.putPairingSlot)
	m.HandleFunc("GET /v1/pairings/{nameplate}/{slot}", s.getPairingSlot)
	s.mux = m
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) now() time.Time {
	if s.cfg.Now != nil {
		return s.cfg.Now()
	}
	return time.Now()
}

// --- accounts and chain ----------------------------------------------------

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request) {
	// An invite ticket (PROTOCOL.md §8.3) admits the one account it was
	// issued for; otherwise registration needs the operator's token.
	ticket, isTicket := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "+relayproto.TicketPrefix)
	if !isTicket && !s.registrationAllowed(r) {
		writeError(w, http.StatusUnauthorized, relayproto.CodeUnauthorized, "registration requires a valid registration token")
		return
	}
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var req relayproto.CreateAccountRequest
	if !decode(w, body, &req) {
		return
	}
	account := devicechain.AccountIDOf(&req.Genesis)
	if _, err := devicechain.Verify([]devicechain.Link{req.Genesis}, account); err != nil {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, err.Error())
		return
	}
	raw, _ := json.Marshal(req.Genesis)
	create := func() error { return s.store.CreateAccount(r.Context(), account, raw) }
	if isTicket {
		sum := sha256.Sum256([]byte(ticket))
		create = func() error { return s.store.CreateAccountWithTicket(r.Context(), account, raw, sum[:], s.now()) }
	}
	switch err := create(); {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusUnauthorized, relayproto.CodeUnauthorized, "this invite was already used or has expired: ask for a new one")
		return
	case errors.Is(err, ErrExists):
		writeError(w, http.StatusConflict, relayproto.CodeConflict, "account already exists")
		return
	case err != nil:
		s.internal(w, err)
		return
	}
	s.log.Info("account created", "account", account)
	writeJSON(w, http.StatusCreated, relayproto.CreateAccountResponse{AccountID: account})
}

// putInbox stores sealed messages for another account's devices: access
// requests and their answers (PROTOCOL.md §8.4). Only an account that
// shares a vault with the recipient may send, so strangers can't fill it.
func (s *Server) putInbox(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	to := r.PathValue("account")
	peers, err := s.store.Peers(r.Context(), c.account)
	if err != nil {
		s.internal(w, err)
		return
	}
	if to == c.account || !slices.Contains(peers, to) {
		writeError(w, http.StatusNotFound, relayproto.CodeNotFound, "no such account")
		return
	}
	var req relayproto.InboxMessage
	if !decode(w, c.body, &req) {
		return
	}
	if len(req.Items) == 0 || len(req.Items) > relayproto.MaxGrantsPerPut {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "send 1 or more messages")
		return
	}
	for _, it := range req.Items {
		if it.Device == "" || len(it.Data) == 0 || len(it.Data) > relayproto.MaxInboxBytes {
			writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "each message needs a device and at most 16 KiB of data")
			return
		}
	}
	switch err := s.store.PutInbox(r.Context(), c.account, to, req.Items, s.now()); {
	case errors.Is(err, ErrLimit):
		writeError(w, http.StatusTooManyRequests, relayproto.CodeForbidden, "their inbox is full")
		return
	case err != nil:
		s.internal(w, err)
		return
	}
	s.hub.publish(to, relayproto.Event{Type: "inbox", Account: c.account})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getInbox(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	if !s.mine(w, r) {
		return
	}
	items, err := s.store.Inbox(r.Context(), c.account, c.device, s.now())
	if err != nil {
		s.internal(w, err)
		return
	}
	if items == nil {
		items = []relayproto.InboxItem{}
	}
	writeJSON(w, http.StatusOK, relayproto.InboxMessage{Items: items})
}

func (s *Server) deleteInbox(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	if !s.mine(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "bad id")
		return
	}
	if err := s.store.DeleteInbox(r.Context(), c.account, c.device, id); err != nil {
		s.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// createTicket issues a one-time ticket that lets a teammate create an
// account here: it travels inside an invite, sealed with the invite code.
func (s *Server) createTicket(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	if !s.mine(w, r) {
		return
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		s.internal(w, err)
		return
	}
	ticket := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(ticket))
	switch err := s.store.CreateTicket(r.Context(), c.account, sum[:], s.now().Add(relayproto.TicketTTL)); {
	case errors.Is(err, ErrLimit):
		writeError(w, http.StatusTooManyRequests, relayproto.CodeForbidden, "too many open invites: wait for them to expire")
		return
	case err != nil:
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, relayproto.TicketResponse{Ticket: relayproto.TicketPrefix + ticket})
}

func (s *Server) registrationAllowed(r *http.Request) bool {
	if s.cfg.OpenRegistration {
		return true
	}
	if s.cfg.RegistrationToken == "" {
		return false
	}
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.RegistrationToken)) == 1
}

// mine writes 403 unless the path's {account} is the caller's.
func (s *Server) mine(w http.ResponseWriter, r *http.Request) bool {
	if r.PathValue("account") != callerFrom(r.Context()).account {
		writeError(w, http.StatusForbidden, relayproto.CodeForbidden, "request is signed for another account")
		return false
	}
	return true
}

// getChain serves the caller's own chain, or the chain of an account that
// shares a vault with it: a teammate's machines sign entries in shared
// vaults, so the caller must verify them (PROTOCOL.md §5.7).
func (s *Server) getChain(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	account := r.PathValue("account")
	if account != c.account {
		peers, err := s.store.Peers(r.Context(), c.account)
		if err != nil {
			s.internal(w, err)
			return
		}
		if !slices.Contains(peers, account) {
			writeError(w, http.StatusForbidden, relayproto.CodeForbidden, "that account shares no vault with yours")
			return
		}
	}
	_, links, err := s.loadChain(r.Context(), account)
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, relayproto.ChainResponse{Links: links})
}

func (s *Server) appendLink(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	if !s.mine(w, r) {
		return
	}
	var req relayproto.AppendLinkRequest
	if !decode(w, c.body, &req) {
		return
	}
	_, links, err := s.loadChain(r.Context(), c.account)
	if err != nil {
		s.internal(w, err)
		return
	}
	head := uint64(len(links) - 1)
	if req.Link.Seq != head+1 {
		writeConflict(w, head)
		return
	}
	next, err := devicechain.Verify(append(links, req.Link), c.account)
	if err != nil {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, err.Error())
		return
	}
	raw, _ := json.Marshal(req.Link)
	switch err := s.store.AppendLink(r.Context(), c.account, req.Link.Seq, raw); {
	case errors.Is(err, ErrConflict):
		writeConflict(w, head+1)
		return
	case err != nil:
		s.internal(w, err)
		return
	}
	s.log.Info("chain appended", "account", c.account, "seq", req.Link.Seq, "op", req.Link.Op)
	s.hub.dropDevices(c.account, func(d string) bool { _, ok := next.Device(d); return ok })
	s.hub.publish(c.account, relayproto.Event{Type: "chain", Seq: req.Link.Seq})
	if peers, err := s.store.Peers(r.Context(), c.account); err == nil {
		for _, p := range peers {
			s.hub.publish(p, relayproto.Event{Type: "chain", Seq: req.Link.Seq, Account: c.account})
		}
	}
	writeJSON(w, http.StatusCreated, relayproto.AppendResponse{Seq: req.Link.Seq})
}

// --- vaults and grants -----------------------------------------------------

func (s *Server) listVaults(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	if !s.mine(w, r) {
		return
	}
	vs, err := s.store.Vaults(r.Context(), c.account)
	if err != nil {
		s.internal(w, err)
		return
	}
	shared, err := s.store.Shared(r.Context(), c.account)
	if err != nil {
		s.internal(w, err)
		return
	}
	out := relayproto.VaultsResponse{Vaults: make([]relayproto.VaultInfo, 0, len(vs)+len(shared))}
	for _, v := range append(vs, shared...) {
		out.Vaults = append(out.Vaults, relayproto.VaultInfo{VaultID: v.VaultID, Head: v.Head, Owner: v.Owner})
	}
	writeJSON(w, http.StatusOK, out)
}

func validVaultID(id string) bool {
	b, err := pcrypto.DecodeID(id)
	return err == nil && len(b) == 16 && pcrypto.EncodeID(b) == id
}

func (s *Server) createVault(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	if !s.mine(w, r) {
		return
	}
	var req relayproto.CreateVaultRequest
	if !decode(w, c.body, &req) {
		return
	}
	if !validVaultID(req.VaultID) {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "vault_id must be 16 random bytes in base32")
		return
	}
	// IDs are random, so one another account has was copied from it.
	if taken, err := s.store.VaultTaken(r.Context(), c.account, req.VaultID); err != nil {
		s.internal(w, err)
		return
	} else if taken {
		writeError(w, http.StatusConflict, relayproto.CodeConflict, "vault already exists")
		return
	}
	switch err := s.store.CreateVault(r.Context(), c.account, req.VaultID); {
	case errors.Is(err, ErrExists):
		writeError(w, http.StatusConflict, relayproto.CodeConflict, "vault already exists")
		return
	case err != nil:
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, req)
}

// sharedVault is a vault as a request reaches it: its owner, and the
// accounts whose devices may use it.
type sharedVault struct {
	id      string
	owner   string
	members []string // other accounts
	admins  []string // members who also run the team
}

// runs reports whether account may change the vault's members and key.
func (sv *sharedVault) runs(account string) bool {
	return account == sv.owner || slices.Contains(sv.admins, account)
}

// requireVault resolves {account}/{vault}: the vault must exist, and the
// caller's account must own it or be one of its members. Otherwise 404, so
// the relay doesn't say which vaults exist.
func (s *Server) requireVault(w http.ResponseWriter, r *http.Request) (*sharedVault, bool) {
	c := callerFrom(r.Context())
	sv := &sharedVault{id: r.PathValue("vault"), owner: r.PathValue("account")}
	ok, err := s.store.VaultExists(r.Context(), sv.owner, sv.id)
	if err == nil && ok {
		sv.members, err = s.store.Members(r.Context(), sv.owner, sv.id)
	}
	if err == nil && ok {
		sv.admins, err = s.store.Admins(r.Context(), sv.owner, sv.id)
	}
	if err != nil {
		s.internal(w, err)
		return nil, false
	}
	if !ok || (c.account != sv.owner && !slices.Contains(sv.members, c.account)) {
		writeError(w, http.StatusNotFound, relayproto.CodeNotFound, "no such vault")
		return nil, false
	}
	return sv, true
}

// chains loads the verified chains of every account that may use the vault.
func (s *Server) chains(ctx context.Context, sv *sharedVault) (devicechain.Set, error) {
	var out devicechain.Set
	for _, a := range append([]string{sv.owner}, sv.members...) {
		st, _, err := s.loadChain(ctx, a)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// publish tells every account that uses the vault about a new entry.
func (s *Server) publishLog(sv *sharedVault, seq uint64) {
	s.hub.publish(sv.owner, relayproto.Event{Type: "log", VaultID: sv.id, Seq: seq})
	for _, m := range sv.members {
		s.hub.publish(m, relayproto.Event{Type: "log", VaultID: sv.id, Seq: seq, Account: sv.owner})
	}
}

// putMembers sets which other accounts may use the vault. Only the owner's
// devices may: the relay can't read the vault's signed member list, so this
// is access to ciphertext only. Clients decide whose entries count.
func (s *Server) putMembers(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	sv, ok := s.requireVault(w, r)
	if !ok {
		return
	}
	if !sv.runs(c.account) {
		writeError(w, http.StatusForbidden, relayproto.CodeForbidden, "only the owner and admins change who is in a vault")
		return
	}
	var req relayproto.MembersMessage
	if !decode(w, c.body, &req) {
		return
	}
	if len(req.Accounts) > relayproto.MaxGrantsPerPut || slices.Contains(req.Accounts, sv.owner) {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "members are other accounts")
		return
	}
	admins := slices.Sorted(slices.Values(req.Admins))
	for _, a := range admins {
		if !slices.Contains(req.Accounts, a) {
			writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "admins are members")
			return
		}
	}
	if c.account != sv.owner && !slices.Equal(admins, sv.admins) {
		writeError(w, http.StatusForbidden, relayproto.CodeForbidden, "only the owner makes or unmakes admins")
		return
	}
	switch err := s.store.SetMembers(r.Context(), sv.owner, sv.id, req.Accounts, admins); {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "no such account")
		return
	case err != nil:
		s.internal(w, err)
		return
	}
	// Former and new members alike: refresh.
	for _, a := range append(sv.members, req.Accounts...) {
		s.hub.publish(a, relayproto.Event{Type: "log", VaultID: sv.id, Account: sv.owner})
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getMembers(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.requireVault(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, relayproto.MembersMessage{Accounts: append([]string{}, sv.members...), Admins: sv.admins})
}

func (s *Server) putGrants(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	sv, ok := s.requireVault(w, r)
	if !ok {
		return
	}
	v := sv.id
	chains, err := s.chains(r.Context(), sv)
	if err != nil {
		s.internal(w, err)
		return
	}
	var req relayproto.GrantsMessage
	if !decode(w, c.body, &req) {
		return
	}
	if len(req.Grants) == 0 || len(req.Grants) > relayproto.MaxGrantsPerPut {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, fmt.Sprintf("send 1-%d grants", relayproto.MaxGrantsPerPut))
		return
	}
	for i := range req.Grants {
		g := &req.Grants[i]
		if g.VaultID != v {
			writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "grant is for another vault")
			return
		}
		// The owner's and admins' devices grant to any member's; a
		// member's devices only to their own account's (PROTOCOL.md §5.7).
		to := c.chain
		if sv.runs(c.account) {
			to, _ = chains.ChainOf(g.RecipientID)
		}
		if to == nil {
			writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "grant recipient is not an active device")
			return
		}
		if _, ok := to.Device(g.RecipientID); !ok {
			writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "grant recipient is not an active device")
			return
		}
		if err := g.Verify(chains); err != nil {
			writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, err.Error())
			return
		}
		if g.GranterID != c.device {
			writeError(w, http.StatusForbidden, relayproto.CodeForbidden, "devices may only store their own grants")
			return
		}
	}
	for _, g := range req.Grants {
		raw, _ := json.Marshal(g)
		if err := s.store.PutGrant(r.Context(), sv.owner, v, g.Epoch, g.RecipientID, raw); err != nil {
			s.internal(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getGrants(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	sv, ok := s.requireVault(w, r)
	if !ok {
		return
	}
	raw, err := s.store.Grants(r.Context(), sv.owner, sv.id, c.device)
	if err != nil {
		s.internal(w, err)
		return
	}
	out := relayproto.GrantsMessage{Grants: make([]vault.Grant, len(raw))}
	for i, b := range raw {
		if err := json.Unmarshal(b, &out.Grants[i]); err != nil {
			s.internal(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// --- head receipts (PROTOCOL.md §5.6) -----------------------------------------

// putReceipt stores the caller's own signed receipt. The relay checks the
// signature only to keep junk out; clients verify every receipt themselves.
func (s *Server) putReceipt(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	sv, ok := s.requireVault(w, r)
	if !ok {
		return
	}
	v := sv.id
	var rc vaultlog.Receipt
	if !decode(w, c.body, &rc) {
		return
	}
	if rc.DeviceID != c.device {
		writeError(w, http.StatusForbidden, relayproto.CodeForbidden, "a device may only publish its own receipt")
		return
	}
	if err := vaultlog.VerifyReceipt(&rc, v, c.chain); err != nil {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, err.Error())
		return
	}
	err := s.store.PutReceipt(r.Context(), sv.owner, v, c.device, rc.Seq, c.body)
	if errors.Is(err, ErrConflict) {
		writeError(w, http.StatusConflict, relayproto.CodeConflict, "a newer receipt from this device is stored")
		return
	}
	if err != nil {
		s.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getReceipts(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.requireVault(w, r)
	if !ok {
		return
	}
	raw, err := s.store.Receipts(r.Context(), sv.owner, sv.id)
	if err != nil {
		s.internal(w, err)
		return
	}
	// Served as stored, so fields this relay doesn't know (a receipt's
	// version, from alpha.7) reach the clients that do.
	out := struct {
		Receipts []json.RawMessage `json:"receipts"`
	}{Receipts: make([]json.RawMessage, len(raw))}
	for i, b := range raw {
		if !json.Valid(b) {
			s.internal(w, errors.New("a stored receipt isn't JSON"))
			return
		}
		out.Receipts[i] = b
	}
	writeJSON(w, http.StatusOK, out)
}

// --- vault log ---------------------------------------------------------------

func (s *Server) appendEntry(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	sv, ok := s.requireVault(w, r)
	if !ok {
		return
	}
	v := sv.id
	chains, err := s.chains(r.Context(), sv)
	if err != nil {
		s.internal(w, err)
		return
	}
	var req relayproto.AppendEntryRequest
	if !decode(w, c.body, &req) {
		return
	}
	e := &req.Entry
	if e.AuthorID != c.device {
		writeError(w, http.StatusForbidden, relayproto.CodeForbidden, "devices may only append their own entries")
		return
	}
	head := vaultlog.EmptyHead()
	last, err := s.store.LastEntry(r.Context(), sv.owner, v)
	if err != nil {
		s.internal(w, err)
		return
	}
	if last != nil {
		var prev vaultlog.Entry
		if err := json.Unmarshal(last, &prev); err != nil {
			s.internal(w, err)
			return
		}
		head = vaultlog.HeadOf(&prev)
		if prevChain, ok := chains.ChainOf(prev.AuthorID); ok {
			head.Account = prevChain.AccountID
		}
	}
	if e.Seq != head.Seq+1 {
		writeConflict(w, head.Seq)
		return
	}
	if _, err := vaultlog.Verify(e, v, head, chains); err != nil {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, err.Error())
		return
	}
	// A shared vault's key is the owner's and admins' to change (PROTOCOL.md §5.7).
	if e.Seq == 1 && c.account != sv.owner || e.Op == vaultlog.OpRotate && !sv.runs(c.account) {
		writeError(w, http.StatusForbidden, relayproto.CodeForbidden, "only the owner's and admins' devices change a vault's key")
		return
	}
	raw, _ := json.Marshal(e)
	switch err := s.store.AppendEntry(r.Context(), sv.owner, v, e.Seq, raw); {
	case errors.Is(err, ErrConflict):
		writeConflict(w, e.Seq)
		return
	case err != nil:
		s.internal(w, err)
		return
	}
	s.publishLog(sv, e.Seq)
	writeJSON(w, http.StatusCreated, relayproto.AppendResponse{Seq: e.Seq})
}

func (s *Server) getLog(w http.ResponseWriter, r *http.Request) {
	sv, ok := s.requireVault(w, r)
	if !ok {
		return
	}
	after, limit, ok := pageParams(w, r)
	if !ok {
		return
	}
	raw, err := s.store.Entries(r.Context(), sv.owner, sv.id, after, limit)
	if err != nil {
		s.internal(w, err)
		return
	}
	out := relayproto.LogResponse{Entries: make([]vaultlog.Entry, len(raw))}
	for i, b := range raw {
		if err := json.Unmarshal(b, &out.Entries[i]); err != nil {
			s.internal(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func pageParams(w http.ResponseWriter, r *http.Request) (after uint64, limit int, ok bool) {
	q := r.URL.Query()
	limit = relayproto.DefaultLogLimit
	if a := q.Get("after"); a != "" {
		n, err := strconv.ParseUint(a, 10, 63)
		if err != nil {
			writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "after must be a non-negative integer")
			return 0, 0, false
		}
		after = n
	}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > relayproto.MaxLogLimit {
			writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, fmt.Sprintf("limit must be 1-%d", relayproto.MaxLogLimit))
			return 0, 0, false
		}
		limit = n
	}
	return after, limit, true
}

// --- events --------------------------------------------------------------------

const pingInterval = 30 * time.Second

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	if !s.mine(w, r) {
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept already wrote the HTTP error
	}
	defer conn.CloseNow()

	sub := s.hub.subscribe(c.account, c.device)
	defer s.hub.unsubscribe(c.account, sub)

	// Clients never send data; CloseRead handles control frames and cancels
	// ctx when the client goes away.
	ctx := conn.CloseRead(r.Context())
	ping := time.NewTicker(pingInterval)
	defer ping.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.done:
			conn.Close(websocket.StatusPolicyViolation, "resync required")
			return
		case ev := <-sub.events:
			b, _ := json.Marshal(ev)
			wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Write(wctx, websocket.MessageText, b)
			cancel()
			if err != nil {
				return
			}
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

// --- helpers -------------------------------------------------------------------

func decode(w http.ResponseWriter, body []byte, v any) bool {
	if err := json.Unmarshal(body, v); err != nil {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, relayproto.Error{Code: code, Message: msg})
}

func writeConflict(w http.ResponseWriter, head uint64) {
	writeJSON(w, http.StatusConflict, relayproto.Error{Code: relayproto.CodeConflict, Message: "sequence is not head+1", Head: &head})
}

// internal logs the real error and returns an opaque 500.
func (s *Server) internal(w http.ResponseWriter, err error) {
	s.log.Error("internal error", "err", err)
	writeError(w, http.StatusInternalServerError, "internal", "internal error")
}

// healthz answers ok when the relay can serve: for a store that can tell,
// its database answers too. Uptime checks poll it.
func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	if h, ok := s.store.(interface{ Healthy(context.Context) error }); ok {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := h.Healthy(ctx); err != nil {
			s.log.Error("health check: database", "err", err)
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	w.Write([]byte("ok\n"))
}
