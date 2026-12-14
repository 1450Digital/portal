package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/envfile"
)

// An edit saved after pull looked at the file, but before it replaced it, is
// never written over, whatever pull was about to do.
func TestEditUnderPullIsKept(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	const edit = "PORT=5000\n"

	// untouched runs the write pull decided on after the file was edited.
	untouched := func(what string, want State, s *Session) {
		t.Helper()
		if err := s.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		in, err := s.inspect(".env")
		if err != nil || in.State != want {
			t.Fatalf("%s: %+v %v", what, in, err)
		}
		before := s.co.Files[".env"]
		writeFile(t, s.Project.Root, ".env", edit)
		if _, err := s.pullOne(context.Background(), in); !errors.Is(err, errEdited) {
			t.Fatalf("%s: pulled over an edit: %v", what, err)
		}
		if got := readFile(t, s.Project.Root, ".env"); got != edit {
			t.Fatalf("%s: the edit was lost: %q", what, got)
		}
		if s.co.Files[".env"] != before {
			t.Fatalf("%s: state changed though nothing was written", what)
		}
		if err := s.remove(in); !errors.Is(err, errEdited) {
			t.Fatalf("%s: deleted an edit: %v", what, err)
		}
		left, _ := filepath.Glob(filepath.Join(s.Project.Root, ".*.portal-*"))
		if len(left) != 0 {
			t.Fatalf("%s: left %v behind", what, left)
		}
	}

	untouched("first pull", New, vps.session(ctx))
	os.Remove(filepath.Join(vps.root, ".env"))
	vs := vps.session(ctx)
	if _, err := vs.Pull(ctx); err != nil {
		t.Fatal(err)
	}

	writeFile(t, laptop.root, ".env", laptopEnv+"NEW=1\n")
	if _, err := laptop.session(ctx).Push(ctx); err != nil {
		t.Fatal(err)
	}
	untouched("update", Behind, vs)
	writeFile(t, vps.root, ".env", laptopEnv+"MINE=1\n")
	untouched("merge", Diverged, vs)
}

// The same through Pull: an edit saved while pull is writing its new copy is
// merged with what arrived. A file that never stops changing is left alone.
func TestEditDuringPullIsMerged(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	vs := vps.session(ctx)
	if _, err := vs.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	writeFile(t, laptop.root, ".env", "THEIRS=1\n"+laptopEnv)
	if _, err := laptop.session(ctx).Push(ctx); err != nil {
		t.Fatal(err)
	}

	edits := 0
	testHookReplacing = func() {
		edits++
		writeFile(t, vps.root, ".env", fmt.Sprintf("%sMINE=%d\n", laptopEnv, edits))
	}
	defer func() { testHookReplacing = nil }()
	cs, err := vs.Pull(ctx)
	if err != nil || actions(cs) != ".env:skipped" {
		t.Fatalf("file that keeps changing: %+v %v", cs, err)
	}
	if got := readFile(t, vps.root, ".env"); got != fmt.Sprintf("%sMINE=%d\n", laptopEnv, edits) {
		t.Fatalf("the last edit was lost:\n%s", got)
	}

	writeFile(t, vps.root, ".env", laptopEnv)
	testHookReplacing = func() {
		testHookReplacing = nil
		writeFile(t, vps.root, ".env", laptopEnv+"MINE=once\n")
	}
	cs, err = vs.Pull(ctx)
	if err != nil || actions(cs) != ".env:merged" {
		t.Fatalf("one edit during the pull: %+v %v", cs, err)
	}
	if got := readFile(t, vps.root, ".env"); !strings.Contains(got, "MINE=once\n") || !strings.Contains(got, "THEIRS=1\n") {
		t.Fatalf("want both sides in:\n%s", got)
	}
}

// Resolving a conflict in a file that is edited meanwhile changes nothing.
func TestEditDuringResolveIsKept(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)
	vs := vps.session(ctx)
	if _, err := vs.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	port := func(p string) string { return strings.Replace(laptopEnv, "PORT=3000", "PORT="+p, 1) }
	writeFile(t, laptop.root, ".env", port("4000"))
	if _, err := laptop.session(ctx).Push(ctx); err != nil {
		t.Fatal(err)
	}
	writeFile(t, vps.root, ".env", port("5000"))
	if cs, err := vs.Pull(ctx); err != nil || actions(cs) != ".env:conflict" {
		t.Fatalf("%+v %v", cs, err)
	}

	theirs := func(string) envfile.Side { return envfile.Theirs }
	testHookReplacing = func() { testHookReplacing = nil; writeFile(t, vps.root, ".env", port("5001")) }
	defer func() { testHookReplacing = nil }()
	if _, err := vs.Resolve(context.Background(), ".env", theirs); err == nil || !strings.Contains(err.Error(), "resolve again") {
		t.Fatalf("resolved over an edit: %v", err)
	}
	if got := readFile(t, vps.root, ".env"); got != port("5001") {
		t.Fatalf("the edit was lost:\n%s", got)
	}
	if f := status(t, vs, ".env"); f.State != Conflict {
		t.Fatalf("conflict dropped: %+v", f)
	}
	if _, err := vs.Resolve(context.Background(), ".env", theirs); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, vps.root, ".env"); got != port("4000") {
		t.Fatalf("resolve:\n%s", got)
	}
}
