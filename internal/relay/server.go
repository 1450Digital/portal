// Package relay is Portal's relay server (docs/PROTOCOL.md §7): a verifying
// store for device chains, vault grants and vault logs, plus push hints over
// WebSocket. It only ever handles ciphertext and public keys.
package relay

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	pcrypto "github.com/mohamed-aalabou/portal/internal/crypto"
	"github.com/mohamed-aalabou/portal/internal/devicechain"
	"github.com/mohamed-aalabou/portal/internal/relayproto"
	"github.com/mohamed-aalabou/portal/internal/vault"
	"github.com/mohamed-aalabou/portal/internal/vaultlog"
)

// Config controls who may create accounts.
type Config struct {
	// RegistrationToken, if set, must be presented as a Bearer token to
	// create an account.
	RegistrationToken string
	// OpenRegistration lets anyone create an account. For dev and private
	// networks only.
	OpenRegistration bool
	Logger           *slog.Logger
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
}

// NewServer returns a relay serving from store.
func NewServer(store Store, cfg Config) *Server {
	s := &Server{store: store, cfg: cfg, hub: newHub(), nonces: newNonceCache(), pairs: newPairings(), log: cfg.Logger}
	if s.log == nil {
		s.log = slog.Default()
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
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
	m.HandleFunc("GET /v1/accounts/{account}/events", s.authenticated(s.events))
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
	if !s.registrationAllowed(r) {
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
	switch err := s.store.CreateAccount(r.Context(), account, raw); {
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

func (s *Server) getChain(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	_, links, err := s.loadChain(r.Context(), c.account)
	if err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, relayproto.ChainResponse{Links: links})
}

func (s *Server) appendLink(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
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
	writeJSON(w, http.StatusCreated, relayproto.AppendResponse{Seq: req.Link.Seq})
}

// --- vaults and grants -----------------------------------------------------

func (s *Server) listVaults(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	vs, err := s.store.Vaults(r.Context(), c.account)
	if err != nil {
		s.internal(w, err)
		return
	}
	out := relayproto.VaultsResponse{Vaults: make([]relayproto.VaultInfo, len(vs))}
	for i, v := range vs {
		out.Vaults[i] = relayproto.VaultInfo{VaultID: v.VaultID, Head: v.Head}
	}
	writeJSON(w, http.StatusOK, out)
}

func validVaultID(id string) bool {
	b, err := pcrypto.DecodeID(id)
	return err == nil && len(b) == 16 && pcrypto.EncodeID(b) == id
}

func (s *Server) createVault(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	var req relayproto.CreateVaultRequest
	if !decode(w, c.body, &req) {
		return
	}
	if !validVaultID(req.VaultID) {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "vault_id must be 16 random bytes in base32")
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

// requireVault resolves {vault} and writes 404 if this account has no such vault.
func (s *Server) requireVault(w http.ResponseWriter, r *http.Request) (string, bool) {
	c := callerFrom(r.Context())
	v := r.PathValue("vault")
	ok, err := s.store.VaultExists(r.Context(), c.account, v)
	if err != nil {
		s.internal(w, err)
		return "", false
	}
	if !ok {
		writeError(w, http.StatusNotFound, relayproto.CodeNotFound, "no such vault")
		return "", false
	}
	return v, true
}

func (s *Server) putGrants(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	v, ok := s.requireVault(w, r)
	if !ok {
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
		if _, ok := c.chain.Device(g.RecipientID); !ok {
			writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "grant recipient is not an active device")
			return
		}
		if err := g.Verify(c.chain); err != nil {
			writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, err.Error())
			return
		}
	}
	for _, g := range req.Grants {
		raw, _ := json.Marshal(g)
		if err := s.store.PutGrant(r.Context(), c.account, v, g.Epoch, g.RecipientID, raw); err != nil {
			s.internal(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getGrants(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	v, ok := s.requireVault(w, r)
	if !ok {
		return
	}
	raw, err := s.store.Grants(r.Context(), c.account, v, c.device)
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
	v, ok := s.requireVault(w, r)
	if !ok {
		return
	}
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
	err := s.store.PutReceipt(r.Context(), c.account, v, c.device, rc.Seq, c.body)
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
	c := callerFrom(r.Context())
	v, ok := s.requireVault(w, r)
	if !ok {
		return
	}
	raw, err := s.store.Receipts(r.Context(), c.account, v)
	if err != nil {
		s.internal(w, err)
		return
	}
	out := relayproto.ReceiptsMessage{Receipts: make([]vaultlog.Receipt, len(raw))}
	for i, b := range raw {
		if err := json.Unmarshal(b, &out.Receipts[i]); err != nil {
			s.internal(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// --- vault log ---------------------------------------------------------------

func (s *Server) appendEntry(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	v, ok := s.requireVault(w, r)
	if !ok {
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
	last, err := s.store.LastEntry(r.Context(), c.account, v)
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
	}
	if e.Seq != head.Seq+1 {
		writeConflict(w, head.Seq)
		return
	}
	if _, err := vaultlog.Verify(e, v, head, c.chain); err != nil {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, err.Error())
		return
	}
	raw, _ := json.Marshal(e)
	switch err := s.store.AppendEntry(r.Context(), c.account, v, e.Seq, raw); {
	case errors.Is(err, ErrConflict):
		writeConflict(w, e.Seq)
		return
	case err != nil:
		s.internal(w, err)
		return
	}
	s.hub.publish(c.account, relayproto.Event{Type: "log", VaultID: v, Seq: e.Seq})
	writeJSON(w, http.StatusCreated, relayproto.AppendResponse{Seq: e.Seq})
}

func (s *Server) getLog(w http.ResponseWriter, r *http.Request) {
	c := callerFrom(r.Context())
	v, ok := s.requireVault(w, r)
	if !ok {
		return
	}
	after, limit, ok := pageParams(w, r)
	if !ok {
		return
	}
	raw, err := s.store.Entries(r.Context(), c.account, v, after, limit)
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
