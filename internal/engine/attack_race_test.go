package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/1450digital/portal/internal/vaultlog"
)

// The relay is honest. Sara runs the team, and only reads its project web.
// When Lin is let in, she gets two entries in between the owner's new key
// and the member list that goes with it. Lin's machine takes her for an
// admin, and the owner's machine for a follower, for good.
func TestAttackReaderHijacksNewcomersView(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var mu sync.Mutex
	var before func(r *http.Request)
	relayURL := startRelayWith(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			mu.Lock()
			f := before
			mu.Unlock()
			if f != nil {
				f(r)
			}
			h.ServeHTTP(rw, r)
		})
	})
	w := newWorld(t, ctx, relayURL)
	lin := person(t, ctx, relayURL, "Lin")
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	if _, err := w.mo.e.SetTeamRole(ctx, openVault(t, ctx, w.mo, team), "Sara", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	give(t, ctx, w.mo, team, w.web, RoleReader)
	want(t, "sara", sees(t, ctx, w.sara), "web=web:reader")
	settled(t, ctx, w.mo)

	mo := w.mo.e.Device.ID()
	epoch := epochOf(t, ctx, w.mo, w.web)
	busy := false
	mu.Lock()
	before = func(r *http.Request) {
		// Just before Mo's machine writes the list at the new key.
		if busy || r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, w.web+"/log") {
			return
		}
		busy = true
		defer func() { busy = false }()
		v, err := w.sara.e.OpenVault(ctx, w.web)
		if err != nil || v.head.Epoch == epoch || v.entries[len(v.entries)-1].Op != vaultlog.OpRotate {
			return
		}
		l, _ := json.Marshal(memberList{OwnerName: "Mo", Members: []Member{{Account: w.sara.id(), Name: "Sara", Role: RoleAdmin}, {Account: lin.id(), Name: "Lin", Role: RoleReader}}})
		if _, err := v.write(ctx, vaultlog.OpPut, membersPath, l, 0); err != nil {
			t.Error(err)
		}
		p, _ := json.Marshal(Policy{Followers: []string{mo}})
		if _, err := v.write(ctx, vaultlog.OpPut, policyPath, p, 0); err != nil {
			t.Error(err)
		}
	}
	mu.Unlock()
	joinTeam(t, ctx, w.mo, team, lin, "Lin")
	mu.Lock()
	before = nil
	mu.Unlock()
	settled(t, ctx, w.mo)

	if r := openVault(t, ctx, w.mo, w.web).RoleOf(w.sara.id()); r != RoleReader {
		t.Fatalf("to Mo, Sara is %q", r)
	}
	// Sara, a reader to everyone else, changes the shared value.
	sv := openVault(t, ctx, w.sara, w.web)
	ver, err := sv.write(ctx, vaultlog.OpPut, ".env", []byte("K=from-sara\n"), sv.Latest(".env").Seq)
	if err != nil || !ver.Ignored {
		t.Fatalf("%+v %v", ver, err)
	}
	if got := sees(t, ctx, w.mo); !strings.Contains(got, "web=web:owner") {
		t.Fatalf("mo: %s", got)
	}
	reloaded, err := Load(ctx, lin.h)
	if err != nil {
		t.Fatal(err)
	}
	o, err := reloaded.OpenAll(ctx)
	if err != nil || o.get(w.web) == nil {
		t.Fatalf("%+v %v", o, err)
	}
	lv := o.get(w.web)
	if lv.RoleOf(w.sara.id()) == RoleAdmin {
		t.Fatalf("Lin's machine: Sara is %q, K is %q", lv.RoleOf(w.sara.id()), lv.Latest(".env").Content)
	}
}
