package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/1450digital/portal/internal/devicechain"
	"github.com/1450digital/portal/internal/relayproto"
)

// nonceCache remembers nonces of authenticated requests for the skew window,
// so a captured request can't be replayed. Only requests with a valid
// signature reach it, so only real devices can grow it.
type nonceCache struct {
	mu        sync.Mutex
	seen      map[string]time.Time
	lastPrune time.Time
}

func newNonceCache() *nonceCache { return &nonceCache{seen: map[string]time.Time{}} }

// add records nonce and reports whether it was fresh.
func (c *nonceCache) add(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.lastPrune) > time.Minute {
		for k, exp := range c.seen {
			if now.After(exp) {
				delete(c.seen, k)
			}
		}
		c.lastPrune = now
	}
	if exp, ok := c.seen[key]; ok && now.Before(exp) {
		return false
	}
	// Keep it past the far edge of the window in both directions.
	c.seen[key] = now.Add(2 * relayproto.MaxSkew)
	return true
}

// caller is an authenticated device.
type caller struct {
	account string
	device  string
	chain   *devicechain.State
	body    []byte
}

type ctxKey struct{}

func callerFrom(ctx context.Context) *caller { return ctx.Value(ctxKey{}).(*caller) }

// loadChain fetches and fully verifies an account's chain.
func (s *Server) loadChain(ctx context.Context, account string) (*devicechain.State, []devicechain.Link, error) {
	raw, err := s.store.ChainLinks(ctx, account)
	if err != nil {
		return nil, nil, err
	}
	links := make([]devicechain.Link, len(raw))
	for i, b := range raw {
		if err := json.Unmarshal(b, &links[i]); err != nil {
			return nil, nil, fmt.Errorf("relay: stored link %d is corrupt: %w", i, err)
		}
	}
	st, err := devicechain.Verify(links, account)
	if err != nil {
		return nil, nil, fmt.Errorf("relay: stored chain does not verify: %w", err)
	}
	return st, links, nil
}

// authenticated wraps a handler with device request authentication
// (PROTOCOL.md §7.1). The path's {account} must match the signed account.
func (s *Server) authenticated(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		claims, err := relayproto.ParseClaims(r.Header)
		if err != nil {
			writeError(w, http.StatusUnauthorized, relayproto.CodeUnauthorized, err.Error())
			return
		}
		// The path's {account} may be another account's: its vaults shared
		// with the caller's, or its chain. Each handler checks (mine, vault).
		body, ok := readBody(w, r)
		if !ok {
			return
		}
		chain, _, err := s.loadChain(r.Context(), claims.Account)
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusUnauthorized, relayproto.CodeRemoved, "unknown account")
			return
		}
		if err != nil {
			s.internal(w, err)
			return
		}
		dev, ok := chain.Device(claims.Device)
		if !ok {
			writeError(w, http.StatusUnauthorized, relayproto.CodeRemoved, "device is not active on this account")
			return
		}
		now := s.now()
		if err := claims.Verify(dev.SignPub, r.Method, r.RequestURI, body, now); err != nil {
			code := relayproto.CodeUnauthorized
			if errors.Is(err, relayproto.ErrStale) {
				code = relayproto.CodeStale
			}
			writeError(w, http.StatusUnauthorized, code, err.Error())
			return
		}
		if !s.nonces.add(claims.Account+"/"+claims.Device+"/"+claims.Nonce, now) {
			writeError(w, http.StatusUnauthorized, relayproto.CodeReplayed, "replayed request")
			return
		}
		c := &caller{account: claims.Account, device: claims.Device, chain: chain, body: body}
		h(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, c)))
	}
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, relayproto.MaxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, relayproto.CodeTooLarge, "request body too large")
		} else {
			writeError(w, http.StatusBadRequest, relayproto.CodeInvalid, "reading body: "+err.Error())
		}
		return nil, false
	}
	return body, true
}
