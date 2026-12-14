package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/pairing"
)

// E1b exit test (SYNC-RULES §4.10): a writer not let into production gets
// development on main and can't fetch production's key from the relay;
// granted, she reads it at her role; revoked, it moves to a new key and her
// checkout goes back to development.
func TestRestrictedEnvironment(t *testing.T) {
	ctx := context.Background()
	relayURL := startRelay(t)
	laptop := newLaptopAt(t, ctx, relayURL)
	onMain(t, laptop.root)
	sara := newTeammate(t, ctx, relayURL, "sara-mbp")
	onMain(t, sara.root)
	invite(t, ctx, laptop, sara, RoleWriter)
	pull(t, ctx, sara)

	ls := laptop.session(ctx)
	if _, err := laptop.e.AddEnv(ctx, ls.Dev, "staging", AddEnvOptions{}); err != nil {
		t.Fatal(err)
	}
	prod, err := laptop.e.AddEnv(ctx, ls.Dev, "production", AddEnvOptions{Restricted: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range [][2]string{{"release/*", "staging"}, {"main", "production"}} {
		if err := laptop.e.MapBranch(ctx, ls.Dev, r[0], r[1]); err != nil {
			t.Fatal(err)
		}
	}
	// Only the owner adds environments; a writer doesn't map branches.
	ss := sara.session(ctx)
	if _, err := sara.e.AddEnv(ctx, ss.Dev, "qa", AddEnvOptions{}); err == nil {
		t.Fatal("a writer added an environment")
	}
	if err := sara.e.MapBranch(ctx, ss.Dev, "qa", "staging"); err == nil {
		t.Fatal("a writer mapped a branch")
	}

	// The owner's laptop, on main, switches to production and sets its values.
	if _, err := ls.Pull(ctx); err != nil || ls.EnvName() != "production" || !ls.Team() {
		t.Fatalf("owner to production: %v %s team=%v", err, ls.EnvName(), ls.Team())
	}
	writeFile(t, laptop.root, ".env", prodEnv)
	if _, err := ls.Push(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := ls.Share(ctx, ShareOptions{}); err != nil {
		t.Fatal(err)
	}

	// Sara, on main: development, and the relay won't serve her
	// production's key.
	ss = sara.session(ctx)
	if w := ss.Wants(); ss.EnvName() != DefaultEnv || w.Wanted != "production" || ss.NeedsSwitch() {
		t.Fatalf("sara on main: %s %+v", ss.EnvName(), w)
	}
	if got := readFile(t, sara.root, ".env"); got != laptopEnv {
		t.Fatalf("sara on main has:\n%s", got)
	}
	sara.e.Client.SetOwner(prod.ID, laptop.e.Config.AccountID)
	if _, err := sara.e.Client.Grants(ctx, prod.ID); !isNotFound(err) {
		t.Fatalf("sara fetched production's grants: %v", err)
	}
	if _, _, err := ss.EnvValues(ctx, "production", nil); err == nil {
		t.Fatal("sara read production")
	}
	// Staging is open: she gets it on a release branch, as her own copy.
	git(t, sara.root, "checkout", "-q", "-b", "release/1")
	if err := ss.Rechoose(ctx); err != nil {
		t.Fatal(err)
	}
	if ch, err := ss.Pull(ctx); err != nil || ss.EnvName() != "staging" || !ss.Team() || !strings.Contains(actions(ch), "switched") {
		t.Fatalf("sara to staging: %s %v %s", actions(ch), err, ss.EnvName())
	}

	// Granted as a reader, which her project role allows; not as more.
	if _, err := laptop.e.GrantEnv(ctx, ls.Dev, "staging", "Sara", RoleReader); err == nil {
		t.Fatal("granted an open environment")
	}
	if _, err := laptop.e.GrantEnv(ctx, ls.Dev, "production", "Sara", RoleAdmin); err == nil {
		t.Fatal("granted production as admin")
	}
	if m, err := laptop.e.GrantEnv(ctx, ls.Dev, "production", "Sara", RoleReader); err != nil || m.Role != RoleReader {
		t.Fatalf("grant: %+v %v", m, err)
	}
	git(t, sara.root, "checkout", "-q", "main")
	ss = sara.session(ctx)
	if _, err := ss.Pull(ctx); err != nil || ss.EnvName() != "production" {
		t.Fatalf("sara to production: %v %s %+v", err, ss.EnvName(), ss.Wants())
	}
	if got := readFile(t, sara.root, ".env"); got != prodEnv {
		t.Fatalf("sara on production has:\n%s", got)
	}
	if ss.Shared.MayShare() {
		t.Fatal("a reader of production may share to it")
	}
	if _, _, err := laptop.e.RevokeEnv(ctx, ls.Dev, "production", "Mo"); err == nil {
		t.Fatal("revoked someone not in it")
	}

	// Revoked: a new key she doesn't get, and development again.
	epoch := prod.head.Epoch
	if _, keys, err := laptop.e.RevokeEnv(ctx, ls.Dev, "production", "Sara"); err != nil || !strings.Contains(strings.Join(keys, ","), "STRIPE_KEY") {
		t.Fatalf("revoke: %v %v", keys, err)
	}
	if err := prod.refresh(ctx); err != nil || prod.head.Epoch <= epoch {
		t.Fatalf("production after the revoke: epoch %d (was %d) %v", prod.head.Epoch, epoch, err)
	}
	if ch, err := ss.Pull(ctx); err != nil || ss.EnvName() != DefaultEnv || !strings.Contains(actions(ch), "switched") {
		t.Fatalf("sara after the revoke: %s %v %s", actions(ch), err, ss.EnvName())
	}
	if got := readFile(t, sara.root, ".env"); got != laptopEnv {
		t.Fatalf("sara after the revoke has:\n%s", got)
	}
	if _, err := sara.e.Client.Grants(ctx, prod.ID); !isNotFound(err) {
		t.Fatalf("sara fetched production's grants after the revoke: %v", err)
	}

	// Taken out of the project, she's out of staging too.
	stg, err := laptop.e.EnvVault(ctx, ls.Dev, "staging")
	if err != nil || stg.RoleOf(sara.e.Config.AccountID) != RoleWriter {
		t.Fatalf("staging's team: %v %v", stg.Members(), err)
	}
	if _, _, err := laptop.e.RemoveMember(ctx, laptop.session(ctx).Dev, "Sara"); err != nil {
		t.Fatal(err)
	}
	if err := stg.refresh(ctx); err != nil || stg.RoleOf(sara.e.Config.AccountID) != "" {
		t.Fatalf("staging after sara left: %v %v", stg.Members(), err)
	}
}

// E1b: a service machine uses the environment it was invited to whatever
// the branch, and never falls back to development.
func TestServiceMachineNeverFallsBack(t *testing.T) {
	ctx := context.Background()
	relayURL := startRelay(t)
	laptop := newLaptopAt(t, ctx, relayURL)
	onMain(t, laptop.root)
	ls := laptop.session(ctx)
	for _, en := range []string{"staging", "production"} {
		if _, err := laptop.e.AddEnv(ctx, ls.Dev, en, AddEnvOptions{Restricted: en == "production"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := laptop.e.MapBranch(ctx, ls.Dev, "main", "production"); err != nil {
		t.Fatal(err)
	}
	if _, err := ls.Pull(ctx); err != nil || ls.EnvName() != "production" {
		t.Fatalf("owner to production: %v %s", err, ls.EnvName())
	}
	writeFile(t, laptop.root, ".env", prodEnv)
	if _, err := ls.Push(ctx); err != nil {
		t.Fatal(err)
	}

	service := func(name string, envs []string) *machine {
		t.Helper()
		codes, done := make(chan string, 1), make(chan error, 1)
		go func() {
			_, err := laptop.e.Invite(ctx, laptop.session(ctx).Dev, InviteOptions{Service: true, Envs: envs, Name: "Mo", ShowCode: func(c string) { codes <- c }})
			done <- err
		}()
		m := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal")), root: repo(t, "git@github.com:acme/storefront-api.git")}
		var inv pairing.Invite
		var err error
		select {
		case c := <-codes:
			if m.e, inv, err = AcceptInviteNew(ctx, m.h, relayURL, name, c, AcceptOptions{}); err != nil {
				t.Fatal(err)
			}
		case err := <-done:
			t.Fatalf("invite %s: %v", name, err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if _, err := m.e.AwaitProject(wctx, inv); err != nil {
			t.Fatal(err)
		}
		onMain(t, m.root)
		return m
	}
	if _, err := laptop.e.Invite(ctx, laptop.session(ctx).Dev, InviteOptions{Service: true, Envs: []string{"qa"}}); err == nil {
		t.Fatal("invited to an environment that doesn't exist")
	}

	// The deploy box, invited to production: production, on any branch.
	deploy := service("deploy-box", []string{"production"})
	git(t, deploy.root, "checkout", "-q", "-b", "feature")
	ds := deploy.session(ctx)
	env, _, err := ds.Env(nil)
	if err != nil || ds.EnvName() != "production" || env["STRIPE_KEY"] != "sk_live_1" {
		t.Fatalf("deploy box: %s %v %v", ds.EnvName(), env["STRIPE_KEY"], err)
	}
	if _, _, err := ds.EnvValues(ctx, "staging", nil); err == nil {
		t.Fatal("the deploy box read staging, which it wasn't invited to")
	}

	// The CI runner, invited to every open environment: on main, which maps
	// to production, it stops rather than run with development's values.
	ci := service("ci-runner", nil)
	cs := ci.session(ctx)
	if err := cs.EnvErr(); !errors.Is(err, ErrServiceEnv) {
		t.Fatalf("ci on main: %v (%s)", err, cs.EnvName())
	}
	if _, err := cs.Pull(ctx); !errors.Is(err, ErrServiceEnv) {
		t.Fatalf("ci pull on main: %v", err)
	}
	// Chosen explicitly, an environment it reads works.
	if env, _, err := cs.EnvValues(ctx, "staging", nil); err != nil || env["STRIPE_KEY"] != "sk_test_1" {
		t.Fatalf("ci --env staging: %v %v", env, err)
	}
	// On a branch with no mapping: development, which it reads.
	git(t, ci.root, "checkout", "-q", "-b", "feature")
	if err := cs.Rechoose(ctx); err != nil || cs.EnvErr() != nil || cs.Wants().Name != DefaultEnv {
		t.Fatalf("ci on feature: %+v %v", cs.Wants(), cs.EnvErr())
	}
}

// E1b: admins read every environment and grant restricted ones; the member
// they let in trusts them on the project's word.
func TestAdminRunsEnvironments(t *testing.T) {
	ctx := context.Background()
	relayURL := startRelay(t)
	laptop := newLaptopAt(t, ctx, relayURL)
	onMain(t, laptop.root)
	sara := newTeammate(t, ctx, relayURL, "sara-mbp")
	onMain(t, sara.root)
	lee := newTeammate(t, ctx, relayURL, "lee-mbp")
	onMain(t, lee.root)
	invite(t, ctx, laptop, sara, RoleWriter)
	invite(t, ctx, laptop, lee, RoleWriter)
	ls := laptop.session(ctx)
	if _, err := laptop.e.AddEnv(ctx, ls.Dev, "production", AddEnvOptions{Restricted: true}); err != nil {
		t.Fatal(err)
	}
	if err := laptop.e.MapBranch(ctx, ls.Dev, "main", "production"); err != nil {
		t.Fatal(err)
	}
	if _, err := ls.Pull(ctx); err != nil {
		t.Fatal(err)
	}
	writeFile(t, laptop.root, ".env", prodEnv)
	push(t, ctx, laptop)
	if _, err := laptop.session(ctx).Share(ctx, ShareOptions{}); err != nil {
		t.Fatal(err)
	}
	// Made an admin, Sara reads production.
	if _, err := laptop.e.SetRole(ctx, laptop.session(ctx).Dev, sara.e.Config.AccountID, RoleAdmin); err != nil {
		t.Fatal(err)
	}
	pull(t, ctx, sara)
	if got := readFile(t, sara.root, ".env"); got != prodEnv {
		t.Fatalf("admin sara on main has:\n%s", got)
	}
	// She grants Lee; he reads it, trusting her as the project's admin.
	ss := sara.session(ctx)
	if _, err := sara.e.GrantEnv(ctx, ss.Dev, "production", lee.e.Config.AccountID, ""); err != nil {
		t.Fatal(err)
	}
	pull(t, ctx, lee)
	lss := lee.session(ctx)
	if got := readFile(t, lee.root, ".env"); got != prodEnv || lss.EnvName() != "production" || !lss.Shared.MayShare() {
		t.Fatalf("lee on main: %s may share %v:\n%s", lss.EnvName(), lss.Shared.MayShare(), got)
	}
	// Unmade, Sara is out of production.
	if _, err := laptop.e.SetRole(ctx, laptop.session(ctx).Dev, sara.e.Config.AccountID, RoleWriter); err != nil {
		t.Fatal(err)
	}
	pull(t, ctx, sara)
	if ss = sara.session(ctx); ss.EnvName() != DefaultEnv || ss.Wants().Wanted != "production" {
		t.Fatalf("former admin: %s %+v", ss.EnvName(), ss.Wants())
	}
}
