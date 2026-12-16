package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/1450digital/portal/internal/broker"
	"github.com/1450digital/portal/internal/engine"
)

// AccessRequest gives a machine a project, or takes it away (which changes
// the project's key, so the machine can't read anything written after).
type AccessRequest struct {
	VaultID string `json:"vault_id"`
	Device  string `json:"device"`
	Give    bool   `json:"give"`
}

// SetAccess applies an AccessRequest.
func (d *Daemon) SetAccess(ctx context.Context, r AccessRequest) error {
	return d.do(ctx, func(ctx context.Context) error {
		dev, err := d.e.FindDevice(r.Device)
		if err != nil {
			return err
		}
		v, err := d.e.OpenVault(ctx, r.VaultID)
		if err != nil {
			return err
		}
		if r.Give {
			err = d.e.GiveAccess(ctx, v, dev)
		} else {
			err = d.e.RemoveAccess(ctx, v, dev)
		}
		if err == nil {
			d.Kick()
		}
		return err
	})
}

// PolicyRequest changes who does what in a project: makes Device a follower
// or a source, or (Settlers set) chooses who settles conflicts.
type PolicyRequest struct {
	VaultID  string    `json:"vault_id"`
	Device   string    `json:"device,omitempty"`
	Follower bool      `json:"follower,omitempty"`
	Settlers *[]string `json:"settlers,omitempty"` // machine IDs; empty: every source
}

// SetPolicy applies a PolicyRequest.
func (d *Daemon) SetPolicy(ctx context.Context, r PolicyRequest) error {
	return d.do(ctx, func(ctx context.Context) error {
		v, err := d.e.OpenVault(ctx, r.VaultID)
		if err != nil {
			return err
		}
		switch {
		case r.Settlers != nil:
			err = d.e.SetSettlers(ctx, v, *r.Settlers)
		case r.Device != "":
			dev, ferr := d.e.FindDevice(r.Device)
			if ferr != nil {
				return ferr
			}
			err = d.e.SetFollower(ctx, v, dev.ID, r.Follower)
		default:
			err = errors.New("say which machine, or who settles")
		}
		if err == nil {
			d.Kick()
		}
		return err
	})
}

// SetNewProjects chooses whether a machine gets every new project.
func (d *Daemon) SetNewProjects(ctx context.Context, device string, on bool) error {
	return d.do(ctx, func(ctx context.Context) error {
		dev, err := d.e.FindDevice(device)
		if err != nil {
			return err
		}
		if err := d.e.SetGetsNewProjects(ctx, dev, on); err != nil {
			return err
		}
		if dev.ID == d.e.Device.ID() {
			d.noteSettings(func(s *Settings) { s.Machine.NewProjects = on })
		}
		d.Kick()
		return nil
	})
}

// DeleteProject deletes a project from Portal. Files on disk stay.
func (d *Daemon) DeleteProject(ctx context.Context, vaultID string) error {
	return d.do(ctx, func(ctx context.Context) error {
		v, err := d.e.OpenVault(ctx, vaultID)
		if err != nil {
			return err
		}
		if err := d.e.DeleteProject(ctx, v); err != nil {
			return err
		}
		d.Kick()
		return nil
	})
}

// Sessions is this machine's agent sessions and what they did. Names and
// commands only: never a value or a token.
type Sessions struct {
	Sessions []SessionView  `json:"sessions"`
	Log      []broker.Event `json:"log"` // newest first
}

// SessionView is one agent session.
type SessionView struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Project string    `json:"project"`
	VaultID string    `json:"vault_id"`
	Files   []string  `json:"files"`
	Keys    []string  `json:"keys"`   // empty: every key in its files
	Reveal  []string  `json:"reveal"` // keys it may read
	State   string    `json:"state"`  // active, expired, revoked
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
	Last    time.Time `json:"last,omitzero"` // its newest use
	Uses    int       `json:"uses"`          // lists, runs and reveals
	Refused int       `json:"refused"`
}

// Sessions lists sessions, newest first, and the last 200 log lines.
func (d *Daemon) Sessions() (*Sessions, error) {
	st := broker.Open(d.Home)
	ss, err := st.List()
	if err != nil {
		return nil, err
	}
	evs, err := st.Events("")
	if err != nil {
		return nil, err
	}
	out := &Sessions{Sessions: []SessionView{}, Log: []broker.Event{}}
	byID := map[string]*SessionView{}
	now := time.Now()
	for _, s := range ss {
		out.Sessions = append(out.Sessions, SessionView{
			ID: s.ID, Name: s.Name, Project: s.ProjectID, VaultID: s.VaultID, Files: s.Files,
			Keys: s.Keys, Reveal: s.Reveal, State: s.State(now), Created: s.Created, Expires: s.Expires,
		})
	}
	for i := range out.Sessions {
		byID[out.Sessions[i].ID] = &out.Sessions[i]
	}
	for _, e := range evs {
		if v := byID[e.Session]; v != nil {
			switch e.Action {
			case "list", "run", "reveal":
				v.Uses++
				v.Last = e.At
			case "refused":
				v.Refused++
				v.Last = e.At
			}
		}
	}
	for i := len(evs) - 1; i >= 0 && len(out.Log) < 200; i-- {
		out.Log = append(out.Log, evs[i])
	}
	return out, nil
}

// NewSessionRequest makes an agent session for a project, as
// `portal session new` does.
type NewSessionRequest struct {
	Name    string   `json:"name"`
	VaultID string   `json:"vault_id"`
	Files   []string `json:"files"`  // default .env, then .env.local
	Keys    []string `json:"keys"`   // default every key
	Reveal  []string `json:"reveal"` // keys it may read
	TTL     string   `json:"ttl"`    // like "8h"; default 8h
}

// NewSession is a made session and its token, shown once.
type NewSession struct {
	Session SessionView `json:"session"`
	Token   string      `json:"token"`
}

// CreateSession makes a session. The token goes back over the LocalAPI
// socket, which only this user can open, and is not kept.
func (d *Daemon) CreateSession(ctx context.Context, r NewSessionRequest) (*NewSession, error) {
	ttl := broker.DefaultTTL
	if r.TTL != "" {
		var err error
		if ttl, err = time.ParseDuration(r.TTL); err != nil {
			return nil, fmt.Errorf("ttl: %w", err)
		}
	}
	var out *NewSession
	err := d.do(ctx, func(ctx context.Context) error {
		v, err := d.e.OpenVault(ctx, r.VaultID)
		if err != nil {
			return err
		}
		files := r.Files
		if len(files) == 0 {
			files = engine.DefaultEnvFiles
		}
		env, used := v.Env(files)
		if len(used) == 0 {
			return errors.New("this project has no .env or .env.local on Portal")
		}
		for _, k := range append(append([]string{}, r.Keys...), r.Reveal...) {
			if _, ok := env[k]; !ok {
				return fmt.Errorf("%s is not in this project's env files", k)
			}
		}
		keys := r.Keys
		if len(keys) > 0 {
			for _, k := range r.Reveal {
				if !contains(keys, k) {
					keys = append(keys, k)
				}
			}
		}
		s, token, err := broker.Open(d.Home).Create(ctx, broker.Session{
			Name: r.Name, ProjectID: v.ProjectID, VaultID: v.ID, Files: used, Keys: keys, Reveal: r.Reveal,
		}, ttl)
		if err != nil {
			return err
		}
		out = &NewSession{Token: token, Session: SessionView{
			ID: s.ID, Name: s.Name, Project: s.ProjectID, VaultID: s.VaultID, Files: s.Files,
			Keys: s.Keys, Reveal: s.Reveal, State: s.State(time.Now()), Created: s.Created, Expires: s.Expires,
		}}
		return nil
	})
	return out, err
}

// RevokeSession ends a session at once.
func (d *Daemon) RevokeSession(ctx context.Context, id string) error {
	_, err := broker.Open(d.Home).Revoke(ctx, id, false)
	return err
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
