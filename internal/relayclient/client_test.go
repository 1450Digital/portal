package relayclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/relayproto"
)

// What the client makes of each refusal, from relays that name the reason
// and from older ones that only put it in the message.
func TestRefusals(t *testing.T) {
	dev, err := pcrypto.GenerateDevice("laptop")
	if err != nil {
		t.Fatal(err)
	}
	stale := relayproto.ErrStale.Error()
	for _, tc := range []struct {
		name, method, code, message string
		requests                    int
		removed, stale              bool
	}{
		{"removed", "GET", relayproto.CodeRemoved, "device is not active on this account", 1, true, false},
		{"removed, older relay", "GET", relayproto.CodeUnauthorized, "device is not active on this account", 1, true, false},
		{"no such account, older relay", "GET", relayproto.CodeUnauthorized, "unknown account", 1, true, false},
		{"stale", "GET", relayproto.CodeStale, stale, 2, false, true},
		{"stale, older relay", "GET", relayproto.CodeUnauthorized, stale, 2, false, true},
		{"stale write", "PUT", relayproto.CodeStale, stale, 2, false, true},
		{"replayed", "GET", relayproto.CodeReplayed, "replayed request", 2, false, false},
		{"replayed, older relay", "GET", relayproto.CodeUnauthorized, "replayed request", 2, false, false},
		{"replayed write", "PUT", relayproto.CodeReplayed, "replayed request", 1, false, false},
		{"bad signature", "GET", relayproto.CodeUnauthorized, relayproto.ErrBadRequest.Error(), 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nonces := map[string]bool{}
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				nonces[r.Header.Get(relayproto.HeaderNonce)] = true
				w.WriteHeader(http.StatusUnauthorized)
				json.NewEncoder(w).Encode(relayproto.Error{Code: tc.code, Message: tc.message})
			}))
			defer srv.Close()
			c, err := New(srv.URL, dev, "acct")
			if err != nil {
				t.Fatal(err)
			}
			var in any
			if tc.method != "GET" {
				in = struct{}{}
			}
			err = c.send(context.Background(), tc.method, "/v1/x", in, nil, nil, true)
			if err == nil || IsRemoved(err) != tc.removed || IsStale(err) != tc.stale {
				t.Fatalf("err %v: removed %v, stale %v", err, IsRemoved(err), IsStale(err))
			}
			if requests != tc.requests || len(nonces) != tc.requests {
				t.Fatalf("%d requests with %d nonces, want %d", requests, len(nonces), tc.requests)
			}
		})
	}
}
