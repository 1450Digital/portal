package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/1450digital/portal/internal/relay"
	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

// hostileRelay is a relay whose store the test can write to directly: a
// malicious one.
func hostileRelay(t *testing.T) (string, *relay.SQLite) {
	t.Helper()
	store, err := relay.OpenSQLite(filepath.Join(t.TempDir(), "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(relay.NewServer(store, relay.Config{OpenRegistration: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}))
	t.Cleanup(func() { srv.Close(); store.Close() })
	return srv.URL, store
}

// Someone who runs a team Lin is in, with the relay's help, takes over the
// key of a project that is Lin's alone and was never shared with anyone.
func TestAttackTeamRunnerTakesOverPrivateProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL, store := hostileRelay(t)
	sara, lin := person(t, ctx, relayURL, "Sara"), person(t, ctx, relayURL, "Lin")
	private := newProject(t, ctx, lin, "git@github.com:lin/diary.git", "K=before\n").ID
	team := newTeam(t, ctx, sara, "Design", "Sara").ID
	joinTeam(t, ctx, sara, team, lin, "Lin")

	// The relay tells Sara the vault's ID; she says her team has it.
	st := openVault(t, ctx, sara, team)
	if err := st.setTeamMeta(ctx, func(m *teamMeta) error {
		m.Projects = append(m.Projects, TeamProject{Vault: private, Owner: sara.id(), Project: "x"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	settled(t, ctx, lin) // Lin's daemon reads the team

	// Sara signs a rotate on Lin's vault; the relay stores it.
	raw, err := store.LastEntry(ctx, lin.id(), private)
	if err != nil {
		t.Fatal(err)
	}
	var last vaultlog.Entry
	if err := json.Unmarshal(raw, &last); err != nil {
		t.Fatal(err)
	}
	head := vaultlog.HeadOf(&last)
	k, err := vault.NewKey(private, head.Epoch+1)
	if err != nil {
		t.Fatal(err)
	}
	g, err := k.GrantTo(sara.e.Device, lin.e.Device.Public())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(rotatePayload{Grants: []vault.Grant{g}})
	en := vaultlog.Sign(sara.e.Device, private, head, sara.e.Chain.Seq, vaultlog.Draft{Op: vaultlog.OpRotate, Epoch: k.Epoch, Ciphertext: body}, sara.e.Now())
	b, _ := json.Marshal(en)
	if err := store.AppendEntry(ctx, lin.id(), private, en.Seq, b); err != nil {
		t.Fatal(err)
	}

	// Lin goes on working.
	e, err := Load(ctx, lin.h)
	if err != nil {
		t.Fatal(err)
	}
	v, err := e.OpenVault(ctx, private)
	if err != nil {
		t.Logf("lin's machine refuses the forged log: %v", err)
		return
	}
	ver, err := v.write(ctx, vaultlog.OpPut, ".env", []byte("K=lins-new-secret\n"), v.Latest(".env").Seq)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = store.LastEntry(ctx, lin.id(), private)
	_ = json.Unmarshal(raw, &last)
	if _, content, err := k.OpenFile(ver.Seq, last.Ciphertext); err == nil {
		t.Fatalf("Sara decrypts what Lin wrote to a project never shared with anyone: %q (epoch %d)", content, last.Epoch)
	}
}

// A project's admin writes teams.json so that the owner's own machine makes
// admins of others, and takes another admin out.
func TestAttackAdminMakesAdmins(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"a person", "a team's role", "another admin out"} {
		t.Run(how, func(t *testing.T) {
			ctx := context.Background()
			relayURL := startRelay(t)
			w := newWorld(t, ctx, relayURL)
			lin := person(t, ctx, relayURL, "Lin")
			for _, p := range []struct {
				m    *machine
				name string
				role string
			}{{w.sara, "Sara", RoleAdmin}, {lin, "Lin", map[bool]string{true: RoleAdmin, false: RoleReader}[how == "another admin out"]}} {
				if err := p.m.e.trustProject(w.api, w.mo.id(), "Mo", w.mo.id(), "Mo"); err != nil {
					t.Fatal(err)
				}
				if err := w.mo.e.addMember(ctx, openVault(t, ctx, w.mo, w.api), Member{Account: p.m.id(), Name: p.name, Role: p.role}, "Mo"); err != nil {
					t.Fatal(err)
				}
			}
			settled(t, ctx, w.mo)
			sees(t, ctx, w.sara)
			if _, err := w.sara.e.SetRole(ctx, openVault(t, ctx, w.sara, w.api), "Lin", map[bool]string{true: RoleReader, false: RoleAdmin}[how == "another admin out"]); err == nil {
				t.Fatal("she may do it openly")
			}

			api := openVault(t, ctx, w.sara, w.api)
			rec := teamRecord{Rev: api.Head() + 1}
			switch how {
			case "a person":
				rec.People = []through{{Account: lin.id(), Name: "Lin", Direct: RoleAdmin, Role: RoleAdmin}}
			case "a team's role":
				rec.Teams = []TeamGrant{{Team: "aaaaaaaaaaaaaaaaaaaaaaaaaa", Owner: w.sara.id(), Name: "Agency", Role: RoleAdmin}}
				rec.People = []through{{Account: lin.id(), Name: "Lin", Direct: RoleReader, Teams: []string{"aaaaaaaaaaaaaaaaaaaaaaaaaa"}, Role: RoleAdmin}}
			default:
				rec.People = []through{{Account: lin.id(), Name: "Lin"}}
			}
			b, _ := json.Marshal(rec)
			if _, err := api.write(ctx, vaultlog.OpPut, teamsPath, b, 0); err != nil {
				t.Fatal(err)
			}
			settled(t, ctx, w.mo) // the owner's daemon, as on any sync
			now := openVault(t, ctx, w.mo, w.api).RoleOf(lin.id())
			if how == "another admin out" && now != RoleAdmin || how != "another admin out" && now == RoleAdmin {
				_, admins, _ := w.mo.e.Client.MemberList(ctx, w.api)
				t.Fatalf("Sara, not the owner, changed who is an admin: Lin is now %q, the relay's admins include Lin: %v, she has production's key: %v", now, slices.Contains(admins, lin.id()), strings.Contains(sees(t, ctx, lin), "production"))
			}
		})
	}
}

// An admin of a team names a wrong owner for a project of it once: whoever
// reads that can't get the project any more, also once it's been put right.
func TestAttackWrongOwnerSticks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	relayURL := startRelay(t)
	w := newWorld(t, ctx, relayURL)
	lin := person(t, ctx, relayURL, "Lin")
	team := newTeam(t, ctx, w.sara, "Agency", "Sara").ID // sara's team
	joinTeam(t, ctx, w.sara, team, w.mo, "Mo")
	joinTeam(t, ctx, w.sara, team, lin, "Lin")
	if _, err := w.sara.e.SetTeamRole(ctx, openVault(t, ctx, w.sara, team), "Mo", RoleAdmin); err != nil {
		t.Fatal(err)
	}
	st := openVault(t, ctx, w.sara, team)
	if err := st.setTeamMeta(ctx, func(m *teamMeta) error {
		m.Projects = append(m.Projects, TeamProject{Vault: w.web, Owner: w.sara.id(), Project: "x"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want(t, "before", sees(t, ctx, lin), "")
	give(t, ctx, w.mo, team, w.web, RoleReader) // puts the record right
	settled(t, ctx, w.mo)
	if m := openVault(t, ctx, w.mo, team).teamMeta(); m.project(w.web).Owner != w.mo.id() {
		t.Fatalf("the team's record: %+v", m)
	}
	want(t, "lin is in the project, and reads", fmt.Sprint(openVault(t, ctx, w.mo, w.web).RoleOf(lin.id()), " ", sees(t, ctx, lin)), "reader web=web:reader")
}
