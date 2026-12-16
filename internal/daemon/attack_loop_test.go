package daemon

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
)

// A VPS that followed when an environment was made, and sends again since:
// its daemon writes to the environment as fast as it can, for ever.
func TestAttackDaemonLoops(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	vh, _ := joinMachine(t, ctx, r, "mo-vps", "")
	e, err := engine.Load(ctx, r.laptop)
	if err != nil {
		t.Fatal(err)
	}
	vs, err := e.ReadableVaults(ctx)
	if err != nil || len(vs) != 1 {
		t.Fatal(err)
	}
	ve, err := engine.Load(ctx, vh)
	if err != nil {
		t.Fatal(err)
	}
	vps := ve.Device.ID()
	if err := e.SetFollower(ctx, vs[0], vps, true); err != nil {
		t.Fatal(err)
	}
	ev, err := e.AddEnv(ctx, vs[0], "qa", engine.AddEnvOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.SetFollower(ctx, vs[0], vps, false); err != nil {
		t.Fatal(err)
	}
	// The VPS is the one that shares the project: it makes a team.
	ve, _ = engine.Load(ctx, vh)
	dev, err := ve.OpenVault(ctx, vs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	team, err := ve.CreateTeam(ctx, "Design", "Mo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ve.GiveTeam(ctx, team, dev, engine.TeamAccess{Role: engine.RoleReader}); err != nil {
		t.Fatal(err)
	}
	sara, err := engine.CreateAccount(ctx, home.At(filepath.Join(t.TempDir(), "portal")), r.relayURL, "sara-mbp", "")
	if err != nil {
		t.Fatal(err)
	}
	codes, done := make(chan string, 1), make(chan error, 1)
	go func() {
		_, _, err := ve.InviteToTeam(ctx, team, engine.InviteOptions{ShowCode: func(c string) { codes <- c }})
		done <- err
	}()
	if _, err := sara.AcceptInvite(ctx, <-codes, engine.AcceptOptions{Name: "Sara"}); err != nil {
		t.Fatal(err)
	}
	t.Logf("invite: %v", <-done)

	head := func() uint64 {
		v, err := e.OpenVault(ctx, ev.ID)
		if err != nil {
			t.Fatal(err)
		}
		return v.Head()
	}
	start(t, vh)
	time.Sleep(2 * time.Second)
	a := head()
	time.Sleep(5 * time.Second)
	if b := head(); b != a {
		t.Fatalf("the VPS's daemon, with nothing to do, wrote %d entries to qa in 5 seconds", b-a)
	}
}
