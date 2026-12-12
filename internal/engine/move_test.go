package engine

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/project"
)

func setRemote(t *testing.T, root, url string) {
	t.Helper()
	cmd := exec.Command("git", "remote", "set-url", "origin", url)
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git remote set-url: %s", out)
	}
}

// A repo transferred to another owner on GitHub: the checkout that was
// synced keeps working, init won't split it into a second project, and
// `portal move` renames it for every machine while clones that still use
// the old remote keep finding it.
func TestRepoMoved(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	const oldID, newID = "github.com/acme/storefront-api", "github.com/newco/storefront-api"
	if _, err := vps.session(ctx).Pull(ctx); err != nil {
		t.Fatal(err)
	}

	setRemote(t, laptop.root, "git@github.com:NewCo/storefront-api.git")
	s := laptop.session(ctx)
	if s.Remote != newID || s.Project.ID != oldID {
		t.Fatalf("after the remote changed: remote=%q project=%q", s.Remote, s.Project.ID)
	}
	if f := status(t, s, ".env"); f.State != Synced {
		t.Fatalf("checkout stopped syncing: %+v", f)
	}
	p, _ := project.Detect(laptop.root, "")
	var moved *MovedError
	if _, _, err := laptop.e.InitProject(ctx, p); !errors.As(err, &moved) || moved.From != oldID || moved.To != newID {
		t.Fatalf("init split the project: %v", err)
	}

	// Not onto a name another project has.
	other := repo(t, "git@github.com:acme/admin.git")
	writeFile(t, other, ".env", "X=1\n")
	po, _ := project.Detect(other, "")
	if _, _, err := laptop.e.InitProject(ctx, po); err != nil {
		t.Fatal(err)
	}
	if err := laptop.e.MoveProject(ctx, s, "github.com/acme/admin"); !errors.Is(err, ErrProjectExists) {
		t.Fatalf("move onto another project: %v", err)
	}

	if err := laptop.e.MoveProject(ctx, s, newID); err != nil {
		t.Fatal(err)
	}
	if s := laptop.session(ctx); s.Remote != "" || s.Project.ID != newID {
		t.Fatalf("after move: remote=%q project=%q", s.Remote, s.Project.ID)
	}
	writeFile(t, laptop.root, ".env", laptopEnv+"NEW_KEY=1\n")
	if _, err := laptop.session(ctx).Push(ctx); err != nil {
		t.Fatal(err)
	}

	// The VPS clone still has the old remote: found by its former name.
	vs := vps.session(ctx)
	if vs.Project.ID != newID || vs.Remote != "" {
		t.Fatalf("old-remote clone: project=%q remote=%q", vs.Project.ID, vs.Remote)
	}
	if ch, err := vs.Pull(ctx); err != nil || actions(ch) != ".env:pulled" || !strings.Contains(readFile(t, vps.root, ".env"), "NEW_KEY=1") {
		t.Fatalf("pull on the old-remote clone: %v %v", actions(ch), err)
	}
	if !vps.e.KnowsProject(oldID) || !vps.e.KnowsProject(newID) {
		t.Fatalf("vps config: vaults=%v aliases=%v", vps.e.Config.Vaults, vps.e.Config.Aliases)
	}
	// A fresh clone with the new remote is the same project.
	fresh := repo(t, "https://github.com/newco/storefront-api")
	pf, _ := project.Detect(fresh, "")
	if s, err := vps.e.OpenProject(ctx, pf); err != nil || s.Vault.ID != vs.Vault.ID {
		t.Fatalf("new-remote clone: %v", err)
	}
	// Moving it back works too, and keeps both old names.
	setRemote(t, laptop.root, "git@github.com:acme/storefront-api.git")
	if err := laptop.e.MoveProject(ctx, laptop.session(ctx), oldID); err != nil {
		t.Fatal(err)
	}
	if v := laptop.session(ctx).Vault; v.ProjectID != oldID || len(v.Formerly) != 1 || v.Formerly[0] != newID {
		t.Fatalf("moved back: %q formerly %v", v.ProjectID, v.Formerly)
	}
}

// `portal run` with no --file in a project without .env says what it has.
func TestEnvListsFiles(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, _ := newLaptop(t, ctx)
	r := repo(t, "git@github.com:acme/relay.git")
	writeFile(t, r, "deploy/.env", "TOKEN=x\n")
	p, _ := project.Detect(r, "")
	s, _, err := laptop.e.InitProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, []string{"deploy/.env"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Env(nil); err == nil || !strings.Contains(err.Error(), "It has deploy/.env") {
		t.Fatalf("got %v", err)
	}
}

// A session left open on a checkout's old project (the daemon's) can't write
// its state back over the new one, or push the new project's edits to it.
func TestSwitchedCheckoutIsRefused(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, _ := newLaptop(t, ctx)
	old := laptop.session(ctx)
	setRemote(t, laptop.root, "git@github.com:acme/console.git")
	p, _ := project.Detect(laptop.root, "")
	s, _, err := laptop.e.InitSeparate(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, []string{".env"}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, laptop.root, ".env", "CONSOLE=1\n")
	if _, err := old.Push(ctx); !errors.Is(err, ErrSwitched) {
		t.Fatalf("push from the old session: %v", err)
	}
	if _, err := old.AutoPull(ctx); !errors.Is(err, ErrSwitched) {
		t.Fatalf("pull from the old session: %v", err)
	}
	if co, _ := laptop.h.LoadCheckout(old.Project.Root); co == nil || co.VaultID != s.Vault.ID {
		t.Fatalf("checkout state: %+v", co)
	}
	if ch, err := s.Push(ctx); err != nil || len(ch) != 1 {
		t.Fatalf("push to the new project: %v %v", actions(ch), err)
	}
}
