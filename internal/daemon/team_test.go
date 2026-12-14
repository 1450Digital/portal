package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/pairing"
	"github.com/1450digital/portal/internal/project"
)

// T1 exit criterion (SYNC-RULES.md), with two daemons on two accounts: a
// writer's edit reaches the other only after share, and removing the
// member moves the project to a new key.
func TestTeamOfTwoAccounts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := newRig(t, ctx)

	// Sara has her own account and clone.
	saraHome := home.At(filepath.Join(t.TempDir(), "portal"))
	se, err := engine.CreateAccount(ctx, saraHome, r.relayURL, "sara-mbp", "")
	if err != nil {
		t.Fatal(err)
	}
	saraRoot := repo(t, t.TempDir(), "storefront-api", "https://github.com/acme/storefront-api")

	// Mo invites her; she accepts.
	p, _ := project.Detect(r.root, "")
	s, err := r.e.OpenProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	codes, done := make(chan string, 1), make(chan error, 1)
	go func() {
		_, err := r.e.Invite(ctx, s.Shared, engine.InviteOptions{Role: engine.RoleWriter, Name: "Mo", ShowCode: func(c string) { codes <- c }})
		done <- err
	}()
	inv, err := se.AcceptInvite(ctx, <-codes, engine.AcceptOptions{Name: "Sara", Decide: func(pairing.Invite) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := se.AwaitProject(ctx, inv); err != nil {
		t.Fatal(err)
	}
	sp, _ := project.Detect(saraRoot, "")
	ss, err := se.OpenProject(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ss.Pull(ctx); err != nil {
		t.Fatal(err)
	}

	ld := start(t, r.laptop)
	sd := start(t, saraHome)
	sa := newAPI(t, sd)
	laptopEnv, saraEnv := filepath.Join(r.root, ".env"), filepath.Join(saraRoot, ".env")
	eventually(t, "sara's .env", fileIs(saraEnv, env1))

	// Her edit reaches her copy, not Mo.
	edit := strings.Replace(env1, "PORT=3000", "PORT=9000", 1)
	os.WriteFile(saraEnv, []byte(edit), 0o600)
	m := waitModel(t, sd, func(m *Model) bool {
		return len(m.Projects) == 1 && m.Projects[0].Team != nil && slices.Equal(m.Projects[0].Team.Unshared[".env"], []string{"PORT"})
	})
	if tm := m.Projects[0].Team; tm.Mine || tm.Role != engine.RoleWriter || tm.OwnerName != "Mo" {
		t.Fatalf("sara sees the team as %+v", tm)
	}
	stays(t, laptopEnv, env1, "an unshared edit reached the owner")

	// Shared from her app, it reaches Mo.
	var cs []engine.Change
	if code := sa.call("POST", "/v1/share", ShareRequest{VaultID: m.Projects[0].VaultID}, &cs); code != 200 || len(cs) != 1 {
		t.Fatalf("share: %d %+v", code, cs)
	}
	eventually(t, "the shared edit on Mo's laptop", fileIs(laptopEnv, edit))
	lm := waitModel(t, ld, func(m *Model) bool {
		return len(m.Projects) == 1 && len(m.Projects[0].History) > 0 && m.Projects[0].History[0].By == "Sara · sara-mbp"
	})
	if tm := lm.Projects[0].Team; tm == nil || !tm.Mine || len(tm.Members) != 1 || tm.Members[0].Name != "Sara" {
		t.Fatalf("Mo sees the team as %+v", tm)
	}

	// Mo takes her out from his app: a new key, and she reads no more.
	la := newAPI(t, ld)
	var res MemberResult
	if code := la.call("POST", "/v1/member", MemberRequest{VaultID: lm.Projects[0].VaultID, Member: "Sara", Remove: true}, &res); code != 200 || res.Member.Name != "Sara" {
		t.Fatalf("remove: %d %+v", code, res)
	}
	if !slices.Equal(res.Readable, []string{"PORT", "STRIPE_KEY"}) {
		t.Fatalf("readable: %v", res.Readable)
	}
	later := strings.Replace(edit, "sk_test_1", "sk_test_2", 1)
	os.WriteFile(laptopEnv, []byte(later), 0o600)
	if code := la.call("POST", "/v1/share", ShareRequest{VaultID: lm.Projects[0].VaultID}, nil); code != 200 {
		t.Fatalf("owner share: %d", code)
	}
	stays(t, saraEnv, edit, "a removed member got a later edit")
	eventually(t, "sara's daemon to let the project go", func() bool { return len(sd.Snapshot().Checkouts) == 0 })
	if got := read(saraEnv); got != edit {
		t.Fatalf("sara's file changed when she was taken out:\n%s", got)
	}
}
