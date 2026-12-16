package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

// The relay is honest. Sara is an admin of Mo's own team and was taken out
// of his project. She makes a vault of hers with the project's ID, tells the
// team that she owns it, and Mo's next push goes to her.
func TestAttackRemovedMemberGetsOwnersPushes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL, store := hostileRelay(t)
	mo := newLaptopAt(t, ctx, relayURL)
	sara := person(t, ctx, relayURL, "Sara")
	id := mo.session(ctx).Shared.ID
	team := newTeam(t, ctx, mo, "Design", "Mo").ID
	joinTeam(t, ctx, mo, team, sara, "Sara")
	if _, err := mo.e.SetTeamRole(ctx, openVault(t, ctx, mo, team), "Sara", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	give(t, ctx, mo, team, id, RoleReader)
	sees(t, ctx, sara)
	pull(t, ctx, mo)
	if _, _, err := mo.e.RemoveMember(ctx, openVault(t, ctx, mo, id), "Sara"); err != nil {
		t.Fatal(err)
	}
	want(t, "out", sees(t, ctx, sara), "")
	if mo.e.trustsOwner(sara.id()) {
		t.Fatal("Mo never took an invite from Sara")
	}

	// Her vault, with what she last read in it.
	content := []byte(laptopEnv)
	if err := sara.e.Client.CreateVault(ctx, id); err == nil {
		t.Fatal("the relay gave out an ID someone else has")
	}
	if err := store.CreateVault(ctx, sara.id(), id); err != nil {
		t.Fatal(err)
	}
	sara.e.Client.SetOwner(id, "") // hers
	k, _ := vault.NewKey(id, 1)
	var gs []vault.Grant
	for _, m := range []*machine{sara, mo} {
		g, err := k.GrantTo(sara.e.Device, m.e.Device.Public())
		if err != nil {
			t.Fatal(err)
		}
		gs = append(gs, g)
	}
	if err := sara.e.Client.SetMembers(ctx, id, []string{mo.id()}, nil); err != nil {
		t.Fatal(err)
	}
	if err := sara.e.Client.PutGrants(ctx, id, gs); err != nil {
		t.Fatal(err)
	}
	ev := &Vault{ID: id, Owner: sara.id(), e: sara.e, keys: map[uint64]*vault.Key{1: k}, head: vaultlog.EmptyHead(), latest: map[string]*Version{}}
	b, _ := json.Marshal(projectMeta{ProjectID: "github.com/acme/storefront-api"})
	if _, err := ev.write(ctx, vaultlog.OpPut, projectMetaPath, b, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := ev.write(ctx, vaultlog.OpPut, ".env", content, 0); err != nil {
		t.Fatal(err)
	}
	if err := openVault(t, ctx, sara, team).setTeamMeta(ctx, func(m *teamMeta) error {
		m.Projects = []TeamProject{{Vault: id, Owner: sara.id(), Project: "x"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Mo's daemon syncs, and he edits his .env.
	runTeams(t, ctx, mo)
	p, _ := mo.h.Checkouts()
	s, err := mo.e.OpenCheckout(ctx, p[0])
	if err != nil {
		t.Fatalf("Mo's checkout doesn't open any more: %v", err)
	}
	_, perr := s.Pull(ctx)
	writeFile(t, mo.root, ".env", laptopEnv+"NEW_SECRET=mos-own\n")
	s.Reload()
	_, serr := s.Push(ctx)
	sara.e.Client.SetOwner(id, "")
	es, err := sara.e.Client.Log(ctx, id, 2, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, en := range es {
		if _, c, err := k.OpenFile(en.Seq, en.Ciphertext); err == nil && strings.Contains(string(c), "mos-own") {
			t.Fatalf("Sara, taken out of the project, decrypts what Mo just pushed to it, NEW_SECRET included (pull: %v, push: %v)", perr, serr)
		}
	}
	t.Logf("pull %v, push %v", perr, serr)
}
