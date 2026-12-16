package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

// The team-admin half of TestAttackTeamRunnerTakesOverPrivateProject: she
// runs the team but not the project, and gives a newcomer her own fork of it.
func TestAttackTeamAdminForksProjectForNewcomer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL, store := hostileRelay(t)
	w := newWorld(t, ctx, relayURL)
	lin := person(t, ctx, relayURL, "Lin")
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	if _, err := w.mo.e.SetTeamRole(ctx, openVault(t, ctx, w.mo, team), "Sara", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	give(t, ctx, w.mo, team, w.web, RoleReader) // Sara only reads web
	want(t, "sara", sees(t, ctx, w.sara), "web=web:reader")
	joinTeam(t, ctx, w.sara, team, lin, "Lin") // Mo's machines are off

	web := openVault(t, ctx, w.sara, w.web)
	k, _ := vault.NewKey(w.web, web.head.Epoch+1)
	var gs []vault.Grant
	for _, d := range []pcrypto.DevicePublic{lin.e.Device.Public(), w.sara.e.Device.Public()} {
		g, err := k.GrantTo(w.sara.e.Device, d)
		if err != nil {
			t.Fatal(err)
		}
		gs = append(gs, g)
		raw, _ := json.Marshal(g)
		if err := store.PutGrant(ctx, w.mo.id(), w.web, k.Epoch, d.ID, raw); err != nil {
			t.Fatal(err)
		}
	}
	head := web.head
	put := func(d vaultlog.Draft) {
		en := vaultlog.Sign(w.sara.e.Device, w.web, head, w.sara.e.Chain.Seq, d, w.sara.e.Now())
		b, _ := json.Marshal(en)
		if err := store.AppendEntry(ctx, w.mo.id(), w.web, en.Seq, b); err != nil {
			t.Fatal(err)
		}
		head = vaultlog.HeadOf(&en)
	}
	file := func(path string, content []byte) {
		ct, err := k.SealFile(head.Seq+1, path, content)
		if err != nil {
			t.Fatal(err)
		}
		put(vaultlog.Draft{Op: vaultlog.OpPut, Epoch: k.Epoch, Ciphertext: ct})
	}
	body, _ := json.Marshal(rotatePayload{Grants: gs})
	put(vaultlog.Draft{Op: vaultlog.OpRotate, Epoch: k.Epoch, Ciphertext: body})
	l, _ := json.Marshal(memberList{OwnerName: "Mo", Members: []Member{{Account: w.sara.id(), Name: "Sara", Role: RoleAdmin}, {Account: lin.id(), Name: "Lin", Role: RoleWriter}}})
	file(membersPath, l)
	pm, _ := json.Marshal(projectMeta{ProjectID: "github.com/acme/web"})
	file(projectMetaPath, pm)
	file(".env", []byte("K=from-sara\n"))
	if err := store.SetMembers(ctx, w.mo.id(), w.web, []string{w.sara.id(), lin.id()}, nil); err != nil {
		t.Fatal(err)
	}
	e, err := Load(ctx, lin.h)
	if err != nil {
		t.Fatal(err)
	}
	o, err := e.OpenAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if v := o.get(w.web); v != nil {
		t.Fatalf("Lin takes Sara's copy for Mo's project: %s", v.Latest(".env").Content)
	}
}

// A plain member of a team publishes one false receipt. From then on no
// machine applies the team to any project, so taking her out never reaches
// them: she keeps reading what's written.
func TestAttackFalseReceiptBlocksRemoval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	give(t, ctx, w.mo, team, w.web, RoleReader)
	want(t, "sara reads", sees(t, ctx, w.sara), "web=web:reader")

	// Sara, a reader, signs that she's seen entry 1000000 of the team's log.
	openVault(t, ctx, w.sara, team)
	r := vaultlog.SignReceipt(w.sara.e.Device, team, vaultlog.Head{Seq: 1_000_000, Hash: bytes.Repeat([]byte{1}, 32)}, w.sara.e.Now())
	if err := w.sara.e.Client.PutReceipt(ctx, r); err != nil {
		t.Fatal(err)
	}
	_, res, err := w.mo.e.LeaveTeam(ctx, openVault(t, ctx, w.mo, team), "Sara")
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if f := runTeams(t, ctx, w.mo); len(f) > 0 {
			t.Logf("failed: %v", f)
		}
	}
	web := openVault(t, ctx, w.mo, w.web)
	if _, err := web.write(ctx, vaultlog.OpPut, ".env", []byte("K=written-after-she-left\n"), web.Latest(".env").Seq); err != nil {
		t.Fatal(err)
	}
	if got := sees(t, ctx, w.sara); got != "" {
		t.Fatalf("out of the team, and three syncs later she still reads: %s (pending: %+v)", got, res.Pending)
	}
}

// An admin of a team puts an account that doesn't exist in its list: no
// removal reaches any project of the team, and the projects don't say so.
func TestAttackBogusAccountBlocksRemovals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	lin := person(t, ctx, relayURL, "Lin")
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	joinTeam(t, ctx, w.mo, team, lin, "Lin")
	give(t, ctx, w.mo, team, w.web, RoleReader)
	if _, err := w.mo.e.SetTeamRole(ctx, openVault(t, ctx, w.mo, team), "Sara", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	sees(t, ctx, w.sara)
	want(t, "lin", sees(t, ctx, lin), "web=web:reader")
	bogus := strings.Repeat("a", len(lin.id()))
	st := openVault(t, ctx, w.sara, team)
	if err := st.setMembers(ctx, func(l memberList) memberList {
		l.Members = append(l.Members, Member{Account: bogus, Name: "Nobody", Role: RoleReader})
		return l
	}); err != nil {
		t.Fatal(err)
	}
	_, res, err := w.mo.e.LeaveTeam(ctx, openVault(t, ctx, w.mo, team), "Lin")
	t.Logf("taking Lin out: %+v, %v", res, err)
	f := runTeams(t, ctx, w.mo)
	t.Logf("sync: %v", f)
	web := openVault(t, ctx, w.mo, w.web)
	if _, err := web.write(ctx, vaultlog.OpPut, ".env", []byte("K=later\n"), web.Latest(".env").Seq); err != nil {
		t.Fatal(err)
	}
	if got := sees(t, ctx, lin); got != "" {
		o, _ := w.mo.e.OpenAll(ctx)
		info := w.mo.e.TeamInfo(ctx, openVault(t, ctx, w.mo, team), o, f)
		t.Errorf("Lin still reads: %s; leaving: %v, why: %q", got, info.Reach[0].Leaving, info.Reach[0].Undone)
	}
}

// The same in a project: an admin there lists an account that doesn't
// exist, and the owner can't take that admin out.
func TestAttackBogusAccountKeepsAdminIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	if err := w.sara.e.trustProject(w.web, w.mo.id(), "Mo", w.mo.id(), "Mo"); err != nil {
		t.Fatal(err)
	}
	if err := w.mo.e.addMember(ctx, openVault(t, ctx, w.mo, w.web), Member{Account: w.sara.id(), Name: "Sara", Role: RoleAdmin}, "Mo"); err != nil {
		t.Fatal(err)
	}
	sees(t, ctx, w.sara)
	sv := openVault(t, ctx, w.sara, w.web)
	if err := sv.setMembers(ctx, func(l memberList) memberList {
		l.Members = append(l.Members, Member{Account: strings.Repeat("a", len(w.sara.id())), Name: "Nobody", Role: RoleReader})
		return l
	}); err != nil {
		t.Fatal(err)
	}
	_, _, err := w.mo.e.RemoveMember(ctx, openVault(t, ctx, w.mo, w.web), "Sara")
	if err != nil && openVault(t, ctx, w.mo, w.web).RoleOf(w.sara.id()) != "" {
		t.Fatalf("Sara is still an admin: %v", err)
	}
}

// ignoredGrowth runs n passes on m and returns how many entries they added.
func growth(t *testing.T, ctx context.Context, m *machine, id string, n int) []uint64 {
	t.Helper()
	var out []uint64
	for range n {
		runTeams(t, ctx, m)
		out = append(out, openVault(t, ctx, m, id).Head())
	}
	return out
}

// The owner invites from a machine that can't read production, under a
// slightly different name. An admin's machine then writes the production
// list over and over, and nobody counts it.
func TestAttackAdminLoopsOnOwnerName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	lin := person(t, ctx, relayURL, "Lin")
	vps := addMachine(t, ctx, w.mo, "mo-vps") // reads api, not production
	if err := w.sara.e.trustProject(w.api, w.mo.id(), "Mo", w.mo.id(), "Mo"); err != nil {
		t.Fatal(err)
	}
	if err := w.mo.e.addMember(ctx, openVault(t, ctx, w.mo, w.api), Member{Account: w.sara.id(), Name: "Sara", Role: RoleAdmin}, "Mo"); err != nil {
		t.Fatal(err)
	}
	settled(t, ctx, w.sara)
	before := growth(t, ctx, w.sara, w.prod, 2)
	if err := vps.e.addMember(ctx, openVault(t, ctx, vps, w.api), Member{Account: lin.id(), Name: "Lin", Role: RoleReader}, "Mo Aalabou"); err != nil {
		t.Fatal(err)
	}
	after := growth(t, ctx, w.sara, w.prod, 3)
	if after[2] != before[1] {
		t.Fatalf("production's log at Sara's syncs: %v, then %v", before, after)
	}
}

// A machine that follows in an environment but sends in its project writes
// the environment's list at every sync.
func TestAttackFollowerInEnvLoops(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	vps := addMachine(t, ctx, w.mo, "mo-vps")
	id := vps.e.Device.ID()
	if err := w.mo.e.SetFollower(ctx, openVault(t, ctx, w.mo, w.api), id, true); err != nil {
		t.Fatal(err)
	}
	ev := addEnv(t, ctx, w.mo, w.api, "qa", "qa", false) // copies the rules
	if err := w.mo.e.SetFollower(ctx, openVault(t, ctx, w.mo, w.api), id, false); err != nil {
		t.Fatal(err)
	}
	if !ev.Policy().Follower(id) {
		t.Skip("the environment's rules follow")
	}
	if err := w.sara.e.trustProject(w.api, w.mo.id(), "Mo", w.mo.id(), "Mo"); err != nil {
		t.Fatal(err)
	}
	if err := vps.e.addMember(ctx, openVault(t, ctx, vps, w.api), Member{Account: w.sara.id(), Name: "Sara", Role: RoleReader}, "Mo"); err != nil {
		t.Logf("add: %v", err)
	}
	got := growth(t, ctx, vps, ev.ID, 3)
	if got[2] != got[0] {
		t.Fatalf("qa's log at the VPS's syncs: %v", got)
	}
}

// Taken out of a team from a machine that can't read production: said to be
// done, while production still lets them in.
func TestAttackUnreadableEnvSaidDone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	vps := addMachine(t, ctx, w.mo, "mo-vps")
	team := newTeam(t, ctx, w.mo, "Ops", "Mo").ID
	give(t, ctx, w.mo, team, w.api, RoleReader, "production")
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	want(t, "sara", sees(t, ctx, w.sara), "api/production=production:reader api=api:reader")
	_, res, err := vps.e.LeaveTeam(ctx, openVault(t, ctx, vps, team), "Sara")
	if err != nil {
		t.Fatal(err)
	}
	f := runTeams(t, ctx, vps)
	// Production moves on.
	ev := openVault(t, ctx, w.mo, w.prod)
	if _, err := ev.write(ctx, vaultlog.OpPut, ".env", []byte("K=new-production\n"), ev.Latest(".env").Seq); err != nil {
		t.Fatal(err)
	}
	o, _ := vps.e.OpenAll(ctx)
	info := vps.e.TeamInfo(ctx, openVault(t, ctx, vps, team), o, f)
	e, _ := Load(ctx, w.sara.h)
	e.Client.SetOwner(w.prod, w.mo.id())
	pv, err := e.OpenVault(ctx, w.prod)
	if err == nil && len(res.Pending) == 0 && info.Reach[0].Done() {
		t.Fatalf("said to be done everywhere (pending %v, rotated %v), and Sara reads %q", res.Pending, res.Rotated, pv.Latest(".env").Content)
	}
}

// The record says someone is out before the list does: a page drawn in
// between says they're out, and nothing is left to do.
func TestAttackRecordFirstSaidDone(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"out of the team", "out of the project"} {
		t.Run(how, func(t *testing.T) {
			ctx := context.Background()
			gate := &relayGate{}
			w := newWorld(t, ctx, startRelayWith(t, gate.wrap))
			vps := addMachine(t, ctx, w.mo, "mo-vps")
			team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
			give(t, ctx, w.mo, team, w.web, RoleReader)
			joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
			want(t, "sara", sees(t, ctx, w.sara), "web=web:reader")
			// The machine dies after the first write to the project.
			var n atomic.Int64
			gate.set(func(r *http.Request) bool {
				return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, w.web+"/log") && n.Add(1) > 1
			})
			if how == "out of the team" {
				_, _, _ = w.mo.e.LeaveTeam(ctx, openVault(t, ctx, w.mo, team), "Sara")
			} else {
				_, _, _ = w.mo.e.RemoveMember(ctx, openVault(t, ctx, w.mo, w.web), "Sara")
			}
			gate.set(nil)
			// What `portal teams show` says on another of Mo's machines.
			web := openVault(t, ctx, w.mo, w.web)
			if _, err := web.write(ctx, vaultlog.OpPut, ".env", []byte("K=later\n"), web.Latest(".env").Seq); err != nil {
				t.Fatal(err)
			}
			got := sees(t, ctx, w.sara)
			o, err := vps.e.OpenAll(ctx)
			if err != nil {
				t.Fatal(err)
			}
			r := vps.e.TeamInfo(ctx, openVault(t, ctx, vps, team), o, nil).Reach[0]
			if got != "" && r.Done() {
				t.Fatalf("shown as done (leaving %v, kept out %v), and Sara reads %s", r.Leaving, r.KeptOut, got)
			}
		})
	}
}

// claim has thief add someone else's machine to their own account.
func claim(t *testing.T, ctx context.Context, thief *machine, d pcrypto.DevicePublic) {
	t.Helper()
	l, err := thief.e.Chain.NewAdd(thief.e.Device, d, thief.e.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := thief.e.Client.AppendLink(ctx, l); err != nil {
		t.Fatal(err)
	}
	if err := thief.e.SyncChain(ctx); err != nil {
		t.Fatal(err)
	}
}

// below makes accounts until one sorts before id.
func below(t *testing.T, ctx context.Context, relayURL, id string) *machine {
	t.Helper()
	for i := range 60 {
		if m := person(t, ctx, relayURL, fmt.Sprintf("Eve%d", i)); m.id() < id {
			return m
		}
	}
	t.Skip("no luck with account IDs")
	return nil
}

// A plain member adds a teammate's machine to their own account, then is
// taken out of the team: the owner's machine changes the project's key at
// every sync from then on, six times each.
func TestAttackClaimedMachineRotatesForever(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	eve := below(t, ctx, relayURL, w.sara.id())
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	give(t, ctx, w.mo, team, w.web, RoleReader)
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	claim(t, ctx, eve, w.sara.e.Device.Public())
	_, _, err := tryJoinTeam(t, ctx, w.mo, team, eve, "Eve")
	t.Logf("Eve joins: %v", err)
	_, _, err = w.mo.e.LeaveTeam(ctx, openVault(t, ctx, w.mo, team), "Eve")
	t.Logf("Eve out: %v", err)
	var epochs []uint64
	var fails map[string]error
	for range 3 {
		fails = runTeams(t, ctx, w.mo)
		epochs = append(epochs, epochOf(t, ctx, w.mo, w.web))
	}
	if epochs[2] != epochs[0] {
		t.Fatalf("web's key at each sync: epoch %v; %v", epochs, fails)
	}
}

// The same, against someone who writes: the project can't be opened.
func TestAttackClaimedMachineBricksProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	eve := below(t, ctx, relayURL, w.sara.id())
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	give(t, ctx, w.mo, team, w.web, RoleWriter)
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	want(t, "sara", sees(t, ctx, w.sara), "web=web:writer")
	sv := openVault(t, ctx, w.sara, w.web)
	if _, err := sv.write(ctx, vaultlog.OpPut, ".env", []byte("K=sara\n"), sv.Latest(".env").Seq); err != nil {
		t.Fatal(err)
	}
	openVault(t, ctx, w.mo, w.web)
	claim(t, ctx, eve, w.sara.e.Device.Public())
	_, _, _ = tryJoinTeam(t, ctx, w.mo, team, eve, "Eve") // a plain member
	e, err := Load(ctx, w.mo.h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.OpenVault(ctx, w.web); err != nil {
		t.Fatalf("Mo can't open his own project: %v", err)
	}
}

// A member with more machines than the relay takes grants in one go.
func TestAttackManyMachinesBlockKeyChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	lin := person(t, ctx, relayURL, "Lin")
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	give(t, ctx, w.mo, team, w.web, RoleReader)
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	for i := range 257 {
		d, err := pcrypto.GenerateDevice(fmt.Sprintf("d%d", i))
		if err != nil {
			t.Fatal(err)
		}
		claim(t, ctx, w.sara, d.Public())
	}
	_, _, err := tryJoinTeam(t, ctx, w.mo, team, lin, "Lin")
	t.Logf("inviting Lin: %v", err)
	var f map[string]error
	for range 2 {
		f = runTeams(t, ctx, w.mo)
	}
	if got := sees(t, ctx, lin); got != "web=web:reader" {
		t.Fatalf("Lin reads %q; every sync: %v", got, f)
	}
}

// A vault someone else broke stops this person running their own teams.
func TestAttackForeignVaultBlocksTeams(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	lin := person(t, ctx, relayURL, "Lin")
	team := newTeam(t, ctx, w.mo, "Design", "Mo").ID
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	evil := newTeam(t, ctx, lin, "Other", "Lin").ID
	joinTeam(t, ctx, lin, evil, w.mo, "Mo")
	// Lin writes an entry to her own team that doesn't decrypt.
	ev := openVault(t, ctx, lin, evil)
	en := vaultlog.Sign(lin.e.Device, evil, ev.head, lin.e.Chain.Seq, vaultlog.Draft{Op: vaultlog.OpPut, Epoch: ev.head.Epoch, Ciphertext: bytes.Repeat([]byte{7}, 64)}, lin.e.Now())
	if err := lin.e.Client.Append(ctx, en); err != nil {
		t.Fatal(err)
	}
	if _, err := w.mo.e.FindTeam(ctx, "Design"); err != nil {
		t.Fatalf("`portal teams remove Design sara` stops here: %v", err)
	}
}

// Passes over projects in order cost no requests beyond opening them.
func TestAttackQuietPassRequests(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var on atomic.Bool
	var reqs []string
	relayURL := startRelayWith(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if on.Load() {
				reqs = append(reqs, r.Method+" "+r.URL.Path[strings.LastIndex(r.URL.Path, "/"):])
			}
			h.ServeHTTP(rw, r)
		})
	})
	w := newWorld(t, ctx, relayURL)
	if err := w.sara.e.trustProject(w.api, w.mo.id(), "Mo", w.mo.id(), "Mo"); err != nil {
		t.Fatal(err)
	}
	if err := w.mo.e.addMember(ctx, openVault(t, ctx, w.mo, w.api), Member{Account: w.sara.id(), Name: "Sara", Role: RoleReader}, "Mo"); err != nil {
		t.Fatal(err)
	}
	settled(t, ctx, w.mo)
	o, err := w.mo.e.OpenAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	on.Store(true)
	if f := w.mo.e.SettleTeams(ctx, o); len(f) > 0 {
		t.Fatal(f)
	}
	on.Store(false)
	if len(reqs) > 0 {
		t.Fatalf("a quiet pass asked: %v", reqs)
	}
	on.Store(true)
	runTeams(t, ctx, w.mo) // after a restart
	on.Store(false)
	n := map[string]int{}
	for _, r := range reqs {
		n[r]++
	}
	t.Logf("a pass after a restart, opening included: %v", n)
}

// The same for someone who keeps the project by name, and loses production.
func TestAttackUnreadableEnvSaidDoneByName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWorld(t, ctx, startRelay(t))
	vps := addMachine(t, ctx, w.mo, "mo-vps")
	joinProject(t, ctx, w.mo, w.api, w.sara, "Sara", RoleReader)
	team := newTeam(t, ctx, w.mo, "Ops", "Mo").ID
	give(t, ctx, w.mo, team, w.api, RoleReader, "production")
	joinTeam(t, ctx, w.mo, team, w.sara, "Sara")
	want(t, "sara", sees(t, ctx, w.sara), "api/production=production:reader api/staging=staging:reader api=api:reader")
	_, res, err := vps.e.LeaveTeam(ctx, openVault(t, ctx, vps, team), "Sara")
	if err != nil || len(res.Pending) != 1 || !strings.Contains(res.Pending[0].Why, "Sara may still read production") {
		t.Fatalf("%+v %v", res, err)
	}
	settled(t, ctx, w.mo)
	want(t, "sara", sees(t, ctx, w.sara), "api/staging=staging:reader api=api:reader")
}
