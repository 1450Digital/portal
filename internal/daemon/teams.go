package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/pairing"
)

// Teams that span projects (SYNC-RULES §4.11).
//
// Every sync brings the projects this machine runs in line with their teams
// (engine.SettleTeams) and finishes what an earlier one couldn't: what's
// left to do is worked out from the signed logs each time, so nothing has
// to be remembered here.

// Team is a team as the app shows it.
type Team struct {
	*engine.TeamInfo
	// Invite is an invite started from the app.
	Invite *TeamInvite `json:"invite,omitempty"`
}

// settleTeams opens everything once, and brings projects in line with
// their teams. Nil if the relay didn't even list the vaults.
func (d *Daemon) settleTeams(ctx context.Context) (*engine.Opened, map[string]error) {
	o, err := d.e.OpenAll(ctx)
	if err != nil {
		d.Log.Warn("opening projects", "err", err)
		return nil, nil
	}
	if err := d.e.ShareTrust(ctx, o.Vaults); err != nil {
		d.Log.Warn("telling your other machines whose projects you joined", "err", err)
	}
	failed := d.e.SettleTeams(ctx, o)
	for id, err := range failed {
		if msg := err.Error(); d.teamErrs[id] != msg {
			d.Log.Warn("bringing a project in line with its teams", "vault", id, "err", err)
			d.teamErrs[id] = msg
		}
	}
	maps.DeleteFunc(d.teamErrs, func(id, _ string) bool { return failed[id] == nil })
	return o, failed
}

// teamsOf lists the teams for the app. One that was deleted stays until no
// project has it any more.
func (d *Daemon) teamsOf(ctx context.Context, o *engine.Opened, failed map[string]error) []Team {
	out := []Team{}
	for _, t := range o.Teams() {
		info := d.e.TeamInfo(ctx, t, o, failed)
		if info.Deleted && len(info.Reach) == 0 {
			continue
		}
		out = append(out, Team{TeamInfo: info, Invite: d.inviteOf(t.ID)})
	}
	return out
}

// TeamChange changes a team, or what a project gives one: what `portal
// teams` does in a terminal.
type TeamChange struct {
	// Action: create (Name, As), rename (Name), delete, remove (Member),
	// role (Member, Role), give (VaultID, Role, Limited, Envs), take
	// (VaultID), or let-in (VaultID, Member: back into a project they were
	// taken out of by hand).
	Action string `json:"action"`
	Team   string `json:"team,omitempty"` // the team's ID
	Name   string `json:"name,omitempty"`
	// As is what this person is called, for a first team.
	As      string   `json:"as,omitempty"`
	Member  string   `json:"member,omitempty"`
	Role    string   `json:"role,omitempty"`
	VaultID string   `json:"vault_id,omitempty"`
	Limited bool     `json:"limited,omitempty"`
	Envs    []string `json:"envs,omitempty"`
}

// TeamChanged says what a TeamChange did.
type TeamChanged struct {
	Team string `json:"team"`
	*engine.TeamResult
}

// ChangeTeam applies a TeamChange.
func (d *Daemon) ChangeTeam(ctx context.Context, r TeamChange) (TeamChanged, error) {
	out := TeamChanged{Team: r.Team}
	err := d.do(ctx, func(ctx context.Context) error {
		defer d.Kick()
		if r.Action == "create" {
			as := strings.TrimSpace(r.As)
			if as == "" {
				as = gitUserName()
			}
			t, err := d.e.CreateTeam(ctx, r.Name, as)
			if err == nil {
				out.Team = t.ID
			}
			return err
		}
		var v *engine.Vault
		var err error
		if r.VaultID != "" {
			if v, err = d.e.OpenVault(ctx, r.VaultID); err != nil {
				return err
			}
		}
		switch r.Action {
		case "give", "take", "let-in":
			if v == nil {
				return errors.New("which project?")
			}
		}
		switch r.Action {
		case "take": // needs the project only: its team may not be ours
			out.TeamResult, err = d.e.TakeTeam(ctx, r.Team, v)
			return err
		case "let-in":
			_, err = d.e.LetBackIn(ctx, v, r.Member)
			return err
		}
		t, err := d.e.OpenVault(ctx, r.Team)
		if err != nil {
			return err
		}
		switch r.Action {
		case "rename":
			return d.e.RenameTeam(ctx, t, r.Name)
		case "delete":
			out.TeamResult, err = d.e.DeleteTeam(ctx, t)
		case "remove":
			_, out.TeamResult, err = d.e.LeaveTeam(ctx, t, r.Member)
		case "role":
			_, err = d.e.SetTeamRole(ctx, t, r.Member, r.Role)
		case "give":
			out.TeamResult, err = d.e.GiveTeam(ctx, t, v, engine.TeamAccess{Role: r.Role, Limited: r.Limited, Envs: r.Envs})
		default:
			err = fmt.Errorf("unknown action %q", r.Action)
		}
		return err
	})
	return out, err
}

// --- joining with a code -----------------------------------------------------

// joinWait is how long the app has to answer an invite it was shown.
const joinWait = 5 * time.Minute

// JoinOffer is an invite someone typed the code of, before they answer it:
// to a project, or to a team.
type JoinOffer struct {
	ID        string                `json:"id"`
	From      string                `json:"from"`
	OwnerName string                `json:"owner_name,omitempty"` // when an admin invites
	Team      string                `json:"team,omitempty"`
	Project   string                `json:"project,omitempty"`
	Role      string                `json:"role,omitempty"`
	Projects  []pairing.TeamProject `json:"projects,omitempty"`
	More      int                   `json:"more,omitempty"`
}

type pendingJoin struct {
	answer chan joinAnswer
	done   chan error
}

type joinAnswer struct {
	accept bool
}

// BeginJoin answers an invite code and returns the invite. Nothing is
// joined until DecideJoin. name is what the team will call this person.
func (d *Daemon) BeginJoin(ctx context.Context, code, name string) (JoinOffer, error) {
	d.init()
	if name = strings.TrimSpace(name); name == "" {
		name = gitUserName()
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	p := &pendingJoin{answer: make(chan joinAnswer, 1), done: make(chan error, 1)}
	offers := make(chan pairing.Invite, 1)
	jctx, cancel := context.WithTimeout(context.Background(), 2*joinWait)
	go func() {
		defer cancel()
		_, err := d.e.AcceptInvite(jctx, code, engine.AcceptOptions{
			Name: name,
			Decide: func(inv pairing.Invite) bool {
				offers <- inv
				select {
				case a := <-p.answer:
					return a.accept
				case <-time.After(joinWait):
					return false
				}
			},
			Commit: func(step func(context.Context) error) error { return d.do(jctx, step) },
		})
		p.done <- err
		d.pairMu.Lock()
		delete(d.joins, id)
		d.pairMu.Unlock()
		d.Kick()
	}()
	select {
	case inv := <-offers:
		d.pairMu.Lock()
		d.joins[id] = p
		d.pairMu.Unlock()
		return JoinOffer{ID: id, From: inv.Name, OwnerName: inv.OwnerName, Team: inv.Team, Project: inv.Project, Role: inv.Role, Projects: inv.Projects, More: inv.More}, nil
	case err := <-p.done:
		return JoinOffer{}, err
	case <-ctx.Done():
		cancel()
		return JoinOffer{}, ctx.Err()
	}
}

// DecideJoin accepts or declines an invite. Once accepted, what it gives
// arrives as the inviter's machine lets this account in.
func (d *Daemon) DecideJoin(ctx context.Context, id string, accept bool) error {
	d.pairMu.Lock()
	p := d.joins[id]
	delete(d.joins, id)
	d.pairMu.Unlock()
	if p == nil {
		return errors.New("that invite is gone: ask for a new code")
	}
	p.answer <- joinAnswer{accept: accept}
	select {
	case err := <-p.done:
		if !accept && errors.Is(err, engine.ErrDeclined) {
			return nil
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// adoptTrust takes over what a command saved while the daemon runs about
// whose projects this account joined (`portal team accept`), before the
// daemon next saves its own copy of the config over it.
func adoptTrust(into, from *home.Config) {
	for id, a := range from.Owners {
		if into.Owners == nil {
			into.Owners = map[string]string{}
		}
		if into.Owners[id] == "" {
			into.Owners[id] = a
		}
	}
	for id, a := range from.InvitedBy {
		if into.InvitedBy == nil {
			into.InvitedBy = map[string]string{}
		}
		into.InvitedBy[id] = a
	}
}
