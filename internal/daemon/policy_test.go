package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A1 exit criterion (SYNC-RULES.md): a follower set from the laptop takes
// effect on the VPS, and the VPS can't undo it.
func TestFollowerSetFromTheLaptop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	vpsHome, vps := joinMachine(t, ctx, r, "vps", "")
	laptopEnv, vpsEnv := filepath.Join(r.root, ".env"), filepath.Join(vps, ".env")
	ld := start(t, r.laptop)
	vd := start(t, vpsHome)
	la, va := newAPI(t, ld), newAPI(t, vd)
	sends := func(d *Daemon) func() bool {
		return func() bool {
			cos := d.Snapshot().Checkouts
			return len(cos) == 1 && cos[0].Sends
		}
	}
	eventually(t, "the vps to send, as a source", sends(vd))

	// From the laptop's app: the vps follows.
	m := waitModel(t, ld, func(m *Model) bool { return len(m.Projects) == 1 })
	vaultID := m.Projects[0].VaultID
	vpsID := vd.e.Device.ID()
	if code := la.call("POST", "/v1/policy", PolicyRequest{VaultID: vaultID, Device: vpsID, Follower: true}, nil); code != 200 {
		t.Fatalf("laptop sets the vps a follower: %d", code)
	}
	eventually(t, "the vps to stop sending", func() bool { return !sends(vd)() && len(vd.Snapshot().Checkouts) == 1 })

	// An edit on the vps stays there.
	edit := strings.Replace(env1, "PORT=3000", "PORT=9000", 1)
	os.WriteFile(vpsEnv, []byte(edit), 0o600)
	stays(t, laptopEnv, env1, "the follower's edit reached the laptop")

	// The vps can't undo it, nor change who settles or reads.
	for what, req := range map[string]PolicyRequest{
		"make itself a source": {VaultID: vaultID, Device: vpsID},
		"choose settlers":      {VaultID: vaultID, Settlers: &[]string{vpsID}},
		"demote the laptop":    {VaultID: vaultID, Device: r.e.Device.ID(), Follower: true},
	} {
		if code := va.call("POST", "/v1/policy", req, nil); code == 200 {
			t.Errorf("the vps could %s", what)
		}
	}
	if code := va.call("POST", "/v1/access", AccessRequest{VaultID: vaultID, Device: r.e.Device.ID()}, nil); code == 200 {
		t.Error("the vps took the laptop's access away")
	}
	vm := waitModel(t, vd, func(m *Model) bool { return len(m.Projects) == 1 })
	if p := vm.Projects[0].Policy; p.Admin || !slices.Contains(p.Followers, vpsID) || p.SetBy != "macbook-pro" {
		t.Fatalf("vps sees the rules as %+v", p)
	}

	// The laptop's history says who did it.
	m = waitModel(t, ld, func(m *Model) bool {
		for _, e := range m.Projects[0].History {
			if e.Policy != nil && strings.Join(e.Policy.Followers, ",") == "vps" && e.By == "macbook-pro" {
				return true
			}
		}
		return false
	})

	// The laptop makes it a source again: its edit goes out.
	if code := la.call("POST", "/v1/policy", PolicyRequest{VaultID: vaultID, Device: vpsID}, nil); code != 200 {
		t.Fatalf("laptop sets the vps a source: %d", code)
	}
	eventually(t, "the vps's edit on the laptop", fileIs(laptopEnv, edit))
}
