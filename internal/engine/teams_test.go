package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/pairing"
	"github.com/1450digital/portal/internal/vaultlog"
)

// person makes an account with one machine and no project.
func person(t *testing.T, ctx context.Context, relayURL, name string) *machine {
	t.Helper()
	m := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal"))}
	var err error
	if m.e, err = CreateAccount(ctx, m.h, relayURL, strings.ToLower(name)+"-mbp", ""); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *machine) id() string { return m.e.Config.AccountID }

func newTeam(t *testing.T, ctx context.Context, m *machine, name, as string) *Vault {
	t.Helper()
	team, err := m.e.CreateTeam(ctx, name, as)
	if err != nil {
		t.Fatal(err)
	}
	return team
}

// joinTeam has from invite who into a team, and who accept.
func joinTeam(t *testing.T, ctx context.Context, from *machine, team string, who *machine, name string) (pairing.Invite, *TeamResult) {
	t.Helper()
	inv, res, err := tryJoinTeam(t, ctx, from, team, who, name)
	if err != nil {
		t.Fatalf("%s joins: %v", name, err)
	}
	return inv, res
}

func tryJoinTeam(t *testing.T, ctx context.Context, from *machine, team string, who *machine, name string) (pairing.Invite, *TeamResult, error) {
	t.Helper()
	v := openVault(t, ctx, from, team)
	codes := make(chan string, 1)
	type result struct {
		r   *TeamResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		_, r, err := from.e.InviteToTeam(ctx, v, InviteOptions{ShowCode: func(c string) { codes <- c }})
		done <- result{r, err}
	}()
	var code string
	select {
	case code = <-codes:
	case r := <-done:
		return pairing.Invite{}, nil, r.err
	}
	inv, err := who.e.AcceptInvite(ctx, code, AcceptOptions{Name: name})
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	r := <-done
	return inv, r.r, r.err
}

// runTeams is a daemon's pass: a fresh load, as after a restart.
func runTeams(t *testing.T, ctx context.Context, m *machine) map[string]error {
	t.Helper()
	e, err := Load(ctx, m.h)
	if err != nil {
		t.Fatal(err)
	}
	m.e = e
	o, err := e.OpenAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return e.SettleTeams(ctx, o)
}

func settled(t *testing.T, ctx context.Context, m *machine) {
	t.Helper()
	if f := runTeams(t, ctx, m); len(f) > 0 {
		t.Fatalf("settling: %v", f)
	}
}

// sees lists the projects and environments m reads, as "name=value of K".
func sees(t *testing.T, ctx context.Context, m *machine) string {
	t.Helper()
	e, err := Load(ctx, m.h)
	if err != nil {
		t.Fatal(err)
	}
	m.e = e
	vs, err := e.KeyedVaults(ctx)
	if err != nil {
		t.Fatalf("what %s reads: %v", e.Device.Public().Name, err)
	}
	live := map[string]bool{}
	for _, v := range vs {
		live[v.ID] = live[v.ID] || v.Kind == ""
		for _, en := range v.Environments().Envs {
			live[en.Vault] = true
		}
	}
	var out []string
	for _, v := range vs {
		if !live[v.ID] {
			continue // an environment since removed
		}
		name := v.ProjectID[strings.LastIndex(v.ProjectID, "/")+1:]
		if v.IsEnvironment() {
			name += "/" + v.Environment
		}
		k := "?"
		if l := v.Latest(".env"); l != nil {
			k = strings.TrimSpace(strings.TrimPrefix(string(l.Content), "K="))
		}
		out = append(out, name+"="+k+":"+v.MyRole())
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// cantRead checks, from the owner's copy of the log and from the relay, that
// who holds no key to the vault's current epoch and gets nothing served.
func cantRead(t *testing.T, ctx context.Context, owner, who *machine, vaultID string) {
	t.Helper()
	v := openVault(t, ctx, owner, vaultID)
	if rot := v.lastRotate(); rot != nil {
		var p rotatePayload
		if err := json.Unmarshal(rot.Ciphertext, &p); err != nil {
			t.Fatal(err)
		}
		for _, g := range p.Grants {
			if g.RecipientID == who.e.Device.ID() {
				t.Fatalf("%s was given the key to %s's %s (epoch %d)", who.e.Device.Public().Name, v.ProjectID, v.EnvName(), rot.Epoch)
			}
		}
		if n := v.head.Epoch; n != rot.Epoch {
			t.Fatalf("head at epoch %d, rotate %d", n, rot.Epoch)
		}
	} else if who.id() != v.owner() && v.RoleOf(who.id()) != "" {
		t.Fatal("a member and no new key")
	}
	who.e.Client.SetOwner(vaultID, v.owner())
	if _, err := who.e.Client.Grants(ctx, vaultID); !isNotFound(err) {
		t.Fatalf("the relay serves %s the grants of %s: %v", who.e.Device.Public().Name, v.EnvName(), err)
	}
	if _, err := who.e.Client.Log(ctx, vaultID, 0, 10); !isNotFound(err) {
		t.Fatalf("the relay serves %s the log of %s: %v", who.e.Device.Public().Name, v.EnvName(), err)
	}
}

// neverRead checks that no key of the vault was ever made for who.
func neverRead(t *testing.T, ctx context.Context, owner, who *machine, vaultID string) {
	t.Helper()
	cantRead(t, ctx, owner, who, vaultID)
	v := openVault(t, ctx, owner, vaultID)
	for i := range v.entries {
		if v.entries[i].Op == vaultlog.OpRotate && hasOf(who.e.Chain, sealedTo(&v.entries[i])) {
			t.Fatalf("%s once had the key to %s", who.e.Device.Public().Name, v.EnvName())
		}
	}
}

func want(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s:\n got  %s\n want %s", what, got, want)
	}
}

func addEnv(t *testing.T, ctx context.Context, m *machine, project, name, value string, restricted bool) *Vault {
	t.Helper()
	dev := openVault(t, ctx, m, project)
	ev, err := m.e.AddEnv(ctx, dev, name, AddEnvOptions{Empty: true, Restricted: restricted})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ev.write(ctx, vaultlog.OpPut, ".env", []byte("K="+value+"\n"), 0); err != nil {
		t.Fatal(err)
	}
	return ev
}

func give(t *testing.T, ctx context.Context, m *machine, team, project, role string, envs ...string) *TeamResult {
	t.Helper()
	a := TeamAccess{Role: role, Limited: len(envs) > 0}
	if a.Limited {
		a.Envs = envs
	}
	r, err := m.e.GiveTeam(ctx, openVault(t, ctx, m, team), openVault(t, ctx, m, project), a)
	if err != nil {
		t.Fatalf("give: %v", err)
	}
	return r
}

func epochOf(t *testing.T, ctx context.Context, m *machine, id string) uint64 {
	t.Helper()
	return openVault(t, ctx, m, id).head.Epoch
}

// teamWorld: Mo has three projects (api, web, docs); api has the open
// environment staging and the restricted production.
type teamWorld struct {
	relay          string
	mo, sara       *machine
	api, web, docs string
	staging, prod  string
}

func newWorld(t *testing.T, ctx context.Context, relayURL string) *teamWorld {
	t.Helper()
	w := &teamWorld{relay: relayURL, mo: person(t, ctx, relayURL, "Mo"), sara: person(t, ctx, relayURL, "Sara")}
	w.api = newProject(t, ctx, w.mo, "git@github.com:acme/api.git", "K=api\n").ID
	w.web = newProject(t, ctx, w.mo, "git@github.com:acme/web.git", "K=web\n").ID
	w.docs = newProject(t, ctx, w.mo, "git@github.com:acme/docs.git", "K=docs\n").ID
	w.staging = addEnv(t, ctx, w.mo, w.api, "staging", "staging", false).ID
	w.prod = addEnv(t, ctx, w.mo, w.api, "production", "production", true).ID
	return w
}

// Joining a team with one code gives its projects and environments and
// nothing else, and what it's given later arrives by itself.
func TestTeamGivesItsProjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	give(t, ctx, w.mo, team, w.web, RoleWriter)

	inv, res := joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	if !inv.ToTeam() || inv.Team != "Design" || inv.Name != "Mo" || len(inv.Projects) != 1 || inv.Projects[0].Project != "github.com/acme/web" || inv.Projects[0].Role != RoleWriter || inv.Projects[0].Envs != nil {
		t.Fatalf("invite: %+v", inv)
	}
	if len(res.Pending) != 0 {
		t.Fatalf("pending: %+v", res.Pending)
	}
	want(t, "sara reads", sees(t, ctx, w.sara), "web=web:writer")
	for _, id := range []string{w.api, w.docs, w.staging, w.prod} {
		neverRead(t, ctx, w.mo, w.sara, id)
	}

	// Given later: there with no new invite, with its open environment but
	// not the restricted one.
	give(t, ctx, w.mo, team, w.api, RoleReader)
	want(t, "sara reads", sees(t, ctx, w.sara), "api/staging=staging:reader api=api:reader web=web:writer")
	neverRead(t, ctx, w.mo, w.sara, w.prod)

	// So is an open environment made later.
	addEnv(t, ctx, w.mo, w.api, "qa", "qa", false)
	want(t, "sara reads", sees(t, ctx, w.sara), "api/qa=qa:reader api/staging=staging:reader api=api:reader web=web:writer")

	// She sees the team, its people and what it reaches.
	ts, err := w.sara.e.Teams(ctx)
	if err != nil || len(ts) != 1 {
		t.Fatalf("sara's teams: %v %v", ts, err)
	}
	o, _ := w.sara.e.OpenAll(ctx)
	info := w.sara.e.TeamInfo(ctx, ts[0], o, nil)
	if info.Name != "Design" || info.Role != RoleMember || info.Runs || len(info.People) != 2 || info.People[0].Name != "Mo" || info.People[1].Name != "Sara" {
		t.Fatalf("sara sees: %+v", info)
	}
	if len(info.Reach) != 2 || !slices.Equal(info.Reach[0].Reads, []string{"development", "staging", "qa"}) || !info.Reach[0].All || info.Reach[0].Runs || !info.Reach[0].Done() {
		t.Fatalf("sara sees it reach: %+v", info.Reach)
	}

	// Everything twice changes nothing.
	heads := func() (out []uint64) {
		for _, id := range []string{team, w.api, w.web, w.staging, w.prod} {
			out = append(out, openVault(t, ctx, w.mo, id).Head())
		}
		return out
	}
	before := heads()
	settled(t, ctx, w.mo)
	settled(t, ctx, w.sara)
	if after := heads(); !slices.Equal(before, after) {
		t.Fatalf("settling again wrote: %v -> %v", before, after)
	}
}

// Someone with no account joins a team with the invite's ticket.
func TestTeamJoinWithNoAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	team := newTeam(t, ctx, w.mo, "Design", "Mo")
	give(t, ctx, w.mo, team.ID, w.web, RoleReader)
	codes := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		_, _, err := w.mo.e.InviteToTeam(ctx, team, InviteOptions{ShowCode: func(c string) { codes <- c }})
		done <- err
	}()
	lin := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal"))}
	e, inv, err := AcceptInviteNew(ctx, lin.h, w.relay, "lin-mbp", <-codes, AcceptOptions{Name: "Lin"})
	if err != nil || !inv.ToTeam() {
		t.Fatalf("accept: %+v %v", inv, err)
	}
	lin.e = e
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	want(t, "lin reads", sees(t, ctx, lin), "web=web:reader")
}

// Access limited to chosen environments: development and those, and never
// the key to another, open or restricted.
func TestTeamLimitedToEnvironments(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	team := newTeam(t, ctx, w.mo, "Contractors", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	qa := addEnv(t, ctx, w.mo, w.api, "qa", "qa", false).ID
	give(t, ctx, w.mo, team, w.api, RoleWriter, "staging")
	want(t, "sara reads", sees(t, ctx, w.sara), "api/staging=staging:writer api=api:writer")
	neverRead(t, ctx, w.mo, w.sara, qa)
	neverRead(t, ctx, w.mo, w.sara, w.prod)

	// A person, not a service machine, wherever she's shown.
	m, err := openVault(t, ctx, w.mo, w.api).FindMember("sara")
	if err != nil || m.Service || !m.Limited() || !slices.Equal(m.Envs, []string{"development", "staging"}) {
		t.Fatalf("sara in the project: %+v %v", m, err)
	}
	sv := openVault(t, ctx, w.sara, w.api)
	if svc, _ := sv.serviceEnvs(w.sara.id()); svc {
		t.Fatal("sara's own machine takes her for a service machine")
	}

	// An open environment made later isn't included.
	later := addEnv(t, ctx, w.mo, w.api, "preview", "preview", false).ID
	neverRead(t, ctx, w.mo, w.sara, later)

	// A restricted one is reached when it's named, and lost when it isn't.
	give(t, ctx, w.mo, team, w.api, RoleReader, "staging", "production")
	want(t, "sara reads", sees(t, ctx, w.sara), "api/production=production:reader api/staging=staging:reader api=api:reader")
	r := give(t, ctx, w.mo, team, w.api, RoleReader, "staging")
	if !slices.Contains(r.Rotated, "github.com/acme/api · production") || slices.Contains(r.Rotated, "github.com/acme/api") {
		t.Fatalf("rotated: %v", r.Rotated)
	}
	want(t, "sara reads", sees(t, ctx, w.sara), "api/staging=staging:reader api=api:reader")
	cantRead(t, ctx, w.mo, w.sara, w.prod)

	// Opening a restricted environment doesn't let her in either.
	if err := w.mo.e.RestrictEnv(ctx, openVault(t, ctx, w.mo, w.api), "production", false); err != nil {
		t.Fatal(err)
	}
	cantRead(t, ctx, w.mo, w.sara, w.prod)

	// An environment made again with the same name isn't the one named.
	if err := w.mo.e.RemoveEnv(ctx, openVault(t, ctx, w.mo, w.api), "staging"); err != nil {
		t.Fatal(err)
	}
	again := addEnv(t, ctx, w.mo, w.api, "staging", "new", false).ID
	settled(t, ctx, w.mo)
	neverRead(t, ctx, w.mo, w.sara, again)

	// Development only is a limit too.
	if _, err := w.mo.e.GiveTeam(ctx, openVault(t, ctx, w.mo, team), openVault(t, ctx, w.mo, w.api), TeamAccess{Role: RoleReader, Limited: true}); err != nil {
		t.Fatal(err)
	}
	want(t, "sara reads", sees(t, ctx, w.sara), "api=api:reader")
}

// Two teams, and a role by name: the highest role wins, each environment
// by what reaches it, and losing one way in keeps the others.
func TestOverlappingTeams(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	lin := person(t, ctx, relayURL, "Lin")
	design, ops := newTeam(t, ctx, w.mo, "Design", "Mo").ID, newTeam(t, ctx, w.mo, "Ops", "Mo").ID
	joinTeam(t, ctx, w.mo, design, w.sara, "Sara")
	joinTeam(t, ctx, w.mo, ops, w.sara, "Sara")
	joinTeam(t, ctx, w.mo, design, lin, "Lin")
	give(t, ctx, w.mo, design, w.api, RoleReader)
	give(t, ctx, w.mo, ops, w.api, RoleWriter, "production")
	// Design reads development and staging; Ops writes development and
	// production.
	want(t, "sara reads", sees(t, ctx, w.sara), "api/production=production:writer api/staging=staging:reader api=api:writer")
	want(t, "lin reads", sees(t, ctx, lin), "api/staging=staging:reader api=api:reader")

	// Off Ops: production is lost and moves to a new key; the rest stays,
	// with Design's role and no new key.
	dev, prod := epochOf(t, ctx, w.mo, w.api), epochOf(t, ctx, w.mo, w.prod)
	_, r, err := w.mo.e.LeaveTeam(ctx, openVault(t, ctx, w.mo, ops), "Sara")
	if err != nil || len(r.Pending) != 0 || !slices.Equal(r.Rotated, []string{"github.com/acme/api · production"}) || !slices.Equal(r.Exposed["github.com/acme/api · production"], []string{"K"}) {
		t.Fatalf("leaving ops: %+v %v", r, err)
	}
	want(t, "sara reads", sees(t, ctx, w.sara), "api/staging=staging:reader api=api:reader")
	cantRead(t, ctx, w.mo, w.sara, w.prod)
	if epochOf(t, ctx, w.mo, w.api) != dev || epochOf(t, ctx, w.mo, w.prod) != prod+1 {
		t.Fatal("the wrong keys changed")
	}

	// A role by name on top: an admin. Taking the project off the team
	// leaves her that, and takes Lin out.
	if _, err := w.mo.e.SetRole(ctx, openVault(t, ctx, w.mo, w.api), "Sara", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	want(t, "sara reads", sees(t, ctx, w.sara), "api/production=production:admin api/staging=staging:admin api=api:admin")
	if r, err = w.mo.e.TakeTeam(ctx, design, openVault(t, ctx, w.mo, w.api)); err != nil || !slices.Equal(r.Rotated, []string{"github.com/acme/api", "github.com/acme/api · staging"}) {
		t.Fatalf("taking api off design: %+v %v", r, err)
	}
	want(t, "sara reads", sees(t, ctx, w.sara), "api/production=production:admin api/staging=staging:admin api=api:admin")
	want(t, "lin reads", sees(t, ctx, lin), "")
	for _, id := range []string{w.api, w.staging, w.prod} {
		cantRead(t, ctx, w.mo, lin, id)
	}
	if p := openVault(t, ctx, w.mo, w.api).teams.rec.People; len(p) != 0 {
		t.Fatalf("people left in the record: %+v", p)
	}
}

// Someone invited by name before the team had the project keeps that role
// when the team loses it, or ends.
func TestDirectAccessOutlivesTeam(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	lin := person(t, ctx, relayURL, "Lin")
	api := openVault(t, ctx, w.mo, w.api)
	if err := w.sara.e.trustProject(w.api, w.mo.id(), "Mo", w.mo.id(), "Mo"); err != nil {
		t.Fatal(err)
	}
	if err := w.mo.e.addMember(ctx, api, Member{Account: w.sara.id(), Name: "Sara", Role: RoleReader}, "Mo"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.mo.e.GrantEnv(ctx, openVault(t, ctx, w.mo, w.api), "production", "Sara", ""); err != nil {
		t.Fatal(err)
	}
	const byName = "api/production=production:reader api/staging=staging:reader api=api:reader"
	want(t, "by name", sees(t, ctx, w.sara), byName)

	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	joinTeam(t, ctx, w.mo, team, lin, "Lin")
	give(t, ctx, w.mo, team, w.api, RoleWriter, "production")
	give(t, ctx, w.mo, team, w.web, RoleWriter)
	// Staging isn't the team's: she still only reads it.
	want(t, "with the team", sees(t, ctx, w.sara), "api/production=production:writer api/staging=staging:reader api=api:writer web=web:writer")
	want(t, "lin", sees(t, ctx, lin), "api/production=production:writer api=api:writer web=web:writer")

	was := []uint64{epochOf(t, ctx, w.mo, w.api), epochOf(t, ctx, w.mo, w.web), epochOf(t, ctx, w.mo, w.prod), epochOf(t, ctx, w.mo, w.staging)}
	r, err := w.mo.e.DeleteTeam(ctx, openVault(t, ctx, w.mo, team))
	if err != nil || len(r.Pending) != 0 {
		t.Fatalf("delete: %+v %v", r, err)
	}
	want(t, "rotated", strings.Join(r.Rotated, ", "), "github.com/acme/api, github.com/acme/api · production, github.com/acme/web")
	want(t, "after the team", sees(t, ctx, w.sara), byName)
	want(t, "lin", sees(t, ctx, lin), "")
	now := []uint64{epochOf(t, ctx, w.mo, w.api), epochOf(t, ctx, w.mo, w.web), epochOf(t, ctx, w.mo, w.prod), epochOf(t, ctx, w.mo, w.staging)}
	if !slices.Equal(now, []uint64{was[0] + 1, was[1] + 1, was[2] + 1, was[3]}) {
		t.Fatalf("epochs %v -> %v", was, now)
	}
	if ts, _ := w.sara.e.Teams(ctx); len(ts) != 0 {
		t.Fatal("a deleted team is still listed")
	}
	if _, _, err := tryJoinTeam(t, ctx, w.mo, team, lin, "Lin"); err == nil {
		t.Fatal("invited to a deleted team")
	}
}

// Taken out of a project by hand, someone stays out though their team has
// it, until let back in; then their machines read it again from then on.
func TestKeptOutOfProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	give(t, ctx, w.mo, team, w.api, RoleWriter)
	give(t, ctx, w.mo, team, w.web, RoleWriter)

	// A checkout of hers, to come back to.
	w.sara.root = repo(t, "git@github.com:acme/api.git")
	pull(t, ctx, w.sara)

	if _, _, err := w.mo.e.RemoveMember(ctx, openVault(t, ctx, w.mo, w.api), "Sara"); err != nil {
		t.Fatal(err)
	}
	settled(t, ctx, w.mo)
	want(t, "kept out", sees(t, ctx, w.sara), "web=web:writer")
	cantRead(t, ctx, w.mo, w.sara, w.api)
	cantRead(t, ctx, w.mo, w.sara, w.staging)
	th := openVault(t, ctx, w.mo, w.api).Through()
	if len(th) != 1 || !th[0].Out || th[0].Name != "Sara" || th[0].Teams[0].Name != "Design" {
		t.Fatalf("through: %+v", th)
	}
	// A change to the team's access doesn't bring her back.
	give(t, ctx, w.mo, team, w.api, RoleReader)
	want(t, "still kept out", sees(t, ctx, w.sara), "web=web:writer")

	api := openVault(t, ctx, w.mo, w.api)
	if _, err := api.write(ctx, vaultlog.OpPut, ".env", []byte("K=changed\n"), api.Latest(".env").Seq); err != nil {
		t.Fatal(err)
	}
	if _, err := w.mo.e.LetBackIn(ctx, openVault(t, ctx, w.mo, w.api), "sara"); err != nil {
		t.Fatal(err)
	}
	want(t, "let back in", sees(t, ctx, w.sara), "api/staging=staging:reader api=changed:reader web=web:writer")
	pull(t, ctx, w.sara)
	if got := readFile(t, w.sara.root, ".env"); got != "K=changed\n" {
		t.Fatalf("her checkout: %q", got)
	}

	// Given a role by name, she's in by name too.
	if _, _, err := w.mo.e.RemoveMember(ctx, openVault(t, ctx, w.mo, w.api), "Sara"); err != nil {
		t.Fatal(err)
	}
	if err := w.mo.e.addMember(ctx, openVault(t, ctx, w.mo, w.api), Member{Account: w.sara.id(), Name: "Sara", Role: RoleReader}, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.mo.e.LeaveTeam(ctx, openVault(t, ctx, w.mo, team), "Sara"); err != nil {
		t.Fatal(err)
	}
	want(t, "by name", sees(t, ctx, w.sara), "api/staging=staging:reader api=changed:reader")
}

// The same for one restricted environment.
func TestKeptOutOfEnvironment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	team := newTeam(t, ctx, w.mo, "Ops", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	give(t, ctx, w.mo, team, w.api, RoleWriter, "staging", "production")
	if _, _, err := w.mo.e.RevokeEnv(ctx, openVault(t, ctx, w.mo, w.api), "production", "Sara"); err != nil {
		t.Fatal(err)
	}
	settled(t, ctx, w.mo)
	want(t, "revoked", sees(t, ctx, w.sara), "api/staging=staging:writer api=api:writer")
	cantRead(t, ctx, w.mo, w.sara, w.prod)
	if _, err := w.mo.e.GrantEnv(ctx, openVault(t, ctx, w.mo, w.api), "production", "Sara", RoleReader); err != nil {
		t.Fatal(err)
	}
	want(t, "granted", sees(t, ctx, w.sara), "api/production=production:writer api/staging=staging:writer api=api:writer")
}

// Nobody in a team widens what it reaches: not a member, not an admin of
// the team, whatever they write to the relay.
func TestTeamCantWidenItself(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	lin := person(t, ctx, relayURL, "Lin")
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	give(t, ctx, w.mo, team, w.api, RoleWriter, "staging")
	sees(t, ctx, w.sara)

	// A member of the team changes nothing in it.
	st := openVault(t, ctx, w.sara, team)
	if _, _, err := tryJoinTeam(t, ctx, w.sara, team, lin, "Lin"); err == nil {
		t.Fatal("a member invited someone")
	}
	if err := w.sara.e.RenameTeam(ctx, st, "Mine"); err == nil {
		t.Fatal("a member renamed the team")
	}
	if _, err := w.sara.e.SetTeamRole(ctx, st, "Sara", RoleAdmin); err == nil {
		t.Fatal("a member made herself an admin")
	}
	if _, err := w.sara.e.GiveTeam(ctx, st, openVault(t, ctx, w.sara, w.api), TeamAccess{Role: RoleWriter}); err == nil {
		t.Fatal("a member gave the team more")
	}
	if _, err := w.sara.e.TakeTeam(ctx, team, openVault(t, ctx, w.sara, w.api)); err == nil {
		t.Fatal("a member took the project off the team")
	}

	// Writing the records directly: in the log, and counted by no one.
	sapi := openVault(t, ctx, w.sara, w.api)
	rec := sapi.teams.rec
	rec.Rev++
	rec.Teams = []TeamGrant{{Team: team, Owner: w.mo.id(), Name: "Design", Role: RoleWriter}}
	rec.People = nil
	b, _ := json.Marshal(rec)
	if v, err := sapi.write(ctx, vaultlog.OpPut, teamsPath, b, sapi.Latest(teamsPath).Seq); err != nil || !v.Ignored {
		t.Fatalf("a writer's record: %+v %v", v, err)
	}
	lb, _ := json.Marshal(memberList{Members: []Member{{Account: w.sara.id(), Name: "Sara", Role: RoleAdmin}, {Account: lin.id(), Name: "Lin", Role: RoleWriter}}})
	if v, err := sapi.write(ctx, vaultlog.OpPut, membersPath, lb, sapi.Latest(membersPath).Seq); err != nil || !v.Ignored {
		t.Fatalf("a writer's member list: %+v %v", v, err)
	}
	st = openVault(t, ctx, w.sara, team)
	if v, err := st.write(ctx, vaultlog.OpPut, membersPath, lb, st.Latest(membersPath).Seq); err != nil || !v.Ignored {
		t.Fatalf("a member's list of the team: %+v %v", v, err)
	}
	mb, _ := json.Marshal(teamMeta{Name: "Mine", Projects: []TeamProject{{Vault: w.docs, Owner: w.mo.id(), Project: "x"}}})
	if v, err := st.write(ctx, vaultlog.OpPut, teamPath, mb, st.Latest(teamPath).Seq); err != nil || !v.Ignored {
		t.Fatalf("a member's record of the team: %+v %v", v, err)
	}
	if err := w.sara.e.Client.SetMembers(ctx, w.api, []string{w.sara.id(), lin.id()}, nil); err == nil {
		t.Fatal("the relay let a member change who is in the project")
	}
	settled(t, ctx, w.mo)
	want(t, "sara reads", sees(t, ctx, w.sara), "api/staging=staging:writer api=api:writer")
	want(t, "lin reads", sees(t, ctx, lin), "")
	neverRead(t, ctx, w.mo, w.sara, w.prod)
	neverRead(t, ctx, w.mo, w.sara, w.docs)

	// An admin of the team runs its people, not what it reaches.
	if _, err := w.mo.e.SetTeamRole(ctx, openVault(t, ctx, w.mo, team), "Sara", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	sees(t, ctx, w.sara)
	if _, err := w.sara.e.GiveTeam(ctx, openVault(t, ctx, w.sara, team), openVault(t, ctx, w.sara, w.api), TeamAccess{Role: RoleWriter}); err == nil {
		t.Fatal("an admin of the team widened it")
	}
	if _, err := w.sara.e.DeleteTeam(ctx, openVault(t, ctx, w.sara, team)); err == nil {
		t.Fatal("an admin deleted the team")
	}
	// Saying that the team has another project gives nobody that project.
	st = openVault(t, ctx, w.sara, team)
	if err := st.setTeamMeta(ctx, func(m *teamMeta) error {
		m.Projects = append(m.Projects, TeamProject{Vault: w.docs, Owner: w.mo.id(), Project: "github.com/acme/docs"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	settled(t, ctx, w.sara)
	settled(t, ctx, w.mo)
	neverRead(t, ctx, w.mo, w.sara, w.docs)
	if m := openVault(t, ctx, w.mo, team).teamMeta(); m.project(w.docs) != nil {
		t.Fatal("the team still says it has docs")
	}

	// She invites Lin: in the team at once, and in the project once a
	// machine that runs it has seen that.
	inv, res := joinTeam(t, ctx, w.sara, team, lin, "Lin")
	if inv.Name != "Sara" || inv.OwnerName != "Mo" || inv.OwnerAccount() != w.mo.id() {
		t.Fatalf("invite: %+v", inv)
	}
	if len(res.Pending) != 1 || res.Pending[0].Why != "Lin isn't in yet: waiting for Mo" {
		t.Fatalf("pending: %+v", res.Pending)
	}
	want(t, "lin reads", sees(t, ctx, lin), "")
	settled(t, ctx, w.mo)
	want(t, "lin reads", sees(t, ctx, lin), "api/staging=staging:writer api=api:writer")
	neverRead(t, ctx, w.mo, lin, w.prod)

	// And takes her out of the team; the project follows the same way.
	if _, res, err := w.sara.e.LeaveTeam(ctx, openVault(t, ctx, w.sara, team), "Lin"); err != nil || len(res.Pending) != 1 || res.Pending[0].Why != "Lin can still read it: waiting for Mo" {
		t.Fatalf("lin out: %+v %v", res, err)
	}
	settled(t, ctx, w.mo)
	want(t, "lin reads", sees(t, ctx, lin), "")
	cantRead(t, ctx, w.mo, lin, w.api)
	cantRead(t, ctx, w.mo, lin, w.staging)
}

// relayGate lets a test refuse writes to the relay.
type relayGate struct {
	mu     sync.Mutex
	refuse func(r *http.Request) bool
}

func (g *relayGate) set(f func(r *http.Request) bool) { g.mu.Lock(); g.refuse = f; g.mu.Unlock() }

func (g *relayGate) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		no := g.refuse != nil && g.refuse(r)
		g.mu.Unlock()
		if no {
			http.Error(w, `{"error":{"code":"internal","message":"refused by the test"}}`, http.StatusInternalServerError)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// A change cut short after any number of writes is finished by the next
// pass, whoever runs it, and gives exactly what an uninterrupted one does.
func TestInterruptedTeamChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	gate := &relayGate{}
	w := newWorld(t, ctx, startRelayWith(t, gate.wrap))
	moVPS := addMachine(t, ctx, w.mo, "mo-vps")
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	give(t, ctx, w.mo, team, w.web, RoleWriter)
	give(t, ctx, w.mo, team, w.docs, RoleReader)
	give(t, ctx, w.mo, team, w.api, RoleWriter, "production")
	all := "api/production=production:writer api=api:writer docs=docs:reader web=web:writer"
	stopAfter := func(n int) {
		var writes atomic.Int64
		gate.set(func(r *http.Request) bool {
			if r.Method == http.MethodGet || strings.Contains(r.URL.Path, "/receipts") || strings.Contains(r.URL.Path, "/pairings") {
				return false
			}
			return writes.Add(1) > int64(n)
		})
	}
	step := 7
	if os.Getenv("PORTAL_TEST_EVERY_CUT") != "" {
		step = 1 // every one of them: about a minute and a half
	}
	for n := 1; ; n += step {
		if n > 120 {
			t.Fatal("never done")
		}
		who := person(t, ctx, w.relay, fmt.Sprintf("Sara%d", n))
		// In the team, and then the machine dies after n writes.
		tv := openVault(t, ctx, w.mo, team)
		if err := who.e.trustProject(team, w.mo.id(), "Mo", w.mo.id(), "Mo"); err != nil {
			t.Fatal(err)
		}
		m := Member{Account: who.id(), Name: fmt.Sprintf("Sara%d", n), Role: RoleReader}
		stopAfter(n)
		err := w.mo.e.joinTeam(ctx, tv, m, "Mo")
		var failed map[string]error
		if err == nil {
			if o, oerr := w.mo.e.OpenAll(ctx); oerr == nil {
				failed = w.mo.e.SettleTeams(ctx, o)
			}
		}
		gate.set(nil)
		whole := err == nil && len(failed) == 0
		// Another of Mo's machines finishes it, if she got in at all.
		settled(t, ctx, moVPS)
		settled(t, ctx, w.mo) // only the laptop holds production
		in := openVault(t, ctx, moVPS, team).RoleOf(who.id()) != ""
		if in {
			want(t, fmt.Sprintf("in, cut after %d writes", n), sees(t, ctx, who), all)
			neverRead(t, ctx, moVPS, who, w.staging)
		} else if whole {
			t.Fatal("done, but not in")
		}

		// The same for taking her out.
		if in {
			stopAfter(n)
			_, _, err = w.mo.e.LeaveTeam(ctx, openVaultQuiet(ctx, w.mo, team, gate), "Sara"+fmt.Sprint(n))
			gate.set(nil)
			settled(t, ctx, moVPS)
			settled(t, ctx, w.mo)
			if openVault(t, ctx, moVPS, team).RoleOf(who.id()) == "" {
				want(t, fmt.Sprintf("out, cut after %d writes", n), sees(t, ctx, who), "")
				for _, id := range []string{team, w.api, w.web, w.docs, w.prod} {
					cantRead(t, ctx, w.mo, who, id)
				}
			} else if err == nil {
				t.Fatal("left, but still in")
			} else if _, _, err := w.mo.e.LeaveTeam(ctx, openVault(t, ctx, w.mo, team), m.Name); err != nil {
				t.Fatal(err)
			}
		}
		if whole {
			return
		}
	}
}

// openVaultQuiet opens a vault while the gate refuses writes: reads pass.
func openVaultQuiet(ctx context.Context, m *machine, id string, g *relayGate) *Vault {
	g.mu.Lock()
	f := g.refuse
	g.refuse = nil
	g.mu.Unlock()
	v, err := m.e.OpenVault(ctx, id)
	g.set(f)
	if err != nil {
		m.t.Fatal(err)
	}
	return v
}

// A project that can't be reached when someone leaves the team stays
// pending, said as such, while the others are done, and is done later.
func TestUnreachableProjectStaysPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	gate := &relayGate{}
	w := newWorld(t, ctx, startRelayWith(t, gate.wrap))
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	give(t, ctx, w.mo, team, w.web, RoleWriter)
	give(t, ctx, w.mo, team, w.api, RoleWriter)
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	want(t, "sara reads", sees(t, ctx, w.sara), "api/staging=staging:writer api=api:writer web=web:writer")

	tv := openVault(t, ctx, w.mo, team)
	gate.set(func(r *http.Request) bool { return strings.Contains(r.URL.Path, w.api) })
	_, r, err := w.mo.e.LeaveTeam(ctx, tv, "Sara")
	if err != nil || !slices.Equal(r.Rotated, []string{"github.com/acme/web"}) {
		t.Fatalf("leave: %+v %v", r, err)
	}
	if len(r.Pending) != 1 || r.Pending[0].Project != "github.com/acme/api" || !strings.Contains(r.Pending[0].Why, "refused by the test") {
		t.Fatalf("pending: %+v", r.Pending)
	}
	cantRead(t, ctx, w.mo, w.sara, w.web)

	// Reachable for reading, not for writing: the page names her.
	gate.set(func(r *http.Request) bool {
		return strings.Contains(r.URL.Path, w.api) && r.Method != http.MethodGet && !strings.Contains(r.URL.Path, "/receipts")
	})
	failed := runTeams(t, ctx, w.mo)
	if failed[w.api] == nil || len(failed) != 1 {
		t.Fatalf("failed: %v", failed)
	}
	o, _ := w.mo.e.OpenAll(ctx)
	info := w.mo.e.TeamInfo(ctx, openVault(t, ctx, w.mo, team), o, failed)
	if info.Reach[0].Done() || !slices.Equal(info.Reach[0].Leaving, []string{"Sara"}) || !strings.HasPrefix(info.Reach[0].Why(), "Sara can still read it: ") || !info.Reach[1].Done() {
		t.Fatalf("shown as: %+v", info.Reach)
	}
	// Even the team gone, it's remembered.
	if _, err := w.mo.e.DeleteTeam(ctx, openVault(t, ctx, w.mo, team)); err != nil {
		t.Fatal(err)
	}
	o, _ = w.mo.e.OpenAll(ctx)
	info = w.mo.e.TeamInfo(ctx, openVault(t, ctx, w.mo, team), o, nil)
	if !info.Deleted || len(info.Reach) != 1 || info.Reach[0].Done() {
		t.Fatalf("after deleting: %+v", info)
	}

	gate.set(nil)
	settled(t, ctx, w.mo)
	want(t, "sara reads", sees(t, ctx, w.sara), "")
	cantRead(t, ctx, w.mo, w.sara, w.api)
	cantRead(t, ctx, w.mo, w.sara, w.staging)
}

// Two admins of a team and its projects change it at once, over and over:
// they end up saying the same, and it's what was asked.
func TestConcurrentTeamAdmins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	if _, err := w.mo.e.SetTeamRole(ctx, openVault(t, ctx, w.mo, team), "Sara", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	give(t, ctx, w.mo, team, w.api, RoleReader)
	give(t, ctx, w.mo, team, w.web, RoleReader)
	for _, id := range []string{w.api, w.web} {
		if _, err := w.mo.e.SetRole(ctx, openVault(t, ctx, w.mo, id), "Sara", RoleAdmin); err != nil {
			t.Fatal(err)
		}
	}
	settled(t, ctx, w.mo)
	sees(t, ctx, w.sara)

	var people []*machine
	for i := range 4 {
		p := person(t, ctx, relayURL, fmt.Sprintf("P%d", i))
		if err := p.e.trustProject(team, w.mo.id(), "Mo", w.sara.id(), "Sara"); err != nil {
			t.Fatal(err)
		}
		people = append(people, p)
	}
	at := func(f ...func() error) {
		t.Helper()
		errs := make(chan error, len(f))
		for _, g := range f {
			go func() { errs <- g() }()
		}
		for range f {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
	}
	add := func(by *machine, i int) func() error {
		return func() error {
			tv, err := by.e.OpenVault(ctx, team)
			if err != nil {
				return err
			}
			if err := by.e.joinTeam(ctx, tv, Member{Account: people[i].id(), Name: fmt.Sprintf("P%d", i), Role: RoleReader}, ""); err != nil {
				return fmt.Errorf("add %d: %w", i, err)
			}
			_, err = by.e.settled(ctx, team, nil)
			return err
		}
	}
	at(add(w.mo, 0), add(w.sara, 1))
	at(add(w.mo, 2), add(w.sara, 3))
	settled(t, ctx, w.mo)
	settled(t, ctx, w.sara)
	for i, p := range people {
		want(t, fmt.Sprintf("P%d reads", i), sees(t, ctx, p), "api/staging=staging:reader api=api:reader web=web:reader")
	}

	// One takes P0 out while the other changes the team's role, and takes
	// web away.
	at(func() error {
		tv, err := w.sara.e.OpenVault(ctx, team)
		if err != nil {
			return err
		}
		_, _, err = w.sara.e.LeaveTeam(ctx, tv, "P0")
		return err
	}, func() error {
		tv, err := w.mo.e.OpenVault(ctx, team)
		if err != nil {
			return err
		}
		api, err := w.mo.e.OpenVault(ctx, w.api)
		if err != nil {
			return err
		}
		if _, err := w.mo.e.GiveTeam(ctx, tv, api, TeamAccess{Role: RoleWriter}); err != nil {
			return err
		}
		web, err := w.mo.e.OpenVault(ctx, w.web)
		if err != nil {
			return err
		}
		_, err = w.mo.e.TakeTeam(ctx, team, web)
		return err
	})
	settled(t, ctx, w.mo)
	settled(t, ctx, w.sara)
	want(t, "P0 reads", sees(t, ctx, people[0]), "")
	for i, p := range people[1:] {
		want(t, fmt.Sprintf("P%d reads", i+1), sees(t, ctx, p), "api/staging=staging:writer api=api:writer")
	}
	heads := func() string {
		return fmt.Sprint(openVault(t, ctx, w.mo, team).Head(), openVault(t, ctx, w.mo, w.api).Head(), openVault(t, ctx, w.mo, w.web).Head(), openVault(t, ctx, w.mo, w.staging).Head())
	}
	before := heads()
	settled(t, ctx, w.mo)
	settled(t, ctx, w.sara)
	want(t, "heads once settled", heads(), before)
}

// oldMember is a member as clients from before teams read and write it.
type oldMember struct {
	Account string   `json:"account"`
	Name    string   `json:"name"`
	Role    string   `json:"role"`
	Service bool     `json:"service,omitempty"`
	Envs    []string `json:"envs,omitempty"`
}

type oldList struct {
	OwnerName string      `json:"owner_name,omitempty"`
	Members   []oldMember `json:"members"`
}

// asOld rewrites v's member list as a client from before teams does: the
// fields it doesn't know are gone.
func asOld(t *testing.T, ctx context.Context, v *Vault, change func(*oldList)) {
	t.Helper()
	cur := v.Latest(membersPath)
	var l oldList
	if err := json.Unmarshal(cur.Content, &l); err != nil {
		t.Fatal(err)
	}
	change(&l)
	b, _ := json.Marshal(l)
	if _, err := v.write(ctx, vaultlog.OpPut, membersPath, b, cur.Seq); err != nil {
		t.Fatal(err)
	}
}

// Clients from before teams rewrite the member list, knowing nothing of why
// people are in it: nothing is widened, and the next pass puts right what
// they got wrong.
func TestOlderClientWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	give(t, ctx, w.mo, team, w.api, RoleReader, "staging")
	const limited = "api/staging=staging:reader api=api:reader"

	// To an old client she's a service machine invited to chosen
	// environments, so its own rule (alpha.9's envReaders) leaves her out of
	// the others.
	var l oldList
	api := openVault(t, ctx, w.mo, w.api)
	if err := json.Unmarshal(api.Latest(membersPath).Content, &l); err != nil {
		t.Fatal(err)
	}
	if m := l.Members[0]; !m.Service || len(m.Envs) < 2 || slices.Contains(m.Envs, "production") || m.Envs[0] != DefaultEnv {
		t.Fatalf("an old client sees %+v", m)
	}

	// It rewrites the list (say, to add someone), dropping what it doesn't
	// know. She's still a person, limited as before.
	asOld(t, ctx, api, func(*oldList) {})
	m, _ := openVault(t, ctx, w.mo, w.api).FindMember("Sara")
	if m.Service || !m.Limited() {
		t.Fatalf("after an old rewrite: %+v", m)
	}
	settled(t, ctx, w.mo)
	want(t, "after an old rewrite", sees(t, ctx, w.sara), limited)
	if !openVault(t, ctx, w.mo, w.api).mem.list.get(w.sara.id()).Person {
		t.Fatal("the mark isn't put back")
	}

	// It writes back a version of the record it knew from before: ignored,
	// and the current one written again for whoever joined in between.
	old := *openVault(t, ctx, w.mo, w.api).Latest(teamsPath)
	give(t, ctx, w.mo, team, w.api, RoleReader) // all open ones
	api = openVault(t, ctx, w.mo, w.api)
	rev := api.teams.rec.Rev
	if ver, err := api.write(ctx, vaultlog.OpPut, teamsPath, old.Content, old.Seq); err != nil || !ver.Ignored {
		t.Fatalf("a stale record counted: %+v %v", ver, err)
	}
	settled(t, ctx, w.mo)
	if api = openVault(t, ctx, w.mo, w.api); api.teams.rec.Rev != rev+1 || api.teams.rec.Teams[0].Limited {
		t.Fatalf("the record after: %+v", api.teams.rec)
	}

	// Raises her: a role by name. Lowers her: the team's comes back.
	asOld(t, ctx, api, func(l *oldList) { l.Members[0].Role = RoleWriter })
	settled(t, ctx, w.mo)
	want(t, "raised", sees(t, ctx, w.sara), "api/staging=staging:writer api=api:writer")
	give(t, ctx, w.mo, team, w.api, RoleWriter)
	asOld(t, ctx, openVault(t, ctx, w.mo, w.api), func(l *oldList) { l.Members[0].Role = RoleReader })
	settled(t, ctx, w.mo)
	want(t, "lowered", sees(t, ctx, w.sara), "api/staging=staging:writer api=api:writer")

	// Takes her out (the list, the relay, a new key): she's kept out.
	api = openVault(t, ctx, w.mo, w.api)
	asOld(t, ctx, api, func(l *oldList) { l.Members = nil })
	if err := w.mo.e.setRelayMembers(ctx, api, api.mem.list); err != nil {
		t.Fatal(err)
	}
	if _, err := api.rotate(ctx, func() bool { return true }, api.Access); err != nil {
		t.Fatal(err)
	}
	settled(t, ctx, w.mo)
	settled(t, ctx, w.mo)
	want(t, "taken out", sees(t, ctx, w.sara), "")
	cantRead(t, ctx, w.mo, w.sara, w.staging)
	if th := openVault(t, ctx, w.mo, w.api).Through(); len(th) != 1 || !th[0].Out {
		t.Fatalf("through: %+v", th)
	}

	// Adds her back, key first and then the list, as it did: a newer
	// machine in between doesn't take the key away again.
	api = openVault(t, ctx, w.mo, w.api)
	if err := w.mo.e.Client.SetMembers(ctx, w.api, []string{w.sara.id()}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := api.rotate(ctx, func() bool { return true }, func() []string { return append(api.Access(), w.sara.e.Device.ID()) }); err != nil {
		t.Fatal(err)
	}
	epoch := api.head.Epoch
	settled(t, ctx, w.mo)
	if epochOf(t, ctx, w.mo, w.api) != epoch {
		t.Fatal("a newer machine undid an older one's invite halfway")
	}
	api = openVault(t, ctx, w.mo, w.api)
	asOld(t, ctx, api, func(l *oldList) {
		l.Members = []oldMember{{Account: w.sara.id(), Name: "Sara", Role: RoleReader}}
	})
	if err := api.reseal(ctx); err != nil {
		t.Fatal(err)
	}
	settled(t, ctx, w.mo)
	want(t, "added back", sees(t, ctx, w.sara), "api/staging=staging:writer api=api:writer")
	if _, _, err := w.mo.e.LeaveTeam(ctx, openVault(t, ctx, w.mo, team), "Sara"); err != nil {
		t.Fatal(err)
	}
	want(t, "by name only", sees(t, ctx, w.sara), limited)
}

// The machine that doesn't see all of a team leaves its projects alone.
func TestStaleTeamViewIsNotApplied(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	stale := w.mo.e.viewOf(openVault(t, ctx, w.mo, team)) // nobody in it yet
	give(t, ctx, w.mo, team, w.web, RoleWriter)
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	web := openVault(t, ctx, w.mo, w.web)
	head := web.Head()
	if _, err := w.mo.e.applyProject(ctx, web, map[string]*teamView{team: stale}, nil); err != nil {
		t.Fatal(err)
	}
	if web.Head() != head || web.RoleOf(w.sara.id()) != RoleWriter {
		t.Fatal("an old view of the team took someone out")
	}
}

// An admin of a project who runs a team of their own gives it the project;
// its people trust the project's owner for that project only.
func TestAdminsTeam(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	lin := person(t, ctx, relayURL, "Lin")
	if err := w.sara.e.trustProject(w.api, w.mo.id(), "Mo", w.mo.id(), "Mo"); err != nil {
		t.Fatal(err)
	}
	if err := w.mo.e.addMember(ctx, openVault(t, ctx, w.mo, w.api), Member{Account: w.sara.id(), Name: "Sara", Role: RoleAdmin}, "Mo"); err != nil {
		t.Fatal(err)
	}
	sees(t, ctx, w.sara)
	team := newTeam(t, ctx, w.sara, "Agency", "Sara").ID
	joinTeam(t, ctx, w.sara, team, lin, "Lin")
	// Only the owner's machines let a team's people in, so he has to be in
	// the team.
	limited := TeamAccess{Role: RoleWriter, Limited: true, Envs: []string{"staging"}}
	if _, err := w.sara.e.GiveTeam(ctx, openVault(t, ctx, w.sara, team), openVault(t, ctx, w.sara, w.api), limited); err == nil || !strings.Contains(err.Error(), "Mo has to be in Agency first") {
		t.Fatalf("given to a team without the owner: %v", err)
	}
	joinTeam(t, ctx, w.sara, team, w.mo, "Mo")
	res, err := w.sara.e.GiveTeam(ctx, openVault(t, ctx, w.sara, team), openVault(t, ctx, w.sara, w.api), limited)
	if err != nil || len(res.Pending) != 1 || res.Pending[0].Why != "Lin isn't in yet: waiting for Mo" {
		t.Fatalf("given: %+v %v", res, err)
	}
	want(t, "lin reads", sees(t, ctx, lin), "")
	settled(t, ctx, w.mo)
	want(t, "lin reads", sees(t, ctx, lin), "api/staging=staging:writer api=api:writer")
	neverRead(t, ctx, w.mo, lin, w.prod)
	if lin.e.trustsOwner(w.mo.id()) {
		t.Fatal("lin trusts Mo for anything, on a team's word")
	}

	// Mo leaves that team, so his machines can't read it. They leave its
	// people alone, and he can take it off the project.
	if _, _, err := w.sara.e.LeaveTeam(ctx, openVault(t, ctx, w.sara, team), "Mo"); err != nil {
		t.Fatal(err)
	}
	settled(t, ctx, w.mo)
	want(t, "lin reads", sees(t, ctx, lin), "api/staging=staging:writer api=api:writer")
	g := openVault(t, ctx, w.mo, w.api).TeamGrants()
	if len(g) != 1 || g[0].Name != "Agency" {
		t.Fatalf("mo sees %+v", g)
	}
	if _, err := w.mo.e.TakeTeam(ctx, team, openVault(t, ctx, w.mo, w.api)); err != nil {
		t.Fatal(err)
	}
	want(t, "lin reads", sees(t, ctx, lin), "")
	cantRead(t, ctx, w.mo, lin, w.api)
	cantRead(t, ctx, w.mo, lin, w.staging)

	// Sara no longer an admin: her team gets nothing new of it.
	if _, err := w.mo.e.SetRole(ctx, openVault(t, ctx, w.mo, w.api), "Sara", RoleWriter); err != nil {
		t.Fatal(err)
	}
	if _, err := w.sara.e.GiveTeam(ctx, openVault(t, ctx, w.sara, team), openVault(t, ctx, w.sara, w.api), TeamAccess{Role: RoleReader}); err == nil {
		t.Fatal("a writer gave a team the project")
	}
}

func TestTeamNamesAndErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	team := newTeam(t, ctx, w.mo, "  Design   crew ", "Mo")
	if team.TeamName() != "Design crew" {
		t.Fatalf("name %q", team.TeamName())
	}
	for _, bad := range []string{"", "   ", strings.Repeat("x", 41), "design CREW"} {
		if _, err := w.mo.e.CreateTeam(ctx, bad, ""); err == nil {
			t.Fatalf("made a team called %q", bad)
		}
	}
	if err := w.mo.e.RenameTeam(ctx, team, "Design"); err != nil {
		t.Fatal(err)
	}
	if v, err := w.mo.e.FindTeam(ctx, "design"); err != nil || v.ID != team.ID {
		t.Fatalf("find: %v", err)
	}
	api := openVault(t, ctx, w.mo, w.api)
	for _, a := range []TeamAccess{{Role: RoleAdmin}, {Role: ""}, {Role: RoleReader, Limited: true, Envs: []string{"nope"}}, {Role: RoleReader, Envs: []string{"staging"}}} {
		if _, err := w.mo.e.GiveTeam(ctx, team, api, a); err == nil {
			t.Fatalf("gave %+v", a)
		}
	}
	// A team isn't a project, and isn't listed as one.
	vs, err := w.mo.e.ReadableVaults(ctx)
	if err != nil || len(vs) != 3 {
		t.Fatalf("projects: %d %v", len(vs), err)
	}
	var notMine *ErrNotOwner
	if _, err := w.mo.e.Invite(ctx, team, InviteOptions{Role: RoleReader}); err == nil || errors.As(err, &notMine) {
		t.Fatalf("a project invite to a team: %v", err)
	}
	// Lowering someone below what their team gives says so.
	give(t, ctx, w.mo, team.ID, w.api, RoleWriter)
	joinTeam(t, ctx, w.mo, team.ID, w.sara, "Sara")
	if _, err := w.mo.e.SetRole(ctx, openVault(t, ctx, w.mo, w.api), "Sara", RoleReader); err == nil || !strings.Contains(err.Error(), "through Design") {
		t.Fatalf("lowered below the team's role: %v", err)
	}
}

// A machine added to a member's account, and one taken off it.
func TestTeamMembersMachines(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	give(t, ctx, w.mo, team, w.web, RoleWriter)
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	sees(t, ctx, w.sara)
	vps := addMachine(t, ctx, w.sara, "sara-vps")
	before := epochOf(t, ctx, w.mo, w.web)
	if _, err := w.sara.e.RevokeDevice(ctx, vps.e.Device.ID()); err != nil {
		t.Fatal(err)
	}
	e := w.mo.e
	if _, err := e.loadPeer(ctx, w.sara.id()); err != nil {
		t.Fatal(err)
	}
	o, err := e.OpenAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if f := e.SettleTeams(ctx, o); len(f) > 0 {
		t.Fatal(f)
	}
	if epochOf(t, ctx, w.mo, w.web) <= before {
		t.Fatal("the project kept the key a removed machine held")
	}
	want(t, "sara reads", sees(t, ctx, w.sara), "web=web:writer")

}

// An admin syncs just after the owner's machine changed a project's key for
// someone a team let in, and before it wrote the member list that goes with
// it: the admin writes that list. Someone let in by the team knows only the
// owner until they've read a list, so the owner's machine writes it again.
func TestAdminListsFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	give(t, ctx, w.mo, team, w.api, RoleReader)
	if _, err := w.mo.e.SetRole(ctx, openVault(t, ctx, w.mo, w.api), "Sara", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	settled(t, ctx, w.mo)
	sees(t, ctx, w.sara)

	p := person(t, ctx, relayURL, "P")
	if err := p.e.trustProject(team, w.mo.id(), "Mo", "", ""); err != nil {
		t.Fatal(err)
	}
	e := w.mo.e
	if err := e.joinTeam(ctx, openVault(t, ctx, w.mo, team), Member{Account: p.id(), Name: "P", Role: RoleReader}, ""); err != nil {
		t.Fatal(err)
	}
	// What applyProject does, stopped right after the new key.
	o, err := e.OpenAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v := o.get(w.api)
	rec, list, _ := e.resolveTeams(v, v.foldTeams(), e.viewsOf(o))
	if _, err := e.writeTeams(ctx, v, rec, list); err != nil {
		t.Fatal(err)
	}
	if err := e.learnMembers(ctx, v, true); err != nil {
		t.Fatal(err)
	}
	if ok, err := v.rotate(ctx, v.needsListKey, v.Access); !ok || err != nil {
		t.Fatalf("new key: %v %v", ok, err)
	}
	at := v.head.Seq

	settled(t, ctx, w.sara)
	v = openVault(t, ctx, w.sara, w.api)
	if l := v.Latest(membersPath); l.Seq <= at || l.Author != w.sara.e.Device.ID() {
		t.Fatalf("the test needs Sara to write the list first: %d by %s, key at %d", l.Seq, l.Author, at)
	}
	settled(t, ctx, w.mo)
	settled(t, ctx, w.sara)
	want(t, "P reads", sees(t, ctx, p), "api/staging=staging:reader api=api:reader")

	head := openVault(t, ctx, w.mo, w.api).Head()
	settled(t, ctx, w.mo)
	settled(t, ctx, w.sara)
	if h := openVault(t, ctx, w.mo, w.api).Head(); h != head {
		t.Errorf("still writing once settled: %d, then %d", head, h)
	}
}
