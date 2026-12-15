package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/vaultlog"
)

// A1 at the engine level: a follower set from the laptop takes effect on the
// VPS, and the VPS can't undo it.
func TestFollowerSetByAdmin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	vpsID, laptopID := vps.e.Device.ID(), laptop.e.Device.ID()
	ls := laptop.session(ctx)
	vs := vps.session(ctx)
	vs.Pull(ctx)
	if vps.e.Follows(vs.Vault) {
		t.Fatal("follows before anyone said so")
	}

	if err := laptop.e.SetFollower(ctx, ls.Vault, vpsID, true); err != nil {
		t.Fatal(err)
	}
	vs = vps.session(ctx)
	if !vps.e.Follows(vs.Vault) || vs.Sends() || vps.e.MaySettle(vs.Vault) {
		t.Fatalf("vps after the laptop made it a follower: follows=%v sends=%v", vps.e.Follows(vs.Vault), vs.Sends())
	}

	// The VPS can't step back up, nor change who reads the project.
	for name, err := range map[string]error{
		"make itself a source": vps.e.SetFollower(ctx, vs.Vault, vpsID, false),
		"demote the laptop":    vps.e.SetFollower(ctx, vs.Vault, laptopID, true),
		"choose settlers":      vps.e.SetSettlers(ctx, vs.Vault, []string{vpsID}),
		"take the laptop out":  vps.e.RemoveAccess(ctx, vs.Vault, laptop.e.Device.Public()),
		"delete the project":   vps.e.DeleteProject(ctx, vs.Vault),
	} {
		if !errors.Is(err, ErrNotAdmin) {
			t.Errorf("vps could %s: %v", name, err)
		}
	}

	// A changed build writes the policy anyway: every machine ignores it.
	b, _ := json.Marshal(Policy{})
	if _, err := vs.Vault.write(ctx, vaultlog.OpPut, policyPath, b, vs.Vault.Latest(policyPath).Seq); err != nil {
		t.Fatal(err)
	}
	for _, m := range []*machine{laptop, vps} {
		s := m.session(ctx)
		if !s.Vault.Policy().Follower(vpsID) || len(s.Vault.IgnoredPolicy()) != 1 || s.Vault.IgnoredPolicy()[0].Author != vpsID {
			t.Fatalf("%s took the follower's own policy: %+v ignored=%d", m.e.Device.Public().Name, s.Vault.Policy(), len(s.Vault.IgnoredPolicy()))
		}
	}
	if !vps.e.Follows(vps.session(ctx).Vault) {
		t.Fatal("the vps stepped up")
	}

	// The laptop can't leave the project with no machine that sends.
	ls = laptop.session(ctx)
	if err := laptop.e.SetFollower(ctx, ls.Vault, laptopID, true); err == nil {
		t.Fatal("every machine became a follower")
	}

	// The laptop makes it a source again. Its own setting no longer counts:
	// the policy has named it.
	if err := laptop.e.SetFollower(ctx, ls.Vault, vpsID, false); err != nil {
		t.Fatal(err)
	}
	vps.e.Config.Role = home.RoleFollower
	vs = vps.session(ctx)
	if err := vps.e.RecordRole(ctx, vs.Vault); err != nil {
		t.Fatal(err)
	}
	if vps.e.Follows(vs.Vault) {
		t.Fatal("the vps's own setting overrode the policy")
	}
	if by, _ := vs.Vault.PolicySetBy(); by != laptopID {
		t.Fatalf("policy set by %s", by)
	}
}

// A follower from before A1 records its own role: stepping down is allowed.
func TestFollowerRecordsItself(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	vps.e.Config.Role = home.RoleFollower
	vs := vps.session(ctx)
	if !vps.e.Follows(vs.Vault) {
		t.Fatal("own setting not used")
	}
	if err := vps.e.RecordRole(ctx, vs.Vault); err != nil {
		t.Fatal(err)
	}
	ls := laptop.session(ctx)
	if p := ls.Vault.Policy(); !p.Follower(vps.e.Device.ID()) || len(ls.Vault.IgnoredPolicy()) != 0 {
		t.Fatalf("laptop sees %+v", p)
	}
	// From now on the policy decides, on the VPS too.
	vps.e.Config.Role = home.RoleSource
	if !vps.e.Follows(vps.session(ctx).Vault) {
		t.Fatal("own setting made it a source again")
	}
}

// Only the machines an admin chose settle conflicts with their own value;
// the others take the shared value or keep their own.
func TestOnlySettlersSettle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, desk := newPair(t, ctx)
	ls := laptop.session(ctx)
	if err := laptop.e.SetSettlers(ctx, ls.Vault, []string{laptop.e.Device.ID()}); err != nil {
		t.Fatal(err)
	}
	ds := desk.session(ctx)
	ds.Pull(ctx)
	base := readFile(t, desk.root, ".env")
	writeFile(t, desk.root, ".env", strings.Replace(base, "PORT=3000", "PORT=4000", 1))
	writeFile(t, laptop.root, ".env", strings.Replace(base, "PORT=3000", "PORT=5000", 1))
	if ch, err := laptop.session(ctx).Push(ctx); err != nil || actions(ch) != ".env:pushed" {
		t.Fatalf("laptop push: %v %v", actions(ch), err)
	}
	ds = desk.session(ctx)
	ds.Pull(ctx)
	if f := status(t, ds, ".env"); f.State != Conflict {
		t.Fatalf("desk: %+v", f)
	}
	if _, err := ds.Resolve(ctx, ".env", func(string) envfile.Side { return envfile.Mine }); !errors.Is(err, ErrSettle) {
		t.Fatalf("desk settled with its own value: %v", err)
	}
	if !strings.Contains(readFile(t, desk.root, ".env"), "PORT=4000") {
		t.Fatal("the refused resolve changed the file")
	}
	if c, err := ds.Resolve(ctx, ".env", func(string) envfile.Side { return envfile.Own }); err != nil || c.Action != "resolved" {
		t.Fatalf("desk keeps its own: %+v %v", c, err)
	}
	if f := status(t, ds, ".env"); f.State != Synced || strings.Join(f.Kept, ",") != "PORT" {
		t.Fatalf("desk after keeping its own: %+v", f)
	}
}

// The owner's only machine can't become a follower just because a
// teammate's machine still sends: the teammate couldn't make it a source
// again, and the project would have no one to run it. An admin's machine
// that sends can, so then it may.
func TestOwnerKeepsAMachineThatSends(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	laptop, relayURL := newLaptop(t, ctx)
	sara := newTeammate(t, ctx, relayURL, "sara-mbp")
	invite(t, ctx, laptop, sara, RoleWriter)
	pull(t, ctx, sara)

	s := laptop.session(ctx)
	err := laptop.e.SetFollower(ctx, s.Dev, laptop.e.Device.ID(), true)
	if err == nil || !strings.Contains(err.Error(), "owner or admins") {
		t.Fatalf("the owner's only machine became a follower: %v", err)
	}
	if laptop.e.Follows(s.Dev) {
		t.Fatal("it follows anyway")
	}

	if _, err := laptop.e.SetRole(ctx, s.Dev, "Sara", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	pull(t, ctx, sara)
	s = laptop.session(ctx)
	if err := laptop.e.SetFollower(ctx, s.Dev, laptop.e.Device.ID(), true); err != nil {
		t.Fatalf("with an admin whose machine sends: %v", err)
	}
}
