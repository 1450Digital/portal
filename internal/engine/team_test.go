package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/keystore"
	"github.com/1450digital/portal/internal/pairing"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/relay"
	"github.com/1450digital/portal/internal/vaultlog"
)

// newTeammate makes a second account on the relay with a clone of the same
// repo.
func newTeammate(t *testing.T, ctx context.Context, relayURL, device string) *machine {
	t.Helper()
	m := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal")), root: repo(t, "git@github.com:acme/storefront-api.git")}
	var err error
	if m.e, err = CreateAccount(ctx, m.h, relayURL, device, ""); err != nil {
		t.Fatal(err)
	}
	return m
}

// invite runs an invite from owner's project and its acceptance on mate.
func invite(t *testing.T, ctx context.Context, owner, mate *machine, role string) (Member, *Vault) {
	t.Helper()
	codes := make(chan string, 1)
	type res struct {
		m   Member
		err error
	}
	done := make(chan res, 1)
	s := owner.session(ctx)
	go func() {
		m, err := owner.e.Invite(ctx, s.Shared, InviteOptions{Role: role, Name: "Mo", ShowCode: func(c string) { codes <- c }})
		done <- res{m, err}
	}()
	var code string
	select {
	case code = <-codes:
	case r := <-done:
		t.Fatalf("invite: %v", r.err)
	}
	var seen pairing.Invite
	inv, err := mate.e.AcceptInvite(ctx, code, AcceptOptions{Name: "Sara", Decide: func(i pairing.Invite) bool { seen = i; return true }})
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	if seen.Name != "Mo" || seen.Role != role || seen.Project != "github.com/acme/storefront-api" {
		t.Fatalf("invite seen: %+v", seen)
	}
	r := <-done
	if r.err != nil {
		t.Fatalf("invite: %v", r.err)
	}
	if r.m.Name != "Sara" || r.m.Role != role || r.m.Account != mate.e.Config.AccountID {
		t.Fatalf("member: %+v", r.m)
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	v, err := mate.e.AwaitProject(wctx, inv)
	if err != nil {
		t.Fatalf("await: %v", err)
	}
	return r.m, v
}

func pull(t *testing.T, ctx context.Context, m *machine) {
	t.Helper()
	if _, err := m.session(ctx).Pull(ctx); err != nil {
		t.Fatalf("pull: %v", err)
	}
}

func push(t *testing.T, ctx context.Context, m *machine) []Change {
	t.Helper()
	cs, err := m.session(ctx).Push(ctx)
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	return cs
}

// T1 exit test: two accounts share a project; a writer's edit reaches the
// other only after `share`; removing the member rotates the key.
func TestTeamShareAndRemove(t *testing.T) {
	ctx := context.Background()
	relayURL := startRelay(t)
	laptop, vps := newPairAt(t, ctx, relayURL)
	pull(t, ctx, vps)
	// A machine value on the laptop, from before the team: never the team's.
	ls := laptop.session(ctx)
	if _, err := ls.Keep(ctx, ".env", []string{"DATABASE_URL"}, map[string]string{"DATABASE_URL": "postgres://localhost/mo"}); err != nil {
		t.Fatal(err)
	}

	sara := newTeammate(t, ctx, relayURL, "sara-mbp")
	m, sv := invite(t, ctx, laptop, sara, RoleWriter)

	// Sara reads the project as it is, not its history or anyone's values.
	if sv.Owner != laptop.e.Config.AccountID || sv.MyRole() != RoleWriter || !sv.Team() {
		t.Fatalf("sara's view: owner=%s role=%s team=%v", sv.Owner, sv.MyRole(), sv.Team())
	}
	if _, ok := sv.keys[1]; ok {
		t.Fatal("a new member got the key to the project's history")
	}
	for _, ver := range sv.versions {
		if strings.HasPrefix(ver.Path, machinePrefix) {
			t.Fatalf("a new member reads a machine's values: %s", ver.Path)
		}
	}
	pull(t, ctx, sara)
	if got := readFile(t, sara.root, ".env"); got != laptopEnv {
		t.Fatalf("sara's .env:\n%s", got)
	}

	// Sara's edit reaches her own copy only.
	writeFile(t, sara.root, ".env", strings.Replace(laptopEnv, "sk_test_1", "sk_test_sara", 1))
	if cs := push(t, ctx, sara); actions(cs) != ".env:pushed" {
		t.Fatalf("sara push: %s", actions(cs))
	}
	ss := sara.session(ctx)
	if !ss.Team() {
		t.Fatal("sara's checkout isn't on her personal copy")
	}
	if u := ss.Unshared(); !slices.Equal(u[".env"], []string{"STRIPE_KEY"}) {
		t.Fatalf("unshared: %v", u)
	}
	pull(t, ctx, laptop)
	if strings.Contains(readFile(t, laptop.root, ".env"), "sk_test_sara") {
		t.Fatal("an unshared edit reached the owner")
	}

	// Shared, it reaches everyone, with the laptop's own value kept.
	if cs, err := ss.Share(ctx, ShareOptions{}); err != nil || actions(cs) != ".env:shared" {
		t.Fatalf("share: %s %v", actions(cs), err)
	}
	if u := sara.session(ctx).Unshared(); len(u) != 0 {
		t.Fatalf("still unshared after share: %v", u)
	}
	pull(t, ctx, laptop)
	pull(t, ctx, vps)
	lenv := readFile(t, laptop.root, ".env")
	if !strings.Contains(lenv, "sk_test_sara") || !strings.Contains(lenv, "localhost/mo") {
		t.Fatalf("laptop .env:\n%s", lenv)
	}
	if !strings.Contains(readFile(t, vps.root, ".env"), "sk_test_sara") {
		t.Fatal("the share didn't reach the owner's other machine")
	}
	ls = laptop.session(ctx)
	if by := ls.Shared.Person(ls.Shared.Latest(".env").Author); by != "Sara · sara-mbp" {
		t.Fatalf("attribution: %q", by)
	}

	// The owner's edit reaches the owner's machines, then the team on share.
	writeFile(t, laptop.root, ".env", strings.Replace(lenv, "PORT=3000", "PORT=4000", 1))
	push(t, ctx, laptop)
	pull(t, ctx, vps)
	pull(t, ctx, sara)
	if !strings.Contains(readFile(t, vps.root, ".env"), "PORT=4000") {
		t.Fatal("the owner's edit didn't reach their own machine")
	}
	if strings.Contains(readFile(t, sara.root, ".env"), "PORT=4000") {
		t.Fatal("the owner's unshared edit reached the team")
	}
	if _, err := laptop.session(ctx).Share(ctx, ShareOptions{Only: []string{"PORT"}}); err != nil {
		t.Fatal(err)
	}
	pull(t, ctx, sara)
	senv := readFile(t, sara.root, ".env")
	if !strings.Contains(senv, "PORT=4000") || strings.Contains(senv, "localhost/mo") {
		t.Fatalf("sara .env after the owner shared:\n%s", senv)
	}

	// A member doesn't manage the project.
	ss = sara.session(ctx)
	var notOwner *ErrNotOwner
	if _, err := sara.e.Invite(ctx, ss.Shared, InviteOptions{Role: RoleWriter}); !errors.As(err, &notOwner) {
		t.Fatalf("member invited: %v", err)
	}
	if err := sara.e.SetFollower(ctx, ss.Shared, laptop.e.Device.ID(), true); err == nil {
		t.Fatal("member set the project's rules")
	}

	// Removing her moves the project to a key her machines don't get.
	ls = laptop.session(ctx)
	epoch := ls.Shared.head.Epoch
	gone, keys, err := laptop.e.RemoveMember(ctx, ls.Shared, "sara")
	if err != nil || gone.Account != m.Account {
		t.Fatalf("remove: %+v %v", gone, err)
	}
	if !slices.Equal(keys, []string{"DATABASE_URL", "PORT", "STRIPE_KEY"}) {
		t.Fatalf("keys she could read: %v", keys)
	}
	if ls.Shared.head.Epoch != epoch+1 || ls.Shared.Team() {
		t.Fatalf("after remove: epoch %d→%d team=%v", epoch, ls.Shared.head.Epoch, ls.Shared.Team())
	}
	rot := ls.Shared.lastRotate()
	var p rotatePayload
	_ = json.Unmarshal(rot.Ciphertext, &p)
	for _, g := range p.Grants {
		if sara.e.accountOf(g.RecipientID) == m.Account || g.RecipientID == sara.e.Device.ID() {
			t.Fatal("the removed member's machine got the new key")
		}
	}
	if _, err := sara.e.OpenVault(ctx, ls.Shared.ID); err == nil {
		t.Fatal("a removed member still opens the project")
	}
	// The owner's machines go on syncing.
	writeFile(t, laptop.root, ".env", strings.Replace(readFile(t, laptop.root, ".env"), "PORT=4000", "PORT=5000", 1))
	push(t, ctx, laptop)
	pull(t, ctx, vps)
	if !strings.Contains(readFile(t, vps.root, ".env"), "PORT=5000") {
		t.Fatal("the owner's machines stopped syncing after the remove")
	}
}

// A reader receives, keeps its own values, and can't change the team's:
// its writes to the shared vault are ignored by every machine.
func TestReaderCannotWrite(t *testing.T) {
	ctx := context.Background()
	relayURL := startRelay(t)
	laptop := newLaptopAt(t, ctx, relayURL)
	sara := newTeammate(t, ctx, relayURL, "sara-mbp")
	_, sv := invite(t, ctx, laptop, sara, RoleReader)
	pull(t, ctx, sara)
	writeFile(t, sara.root, ".env", strings.Replace(laptopEnv, "sk_test_1", "sk_test_sara", 1))
	push(t, ctx, sara)
	if _, err := sara.session(ctx).Share(ctx, ShareOptions{}); !errors.Is(err, ErrMayNotShare) {
		t.Fatalf("reader shared: %v", err)
	}
	// Written straight to the shared vault: in the log, but it counts for
	// no one.
	if _, err := sv.write(ctx, vaultlog.OpPut, ".env", []byte("STRIPE_KEY=forged\n"), sv.Latest(".env").Seq); err != nil {
		t.Fatal(err)
	}
	if _, err := sv.write(ctx, vaultlog.OpPut, membersPath, []byte(`{"members":[]}`), 0); err != nil {
		t.Fatal(err)
	}
	pull(t, ctx, laptop)
	if strings.Contains(readFile(t, laptop.root, ".env"), "forged") {
		t.Fatal("a reader's write reached the owner")
	}
	ls := laptop.session(ctx)
	if !ls.Shared.Team() {
		t.Fatal("a reader's member list counted")
	}
}

// An account no one invited can't put its vault forward as a project.
func TestUninvitedOwnerIsNotTrusted(t *testing.T) {
	ctx := context.Background()
	relayURL := startRelay(t)
	laptop := newLaptopAt(t, ctx, relayURL)
	sara := newTeammate(t, ctx, relayURL, "sara-mbp")
	s := laptop.session(ctx)
	// The owner adds Sara on the relay without her accepting an invite.
	if err := laptop.e.Client.SetMembers(ctx, s.Shared.ID, []string{sara.e.Config.AccountID}, nil); err != nil {
		t.Fatal(err)
	}
	sara.e.Client.SetOwner(s.Shared.ID, laptop.e.Config.AccountID)
	if _, err := sara.e.OpenVault(ctx, s.Shared.ID); !errors.Is(err, ErrNotTrusted) {
		t.Fatalf("opened an uninvited project: %v", err)
	}
}

// On a relay that needs a registration token, the invite admits the
// teammate: a machine with no account joins with the invite alone, and the
// invite's ticket admits no one else.
func TestInviteAdmitsTeammate(t *testing.T) {
	ctx := context.Background()
	t.Setenv(keystore.EnvBackend, "file")
	store, err := relay.OpenSQLite(filepath.Join(t.TempDir(), "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(relay.NewServer(store, relay.Config{RegistrationToken: "operator-only", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}))
	t.Cleanup(func() { srv.Close(); store.Close() })

	mo := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal")), root: repo(t, "git@github.com:acme/storefront-api.git")}
	if mo.e, err = CreateAccount(ctx, mo.h, srv.URL, "mo-macbook", "operator-only"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, mo.root, ".env", laptopEnv)
	p, _ := project.Detect(mo.root, "")
	s, _, err := mo.e.InitProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, []string{".env"}); err != nil {
		t.Fatal(err)
	}
	stranger := home.At(filepath.Join(t.TempDir(), "portal"))
	if _, err := CreateAccount(ctx, stranger, srv.URL, "stranger", ""); err == nil {
		t.Fatal("an account was made without a token or an invite")
	}

	codes := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		_, err := mo.e.Invite(ctx, mo.session(ctx).Shared, InviteOptions{Role: RoleWriter, Name: "Mo", ShowCode: func(c string) { codes <- c }})
		done <- err
	}()
	sara := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal")), root: repo(t, "git@github.com:acme/storefront-api.git")}
	var ticket string
	sara.e, _, err = AcceptInviteNew(ctx, sara.h, srv.URL, "sara-mbp", <-codes, AcceptOptions{Name: "Sara", Decide: func(i pairing.Invite) bool { ticket = i.Ticket; return true }})
	if err != nil {
		t.Fatalf("accept with no account: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	pull(t, ctx, sara)
	if readFile(t, sara.root, ".env") != laptopEnv {
		t.Fatal("the new teammate didn't get the project")
	}
	// The ticket was used up.
	again := home.At(filepath.Join(t.TempDir(), "portal"))
	if _, err := CreateAccount(ctx, again, srv.URL, "copycat", ticket); err == nil {
		t.Fatal("an invite's ticket made a second account")
	}
}

// An admin runs the team like the owner, but can't make admins; a forged
// member list that does is ignored by everyone.
func TestAdmins(t *testing.T) {
	ctx := context.Background()
	relayURL := startRelay(t)
	laptop, vps := newPairAt(t, ctx, relayURL)
	pull(t, ctx, vps)
	sara := newTeammate(t, ctx, relayURL, "sara-mbp")
	invite(t, ctx, laptop, sara, RoleWriter)
	pull(t, ctx, sara)
	if _, err := laptop.e.SetRole(ctx, laptop.session(ctx).Shared, sara.e.Config.AccountID, RoleAdmin); err != nil {
		t.Fatal(err)
	}

	// Sara, an admin, invites Lee and changes his role.
	lee := newTeammate(t, ctx, relayURL, "lee-mbp")
	ss := sara.session(ctx)
	if !ss.Shared.Manages() {
		t.Fatal("sara doesn't run the team")
	}
	invite(t, ctx, sara, lee, RoleReader)
	pull(t, ctx, lee)
	if readFile(t, lee.root, ".env") != laptopEnv {
		t.Fatal("lee didn't get the project from an admin's invite")
	}
	ls := laptop.session(ctx)
	if got := ls.Shared.RoleOf(lee.e.Config.AccountID); got != RoleReader {
		t.Fatalf("the owner sees lee as %q", got)
	}
	ss = sara.session(ctx)
	if _, err := sara.e.SetRole(ctx, ss.Shared, lee.e.Config.AccountID, RoleWriter); err != nil {
		t.Fatal(err)
	}
	if _, err := sara.e.SetRole(ctx, ss.Shared, lee.e.Config.AccountID, RoleAdmin); err == nil {
		t.Fatal("an admin made an admin")
	}
	// The relay refuses an admin who changes who the admins are.
	all := []string{sara.e.Config.AccountID, lee.e.Config.AccountID}
	if err := sara.e.Client.SetMembers(ctx, ss.Shared.ID, all, all); err == nil {
		t.Fatal("the relay let an admin make an admin")
	}
	// A member list that makes an admin, written past the check, counts
	// for no one.
	if err := ss.Shared.setMembers(ctx, func(l memberList) memberList {
		for i := range l.Members {
			if l.Members[i].Account == lee.e.Config.AccountID {
				l.Members[i].Role = RoleAdmin
			}
		}
		return l
	}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []*machine{laptop, sara, lee} {
		if got := m.session(ctx).Shared.RoleOf(lee.e.Config.AccountID); got != RoleWriter {
			t.Fatalf("after a forged list, lee is %q", got)
		}
	}

	// Sara sets the owner's VPS to follow: the rules count.
	ss = sara.session(ctx)
	if err := sara.e.SetFollower(ctx, ss.Shared, vps.e.Device.ID(), true); err != nil {
		t.Fatal(err)
	}
	if !laptop.session(ctx).Shared.Policy().Follower(vps.e.Device.ID()) {
		t.Fatal("an admin's rules didn't count")
	}

	// Sara takes Lee out: a new key, which the owner's machines get.
	ss = sara.session(ctx)
	epoch := ss.Shared.head.Epoch
	if _, _, err := sara.e.RemoveMember(ctx, ss.Shared, lee.e.Config.AccountID); err != nil {
		t.Fatal(err)
	}
	edit(t, laptop, "PORT=3000", "PORT=4100")
	push(t, ctx, laptop)
	if _, err := laptop.session(ctx).Share(ctx, ShareOptions{}); err != nil {
		t.Fatal(err)
	}
	pull(t, ctx, vps)
	pull(t, ctx, sara)
	ls = laptop.session(ctx)
	if ls.Shared.head.Epoch <= epoch || !strings.Contains(readFile(t, sara.root, ".env"), "PORT=4100") {
		t.Fatalf("after an admin's removal: epoch %d, sara:\n%s", ls.Shared.head.Epoch, readFile(t, sara.root, ".env"))
	}
	lp, _ := project.Detect(lee.root, "")
	if _, err := lee.e.OpenProject(ctx, lp); !errors.Is(err, ErrOutOfTeam) {
		t.Fatalf("lee after removal: %v", err)
	}

	// Once the owner unmakes her, she manages nothing.
	if _, err := laptop.e.SetRole(ctx, ls.Shared, sara.e.Config.AccountID, RoleWriter); err != nil {
		t.Fatal(err)
	}
	ss = sara.session(ctx)
	var notOwner *ErrNotOwner
	if _, err := sara.e.Invite(ctx, ss.Shared, InviteOptions{Role: RoleReader}); !errors.As(err, &notOwner) {
		t.Fatalf("a former admin invited: %v", err)
	}
}

// T2 exit test, second half: a CI runner joins as a team-owned reader that
// keeps secrets off its disk, and is removed with a new key.
func TestServiceMachine(t *testing.T) {
	ctx := context.Background()
	relayURL := startRelay(t)
	laptop := newLaptopAt(t, ctx, relayURL)
	codes := make(chan string, 1)
	done := make(chan error, 1)
	var m Member
	go func() {
		var err error
		m, err = laptop.e.Invite(ctx, laptop.session(ctx).Shared, InviteOptions{Service: true, Role: RoleWriter, Name: "Mo", ShowCode: func(c string) { codes <- c }})
		done <- err
	}()
	ci := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal")), root: repo(t, "git@github.com:acme/storefront-api.git")}
	var err error
	var inv pairing.Invite
	if ci.e, inv, err = AcceptInviteNew(ctx, ci.h, relayURL, "ci-runner", <-codes, AcceptOptions{Name: "someone"}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !m.Service || m.Role != RoleReader || m.Name != "ci-runner" || !inv.Service {
		t.Fatalf("member %+v, invite %+v", m, inv)
	}
	if !ci.e.Config.InjectOnly() {
		t.Fatal("a service machine writes secrets to disk")
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := ci.e.AwaitProject(wctx, inv); err != nil {
		t.Fatal(err)
	}
	cs := ci.session(ctx)
	env, _, err := cs.Env(nil)
	if err != nil || env["STRIPE_KEY"] != "sk_test_1" {
		t.Fatalf("injected env: %v %v", env, err)
	}
	if _, err := os.Stat(filepath.Join(ci.root, ".env")); !os.IsNotExist(err) {
		t.Fatalf(".env on the service machine's disk: %v", err)
	}
	ls := laptop.session(ctx)
	if _, err := laptop.e.SetRole(ctx, ls.Shared, "ci-runner", RoleWriter); err == nil {
		t.Fatal("a service machine became a writer")
	}

	// A service invite isn't for a person's account.
	sara := newTeammate(t, ctx, relayURL, "sara-mbp")
	go func() {
		_, err := laptop.e.Invite(ctx, laptop.session(ctx).Shared, InviteOptions{Service: true, ShowCode: func(c string) { codes <- c }})
		done <- err
	}()
	if _, err := sara.e.AcceptInvite(ctx, <-codes, AcceptOptions{}); !errors.Is(err, ErrServiceNeedsNew) {
		t.Fatalf("a person's account took a service invite: %v", err)
	}
	<-done

	epoch := ls.Shared.head.Epoch
	if _, _, err := laptop.e.RemoveMember(ctx, laptop.session(ctx).Shared, "ci-runner"); err != nil {
		t.Fatal(err)
	}
	if laptop.session(ctx).Shared.head.Epoch <= epoch {
		t.Fatal("removing the service machine didn't change the key")
	}
	p, _ := project.Detect(ci.root, "")
	if _, err := ci.e.OpenProject(ctx, p); !errors.Is(err, ErrOutOfTeam) {
		t.Fatalf("service machine after removal: %v", err)
	}
}
