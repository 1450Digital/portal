package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mirrorState(s *Session, to string) string {
	for _, m := range s.Mirrors() {
		if m.To == to {
			return m.State
		}
	}
	return "none"
}

// One environment into several files: mirrors follow the checkout's file,
// whatever its environment, and an edit there is never written over.
func TestMirrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	onMain(t, laptop.root)
	onMain(t, vps.root)
	s := laptop.session(ctx)
	for _, bad := range [][2]string{{".env", ".env"}, {".env", "../.env"}, {".env", ".git/env"}, {".env.local", ".env"}} {
		if err := laptop.e.MirrorFile(ctx, s.Dev, bad[0], bad[1], nil); err == nil {
			t.Fatalf("mirrored %s to %s", bad[0], bad[1])
		}
	}
	if err := laptop.e.MirrorFile(ctx, s.Dev, "config.json", "web/config.json", []string{"A"}); err == nil {
		t.Fatal("took keys for a file that isn't .env")
	}
	if err := laptop.e.MirrorFile(ctx, s.Dev, ".env", ".env.local", nil); err != nil {
		t.Fatal(err)
	}
	if err := laptop.e.MirrorFile(ctx, s.Dev, ".env", "apps/web/.env", []string{"STRIPE_*"}); err != nil {
		t.Fatal(err)
	}
	if err := laptop.e.MirrorFile(ctx, s.Dev, ".env.local", "x/.env", nil); err == nil {
		t.Fatal("mirrored a mirror")
	}

	vs := vps.session(ctx)
	ch, err := vs.Pull(ctx)
	if err != nil || !strings.Contains(actions(ch), ".env.local:mirrored") || !strings.Contains(actions(ch), "apps/web/.env:mirrored") {
		t.Fatalf("first pull: %s %v", actions(ch), err)
	}
	header := "# Written by Portal from .env: edit that file, not this one.\n"
	if got := readFile(t, vps.root, ".env.local"); got != header+laptopEnv {
		t.Fatalf(".env.local:\n%s", got)
	}
	if got := readFile(t, vps.root, "apps/web/.env"); got != header+"STRIPE_KEY=sk_test_1\n" {
		t.Fatalf("apps/web/.env:\n%s", got)
	}
	if st := mirrorState(vs, ".env.local"); st != "written" {
		t.Fatalf("state %s", st)
	}

	// On main, production: the mirrors get production values.
	if _, err := laptop.e.AddEnv(ctx, s.Dev, "production", AddEnvOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := laptop.e.MapBranch(ctx, s.Dev, "main", "production"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pull(ctx); err != nil || s.EnvName() != "production" {
		t.Fatalf("laptop switch: %v %s", err, s.EnvName())
	}
	writeFile(t, laptop.root, ".env", prodEnv)
	if _, err := s.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, laptop.root, ".env.local"); got != header+prodEnv {
		t.Fatalf("laptop's .env.local after its own push:\n%s", got)
	}
	vs = vps.session(ctx)
	if ch, err := vs.Pull(ctx); err != nil || vs.EnvName() != "production" {
		t.Fatalf("vps switch: %s %v %s", actions(ch), err, vs.EnvName())
	}
	if got := readFile(t, vps.root, "apps/web/.env"); got != header+"STRIPE_KEY=sk_live_1\n" {
		t.Fatalf("apps/web/.env on production:\n%s", got)
	}

	// Edited by hand: left alone, and said so, until deleted.
	writeFile(t, vps.root, ".env.local", "PORT=1\n")
	writeFile(t, laptop.root, ".env", prodEnv+"NEW=1\n")
	if _, err := s.Push(ctx); err != nil {
		t.Fatal(err)
	}
	ch, err = vs.Pull(ctx)
	if err != nil || !strings.Contains(actions(ch), ".env.local:skipped") || readFile(t, vps.root, ".env.local") != "PORT=1\n" {
		t.Fatalf("over an edit: %s %v", actions(ch), err)
	}
	if st := mirrorState(vs, ".env.local"); st != "edited" {
		t.Fatalf("state %s", st)
	}
	os.Remove(filepath.Join(vps.root, ".env.local"))
	if _, err := vs.Pull(ctx); err != nil || !strings.Contains(readFile(t, vps.root, ".env.local"), "NEW=1") {
		t.Fatalf("after deleting: %v", err)
	}

	// A path git doesn't ignore is never written.
	if err := laptop.e.MirrorFile(ctx, s.Dev, ".env", "deploy/secrets.txt", nil); err != nil {
		t.Fatal(err)
	}
	vs = vps.session(ctx)
	ch, _ = vs.Pull(ctx)
	if !strings.Contains(actions(ch), "deploy/secrets.txt:skipped") || mirrorState(vs, "deploy/secrets.txt") != "tracked" {
		t.Fatalf("not ignored: %s", actions(ch))
	}
	if _, err := os.Stat(filepath.Join(vps.root, "deploy/secrets.txt")); err == nil {
		t.Fatal("wrote a file git would commit")
	}

	// A mirror's path can't be synced too; unmirrored, it goes.
	if ch, _ := vs.Add(ctx, []string{"apps/web/.env"}); !strings.Contains(actions(ch), "apps/web/.env:skipped") {
		t.Fatalf("added a mirror: %s", actions(ch))
	}
	if err := laptop.e.UnmirrorFile(ctx, s.Dev, ".env.local"); err != nil {
		t.Fatal(err)
	}
	vs = vps.session(ctx)
	if ch, err := vs.Pull(ctx); err != nil || !strings.Contains(actions(ch), ".env.local:removed") {
		t.Fatalf("unmirror: %s %v", actions(ch), err)
	}
	if _, err := os.Stat(filepath.Join(vps.root, ".env.local")); err == nil {
		t.Fatal(".env.local is still there")
	}
}
