package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/vaultlog"
)

// R3: two machines change the same key. Only that key waits for a decision;
// the rest of the file keeps syncing both ways, and the key keeps each
// machine's own value meanwhile.
func TestConflictHoldsOneKey(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	base := readFile(t, laptop.root, ".env")

	ls, vs := laptop.session(ctx), vps.session(ctx)
	if _, err := vs.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	writeFile(t, laptop.root, ".env", strings.Replace(base, "PORT=3000", "PORT=4000", 1))
	if ch, err := ls.Push(ctx); err != nil || actions(ch) != ".env:pushed" {
		t.Fatalf("laptop push: %v %v", actions(ch), err)
	}
	vpsEdit := strings.Replace(base, "PORT=3000", "PORT=8080", 1) + "AGENT_KEY=a1\n"
	writeFile(t, vps.root, ".env", vpsEdit)
	ch, err := vs.Pull(ctx)
	if err != nil || actions(ch) != ".env:conflict" || strings.Join(ch[0].Keys, ",") != "PORT" {
		t.Fatalf("vps pull: %+v %v", ch, err)
	}
	// The VPS keeps 8080 and its new key; its other edits still go out.
	if got := readFile(t, vps.root, ".env"); got != vpsEdit {
		t.Fatalf("vps file:\n%s", got)
	}
	if ch, _ := vs.Push(ctx); actions(ch) != ".env:pushed,.env:conflict" {
		t.Fatalf("vps push: %v", actions(ch))
	}
	ls = laptop.session(ctx)
	ls.Pull(ctx)
	got := readFile(t, laptop.root, ".env")
	if !strings.Contains(got, "AGENT_KEY=a1") || !strings.Contains(got, "PORT=4000") {
		t.Fatalf("laptop got the VPS's other edit, and kept its PORT:\n%s", got)
	}
	if f := status(t, ls, ".env"); f.State != Synced {
		t.Fatalf("laptop: %+v", f)
	}

	// Later changes to other keys still reach the VPS.
	writeFile(t, laptop.root, ".env", strings.Replace(got, "sk_test_1", "sk_test_9", 1))
	ls.Push(ctx)
	vs = vps.session(ctx)
	if ch, _ := vs.Pull(ctx); actions(ch) != ".env:pulled" {
		t.Fatalf("vps pull again: %v", actions(ch))
	}
	if f := status(t, vs, ".env"); f.State != Conflict || !f.Held {
		t.Fatalf("PORT is still held: %+v", f)
	}
	got = readFile(t, vps.root, ".env")
	if !strings.Contains(got, "sk_test_9") || !strings.Contains(got, "PORT=8080") {
		t.Fatalf("vps after the second pull:\n%s", got)
	}
	cv, _ := vs.ConflictView(".env")
	if cv == nil || len(cv.Keys) != 1 || cv.Keys[0].Key != "PORT" || cv.Them != "macbook-pro" {
		t.Fatalf("conflict view: %+v", cv)
	}
	cs, _ := vs.Conflicts(".env")
	if len(cs) != 1 || *cs[0].Base != "3000" || *cs[0].Mine != "8080" || *cs[0].Theirs != "4000" {
		t.Fatalf("conflict detail: %+v", cs)
	}

	// Taking theirs writes it here; nothing is left to push.
	if _, err := vs.Resolve(context.Background(), ".env", func(string) envfile.Side { return envfile.Theirs }); err != nil {
		t.Fatal(err)
	}
	if f := status(t, vs, ".env"); f.State != Synced || !strings.Contains(readFile(t, vps.root, ".env"), "PORT=4000") {
		t.Fatalf("after taking theirs: %+v\n%s", f, readFile(t, vps.root, ".env"))
	}
}

// The conflict names who changed the key, though someone else (here, the
// machine that asks) wrote the file since; and a port is shown, or both
// sides are the same dots.
func TestConflictNamesWhoChangedTheKey(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	base := readFile(t, laptop.root, ".env")
	ls, vs := laptop.session(ctx), vps.session(ctx)
	vs.Pull(ctx)
	writeFile(t, laptop.root, ".env", strings.Replace(base, "PORT=3000", "PORT=4000", 1))
	ls.Push(ctx)
	writeFile(t, vps.root, ".env", strings.Replace(base, "PORT=3000", "PORT=8080", 1)+"MINE=1\n")
	vs.Pull(ctx)
	if ch, err := vs.Push(ctx); err != nil || actions(ch) != ".env:pushed,.env:conflict" {
		t.Fatalf("push: %v %v", actions(ch), err)
	}
	me := vps.e.Device.Public().Name
	cv, err := vs.ConflictView(".env")
	if err != nil || cv == nil || len(cv.Keys) != 1 {
		t.Fatalf("conflict view: %+v %v", cv, err)
	}
	if cv.Them != me {
		t.Fatalf("the test needs this machine to have written the file last, not %s", cv.Them)
	}
	k := cv.Keys[0]
	if k.Them != "macbook-pro" || k.ThemAt.IsZero() {
		t.Errorf("PORT was changed by macbook-pro, not %q", k.Them)
	}
	if k.Base != "3000" || k.Mine != "8080" || k.Theirs != "4000" {
		t.Errorf("ports are config: %+v", k)
	}
}

func TestMaskFor(t *testing.T) {
	for _, c := range [][3]string{
		{"PORT", "3000", "3000"}, {"REDIS_PORT", "6379", "6379"}, {"DB_HOST", "10.0.0.4", "10.0.0.4"}, {"HOST", "localhost", "localhost"},
		{"PORT", "s3cret", "••••••"}, {"PORT", "99999999", "••••••••"}, {"DB_HOST", "hunter2", "•••••••"}, {"PIN", "3000", "••••"}, {"PASSPORT", "3000", "••••"},
	} {
		if got := maskFor(c[0], &c[1]); got != c[2] {
			t.Errorf("maskFor(%s=%s) = %s, want %s", c[0], c[1], got, c[2])
		}
	}
	if maskFor("PORT", nil) != "(not set)" {
		t.Error("a deleted port")
	}
}

// Changing a held key to the value everyone else has settles it.
func TestHeldKeySettlesBySelf(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	base := readFile(t, laptop.root, ".env")
	ls, vs := laptop.session(ctx), vps.session(ctx)
	vs.Pull(ctx)
	writeFile(t, laptop.root, ".env", strings.Replace(base, "PORT=3000", "PORT=4000", 1))
	ls.Push(ctx)
	writeFile(t, vps.root, ".env", strings.Replace(base, "PORT=3000", "PORT=8080", 1))
	vs.Pull(ctx)
	writeFile(t, vps.root, ".env", strings.Replace(base, "PORT=3000", "PORT=4000", 1))
	if f := status(t, vs, ".env"); f.State != Synced {
		t.Fatalf("same value on both sides: %+v", f)
	}
	vs.Pull(ctx)
	if h := vs.co.Files[".env"].Held; len(h) != 0 {
		t.Fatalf("settled key still held: %v", h)
	}
}

// R5: a file deleted on one machine and edited on another keeps the edit.
func TestEditBeatsFileDelete(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	ls, vs := laptop.session(ctx), vps.session(ctx)
	vs.Pull(ctx)
	prev := ls.Vault.Latest(".env")
	if _, err := ls.Vault.write(ctx, vaultlog.OpDelete, ".env", nil, prev.Seq); err != nil {
		t.Fatal(err)
	}
	edit := readFile(t, vps.root, ".env") + "NEW=1\n"
	writeFile(t, vps.root, ".env", edit)
	ch, _ := vs.Pull(ctx)
	if actions(ch) != ".env:kept" || readFile(t, vps.root, ".env") != edit {
		t.Fatalf("pull: %+v", ch)
	}
	if ch, _ := vs.Push(ctx); actions(ch) != ".env:pushed" {
		t.Fatalf("the edit goes back up: %v", actions(ch))
	}
}

// A follower never stops on a whole-file conflict: it takes the new
// version and sets its own copy aside. A source machine asks.
func TestFollowerTakesOtherFiles(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	writeFile(t, laptop.root, ".mcp.json", `{"servers":{}}`+"\n")
	ls := laptop.session(ctx)
	if _, err := ls.Add(ctx, []string{".mcp.json"}); err != nil {
		t.Fatal(err)
	}
	vs := vps.session(ctx)
	vs.Pull(ctx)

	writeFile(t, laptop.root, ".mcp.json", `{"servers":{"a":{}}}`+"\n")
	ls.Push(ctx)
	writeFile(t, vps.root, ".mcp.json", `{"servers":{"b":{}}}`+"\n")

	vps.e.Config.Role = home.RoleFollower
	vs = vps.session(ctx)
	ch, err := vs.Pull(ctx)
	if err != nil || actions(ch) != ".mcp.json:replaced" {
		t.Fatalf("follower pull: %+v %v", ch, err)
	}
	if readFile(t, vps.root, ".mcp.json") != `{"servers":{"a":{}}}`+"\n" {
		t.Fatal("follower kept its copy in place")
	}
	saved := ch[0].Detail[strings.Index(ch[0].Detail, vps.h.Dir):]
	if b, err := os.ReadFile(saved); err != nil || string(b) != `{"servers":{"b":{}}}`+"\n" {
		t.Fatalf("set-aside copy %s: %q %v", saved, b, err)
	}
	if fi, _ := os.Stat(saved); fi.Mode().Perm() != 0o600 || !strings.HasPrefix(saved, filepath.Join(vps.h.Dir, "set-aside")) {
		t.Fatalf("set-aside copy: %v", fi.Mode())
	}

	// The same on a source machine is a conflict.
	writeFile(t, vps.root, ".mcp.json", `{"servers":{"c":{}}}`+"\n")
	vps.e.Config.Role = ""
	writeFile(t, laptop.root, ".mcp.json", `{"servers":{"d":{}}}`+"\n")
	ls = laptop.session(ctx)
	ls.Pull(ctx)
	ls.Push(ctx)
	vs = vps.session(ctx)
	if ch, _ := vs.Pull(ctx); actions(ch) != ".mcp.json:conflict" {
		t.Fatalf("source pull: %v", actions(ch))
	}
}

// R1, R2: who sends edits by itself.
func TestWhoSends(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	if !laptop.session(ctx).Sends() {
		t.Fatal("an added checkout on a source machine sends")
	}
	vps.e.Config.Role = home.RoleFollower
	if vps.session(ctx).Sends() {
		t.Fatal("a follower doesn't send")
	}
	vps.e.Config.Role = ""
	os.Remove(filepath.Join(vps.root, ".env"))
	s := vps.session(ctx)
	s.Filled()
	if s.Sends() {
		t.Fatal("a filled checkout doesn't send")
	}
	if _, err := s.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	if o := vps.session(ctx).Origin(); o != home.OriginFilled {
		t.Fatalf("origin: %q", o)
	}
	// Adding a file there makes it yours.
	writeFile(t, vps.root, ".env.local", "X=1\n")
	s = vps.session(ctx)
	if _, err := s.Add(ctx, []string{".env.local"}); err != nil {
		t.Fatal(err)
	}
	if s := vps.session(ctx); s.Origin() != home.OriginAdded || !s.Sends() {
		t.Fatalf("origin after add: %q", s.Origin())
	}
}
