package engine

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/vaultlog"
)

// newProject puts a repo with an .env on Portal from m.
func newProject(t *testing.T, ctx context.Context, m *machine, remote, env string) *Vault {
	t.Helper()
	root := repo(t, remote)
	writeFile(t, root, ".env", env)
	p, _ := project.Detect(root, "")
	s, _, err := m.e.InitProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, []string{".env"}); err != nil {
		t.Fatal(err)
	}
	return s.Vault
}

// reads returns the newest .env m can read from the vault, from a fresh
// load as a new command would, or the error it gets.
func reads(t *testing.T, ctx context.Context, m *machine, vaultID string) (string, error) {
	t.Helper()
	e, err := Load(ctx, m.h)
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.OpenVault(ctx, vaultID)
	if err != nil {
		return "", err
	}
	if l := v.Latest(".env"); l != nil {
		return string(l.Content), nil
	}
	return "", nil
}

// joinFor has approver approve a new machine by code for the given vaults
// only (nil: all).
func joinFor(t *testing.T, ctx context.Context, approver *machine, relayURL string, vaults []string) *machine {
	t.Helper()
	m := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal")), root: repo(t, "https://github.com/acme/storefront-api")}
	code, done := startJoin(t, ctx, m.h, relayURL, ModeInject)
	if _, _, err := approver.e.ApprovePairingWith(ctx, code, func(JoinRequest) Decision {
		return Decision{Approve: true, Vaults: vaults}
	}); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	m.e = r.e
	return m
}

// A machine approved for chosen projects gets only those: not the projects
// made later, and not, through a key rotation, any other one.
func TestMachineForChosenProjects(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	laptop, relayURL := newLaptop(t, ctx)
	storefront := laptop.session(ctx).Vault
	admin := newProject(t, ctx, laptop, "git@github.com:acme/admin.git", "ADMIN_TOKEN=a1\n")

	vps := joinFor(t, ctx, laptop, relayURL, []string{storefront.ID})
	desk := joinFor(t, ctx, laptop, relayURL, nil)
	if _, err := reads(t, ctx, vps, storefront.ID); err != nil {
		t.Fatalf("chosen project: %v", err)
	}
	if _, err := reads(t, ctx, vps, admin.ID); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("project not chosen: %v", err)
	}

	news, _ := laptop.e.GetsNewProjects(ctx)
	if news[vps.e.Device.ID()] || !news[desk.e.Device.ID()] || !news[laptop.e.Device.ID()] {
		t.Fatalf("gets new projects: %v", news)
	}
	billing := newProject(t, ctx, laptop, "git@github.com:acme/billing.git", "BILLING=1\n")
	if _, err := reads(t, ctx, vps, billing.ID); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("limited machine got a new project: %v", err)
	}
	if got, err := reads(t, ctx, desk, billing.ID); err != nil || got != "BILLING=1\n" {
		t.Fatalf("full machine: %q %v", got, err)
	}

	// Removing a machine rotates every project's key. The new keys go to
	// those that had the project, not to every machine left.
	if _, err := laptop.e.RevokeDevice(ctx, desk.e.Device.ID()); err != nil {
		t.Fatal(err)
	}
	for _, v := range []*Vault{admin, billing} {
		if gs, err := vps.e.Client.Grants(ctx, v.ID); err != nil || len(gs) != 0 {
			t.Fatalf("%s reached the limited machine through a rotation: %d keys %v", v.ProjectID, len(gs), err)
		}
	}
	if _, err := reads(t, ctx, vps, storefront.ID); err != nil {
		t.Fatalf("rotation took away a chosen project: %v", err)
	}

	// The limited machine can't lift its own limit.
	var err error
	if vps.e, err = Load(ctx, vps.h); err != nil {
		t.Fatal(err)
	}
	if err := vps.e.SetGetsNewProjects(ctx, vps.e.Device.Public(), true); !errors.Is(err, ErrLimited) {
		t.Fatalf("limited machine changed its own limit: %v", err)
	}
	// Its new projects go to the machines that have everything it has.
	ownRoot := repo(t, "git@github.com:acme/vps-tools.git")
	writeFile(t, ownRoot, ".env", "T=1\n")
	p, _ := project.Detect(ownRoot, "")
	vs, _, err := vps.e.InitProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reads(t, ctx, laptop, vs.Vault.ID); err != nil {
		t.Fatalf("laptop can't read the limited machine's new project: %v", err)
	}

	// Turned back on: it gets the next new project, still not the old ones.
	if err := laptop.e.SetGetsNewProjects(ctx, vps.e.Device.Public(), true); err != nil {
		t.Fatal(err)
	}
	ops := newProject(t, ctx, laptop, "git@github.com:acme/ops.git", "OPS=1\n")
	if _, err := reads(t, ctx, vps, ops.ID); err != nil {
		t.Fatalf("machine turned back on: %v", err)
	}
	if _, err := reads(t, ctx, vps, admin.ID); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("turning it on gave it old projects: %v", err)
	}
}

// Giving one project to a machine, and taking it away again.
func TestGiveAndRemoveAccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	if err := laptop.e.SetGetsNewProjects(ctx, vps.e.Device.Public(), false); err != nil {
		t.Fatal(err)
	}
	if err := laptop.e.SetGetsNewProjects(ctx, laptop.e.Device.Public(), false); err == nil {
		t.Fatal("this machine turned itself off")
	}
	admin := newProject(t, ctx, laptop, "git@github.com:acme/admin.git", "ADMIN_TOKEN=a1\n")
	if _, err := reads(t, ctx, vps, admin.ID); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("turned off, still got a new project: %v", err)
	}

	d, _ := laptop.e.Chain.Device(vps.e.Device.ID())
	if err := laptop.e.GiveAccess(ctx, admin, d); err != nil {
		t.Fatal(err)
	}
	if got, err := reads(t, ctx, vps, admin.ID); err != nil || got != "ADMIN_TOKEN=a1\n" {
		t.Fatalf("given: %q %v", got, err)
	}
	if err := laptop.e.RemoveAccess(ctx, admin, laptop.e.Device.Public()); !errors.Is(err, ErrSelf) {
		t.Fatalf("removed itself: %v", err)
	}
	if err := laptop.e.RemoveAccess(ctx, admin, d); err != nil {
		t.Fatal(err)
	}
	// Written after the removal: the VPS can't read it.
	s := openVault(t, ctx, laptop, admin.ID)
	if _, err := s.write(ctx, vaultlog.OpPut, ".env", []byte("ADMIN_TOKEN=a2\n"), s.Latest(".env").Seq); err != nil {
		t.Fatal(err)
	}
	if _, err := reads(t, ctx, vps, admin.ID); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("removed machine reads new writes: %v", err)
	}
	if got, err := reads(t, ctx, laptop, admin.ID); err != nil || got != "ADMIN_TOKEN=a2\n" {
		t.Fatalf("laptop after the removal: %q %v", got, err)
	}
}

func openVault(t *testing.T, ctx context.Context, m *machine, id string) *Vault {
	t.Helper()
	v, err := m.e.OpenVault(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Deleting a project: no machine lists or syncs it, files stay on disk, and
// init starts a new project.
func TestDeleteProject(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	s := laptop.session(ctx)
	old := s.Vault.ID
	if err := laptop.e.DeleteProject(ctx, s.Vault); err != nil {
		t.Fatal(err)
	}
	if readFile(t, laptop.root, ".env") != laptopEnv {
		t.Fatal("deleting touched the file")
	}
	if cos, _ := laptop.h.Checkouts(); len(cos) != 0 {
		t.Fatalf("checkout still tracked: %+v", cos)
	}
	for _, m := range []*machine{laptop, vps} {
		e, _ := Load(ctx, m.h)
		if vs, err := e.ReadableVaults(ctx); err != nil || len(vs) != 0 {
			t.Fatalf("still listed: %d %v", len(vs), err)
		}
		p, _ := project.Detect(m.root, "")
		if _, err := e.OpenProject(ctx, p); !errors.Is(err, ErrNotInitialized) {
			t.Fatalf("deleted project opens: %v", err)
		}
		if _, ok := e.Config.Vaults[old]; ok && m == laptop {
			t.Fatal("still in the config")
		}
	}
	e, _ := Load(ctx, laptop.h)
	p, _ := project.Detect(laptop.root, "")
	ns, created, err := e.InitProject(ctx, p)
	if err != nil || !created || ns.Vault.ID == old {
		t.Fatalf("init after delete: %v %v", created, err)
	}
}
