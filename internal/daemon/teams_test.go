package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
)

func teamNamed(m *Model, name string) *Team {
	if m == nil {
		return nil
	}
	for i := range m.Teams {
		if m.Teams[i].Name == name {
			return &m.Teams[i]
		}
	}
	return nil
}

// A team made, shared, limited and taken apart over the LocalAPI, as the app
// does it, with a daemon on each side.
func TestTeamsAPI(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	mo := start(t, r.laptop)
	ma := newAPI(t, mo)
	api := waitModel(t, mo, func(m *Model) bool { return len(m.Projects) == 1 }).Projects[0].VaultID
	for _, e := range []EnvRequest{{VaultID: api, Action: "add", Env: "staging"}, {VaultID: api, Action: "add", Env: "production", Restricted: true}} {
		if c := ma.call("POST", "/v1/envs", e, nil); c != 200 {
			t.Fatalf("env: %d", c)
		}
	}

	sh := home.At(filepath.Join(t.TempDir(), "portal"))
	if _, err := engine.CreateAccount(ctx, sh, r.relayURL, "sara-mbp", ""); err != nil {
		t.Fatal(err)
	}
	sara := start(t, sh)
	sa := newAPI(t, sara)

	// Mo makes the team and gives it the project, limited to staging.
	var made TeamChanged
	if c := ma.call("POST", "/v1/teams", TeamChange{Action: "create", Name: "Design", As: "Mo"}, &made); c != 200 || made.Team == "" {
		t.Fatalf("create: %d %+v", c, made)
	}
	if c := ma.call("POST", "/v1/teams", TeamChange{Action: "create", Name: "design"}, nil); c == 200 {
		t.Fatal("two teams with one name")
	}
	if c := ma.call("POST", "/v1/teams", TeamChange{Action: "give", Team: made.Team, VaultID: api, Role: "writer", Limited: true, Envs: []string{"staging"}}, nil); c != 200 {
		t.Fatalf("give: %d", c)
	}
	m := waitModel(t, mo, func(m *Model) bool { tm := teamNamed(m, "Design"); return tm != nil && len(tm.Reach) == 1 })
	if tm := teamNamed(m, "Design"); !tm.Mine || !tm.Runs || tm.Role != engine.RoleOwner || !slices.Equal(tm.Reach[0].Reads, []string{"development", "staging"}) || tm.Reach[0].All || !tm.Reach[0].Runs {
		t.Fatalf("mo's team: %+v", tm)
	}
	if pt := m.Projects[0].Team; pt == nil || len(pt.Teams) != 1 || pt.Teams[0].Name != "Design" {
		t.Fatalf("the project's People: %+v", pt)
	}

	// An invite code, typed into Sara's app, shown to her, and accepted.
	var inv TeamInvite
	if c := ma.call("POST", "/v1/invite", InviteRequest{VaultID: made.Team}, &inv); c != 200 || inv.Code == "" {
		t.Fatalf("invite: %d", c)
	}
	if tm := teamNamed(waitModel(t, mo, func(m *Model) bool { tm := teamNamed(m, "Design"); return tm != nil && tm.Invite != nil }), "Design"); tm.Invite.State != "waiting" {
		t.Fatalf("invite shown: %+v", tm.Invite)
	}
	var offer JoinOffer
	if c := sa.call("POST", "/v1/joins", map[string]string{"code": inv.Code, "name": "Sara"}, &offer); c != 200 {
		t.Fatalf("join: %d", c)
	}
	if offer.Team != "Design" || offer.From != "Mo" || len(offer.Projects) != 1 || !slices.Equal(offer.Projects[0].Envs, []string{"development", "staging"}) {
		t.Fatalf("offer: %+v", offer)
	}
	if len(sara.Model().Teams) != 0 {
		t.Fatal("in before she said yes")
	}
	if c := sa.call("POST", "/v1/joins/"+offer.ID, map[string]bool{"accept": true}, nil); c != 200 {
		t.Fatalf("accept: %d", c)
	}
	if c := sa.call("POST", "/v1/joins/"+offer.ID, map[string]bool{"accept": true}, nil); c == 200 {
		t.Fatal("accepted twice")
	}
	sm := waitModel(t, sara, func(m *Model) bool {
		tm := teamNamed(m, "Design")
		return tm != nil && len(m.Projects) == 1 && len(tm.Reach) == 1 && tm.Reach[0].Done()
	})
	if tm := teamNamed(sm, "Design"); tm.Runs || tm.Role != engine.RoleMember || len(tm.People) != 2 {
		t.Fatalf("sara's team: %+v", tm)
	}
	envs := sm.Projects[0].Envs.List
	if len(envs) != 3 || envs[1].Locked != "" || envs[2].Locked != "not let in" {
		t.Fatalf("sara's environments: %+v", envs)
	}

	// Her clone is filled; taken out of the project by hand, it's kept out
	// until let back in.
	root := repo(t, t.TempDir(), "storefront-api", "git@github.com:acme/storefront-api.git")
	if c := sa.call("POST", "/v1/roots", map[string]string{"path": filepath.Dir(root)}, nil); c != 200 {
		t.Fatalf("roots: %d", c)
	}
	eventually(t, "sara's .env", fileIs(filepath.Join(root, ".env"), env1))
	if c := ma.call("POST", "/v1/member", MemberRequest{VaultID: api, Member: "Sara", Remove: true}, nil); c != 200 {
		t.Fatalf("remove: %d", c)
	}
	waitModel(t, sara, func(m *Model) bool { return len(m.Projects) == 0 })
	m = waitModel(t, mo, func(m *Model) bool { return len(m.Projects[0].Team.Through) == 1 && m.Projects[0].Team.Through[0].Out })
	if tm := teamNamed(m, "Design"); !slices.Equal(tm.Reach[0].KeptOut, []string{"Sara"}) || !tm.Reach[0].Done() {
		t.Fatalf("kept out: %+v", tm.Reach)
	}
	if c := ma.call("POST", "/v1/teams", TeamChange{Action: "let-in", VaultID: api, Member: "Sara"}, nil); c != 200 {
		t.Fatalf("let in: %d", c)
	}
	waitModel(t, sara, func(m *Model) bool { return len(m.Projects) == 1 })

	// Out of the team: out of the project, and Mo hears what she could read.
	var left TeamChanged
	if c := ma.call("POST", "/v1/teams", TeamChange{Action: "remove", Team: made.Team, Member: "Sara"}, &left); c != 200 || len(left.Pending) != 0 || !slices.Contains(left.Exposed["github.com/acme/storefront-api"], "STRIPE_KEY") {
		t.Fatalf("leave: %d %+v", c, left.TeamResult)
	}
	waitModel(t, sara, func(m *Model) bool { return len(m.Projects) == 0 && len(m.Teams) == 0 })
	if _, err := os.Stat(filepath.Join(root, ".env")); err != nil {
		t.Fatal("her file went with the project")
	}
	if c := ma.call("POST", "/v1/teams", TeamChange{Action: "delete", Team: made.Team}, nil); c != 200 {
		t.Fatalf("delete: %d", c)
	}
	waitModel(t, mo, func(m *Model) bool { return len(m.Teams) == 0 })
}

// What a command saved while the daemon runs about whose projects this
// account joined isn't lost to the daemon's own copy of the config.
func TestDaemonAdoptsTrust(t *testing.T) {
	into := &home.Config{Owners: map[string]string{"a": "mo"}}
	adoptTrust(into, &home.Config{Owners: map[string]string{"a": "x", "b": "lin"}, InvitedBy: map[string]string{"b": "sara"}})
	if into.Owners["a"] != "mo" || into.Owners["b"] != "lin" || into.InvitedBy["b"] != "sara" {
		t.Fatalf("%+v", into)
	}
}
