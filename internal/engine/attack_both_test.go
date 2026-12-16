package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

func rperson(t *testing.T, ctx context.Context, relayURL, name string) *machine {
	t.Helper()
	m := &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal"))}
	var err error
	if m.e, err = CreateAccount(ctx, m.h, relayURL, strings.ToLower(name)+"-mbp", ""); err != nil {
		t.Fatal(err)
	}
	return m
}

// byName adds who to owner's project v by name, as an invite does.
func byName(t *testing.T, ctx context.Context, owner, who *machine, v, name, role string) {
	t.Helper()
	if err := who.e.trustProject(v, owner.e.Config.AccountID, "Mo", owner.e.Config.AccountID, "Mo"); err != nil {
		t.Fatal(err)
	}
	if err := owner.e.addMember(ctx, openVault(t, ctx, owner, v), Member{Account: who.e.Config.AccountID, Name: name, Role: role}, "Mo"); err != nil {
		t.Fatalf("add %s: %v", name, err)
	}
}

func reload(t *testing.T, ctx context.Context, m *machine) *Engine {
	t.Helper()
	e, err := Load(ctx, m.h)
	if err != nil {
		t.Fatal(err)
	}
	m.e = e
	return e
}

// A plain member adds a teammate's machine to their own chain.
func TestAttackClaimedMachine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	mo, sara := rperson(t, ctx, relayURL, "Mo"), rperson(t, ctx, relayURL, "Sara")
	var eve *machine
	for eve == nil || eve.e.Config.AccountID > sara.e.Config.AccountID {
		eve = rperson(t, ctx, relayURL, "Eve")
	}
	web := newProject(t, ctx, mo, "git@github.com:acme/web.git", "K=web\n").ID
	byName(t, ctx, mo, sara, web, "Sara", RoleWriter)
	byName(t, ctx, mo, eve, web, "Eve", RoleReader)
	sv := openVault(t, ctx, sara, web)
	if _, err := sv.write(ctx, vaultlog.OpPut, ".env", []byte("K=sara\n"), sv.Latest(".env").Seq); err != nil {
		t.Fatal(err)
	}
	openVault(t, ctx, mo, web)
	l, err := eve.e.Chain.NewAdd(eve.e.Device, sara.e.Device.Public(), eve.e.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := eve.e.Client.AppendLink(ctx, l); err != nil {
		t.Fatal(err)
	}
	sv = openVault(t, ctx, sara, web)
	_, werr := sv.write(ctx, vaultlog.OpPut, ".env", []byte("K=again\n"), sv.Latest(".env").Seq)
	e := reload(t, ctx, mo)
	if _, err := e.loadPeer(ctx, eve.e.Config.AccountID); err != nil {
		t.Fatal(err)
	}
	_, operr := e.OpenVault(ctx, web)
	if werr != nil || operr != nil {
		t.Fatalf("Sara writes: %v; Mo opens his project: %v", werr, operr)
	}
}

// A teammate this account once accepted an invite from shares a vault that
// says it is this account's record of which machines get new projects.
func TestAttackForeignAccountVault(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	eve, lin := rperson(t, ctx, relayURL, "Eve"), rperson(t, ctx, relayURL, "Lin")
	p := newProject(t, ctx, eve, "git@github.com:eve/x.git", "K=x\n").ID
	byName(t, ctx, eve, lin, p, "Lin", RoleReader)
	openVault(t, ctx, lin, p)
	av, err := eve.e.createVault(ctx, projectMeta{Kind: kindAccount}, []string{eve.e.Device.ID()})
	if err != nil {
		t.Fatal(err)
	}
	if err := eve.e.Client.SetMembers(ctx, av.ID, []string{lin.e.Config.AccountID}, nil); err != nil {
		t.Fatal(err)
	}
	g, err := av.keys[1].GrantTo(eve.e.Device, lin.e.Device.Public())
	if err != nil {
		t.Fatal(err)
	}
	if err := eve.e.Client.PutGrants(ctx, av.ID, []vault.Grant{g}); err != nil {
		t.Fatal(err)
	}
	e := reload(t, ctx, lin)
	to, err := e.NewProjectMachines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, cerr := e.CreateVault(ctx, "github.com/lin/secret")
	if slices.Contains(to, eve.e.Device.ID()) {
		t.Fatalf("Lin's new projects would be sealed to Eve's machine; making one: %v", cerr)
	}
}

// Someone who knows the ID of a vault makes one with the same ID and shares
// it with its owner.
func TestAttackSameVaultID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL, store := hostileRelay(t)
	mo, eve := rperson(t, ctx, relayURL, "Mo"), rperson(t, ctx, relayURL, "Eve")
	web := newProject(t, ctx, mo, "git@github.com:acme/web.git", "K=web\n").ID
	if err := eve.e.Client.CreateVault(ctx, web); err == nil {
		t.Fatal("the relay gave out an ID someone else has")
	}
	if err := store.CreateVault(ctx, eve.e.Config.AccountID, web); err != nil {
		t.Fatal(err)
	}
	if err := eve.e.Client.SetMembers(ctx, web, []string{mo.e.Config.AccountID}, nil); err != nil {
		t.Fatal(err)
	}
	e := reload(t, ctx, mo)
	vs, err := e.ReadableVaults(ctx)
	if len(vs) != 1 {
		t.Fatalf("Mo's projects: %d, %v", len(vs), err)
	}
}

// A reader writes the list of the owner's machines that hold the project.
func TestAttackReaderWritesAccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	mo, sara := rperson(t, ctx, relayURL, "Mo"), rperson(t, ctx, relayURL, "Sara")
	web := newProject(t, ctx, mo, "git@github.com:acme/web.git", "K=web\n").ID
	vps := addMachine(t, ctx, mo, "mo-vps")
	byName(t, ctx, mo, sara, web, "Sara", RoleReader)
	sv := openVault(t, ctx, sara, web)
	b, _ := json.Marshal(accessList{Devices: []string{mo.e.Device.ID()}})
	if _, err := sv.write(ctx, vaultlog.OpPut, accessPath, b, 0); err != nil {
		t.Fatal(err)
	}
	if v := openVault(t, ctx, mo, web); !slices.Contains(v.Access(), vps.e.Device.ID()) {
		t.Fatal("a reader took the owner's other machine off the project: the next key isn't sealed to it")
	}
}

// A follower writes rules that make it a sender again. They don't count,
// until someone joins and the rules are written again under the new key.
func TestAttackFollowerRulesLaundered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	mo, sara := rperson(t, ctx, relayURL, "Mo"), rperson(t, ctx, relayURL, "Sara")
	web := newProject(t, ctx, mo, "git@github.com:acme/web.git", "K=web\n").ID
	vps := addMachine(t, ctx, mo, "mo-vps")
	id := vps.e.Device.ID()
	if err := mo.e.SetFollower(ctx, openVault(t, ctx, mo, web), id, true); err != nil {
		t.Fatal(err)
	}
	v := openVault(t, ctx, vps, web)
	b, _ := json.Marshal(Policy{})
	if _, err := v.write(ctx, vaultlog.OpPut, policyPath, b, v.Latest(policyPath).Seq); err != nil {
		t.Fatal(err)
	}
	if !openVault(t, ctx, mo, web).Policy().Follower(id) {
		t.Fatal("counted at once")
	}
	byName(t, ctx, mo, sara, web, "Sara", RoleReader)
	if !openVault(t, ctx, mo, web).Policy().Follower(id) {
		t.Fatal("the follower is a sender now, though no sender chose that")
	}
}

// An admin lists an account that doesn't exist; the owner takes the admin out.
func TestAttackBogusAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	mo, sara := rperson(t, ctx, relayURL, "Mo"), rperson(t, ctx, relayURL, "Sara")
	web := newProject(t, ctx, mo, "git@github.com:acme/web.git", "K=web\n").ID
	byName(t, ctx, mo, sara, web, "Sara", RoleAdmin)
	sv := openVault(t, ctx, sara, web)
	if err := sv.setMembers(ctx, func(l memberList) memberList {
		l.Members = append(l.Members, Member{Account: strings.Repeat("a", len(sara.e.Config.AccountID)), Name: "Nobody", Role: RoleReader})
		return l
	}); err != nil {
		t.Fatal(err)
	}
	_, _, err := mo.e.RemoveMember(ctx, openVault(t, ctx, mo, web), "Sara")
	v := openVault(t, ctx, mo, web)
	if err != nil {
		t.Fatalf("%v; Sara's role now: %q", err, v.RoleOf(sara.e.Config.AccountID))
	}
}

// An admin's machine brings production in line after the owner's name
// changed on a machine that can't read production.
func TestAttackOwnerName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	mo, sara, lin := rperson(t, ctx, relayURL, "Mo"), rperson(t, ctx, relayURL, "Sara"), rperson(t, ctx, relayURL, "Lin")
	web := newProject(t, ctx, mo, "git@github.com:acme/web.git", "K=web\n").ID
	prod, err := mo.e.AddEnv(ctx, openVault(t, ctx, mo, web), "production", AddEnvOptions{Restricted: true})
	if err != nil {
		t.Fatal(err)
	}
	vps := addMachine(t, ctx, mo, "mo-vps")
	byName(t, ctx, mo, sara, web, "Sara", RoleAdmin)
	reload(t, ctx, sara)
	before := openVault(t, ctx, mo, prod.ID).Head()
	if err := vps.e.addMember(ctx, openVault(t, ctx, vps, web), Member{Account: lin.e.Config.AccountID, Name: "Lin", Role: RoleReader}, "Mo Aalabou"); err != nil {
		t.Fatal(err)
	}
	if err := sara.e.syncEnvTeams(ctx, openVault(t, ctx, sara, web)); err != nil {
		t.Fatal(err)
	}
	if n := openVault(t, ctx, mo, prod.ID).Head() - before; n > 0 {
		t.Fatalf("one pass wrote %d entries nobody counts", n)
	}
}

// Someone Mo once accepted an invite from makes a vault with the ID of one of
// Mo's own projects, and shares it with him. The relay is honest.
func TestAttackSameVaultIDTakesEdits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL, store := hostileRelay(t)
	mo := newLaptopAt(t, ctx, relayURL)
	eve := rperson(t, ctx, relayURL, "Eve")
	x := newProject(t, ctx, eve, "git@github.com:eve/x.git", "K=x\n").ID
	byName(t, ctx, eve, mo, x, "Mo", RoleReader)
	openVault(t, ctx, mo, x)
	id := mo.session(ctx).Shared.ID
	before := mo.session(ctx).Shared.Latest(".env").Content

	if err := eve.e.Client.CreateVault(ctx, id); err == nil {
		t.Fatal("the relay gave out an ID someone else has")
	}
	if err := store.CreateVault(ctx, eve.e.Config.AccountID, id); err != nil {
		t.Fatal(err)
	}
	k, _ := vault.NewKey(id, 1)
	var gs []vault.Grant
	for _, m := range []*machine{eve, mo} {
		g, err := k.GrantTo(eve.e.Device, m.e.Device.Public())
		if err != nil {
			t.Fatal(err)
		}
		gs = append(gs, g)
	}
	if err := eve.e.Client.SetMembers(ctx, id, []string{mo.e.Config.AccountID}, nil); err != nil {
		t.Fatal(err)
	}
	if err := eve.e.Client.PutGrants(ctx, id, gs); err != nil {
		t.Fatal(err)
	}
	ev := &Vault{ID: id, e: eve.e, keys: map[uint64]*vault.Key{1: k}, head: vaultlog.EmptyHead(), latest: map[string]*Version{}}
	b, _ := json.Marshal(projectMeta{ProjectID: "github.com/acme/storefront-api"})
	if _, err := ev.write(ctx, vaultlog.OpPut, projectMetaPath, b, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := ev.write(ctx, vaultlog.OpPut, ".env", before, 0); err != nil {
		t.Fatal(err)
	}

	reload(t, ctx, mo)
	if _, err := mo.e.Client.Vaults(ctx); err != nil { // as any sync does
		t.Fatal(err)
	}
	p, err := mo.h.Checkouts()
	if err != nil || len(p) != 1 {
		t.Fatal(err)
	}
	s, err := mo.e.OpenCheckout(ctx, p[0])
	if err != nil {
		t.Fatalf("Mo's checkout doesn't open any more: %v", err)
	}
	_, perr := s.Pull(ctx)
	writeFile(t, mo.root, ".env", string(before)+"NEW_SECRET=mos-own\n")
	s.Reload()
	_, serr := s.Push(ctx)
	if err := ev.fetch(ctx); err != nil {
		t.Logf("eve fetches: %v", err)
	}
	es, err := eve.e.Client.Log(ctx, id, 2, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, en := range es {
		if path, content, err := k.OpenFile(en.Seq, en.Ciphertext); err == nil && strings.Contains(string(content), "mos-own") {
			t.Fatalf("Eve reads what Mo just pushed to his own project: %s of %d bytes, NEW_SECRET included (pull: %v, push: %v)", path, len(content), perr, serr)
		}
	}
	t.Logf("pull: %v, push: %v; owner as Mo's machine has it is Eve: %v", perr, serr, s.Shared.Owner == eve.e.Config.AccountID)
}

// Restricting an environment stops halfway: the list of environments says
// restricted, its own member list not yet. Nothing finishes it.
func TestAttackRestrictCutShort(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var block atomic.Value
	block.Store("")
	relayURL := startRelayWith(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if b := block.Load().(string); b != "" && r.Method != http.MethodGet && strings.Contains(r.URL.Path, b) {
				http.Error(rw, `{"error":{"code":"internal","message":"refused by the test"}}`, 500)
				return
			}
			h.ServeHTTP(rw, r)
		})
	})
	mo, sara := rperson(t, ctx, relayURL, "Mo"), rperson(t, ctx, relayURL, "Sara")
	web := newProject(t, ctx, mo, "git@github.com:acme/web.git", "K=web\n").ID
	byName(t, ctx, mo, sara, web, "Sara", RoleReader)
	prod, err := mo.e.AddEnv(ctx, openVault(t, ctx, mo, web), "production", AddEnvOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dev := openVault(t, ctx, mo, web)
	block.Store(prod.ID)
	rerr := mo.e.RestrictEnv(ctx, dev, "production", true)
	block.Store("")
	reload(t, ctx, mo)
	dev = openVault(t, ctx, mo, web)
	if err := mo.e.syncEnvTeams(ctx, dev); err != nil {
		t.Fatal(err)
	}
	if dev.Environments().entry("production").Restricted && openVault(t, ctx, mo, prod.ID).RoleOf(sara.e.Config.AccountID) != "" {
		t.Fatalf("production is restricted, no one was granted it, and Sara is in it (restricting said: %v)", rerr)
	}
}
