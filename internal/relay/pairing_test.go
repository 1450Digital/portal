package relay_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/mohamed-aalabou/portal/internal/pairing"
	"github.com/mohamed-aalabou/portal/internal/relay"
	"github.com/mohamed-aalabou/portal/internal/relayclient"
)

func anon(t *testing.T, url string) *relayclient.Client {
	t.Helper()
	c, err := relayclient.New(url, dev(t, "anon"), "")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func apiStatus(err error) int {
	var e *relayclient.APIError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// TestPairingThroughRelay runs the whole PAKE handshake over the mailbox,
// with each side long-polling before the other has written.
func TestPairingThroughRelay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	srv := startRelay(t, open())
	joinC, apprC := anon(t, srv.URL), anon(t, srv.URL)

	words, _ := pairing.NewWords()
	sess, _ := pairing.NewSessionID()
	j, a1, err := pairing.StartJoin(words, sess)
	if err != nil {
		t.Fatal(err)
	}
	n, tokA, err := joinC.OpenPairing(ctx, sess, a1)
	if err != nil {
		t.Fatal(err)
	}
	shown := pairing.Code{Nameplate: n, Words: words}.String()

	done := make(chan pairing.Reply, 1)
	go func() {
		b1, err := joinC.AwaitPairing(ctx, n, "b1", tokA)
		if err != nil {
			t.Error(err)
			return
		}
		a2, err := j.HandleApprover(b1, pairing.Request{Device: dev(t, "vps").Public(), Mode: "inject"})
		if err != nil {
			t.Error(err)
			return
		}
		if err := joinC.PutPairing(ctx, n, "a2", tokA, a2); err != nil {
			t.Error(err)
			return
		}
		b2, err := joinC.AwaitPairing(ctx, n, "b2", tokA)
		if err != nil {
			t.Error(err)
			return
		}
		r, err := j.OpenReply(b2)
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()

	time.Sleep(50 * time.Millisecond) // joiner is now long-polling b1
	code, err := pairing.ParseCode(shown)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := apprC.ClaimPairing(ctx, code.Nameplate)
	if err != nil {
		t.Fatal(err)
	}
	a, b1, err := pairing.Approve(code, claim.Session, claim.A1)
	if err != nil {
		t.Fatal(err)
	}
	if err := apprC.PutPairing(ctx, n, "b1", claim.Token, b1); err != nil {
		t.Fatal(err)
	}
	a2, err := apprC.AwaitPairing(ctx, n, "a2", claim.Token)
	if err != nil {
		t.Fatal(err)
	}
	req, err := a.OpenRequest(a2)
	if err != nil || req.Device.Name != "vps" {
		t.Fatalf("%+v %v", req, err)
	}
	b2, _ := a.SealReply(pairing.Reply{Approved: true, AccountID: "acct"})
	if err := apprC.PutPairing(ctx, n, "b2", claim.Token, b2); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if !r.Approved || r.AccountID != "acct" {
			t.Fatalf("reply %+v", r)
		}
	case <-ctx.Done():
		t.Fatal("joiner never finished")
	}
}

func TestPairingMailboxRules(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	now := time.Now()
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	srv := startRelay(t, relay.Config{RegistrationToken: regToken, Now: clock})
	c := anon(t, srv.URL)
	sess, _ := pairing.NewSessionID()
	a1 := bytes.Repeat([]byte{1}, 48)

	if _, _, err := c.OpenPairing(ctx, sess[:8], a1); apiStatus(err) != http.StatusBadRequest {
		t.Fatalf("short session: %v", err)
	}
	n, tokA, err := c.OpenPairing(ctx, sess, a1)
	if err != nil || n < 1 || n > 99 {
		t.Fatalf("open: %d %v", n, err)
	}
	claim, err := c.ClaimPairing(ctx, n)
	if err != nil || !bytes.Equal(claim.Session, sess) || !bytes.Equal(claim.A1, a1) || claim.PeerIP == "" {
		t.Fatalf("claim: %+v %v", claim, err)
	}
	if _, err := c.ClaimPairing(ctx, n); apiStatus(err) != http.StatusConflict {
		t.Fatalf("second claim: %v", err)
	}
	// Each side writes only its own slots, once.
	if err := c.PutPairing(ctx, n, "b1", tokA, []byte("x")); apiStatus(err) != http.StatusForbidden {
		t.Fatalf("joiner wrote b1: %v", err)
	}
	if err := c.PutPairing(ctx, n, "a2", claim.Token, []byte("x")); apiStatus(err) != http.StatusForbidden {
		t.Fatalf("approver wrote a2: %v", err)
	}
	if err := c.PutPairing(ctx, n, "b1", claim.Token, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := c.PutPairing(ctx, n, "b1", claim.Token, []byte("again")); apiStatus(err) != http.StatusConflict {
		t.Fatalf("rewrite: %v", err)
	}
	if err := c.PutPairing(ctx, n, "zz", claim.Token, nil); apiStatus(err) != http.StatusNotFound {
		t.Fatalf("unknown slot: %v", err)
	}
	if err := c.PutPairing(ctx, n, "b2", claim.Token, make([]byte, 20<<10)); err == nil {
		t.Fatal("oversized slot accepted")
	}
	// Only the other side may read a slot.
	if _, err := c.AwaitPairing(ctx, n, "b1", claim.Token); apiStatus(err) != http.StatusForbidden {
		t.Fatalf("approver read own slot: %v", err)
	}
	if got, err := c.AwaitPairing(ctx, n, "b1", tokA); err != nil || string(got) != "hello" {
		t.Fatalf("read: %q %v", got, err)
	}
	// Sessions expire.
	mu.Lock()
	now = now.Add(11 * time.Minute)
	mu.Unlock()
	if _, err := c.AwaitPairing(ctx, n, "b1", tokA); apiStatus(err) != http.StatusNotFound {
		t.Fatalf("expired session still readable: %v", err)
	}
	// Rate limit per IP: 10 per 10 minutes (one used above, before expiry).
	var last error
	for i := 0; i < 11; i++ {
		_, _, last = c.OpenPairing(ctx, sess, a1)
	}
	if apiStatus(last) != http.StatusTooManyRequests {
		t.Fatalf("no rate limit: %v", last)
	}
}
