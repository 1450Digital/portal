package daemon

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/1450digital/portal/internal/engine"
)

// Invites started from the app (T2). The code shows at once; the wait for
// the teammate runs beside the daemon's loop, and only the last step, which
// writes to the vault, runs on it.

// InviteRequest starts an invite to a project, or to a team, where only
// Name counts.
type InviteRequest struct {
	VaultID string `json:"vault_id"`          // the project's, or the team's ID
	Role    string `json:"role,omitempty"`    // writer (default) or reader
	Service bool   `json:"service,omitempty"` // a team-owned machine
	// Envs, for a service machine, are the environments it reads (empty:
	// every open one).
	Envs []string `json:"envs,omitempty"`
	Name string   `json:"name,omitempty"` // what the inviter calls themself
}

// TeamInvite is an invite in progress, or just finished.
type TeamInvite struct {
	Code    string    `json:"code"`
	Relay   string    `json:"relay"`
	Role    string    `json:"role"`
	Service bool      `json:"service,omitempty"`
	State   string    `json:"state"`            // waiting, joined, failed
	Member  string    `json:"member,omitempty"` // who joined
	Error   string    `json:"error,omitempty"`
	Expires time.Time `json:"expires"`
	cancel  context.CancelFunc
	done    time.Time
}

// inviteTTL is how long a code works (pairing sessions on the relay).
const inviteTTL = 10 * time.Minute

// Invite starts an invite and returns once its code is ready.
func (d *Daemon) Invite(ctx context.Context, r InviteRequest) (TeamInvite, error) {
	if r.Role == "" {
		r.Role = engine.RoleWriter
	}
	var v *engine.Vault
	var first, team bool // never shared before; a team's
	if err := d.do(ctx, func(ctx context.Context) error {
		var err error
		if v, err = d.e.OpenVault(ctx, r.VaultID); err == nil {
			first, team = v.Mine() && v.OwnerName() == "", v.IsTeam()
		}
		return err
	}); err != nil {
		return TeamInvite{}, err
	}
	ictx, cancel := context.WithTimeout(context.Background(), inviteTTL)
	codes := make(chan string, 1)
	failed := make(chan error, 1)
	// The name the team knows the inviter by stays; git's is only a first
	// one, for a project shared for the first time.
	name := strings.TrimSpace(r.Name)
	if name == "" && first {
		name = gitUserName()
	}
	go func() {
		defer cancel()
		o := engine.InviteOptions{
			Role: r.Role, Service: r.Service, Envs: r.Envs, Name: name,
			ShowCode: func(c string) { codes <- c },
			Commit:   func(step func(context.Context) error) error { return d.do(ictx, step) },
		}
		var m engine.Member
		var err error
		if team {
			m, _, err = d.e.InviteToTeam(ictx, v, o) // what isn't done yet shows on its page
		} else {
			m, err = d.e.Invite(ictx, v, o)
		}
		d.mu.Lock()
		if inv := d.invites[r.VaultID]; inv != nil && inv.cancel != nil {
			inv.done, inv.cancel = time.Now(), nil
			if err != nil {
				inv.State, inv.Error = "failed", inviteError(err)
			} else {
				inv.State, inv.Member = "joined", m.Name
			}
		}
		d.mu.Unlock()
		failed <- err
		d.Kick()
	}()
	select {
	case code := <-codes:
		inv := &TeamInvite{Code: code, Relay: d.e.Config.Relay, Role: r.Role, Service: r.Service, State: "waiting", Expires: time.Now().Add(inviteTTL), cancel: cancel}
		if r.Service {
			inv.Role = engine.RoleReader
		}
		d.mu.Lock()
		if old := d.invites[r.VaultID]; old != nil && old.cancel != nil {
			old.cancel()
		}
		d.invites[r.VaultID] = inv
		d.mu.Unlock()
		d.Kick()
		return *inv, nil
	case err := <-failed:
		return TeamInvite{}, err
	case <-ctx.Done():
		cancel()
		return TeamInvite{}, ctx.Err()
	}
}

// CancelInvite stops a project's invite in progress.
func (d *Daemon) CancelInvite(vaultID string) {
	d.mu.Lock()
	if inv := d.invites[vaultID]; inv != nil {
		if inv.cancel != nil {
			inv.cancel()
		}
		delete(d.invites, vaultID)
	}
	d.mu.Unlock()
	d.Kick()
}

// inviteOf returns a project's invite for the app; finished ones show for a
// minute.
func (d *Daemon) inviteOf(vaultID string) *TeamInvite {
	d.mu.Lock()
	defer d.mu.Unlock()
	inv := d.invites[vaultID]
	if inv == nil {
		return nil
	}
	if !inv.done.IsZero() && time.Since(inv.done) > time.Minute {
		delete(d.invites, vaultID)
		return nil
	}
	c := *inv
	return &c
}

func inviteError(err error) string {
	switch {
	case errors.Is(err, engine.ErrNoAnswer), errors.Is(err, context.DeadlineExceeded):
		return "no one entered the code in time"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	return err.Error()
}

// gitUserName is what the person here is called by default.
func gitUserName() string {
	out, err := exec.Command("git", "config", "--global", "--get", "user.name").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
