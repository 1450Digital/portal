package relay

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/relayproto"
)

// Pairing mailbox (PROTOCOL.md §8.2). Sessions live in memory: they are
// short-lived and carry only PAKE messages and PAKE-encrypted payloads.
const (
	pairTTL          = 10 * time.Minute
	pairPerIP        = 10
	pairSlotMax      = 16 << 10
	pairMaxWait      = 30 * time.Second
	pairMaxNameplate = 999
)

type pairSession struct {
	nameplate      int
	session, a1    []byte
	tokenA, tokenB string
	peerIP         string
	expires        time.Time
	slots          map[string][]byte
	changed        chan struct{} // closed and replaced on every write
}

type pairings struct {
	mu      sync.Mutex
	byPlate map[int]*pairSession
	opened  map[string][]time.Time // per IP, for rate limiting
}

func newPairings() *pairings {
	return &pairings{byPlate: map[int]*pairSession{}, opened: map[string][]time.Time{}}
}

// slotWriter says which side's token may write each slot; the other side reads it.
var slotWriter = map[string]byte{"a2": 'A', "b1": 'B', "b2": 'B'}

func newToken() string {
	b := make([]byte, 16)
	rand.Read(b)
	return pcrypto.EncodeID(b)
}

// clientIP is the address a request came from. Behind a reverse proxy
// (Config.TrustProxy) that is the last address in X-Forwarded-For: the one
// the proxy itself added. Any before it are the client's own claim.
func (s *Server) clientIP(r *http.Request) string {
	if fwd := r.Header.Values("X-Forwarded-For"); len(fwd) > 0 {
		if s.cfg.TrustProxy {
			hops := strings.Split(fwd[len(fwd)-1], ",")
			if ip := net.ParseIP(strings.TrimSpace(hops[len(hops)-1])); ip != nil {
				return ip.String()
			}
		} else {
			s.proxied.Do(func() {
				s.log.Warn("requests come through a proxy, but --trust-proxy is off: everyone shares one pairing limit, and approvers see the proxy's address")
			})
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// sweep drops expired sessions and old rate-limit marks. Caller holds mu.
func (p *pairings) sweep(now time.Time) {
	for n, s := range p.byPlate {
		if now.After(s.expires) {
			delete(p.byPlate, n)
			close(s.changed)
		}
	}
	for ip, ts := range p.opened {
		kept := ts[:0]
		for _, t := range ts {
			if now.Sub(t) < pairTTL {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(p.opened, ip)
		} else {
			p.opened[ip] = kept
		}
	}
}

// freeNameplate prefers short numbers: 1-99 while there is room.
func (p *pairings) freeNameplate() (int, bool) {
	for _, max := range []int{99, pairMaxNameplate} {
		var free []int
		for n := 1; n <= max; n++ {
			if p.byPlate[n] == nil {
				free = append(free, n)
			}
		}
		if len(free) > 0 {
			i, _ := rand.Int(rand.Reader, big.NewInt(int64(len(free))))
			return free[i.Int64()], true
		}
	}
	return 0, false
}

type openPairingRequest struct {
	Session []byte `json:"session"`
	A1      []byte `json:"a1"`
}

type openPairingResponse struct {
	Nameplate int    `json:"nameplate"`
	Token     string `json:"token"`
}

type claimPairingResponse struct {
	Session []byte `json:"session"`
	A1      []byte `json:"a1"`
	Token   string `json:"token"`
	PeerIP  string `json:"peer_ip"`
}

func (s *Server) openPairing(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var req openPairingRequest
	if !decode(w, body, &req) {
		return
	}
	if len(req.Session) != 16 || len(req.A1) != 48 {
		writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "session must be 16 bytes and a1 48 bytes")
		return
	}
	p, now, ip := s.pairs, s.now(), s.clientIP(r)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sweep(now)
	if len(p.opened[ip]) >= pairPerIP {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many pairing attempts; wait a few minutes")
		return
	}
	n, ok := p.freeNameplate()
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "busy", "too many pairings in progress; try again shortly")
		return
	}
	sess := &pairSession{
		nameplate: n, session: req.Session, a1: req.A1, tokenA: newToken(),
		peerIP: ip, expires: now.Add(pairTTL), slots: map[string][]byte{}, changed: make(chan struct{}),
	}
	p.byPlate[n] = sess
	p.opened[ip] = append(p.opened[ip], now)
	writeJSON(w, http.StatusCreated, openPairingResponse{Nameplate: n, Token: sess.tokenA})
}

// lookup finds a live session by the {nameplate} path value.
func (s *Server) lookupPairing(w http.ResponseWriter, r *http.Request) *pairSession {
	n, err := strconv.Atoi(r.PathValue("nameplate"))
	sess := s.pairs.byPlate[n]
	if err != nil || sess == nil || s.now().After(sess.expires) {
		writeError(w, http.StatusNotFound, relayproto.CodeNotFound, "no pairing with that number (expired, or mistyped)")
		return nil
	}
	return sess
}

func (s *Server) claimPairing(w http.ResponseWriter, r *http.Request) {
	s.pairs.mu.Lock()
	defer s.pairs.mu.Unlock()
	sess := s.lookupPairing(w, r)
	if sess == nil {
		return
	}
	if sess.tokenB != "" {
		writeError(w, http.StatusConflict, relayproto.CodeConflict, "another machine already answered this pairing; start a new one")
		return
	}
	sess.tokenB = newToken()
	writeJSON(w, http.StatusOK, claimPairingResponse{Session: sess.session, A1: sess.a1, Token: sess.tokenB, PeerIP: sess.peerIP})
}

func tokenMatches(sess *pairSession, side byte, got string) bool {
	want := sess.tokenA
	if side == 'B' {
		want = sess.tokenB
	}
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func (s *Server) putPairingSlot(w http.ResponseWriter, r *http.Request) {
	slot := r.PathValue("slot")
	writer, ok := slotWriter[slot]
	if !ok {
		writeError(w, http.StatusNotFound, relayproto.CodeNotFound, "unknown slot")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, pairSlotMax)
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var msg struct {
		Data []byte `json:"data"`
	}
	if !decode(w, body, &msg) {
		return
	}
	s.pairs.mu.Lock()
	defer s.pairs.mu.Unlock()
	sess := s.lookupPairing(w, r)
	if sess == nil {
		return
	}
	if !tokenMatches(sess, writer, r.Header.Get(relayproto.HeaderPairingToken)) {
		writeError(w, http.StatusForbidden, relayproto.CodeForbidden, "wrong pairing token for this slot")
		return
	}
	if _, done := sess.slots[slot]; done {
		writeError(w, http.StatusConflict, relayproto.CodeConflict, "slot already written")
		return
	}
	sess.slots[slot] = msg.Data
	close(sess.changed)
	sess.changed = make(chan struct{})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getPairingSlot(w http.ResponseWriter, r *http.Request) {
	slot := r.PathValue("slot")
	writer, ok := slotWriter[slot]
	if !ok {
		writeError(w, http.StatusNotFound, relayproto.CodeNotFound, "unknown slot")
		return
	}
	reader := byte('A')
	if writer == 'A' {
		reader = 'B'
	}
	wait, _ := strconv.Atoi(r.URL.Query().Get("wait"))
	deadline := time.NewTimer(min(time.Duration(wait)*time.Second, pairMaxWait))
	defer deadline.Stop()
	for {
		s.pairs.mu.Lock()
		sess := s.lookupPairing(w, r)
		if sess == nil {
			s.pairs.mu.Unlock()
			return
		}
		if !tokenMatches(sess, reader, r.Header.Get(relayproto.HeaderPairingToken)) {
			s.pairs.mu.Unlock()
			writeError(w, http.StatusForbidden, relayproto.CodeForbidden, "wrong pairing token for this slot")
			return
		}
		data, done := sess.slots[slot]
		changed := sess.changed
		s.pairs.mu.Unlock()
		if done {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(struct {
				Data []byte `json:"data"`
			}{data})
			return
		}
		select {
		case <-changed:
		case <-deadline.C:
			w.WriteHeader(http.StatusNoContent)
			return
		case <-r.Context().Done():
			return
		}
	}
}
