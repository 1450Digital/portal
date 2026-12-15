package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/relayproto"
	"github.com/1450digital/portal/internal/vaultlog"
)

// evil is a relay that rewrites the JSON it serves to one device.
type evil struct {
	victim atomic.Value // device ID
	log    atomic.Int64 // >0: serve the victim at most this many log entries
	inject atomic.Value // vaultlog.Receipt to add to the victim's receipts
}

func (ev *evil) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		victim, _ := ev.victim.Load().(string)
		if r.Method != http.MethodGet || victim == "" || r.Header.Get(relayproto.HeaderDevice) != victim {
			next.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		body := rec.Body.Bytes()
		switch {
		case strings.HasSuffix(r.URL.Path, "/log") && ev.log.Load() > 0:
			var m relayproto.LogResponse
			json.Unmarshal(body, &m)
			var kept []vaultlog.Entry
			for _, e := range m.Entries {
				if int64(e.Seq) <= ev.log.Load() {
					kept = append(kept, e)
				}
			}
			m.Entries = kept
			body, _ = json.Marshal(m)
		case strings.HasSuffix(r.URL.Path, "/receipts"):
			if rc, ok := ev.inject.Load().(vaultlog.Receipt); ok {
				var m relayproto.ReceiptsMessage
				json.Unmarshal(body, &m)
				m.Receipts = append(m.Receipts, rc)
				body, _ = json.Marshal(m)
			}
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.Header().Del("Content-Length")
		w.WriteHeader(rec.Code)
		w.Write(body)
	})
}

func TestHonestRelayRaisesNoAlarms(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	vs := vps.session(ctx)
	if _, err := vs.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	writeFile(t, laptop.root, ".env", laptopEnv+"A=1\n")
	if _, err := laptop.session(ctx).Push(ctx); err != nil {
		t.Fatal(err)
	}
	vs = vps.session(ctx)
	if len(vs.Vault.Withheld) != 0 {
		t.Fatalf("false alarm: %v", vs.Vault.Withheld)
	}
}

func TestWithheldEntriesAreNoticed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ev := &evil{}
	laptop, vps := newPairAt(t, ctx, startRelayWith(t, ev.wrap))
	if _, err := vps.session(ctx).Pull(ctx); err != nil {
		t.Fatal(err)
	}
	have := vps.session(ctx).Vault.Head()

	// The laptop pushes; the relay hides the new entry from the VPS.
	ev.victim.Store(vps.e.Device.ID())
	ev.log.Store(int64(have))
	writeFile(t, laptop.root, ".env", laptopEnv+"ROTATED=1\n")
	if _, err := laptop.session(ctx).Push(ctx); err != nil {
		t.Fatal(err)
	}
	vs := vps.session(ctx)
	if vs.Vault.Head() != have {
		t.Fatal("tamper didn't apply")
	}
	if len(vs.Vault.Withheld) != 1 || vs.Vault.Withheld[0].Device != "macbook-pro" || vs.Vault.Withheld[0].Seq != have+1 {
		t.Fatalf("withholding not noticed: %+v", vs.Vault.Withheld)
	}
	if !strings.Contains(vs.Vault.Withheld[0].String(), "holding back 1 change that macbook-pro has seen") {
		t.Fatal(vs.Vault.Withheld[0].String())
	}
	// Stops once the relay behaves.
	ev.log.Store(0)
	if vs = vps.session(ctx); len(vs.Vault.Withheld) != 0 || vs.Vault.Head() != have+1 {
		t.Fatalf("after recovery: head %d, %v", vs.Vault.Head(), vs.Vault.Withheld)
	}
}

func TestForkIsRefused(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ev := &evil{}
	laptop, vps := newPairAt(t, ctx, startRelayWith(t, ev.wrap))
	v := vps.session(ctx).Vault

	// The laptop has signed a head whose entry differs from what the VPS
	// holds at that seq: the relay showed them different histories.
	other := vaultlog.Head{Seq: v.Head(), Hash: bytes.Repeat([]byte{7}, 32)}
	ev.inject.Store(vaultlog.SignReceipt(laptop.e.Device, v.ID, other, time.Now()))
	ev.victim.Store(vps.e.Device.ID())
	if _, err := vps.e.OpenVault(ctx, v.ID); !errors.Is(err, ErrForked) {
		t.Fatalf("fork not detected: %v", err)
	}
}

// An idle machine re-signs its unchanged head now and then, so the others
// can tell it is still around.
func TestReceiptHeartbeat(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	v := vps.session(ctx).Vault
	issued := func() int64 {
		v, err := laptop.e.OpenVault(ctx, v.ID)
		if err != nil {
			t.Fatal(err)
		}
		return v.Receipts()[vps.e.Device.ID()].IssuedAt
	}
	first := issued()
	if first == 0 {
		t.Fatal("no receipt from the VPS")
	}
	now := time.Now()
	vps.e.Now = func() time.Time { return now.Add(time.Minute) }
	vps.session(ctx)
	if issued() != first {
		t.Fatal("republished before the heartbeat was due")
	}
	vps.e.Now = func() time.Time { return now.Add(ReceiptHeartbeat + time.Minute) }
	vps.session(ctx)
	if got := issued(); got <= first {
		t.Fatalf("idle machine's receipt not refreshed: %d", got)
	}
}

// Machines say which Portal they run in their receipts, signed; one that
// says nothing runs Portal from before environments (SYNC-RULES §4.10).
func TestReceiptsReportVersions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	if _, err := vps.session(ctx).Pull(ctx); err != nil {
		t.Fatal(err)
	}
	ls := laptop.session(ctx)
	if err := ls.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	vers, served := ls.Vault.MachineVersions()
	if !served || vers[vps.e.Device.ID()] == "" || len(ls.Vault.OlderMachines()) != 0 {
		t.Fatalf("versions %v (served %v), older %v", vers, served, ls.Vault.OlderMachines())
	}

	// The VPS goes back to an older Portal: its receipt has no version.
	v := vps.session(ctx).Vault
	old := vaultlog.SignReceipt(vps.e.Device, v.ID, v.head, vps.e.Now().Add(time.Second))
	if err := vps.e.Client.PutReceipt(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := ls.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if o := ls.Vault.OlderMachines(); len(o) != 1 || o[0] != vps.e.Device.ID() {
		t.Fatalf("older machines: %v", o)
	}

	// A version the machine didn't sign doesn't count.
	forged := old
	forged.Version, forged.VersionSig = "9.9.9", bytes.Repeat([]byte{1}, 64)
	if got := forged.VerifiedVersion(laptop.e.chains()); got != "" {
		t.Fatalf("a forged version verified: %q", got)
	}
	forged.SignVersion(laptop.e.Device, "9.9.9") // signed by another machine
	if got := forged.VerifiedVersion(laptop.e.chains()); got != "" {
		t.Fatalf("a version signed by another machine verified: %q", got)
	}
}
