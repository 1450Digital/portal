package engine

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/project"
)

// S2 exit criterion, at the engine level: two machines run the same project
// on different PORTs, with no conflict, while everything else syncs.
func TestEachMachineItsOwnPort(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, desk := newPair(t, ctx)
	base := readFile(t, laptop.root, ".env")
	ds := desk.session(ctx)
	ds.Pull(ctx)

	// The desk runs on 4000, and keeps it.
	writeFile(t, desk.root, ".env", strings.Replace(base, "PORT=3000", "PORT=4000", 1))
	c, err := ds.Keep(ctx, ".env", []string{"PORT"}, nil)
	if err != nil || c.Action != "kept" {
		t.Fatalf("keep: %+v %v", c, err)
	}
	if f := status(t, ds, ".env"); f.State != Synced || strings.Join(f.Kept, ",") != "PORT" {
		t.Fatalf("desk after keep: %+v", f)
	}

	// The laptop moves to 5000 and rotates a key: the desk takes the key and
	// stays on 4000. Nobody has a conflict.
	ls := laptop.session(ctx)
	laptopNext := strings.Replace(strings.Replace(base, "PORT=3000", "PORT=5000", 1), "sk_test_1", "sk_test_2", 1)
	writeFile(t, laptop.root, ".env", laptopNext)
	if ch, err := ls.Push(ctx); err != nil || actions(ch) != ".env:pushed" {
		t.Fatalf("laptop push: %v %v", actions(ch), err)
	}
	ds = desk.session(ctx)
	if ch, err := ds.Pull(ctx); err != nil || actions(ch) != ".env:pulled" {
		t.Fatalf("desk pull: %v %v", actions(ch), err)
	}
	got := readFile(t, desk.root, ".env")
	if !strings.Contains(got, "PORT=4000") || !strings.Contains(got, "sk_test_2") {
		t.Fatalf("desk:\n%s", got)
	}
	if f := status(t, ds, ".env"); f.State != Synced {
		t.Fatalf("desk after pull: %+v", f)
	}

	// An edit to its own PORT stays on the desk.
	writeFile(t, desk.root, ".env", strings.Replace(got, "PORT=4000", "PORT=4001", 1))
	if f := status(t, ds, ".env"); f.State != Modified {
		t.Fatalf("desk edits its own value: %+v", f)
	}
	if ch, err := ds.Push(ctx); err != nil || actions(ch) != ".env:kept" {
		t.Fatalf("desk push: %v %v", actions(ch), err)
	}
	ls = laptop.session(ctx)
	if ch, _ := ls.Pull(ctx); len(ch) != 0 || readFile(t, laptop.root, ".env") != laptopNext {
		t.Fatalf("the desk's own value reached the laptop: %v\n%s", actions(ch), readFile(t, laptop.root, ".env"))
	}

	// Everyone can see who keeps what; the history says so; values are the
	// desk's on the desk only.
	keys := ls.Vault.Keys(".env")
	for _, k := range keys {
		if want := k.Key == "PORT"; want != (strings.Join(k.KeptBy, ",") == "hetzner-agents-1") {
			t.Fatalf("kept by: %+v", keys)
		}
	}
	h := ls.Vault.History()
	if last := h[len(h)-1]; last.Machine != "hetzner-agents-1" || last.Path != ".env" || strings.Join(last.Changed, ",") != "PORT" {
		t.Fatalf("history: %+v", last)
	}
	if env, _ := ds.Vault.Env([]string{".env"}); env["PORT"] != "4001" || env["STRIPE_KEY"] != "sk_test_2" {
		t.Fatalf("desk's injected env: PORT=%s", env["PORT"])
	}
	if env, _ := ls.Vault.Env([]string{".env"}); env["PORT"] != "5000" {
		t.Fatalf("laptop's injected env: PORT=%s", env["PORT"])
	}

	// Another checkout on the desk gets the desk's PORT.
	clone := repo(t, "https://github.com/acme/storefront-api")
	p, _ := project.Detect(clone, "")
	cs, err := desk.e.OpenProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	cs.Pull(ctx)
	if got := readFile(t, clone, ".env"); !strings.Contains(got, "PORT=4001") || !strings.Contains(got, "sk_test_2") {
		t.Fatalf("second checkout on the desk:\n%s", got)
	}

	// Unkeep: back to the shared value, in this checkout and the other.
	if c, err := ds.Unkeep(ctx, ".env", []string{"PORT"}); err != nil || c.Action != "unkept" {
		t.Fatalf("unkeep: %+v %v", c, err)
	}
	if got := readFile(t, desk.root, ".env"); got != laptopNext {
		t.Fatalf("desk after unkeep:\n%s", got)
	}
	if f := status(t, ds, ".env"); f.State != Synced || len(f.Kept) != 0 {
		t.Fatalf("desk status after unkeep: %+v", f)
	}
	cs.Pull(ctx)
	if got := readFile(t, clone, ".env"); got != laptopNext {
		t.Fatalf("second checkout after unkeep:\n%s", got)
	}
	if f := status(t, cs, ".env"); f.State != Synced {
		t.Fatalf("second checkout status: %+v", f)
	}
}

// R3's third choice: each machine keeps its own value.
func TestResolveEachKeepsItsOwn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, desk := newPair(t, ctx)
	base := readFile(t, laptop.root, ".env")
	ls, ds := laptop.session(ctx), desk.session(ctx)
	ds.Pull(ctx)
	writeFile(t, laptop.root, ".env", strings.Replace(base, "PORT=3000", "PORT=4000", 1))
	ls.Push(ctx)
	deskEdit := strings.Replace(base, "PORT=3000", "PORT=8080", 1)
	writeFile(t, desk.root, ".env", deskEdit)
	if ch, _ := ds.Pull(ctx); actions(ch) != ".env:conflict" {
		t.Fatalf("desk pull: %v", actions(ch))
	}
	c, err := ds.Resolve(ctx, ".env", func(string) envfile.Side { return envfile.Own })
	if err != nil || c.Action != "resolved" || strings.Join(c.Keys, ",") != "PORT" {
		t.Fatalf("resolve own: %+v %v", c, err)
	}
	if f := status(t, ds, ".env"); f.State != Synced || strings.Join(f.Kept, ",") != "PORT" || readFile(t, desk.root, ".env") != deskEdit {
		t.Fatalf("desk after resolve: %+v\n%s", f, readFile(t, desk.root, ".env"))
	}
	if ch, _ := ds.Push(ctx); len(ch) != 0 {
		t.Fatalf("desk pushed after keeping its own: %v", actions(ch))
	}

	// The laptop keeps 4000 and moves on; the desk stays on 8080.
	ls = laptop.session(ctx)
	ls.Pull(ctx)
	writeFile(t, laptop.root, ".env", strings.Replace(base, "PORT=3000", "PORT=4500", 1))
	ls.Push(ctx)
	ds = desk.session(ctx)
	ds.Pull(ctx)
	if got := readFile(t, desk.root, ".env"); got != deskEdit {
		t.Fatalf("desk after the laptop moved:\n%s", got)
	}
}

// KEY=VALUE sets a machine value; deleting a kept key here gives it back to
// the shared value rather than deleting it everywhere.
func TestKeepValueAndGiveBack(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, desk := newPair(t, ctx)
	base := readFile(t, laptop.root, ".env")
	ds := desk.session(ctx)
	ds.Pull(ctx)
	if _, err := ds.Keep(ctx, ".env", []string{"PORT"}, map[string]string{"PORT": "7000"}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, desk.root, ".env"); got != strings.Replace(base, "PORT=3000", "PORT=7000", 1) {
		t.Fatalf("after keep PORT=7000:\n%s", got)
	}
	if _, err := ds.Keep(ctx, ".env", []string{"NOPE"}, nil); err == nil {
		t.Fatal("kept a key the file doesn't have")
	}
	writeFile(t, desk.root, ".env", strings.Replace(base, "PORT=3000\n", "", 1))
	ch, err := ds.Push(ctx)
	if err != nil || actions(ch) != ".env:kept" || !strings.Contains(ch[0].Detail, "back to the shared value") {
		t.Fatalf("push after deleting a kept key: %+v %v", ch, err)
	}
	if got := readFile(t, desk.root, ".env"); got != base {
		t.Fatalf("desk after giving PORT back:\n%s", got)
	}
	if f := status(t, ds, ".env"); f.State != Synced || len(f.Kept) != 0 {
		t.Fatalf("status: %+v", f)
	}
	if l := ds.Vault.Latest(".env"); string(l.Content) != base {
		t.Fatalf("the shared file changed:\n%s", l.Content)
	}
}

// R6: undo takes back this machine's newest change and keeps later ones.
func TestUndo(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, desk := newPair(t, ctx)
	base := readFile(t, laptop.root, ".env")
	ls, ds := laptop.session(ctx), desk.session(ctx)
	ds.Pull(ctx)

	rotated := strings.Replace(base, "sk_test_1", "sk_test_2", 1)
	writeFile(t, laptop.root, ".env", rotated)
	ls.Push(ctx)
	ds.Pull(ctx)
	deskEdit := strings.Replace(rotated, "postgres://localhost/dev", "postgres://db/dev", 1)
	writeFile(t, desk.root, ".env", deskEdit)
	ds.Push(ctx)

	ls = laptop.session(ctx)
	ch, err := ls.Undo(ctx, "")
	if err != nil || actions(ch) != ".env:undone,.env:pulled" || strings.Join(ch[0].Keys, ",") != "STRIPE_KEY" {
		t.Fatalf("undo: %+v %v", ch, err)
	}
	want := strings.Replace(deskEdit, "sk_test_2", "sk_test_1", 1)
	if got := readFile(t, laptop.root, ".env"); got != want {
		t.Fatalf("after undo:\n%s", got)
	}
	// Again: redo.
	if ch, err := ls.Undo(ctx, ".env"); err != nil || actions(ch) != ".env:undone,.env:pulled" {
		t.Fatalf("redo: %v %v", actions(ch), err)
	}
	if got := readFile(t, laptop.root, ".env"); got != deskEdit {
		t.Fatalf("after redo:\n%s", got)
	}

	// A key changed again since can't be undone.
	ds = desk.session(ctx)
	ds.Pull(ctx)
	writeFile(t, desk.root, ".env", strings.Replace(deskEdit, "sk_test_2", "sk_test_3", 1))
	ds.Push(ctx)
	ls = laptop.session(ctx)
	if _, err := ls.Undo(ctx, ""); err == nil || !strings.Contains(err.Error(), "STRIPE_KEY changed again since") {
		t.Fatalf("undo over a newer change: %v", err)
	}
	if _, err := ls.Undo(ctx, filepath.Join("nope", ".env")); err == nil {
		t.Fatal("undo of a file this machine never changed")
	}
}
