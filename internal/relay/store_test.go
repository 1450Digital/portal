package relay

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/relayproto"
)

func openTestStore(t *testing.T) *SQLite {
	t.Helper()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "relay", "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestStoreBasics(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)

	if err := s.CreateAccount(ctx, "acct", []byte("g")); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAccount(ctx, "acct", []byte("g")); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate account: %v", err)
	}
	if _, err := s.ChainLinks(ctx, "nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing account: %v", err)
	}
	if err := s.AppendLink(ctx, "acct", 1, []byte("l1")); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendLink(ctx, "acct", 1, []byte("l1b")); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate link seq: %v", err)
	}
	links, _ := s.ChainLinks(ctx, "acct")
	if len(links) != 2 || string(links[1]) != "l1" {
		t.Fatalf("links: %q", links)
	}

	if err := s.CreateVault(ctx, "acct", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateVault(ctx, "acct", "v1"); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate vault: %v", err)
	}
	if ok, _ := s.VaultExists(ctx, "acct", "v1"); !ok {
		t.Fatal("vault missing")
	}
	if ok, _ := s.VaultExists(ctx, "other", "v1"); ok {
		t.Fatal("vault leaked across accounts")
	}

	if last, err := s.LastEntry(ctx, "acct", "v1"); err != nil || last != nil {
		t.Fatalf("empty log: %q %v", last, err)
	}
	for i := uint64(1); i <= 3; i++ {
		if err := s.AppendEntry(ctx, "acct", "v1", i, []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AppendEntry(ctx, "acct", "v1", 3, []byte("x")); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate entry: %v", err)
	}
	if err := s.AppendEntry(ctx, "acct", "nope", 1, []byte("x")); err == nil {
		t.Fatal("entry accepted for a vault that does not exist")
	}
	es, _ := s.Entries(ctx, "acct", "v1", 1, 10)
	if len(es) != 2 || es[0][0] != 2 {
		t.Fatalf("entries after 1: %v", es)
	}
	es, _ = s.Entries(ctx, "acct", "v1", 0, 1)
	if len(es) != 1 {
		t.Fatalf("limit ignored: %v", es)
	}
	last, _ := s.LastEntry(ctx, "acct", "v1")
	if last[0] != 3 {
		t.Fatalf("last: %v", last)
	}
	vs, _ := s.Vaults(ctx, "acct")
	if len(vs) != 1 || vs[0].Head != 3 {
		t.Fatalf("vaults: %+v", vs)
	}

	s.PutGrant(ctx, "acct", "v1", 1, "dev", []byte("old"))
	s.PutGrant(ctx, "acct", "v1", 1, "dev", []byte("new"))
	s.PutGrant(ctx, "acct", "v1", 2, "dev", []byte("e2"))
	s.PutGrant(ctx, "acct", "v1", 2, "other", []byte("x"))
	gs, _ := s.Grants(ctx, "acct", "v1", "dev")
	if len(gs) != 2 || string(gs[0]) != "new" || string(gs[1]) != "e2" {
		t.Fatalf("grants: %q", gs)
	}
}

func TestStoreConcurrentAppendsOneWinner(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	s.CreateAccount(ctx, "acct", []byte("g"))
	s.CreateVault(ctx, "acct", "v")

	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.AppendEntry(ctx, "acct", "v", 1, []byte("x")); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			} else if !errors.Is(err, ErrConflict) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d writers won seq 1", wins)
	}
}

func TestStoreFilePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay", "relay.db")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("db mode %#o", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(filepath.Dir(path)); fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %#o", fi.Mode().Perm())
	}
}

func TestStoreAdminsAndInbox(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	for _, a := range []string{"owner", "sara", "lee", "stranger"} {
		if err := s.CreateAccount(ctx, a, []byte("g")); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateVault(ctx, "owner", "v1"); err != nil {
		t.Fatal(err)
	}

	// Admins are members; an admin who isn't one is refused.
	if err := s.SetMembers(ctx, "owner", "v1", []string{"sara"}, []string{"lee"}); err == nil {
		t.Fatal("an admin who isn't a member was stored")
	}
	if err := s.SetMembers(ctx, "owner", "v1", []string{"sara", "lee"}, []string{"sara"}); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.Admins(ctx, "owner", "v1"); len(a) != 1 || a[0] != "sara" {
		t.Fatalf("admins: %v", a)
	}
	// Taking someone out takes their admin role with them.
	if err := s.SetMembers(ctx, "owner", "v1", []string{"lee"}, nil); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.Admins(ctx, "owner", "v1"); len(a) != 0 {
		t.Fatalf("admins after removal: %v", a)
	}
	if p, _ := s.Peers(ctx, "lee"); len(p) != 1 || p[0] != "owner" {
		t.Fatalf("lee's peers: %v", p)
	}
	if p, _ := s.Peers(ctx, "stranger"); len(p) != 0 {
		t.Fatalf("stranger's peers: %v", p)
	}

	// The inbox: per device, expiring, bounded.
	now := time.Now()
	items := []relayproto.InboxItem{{Device: "d1", Data: []byte("a")}, {Device: "d2", Data: []byte("b")}}
	if err := s.PutInbox(ctx, "lee", "owner", items, now); err != nil {
		t.Fatal(err)
	}
	got, err := s.Inbox(ctx, "owner", "d1", now)
	if err != nil || len(got) != 1 || got[0].From != "lee" || string(got[0].Data) != "a" {
		t.Fatalf("d1's inbox: %+v %v", got, err)
	}
	if other, _ := s.Inbox(ctx, "lee", "d1", now); len(other) != 0 {
		t.Fatalf("inbox leaked across accounts: %+v", other)
	}
	if err := s.DeleteInbox(ctx, "lee", "d1", got[0].ID); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Inbox(ctx, "owner", "d1", now); len(again) != 1 {
		t.Fatal("another account deleted owner's message")
	}
	if err := s.DeleteInbox(ctx, "owner", "d1", got[0].ID); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Inbox(ctx, "owner", "d1", now); len(again) != 0 {
		t.Fatalf("deleted message still there: %+v", again)
	}
	if late, _ := s.Inbox(ctx, "owner", "d2", now.Add(relayproto.InboxTTL+time.Second)); len(late) != 0 {
		t.Fatalf("expired message served: %+v", late)
	}
	many := make([]relayproto.InboxItem, relayproto.MaxInbox)
	for i := range many {
		many[i] = relayproto.InboxItem{Device: "d1", Data: []byte("x")}
	}
	if err := s.PutInbox(ctx, "lee", "owner", many, now); !errors.Is(err, ErrLimit) {
		t.Fatalf("over the limit: %v", err)
	}
	// Expired messages make room.
	if err := s.PutInbox(ctx, "lee", "owner", many, now.Add(relayproto.InboxTTL+time.Second)); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
}
