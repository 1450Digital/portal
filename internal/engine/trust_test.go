package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// Accepting an invite on one machine is enough for all of an account's
// machines: those it has, and those it adds later (PROTOCOL.md §5.7).
func TestInviteCountsOnEveryMachine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	give(t, ctx, w.mo, team, w.web, RoleWriter)
	had := addMachine(t, ctx, w.sara, "sara-vps")
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	want(t, "sara reads", sees(t, ctx, w.sara), "web=web:writer")
	want(t, "the machine sara had reads", sees(t, ctx, had), "web=web:writer")
	later := addMachine(t, ctx, had, "sara-mini") // by one that never accepted anything
	want(t, "a machine added later reads", sees(t, ctx, later), "web=web:writer")

	// Once told, nothing more is written.
	for _, m := range []*machine{w.sara, had, later} {
		settled(t, ctx, m)
	}
	av, _, err := w.sara.e.accountVault(ctx)
	if err != nil || av == nil {
		t.Fatalf("account vault: %v %v", av, err)
	}
	for _, m := range []*machine{w.sara, had, later} {
		settled(t, ctx, m)
		o, err := m.e.OpenAll(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.e.ShareTrust(ctx, o.Vaults); err != nil {
			t.Fatal(err)
		}
	}
	after := openVault(t, ctx, w.sara, av.ID)
	if after.head.Seq != av.head.Seq {
		t.Fatalf("the record was written again: %d then %d", av.head.Seq, after.head.Seq)
	}
	if news, err := w.sara.e.GetsNewProjects(ctx); err != nil || !news[had.e.Device.ID()] || !news[later.e.Device.ID()] {
		t.Fatalf("gets new projects: %v %v", news, err)
	}
}

// Someone who accepted before this was recorded, and an account with two
// account vaults made at once.
func TestTrustToldLater(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	joinProject(t, ctx, w.mo, w.web, w.sara, "Sara", RoleWriter)
	vps := addMachine(t, ctx, w.sara, "sara-vps")
	for _, v := range mustOpenAll(t, ctx, w.sara) {
		if v.Kind == kindAccount { // as an older client left it
			if _, err := v.write(ctx, "delete", trustPath, nil, v.Latest(trustPath).Seq); err != nil {
				t.Fatal(err)
			}
		}
	}
	vps.e.Client.SetOwner(w.web, w.mo.id())
	if _, err := vps.e.OpenVault(ctx, w.web); !errors.Is(err, ErrNotTrusted) {
		t.Fatalf("before it's told: %v", err)
	}
	if _, err := w.sara.e.createVault(ctx, projectMeta{Kind: kindAccount}, []string{w.sara.e.Device.ID(), vps.e.Device.ID()}); err != nil {
		t.Fatal(err)
	}
	if err := w.sara.e.ShareTrust(ctx, mustOpenAll(t, ctx, w.sara)); err != nil {
		t.Fatal(err)
	}
	want(t, "sara's vps reads", sees(t, ctx, vps), "web=web:writer")
}

// A machine given one shared project trusts its owner for that one only.
func TestChosenSharedProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := startRelay(t)
	w := newWorld(t, ctx, url)
	joinProject(t, ctx, w.mo, w.web, w.sara, "Sara", RoleWriter)
	box := joinFor(t, ctx, w.sara, url, []string{w.web})
	want(t, "the box reads", sees(t, ctx, box), "web=web:writer")
	if box.e.trustsOwner(w.mo.id()) {
		t.Fatal("a machine given one project trusts its owner for every one")
	}
	av, limited, err := box.e.accountVault(ctx)
	if err != nil || av != nil || !limited {
		t.Fatalf("the box reads the account vault: %v %v %v", av, limited, err)
	}
	news, err := w.sara.e.GetsNewProjects(ctx)
	if err != nil || news[box.e.Device.ID()] {
		t.Fatalf("gets new projects: %v %v", news, err)
	}
	for _, v := range mustOpenAll(t, ctx, w.sara) {
		if v.Kind == kindAccount && slices.Contains(v.Access(), box.e.Device.ID()) {
			t.Fatal("the box is on the account vault's access list")
		}
	}
}

// The second machine only pulls, without a daemon, and a vault shared by
// someone no machine accepted an invite from is still refused on both.
func TestSecondMachinePullsAndStrangersStayOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := startRelay(t)
	laptop := newLaptopAt(t, ctx, url)
	sara := newTeammate(t, ctx, url, "sara-mbp")
	vps := addMachine(t, ctx, sara, "sara-vps")
	invite(t, ctx, laptop, sara, RoleWriter)
	pull(t, ctx, vps)
	if readFile(t, vps.root, ".env") != laptopEnv {
		t.Fatal("sara's second machine didn't get the project")
	}

	lin := person(t, ctx, url, "Lin")
	theirs := newProject(t, ctx, lin, "git@github.com:acme/trap.git", "K=trap\n")
	if err := lin.e.Client.SetMembers(ctx, theirs.ID, []string{sara.e.Config.AccountID}, nil); err != nil {
		t.Fatal(err)
	}
	for _, m := range []*machine{sara, vps} {
		settled(t, ctx, m)
		m.e.Client.SetOwner(theirs.ID, lin.id())
		if _, err := m.e.OpenVault(ctx, theirs.ID); !errors.Is(err, ErrNotTrusted) {
			t.Fatalf("opened a stranger's project: %v", err)
		}
	}
}

// joinProject has from invite who into one project, and who accept.
func joinProject(t *testing.T, ctx context.Context, from *machine, vault string, who *machine, name, role string) {
	t.Helper()
	codes, done := make(chan string, 1), make(chan error, 1)
	go func() {
		_, err := from.e.Invite(ctx, openVault(t, ctx, from, vault), InviteOptions{Role: role, Name: "Mo", ShowCode: func(c string) { codes <- c }})
		done <- err
	}()
	if _, err := who.e.AcceptInvite(ctx, <-codes, AcceptOptions{Name: name}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("invite: %v", err)
	}
}

func mustOpenAll(t *testing.T, ctx context.Context, m *machine) []*Vault {
	t.Helper()
	o, err := m.e.OpenAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return o.Vaults
}
