package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/1450digital/portal/internal/engine"
)

// EnvRequest changes a project's environments (SYNC-RULES §4.10): what
// `portal env` does in a terminal.
type EnvRequest struct {
	// VaultID is the project's (development's) vault.
	VaultID string `json:"vault_id"`
	// Action: add, remove, map, unmap, restrict, open, grant, revoke,
	// mirror (write From again at To, only Keys if given), unmirror (To),
	// or use (pin the checkout at Root to Env; "" follows its branch again).
	Action string `json:"action"`
	Env    string `json:"env,omitempty"`
	// For add: start as a copy of From (default development), or Empty;
	// Restricted; and Map, a branch to give it at once.
	From       string `json:"from,omitempty"`
	Empty      bool   `json:"empty,omitempty"`
	Restricted bool   `json:"restricted,omitempty"`
	Map        string `json:"map,omitempty"`
	// Pattern is the branch or pattern for map and unmap.
	Pattern string `json:"pattern,omitempty"`
	// To and Keys, for mirror and unmirror.
	To   string   `json:"to,omitempty"`
	Keys []string `json:"keys,omitempty"`
	// Member (account ID or name) and Role, for grant and revoke.
	Member string `json:"member,omitempty"`
	Role   string `json:"role,omitempty"`
	// Root is the checkout to pin, for use.
	Root string `json:"root,omitempty"`
}

// EnvResult says what an EnvRequest did: for revoke, the keys the member
// could read until now.
type EnvResult struct {
	Member   *engine.Member `json:"member,omitempty"`
	Readable []string       `json:"readable,omitempty"`
}

// ChangeEnvs applies an EnvRequest. A checkout whose environment changes
// with it switches on the daemon's next ticks, with the usual holds.
func (d *Daemon) ChangeEnvs(ctx context.Context, r EnvRequest) (EnvResult, error) {
	var res EnvResult
	err := d.do(ctx, func(ctx context.Context) error {
		if r.Action == "use" {
			s, err := d.checkoutSession(ctx, r.Root)
			if err != nil {
				return err
			}
			if err := s.PinEnv(ctx, r.Env); err != nil {
				return err
			}
			d.Kick()
			return nil
		}
		dev, err := d.e.OpenVault(ctx, r.VaultID)
		if err != nil {
			return err
		}
		if dev.IsEnvironment() || dev.ProjectID == "" {
			return errors.New("that's not a project")
		}
		switch r.Action {
		case "add":
			if _, err = d.e.AddEnv(ctx, dev, r.Env, engine.AddEnvOptions{From: r.From, Empty: r.Empty, Restricted: r.Restricted}); err == nil && r.Map != "" {
				err = d.e.MapBranch(ctx, dev, r.Map, r.Env)
			}
		case "remove":
			err = d.e.RemoveEnv(ctx, dev, r.Env)
		case "map":
			err = d.e.MapBranch(ctx, dev, r.Pattern, r.Env)
		case "unmap":
			err = d.e.UnmapBranch(ctx, dev, r.Pattern)
		case "mirror":
			err = d.e.MirrorFile(ctx, dev, r.From, r.To, r.Keys)
		case "unmirror":
			err = d.e.UnmirrorFile(ctx, dev, r.To)
		case "restrict", "open":
			err = d.e.RestrictEnv(ctx, dev, r.Env, r.Action == "restrict")
		case "grant":
			var m engine.Member
			if m, err = d.e.GrantEnv(ctx, dev, r.Env, r.Member, r.Role); err == nil {
				res.Member = &m
			}
		case "revoke":
			var m engine.Member
			if m, res.Readable, err = d.e.RevokeEnv(ctx, dev, r.Env, r.Member); err == nil {
				res.Member = &m
			}
		default:
			err = fmt.Errorf("unknown action %q", r.Action)
		}
		if err == nil {
			d.Kick()
		}
		return err
	})
	return res, err
}
