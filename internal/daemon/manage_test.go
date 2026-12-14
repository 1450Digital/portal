package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
)

// The app's access, session and delete actions, through the local API.
func TestManageFromApp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	deskHome, _ := joinMachine(t, ctx, r, "desk", "")
	d := start(t, r.laptop)
	a := newAPI(t, d)
	deskEngine, err := engine.Load(ctx, deskHome)
	if err != nil {
		t.Fatal(err)
	}
	desk := deskEngine.Device.ID()

	m := waitModel(t, d, func(m *Model) bool { return len(m.Machines) == 2 && len(m.Projects) == 1 })
	vault := m.Projects[0].VaultID
	project := func(m *Model) *Project {
		if len(m.Projects) != 1 {
			return nil
		}
		return &m.Projects[0]
	}

	// Take the project away from the desk, then give it back.
	if code := a.call("POST", "/v1/access", AccessRequest{VaultID: vault, Device: desk, Give: false}, nil); code != 200 {
		t.Fatalf("remove access: %d", code)
	}
	waitModel(t, d, func(m *Model) bool {
		p := project(m)
		return p != nil && !slices.Contains(p.Access, desk) && p.Sync[desk].State == "none"
	})
	if code := a.call("POST", "/v1/access", AccessRequest{VaultID: vault, Device: desk, Give: true}, nil); code != 200 {
		t.Fatalf("give access: %d", code)
	}
	waitModel(t, d, func(m *Model) bool { p := project(m); return p != nil && slices.Contains(p.Access, desk) })
	if code := a.call("POST", "/v1/access", AccessRequest{VaultID: vault, Device: "no-such-machine", Give: true}, nil); code < 400 {
		t.Fatalf("access for an unknown machine: %d", code)
	}

	// New projects.
	if code := a.call("POST", "/v1/devices/"+desk+"/new-projects", map[string]bool{"on": false}, nil); code != 200 {
		t.Fatalf("new projects off: %d", code)
	}
	waitModel(t, d, func(m *Model) bool {
		for _, mc := range m.Machines {
			if mc.ID == desk {
				return !mc.NewProjects
			}
		}
		return false
	})

	// Agent sessions: made, listed, refused for an unknown key or a
	// repeated name, revoked.
	var made NewSession
	if code := a.call("POST", "/v1/sessions", NewSessionRequest{Name: "claude", VaultID: vault, Reveal: []string{"PORT"}, TTL: "1h"}, &made); code != 200 {
		t.Fatalf("new session: %d", code)
	}
	if !strings.HasPrefix(made.Token, "pst_") || made.Session.State != "active" || strings.Join(made.Session.Reveal, ",") != "PORT" {
		t.Fatalf("made: %+v", made.Session)
	}
	if code := a.call("POST", "/v1/sessions", NewSessionRequest{Name: "other", VaultID: vault, Reveal: []string{"NOPE"}}, nil); code < 400 {
		t.Fatalf("a session revealing an unknown key: %d", code)
	}
	if code := a.call("POST", "/v1/sessions", NewSessionRequest{Name: "claude", VaultID: vault}, nil); code < 400 {
		t.Fatalf("a second active session called claude: %d", code)
	}
	var list Sessions
	a.call("GET", "/v1/sessions", nil, &list)
	if len(list.Sessions) != 1 || list.Sessions[0].ID != made.Session.ID || len(list.Log) == 0 {
		t.Fatalf("sessions: %+v", list)
	}
	if strings.Contains(strings.ToLower(list.Log[0].Detail), made.Token) {
		t.Fatal("the log holds the token")
	}
	if code := a.call("POST", "/v1/sessions/"+made.Session.ID+"/revoke", nil, nil); code != 200 {
		t.Fatalf("revoke session: %d", code)
	}
	a.call("GET", "/v1/sessions", nil, &list)
	if list.Sessions[0].State != "revoked" {
		t.Fatalf("after revoke: %+v", list.Sessions[0])
	}

	// Delete the project: it leaves the model, and the file stays.
	if code := a.call("POST", "/v1/projects/"+vault+"/delete", nil, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	waitModel(t, d, func(m *Model) bool { return len(m.Projects) == 0 })
	if got := read(filepath.Join(r.root, ".env")); got != env1 {
		t.Fatalf("deleting the project changed the file: %q", got)
	}
}

// A follower's edit shows as unsent within a tick, not at the next full sync.
func TestKeptEditShowsAtOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	vpsHome, vps := joinMachine(t, ctx, r, "hetzner-agents-1", home.RoleFollower)
	d := &Daemon{Home: vpsHome, Log: quiet(), Every: fast, ScanHome: t.TempDir()}
	d.Every.Sync = time.Hour // only the first sync, and the file ticks
	run(t, d)
	unsent := func() bool {
		for _, co := range d.Snapshot().Checkouts {
			if co.Root == vps && len(co.Files) == 1 {
				return co.Files[0].Unsent
			}
		}
		return false
	}
	eventually(t, "the first sync", func() bool { return len(d.Snapshot().Checkouts) == 1 })
	if unsent() {
		t.Fatal("unsent before any edit")
	}
	env := filepath.Join(vps, ".env")
	os.WriteFile(env, []byte(env1+"DEBUG=1\n"), 0o600)
	eventually(t, "the edit to show as unsent", unsent)
	os.WriteFile(env, []byte(env1), 0o600)
	eventually(t, "the undone edit to show as sent", func() bool { return !unsent() })
}
