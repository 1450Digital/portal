package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/relay"
	"github.com/1450digital/portal/internal/relayproto"
)

// meddledRelay is a real relay whose signed requests pass through meddle
// first, which may serve one itself (true) or change it.
func meddledRelay(t *testing.T) (url string, meddle *atomic.Value) {
	t.Helper()
	store, err := relay.OpenSQLite(filepath.Join(t.TempDir(), "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	h := relay.NewServer(store, relay.Config{OpenRegistration: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	meddle = &atomic.Value{}
	meddle.Store(func(http.Handler, *http.Request) {})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(relayproto.HeaderSignature) != "" {
			meddle.Load().(func(http.Handler, *http.Request))(h, r)
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, meddle
}

// late makes a request look signed ten minutes ago, as one signed before a
// laptop slept and sent after it woke.
func late(r *http.Request) {
	r.Header.Set(relayproto.HeaderTimestamp, strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10))
}

// A request the relay refuses for its age, or because the network delivered
// it twice, says nothing about whether the machine is on the account.
func TestRefusedOnceIsNotRemoved(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	url, meddle := meddledRelay(t)
	laptop, _ := newPairAt(t, ctx, url)

	for name, f := range map[string]func(http.Handler, *http.Request){
		"late": func(_ http.Handler, r *http.Request) { late(r) },
		"delivered twice": func(h http.Handler, r *http.Request) {
			h.ServeHTTP(httptest.NewRecorder(), r.Clone(r.Context()))
		},
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			meddle.Store(func(h http.Handler, r *http.Request) {
				if requests.Add(1) == 1 {
					f(h, r)
				}
			})
			if err := laptop.e.SyncChain(ctx); err != nil {
				t.Fatalf("refused once: %v", err)
			}
			if n := requests.Load(); n != 2 {
				t.Fatalf("%d requests, want the refused one and a new one", n)
			}
		})
	}
	t.Run("a late write", func(t *testing.T) {
		writeFile(t, laptop.root, ".env", laptopEnv+"LATE=1\n")
		s := laptop.session(ctx)
		var held atomic.Bool
		meddle.Store(func(_ http.Handler, r *http.Request) {
			if r.Method == http.MethodPost && held.CompareAndSwap(false, true) {
				late(r)
			}
		})
		if _, err := s.Push(ctx); err != nil || !held.Load() {
			t.Fatalf("push refused once: %v (held %v)", err, held.Load())
		}
	})
}

// A clock that is really off is named as such: the machine is still on the
// account, and joining again would be the wrong advice.
func TestWrongClockIsNotRemoved(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	url, meddle := meddledRelay(t)
	laptop, vps := newPairAt(t, ctx, url)
	var requests atomic.Int32
	meddle.Store(func(_ http.Handler, r *http.Request) { requests.Add(1); late(r) })

	err := laptop.e.SyncChain(ctx)
	if errors.Is(err, ErrRemoved) || !errors.Is(err, ErrClock) || !strings.Contains(err.Error(), "clock") {
		t.Fatalf("wrong clock: %v", err)
	}
	if n := requests.Load(); n != 2 {
		t.Fatalf("%d requests, want one retry", n)
	}

	// A machine that was removed is told so, and at once.
	meddle.Store(func(http.Handler, *http.Request) {})
	if _, err := laptop.e.RevokeDevice(ctx, vps.e.Device.ID()); err != nil {
		t.Fatal(err)
	}
	requests.Store(0)
	meddle.Store(func(http.Handler, *http.Request) { requests.Add(1) })
	if err := vps.e.SyncChain(ctx); !errors.Is(err, ErrRemoved) {
		t.Fatalf("removed: %v", err)
	}
	if n := requests.Load(); n != 1 {
		t.Fatalf("%d requests for a removed machine, want 1", n)
	}
}
