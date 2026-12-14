package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/engine"
)

// S2 exit criterion (SYNC-RULES.md): two machines run the same project on
// different PORTs with no conflict, while the daemons keep everything else
// in sync both ways. Keep and undo go through the app's API.
func TestTwoMachinesTwoPorts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	deskHome, desk := joinMachine(t, ctx, r, "desk", "")
	laptopEnv, deskEnv := filepath.Join(r.root, ".env"), filepath.Join(desk, ".env")
	ld := start(t, r.laptop)
	dd := start(t, deskHome)
	da := newAPI(t, dd)
	eventually(t, "the desk to see its checkout", func() bool { return len(dd.Snapshot().Checkouts) == 1 })

	// The desk keeps PORT, from the app, then moves to 4000. (Edited first,
	// a source machine would send 4000 everywhere within a second.)
	eventually(t, "the desk's .env", fileIs(deskEnv, env1))
	var c engine.Change
	if code := da.call("POST", "/v1/keep", KeepRequest{Root: desk, Path: ".env", Keys: []string{"PORT"}, Keep: true}, &c); code != 200 || c.Action != "kept" {
		t.Fatalf("keep: %d %+v", code, c)
	}
	os.WriteFile(deskEnv, []byte(strings.Replace(env1, "PORT=3000", "PORT=4000", 1)), 0o600)
	stays(t, laptopEnv, env1, "the desk's own PORT reached the laptop")

	// The laptop moves to 5000 and rotates a key.
	laptopEdit := strings.Replace(strings.Replace(env1, "PORT=3000", "PORT=5000", 1), "sk_test_1", "sk_test_2", 1)
	os.WriteFile(laptopEnv, []byte(laptopEdit), 0o600)
	deskWant := strings.Replace(laptopEdit, "PORT=5000", "PORT=4000", 1)
	eventually(t, "the desk to take the key and keep its PORT", fileIs(deskEnv, deskWant))

	// The desk edits its own PORT: it stays there.
	deskEdit := strings.Replace(deskWant, "PORT=4000", "PORT=4001", 1)
	os.WriteFile(deskEnv, []byte(deskEdit), 0o600)
	stays(t, laptopEnv, laptopEdit, "the desk's own PORT reached the laptop")
	stays(t, deskEnv, deskEdit, "the desk's own PORT was overwritten")

	noConflicts := func(d *Daemon) bool {
		for _, co := range d.Snapshot().Checkouts {
			for _, f := range co.Files {
				if f.State != engine.Synced {
					return false
				}
			}
		}
		return true
	}
	eventually(t, "both machines synced, no conflict", func() bool { return noConflicts(ld) && noConflicts(dd) })

	// The laptop's app sees the desk keeps PORT, and can undo its rotation.
	m := waitModel(t, ld, func(m *Model) bool {
		for _, k := range m.Projects[0].Files[0].Keys {
			if k.Key == "PORT" && strings.Join(k.KeptBy, ",") == "desk" {
				return true
			}
		}
		return false
	})
	var rotation Event
	for _, e := range m.Projects[0].History {
		if e.Machine == "" && strings.Join(e.Changed, ",") == "PORT,STRIPE_KEY" {
			rotation = e
		}
	}
	if rotation.Seq == 0 {
		t.Fatalf("history: %+v", m.Projects[0].History)
	}
	la := newAPI(t, ld)
	if code := la.call("POST", "/v1/undo", UndoRequest{VaultID: rotation.VaultID, Seq: rotation.Seq}, &c); code != 200 || c.Action != "undone" {
		t.Fatalf("undo: %d %+v", code, c)
	}
	eventually(t, "the undo on the laptop", fileIs(laptopEnv, env1))
	eventually(t, "the undo on the desk, keeping its PORT", fileIs(deskEnv, strings.Replace(env1, "PORT=3000", "PORT=4001", 1)))

	// Unkeep from the app: the desk takes the shared PORT.
	if code := da.call("POST", "/v1/keep", KeepRequest{Root: desk, Path: ".env", Keys: []string{"PORT"}}, &c); code != 200 || c.Action != "unkept" {
		t.Fatalf("unkeep: %d %+v", code, c)
	}
	eventually(t, "the desk back on the shared PORT", fileIs(deskEnv, env1))
}
