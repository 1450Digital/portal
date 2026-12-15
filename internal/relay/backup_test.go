package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestBackups(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.CreateAccount(ctx, "acct", []byte("genesis")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Not a backup: pruning leaves it alone.
	other := filepath.Join(dir, "notes.txt")
	os.WriteFile(other, []byte("mine"), 0o600)

	start := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	var made []string
	for i := range 4 {
		p, err := s.Backup(ctx, dir, 3, start.Add(time.Duration(i)*6*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, filepath.Base(p))
	}
	if made[0] != "relay-20261215T090000Z.db" {
		t.Fatalf("named %s", made[0])
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := append([]string{"notes.txt"}, made[1:]...); !slices.Equal(names, want) {
		t.Fatalf("kept %v, want %v", names, want)
	}
	fi, err := os.Stat(filepath.Join(dir, made[3]))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode: %v %v", fi.Mode(), err)
	}

	// The copy is a working database with the data in it.
	b, err := OpenSQLite(filepath.Join(dir, made[3]))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	links, err := b.ChainLinks(ctx, "acct")
	if err != nil || len(links) != 1 || string(links[0]) != "genesis" {
		t.Fatalf("restored chain: %q %v", links, err)
	}
}

func TestHealthzChecksTheDatabase(t *testing.T) {
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewServer(s, Config{OpenRegistration: true}))
	defer srv.Close()
	get := func() int {
		r, err := http.Get(srv.URL + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if c := get(); c != http.StatusOK {
		t.Fatalf("healthy relay: %d", c)
	}
	s.Close()
	if c := get(); c != http.StatusServiceUnavailable {
		t.Fatalf("closed database: %d", c)
	}
}
