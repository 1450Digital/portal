package engine

// What an account's machines tell each other about other people
// (PROTOCOL.md §5.7, "Every machine").
//
// Accepting an invite makes an account trust another one's projects. That
// is decided on one machine, so it writes it down where the account's other
// machines read it: trustPath in the account vault, and, for a machine that
// is given chosen projects only and can't read that vault, in the personal
// copy of the project. Only this account's machines can write in either.
// The record only grows, as what a machine trusts does.

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/vaultlog"
)

const trustPath = ".portal/trust.json"

type trustRecord struct {
	// Accounts this one accepted an invite from, or on whose word, with
	// what they're called: a vault they own may be one of its projects. In
	// the account vault only.
	Accounts map[string]string `json:"accounts,omitempty"`
	// Projects are shared vaults it accepted.
	Projects map[string]trustedProject `json:"projects,omitempty"`
}

type trustedProject struct {
	Owner string `json:"owner"`
	// Via is the admin who invited this account, if not the owner.
	Via string `json:"via,omitempty"`
	// Runners ran the project when a team brought it (§5.9).
	Runners []string `json:"runners,omitempty"`
}

func (v *Vault) trustRecord() trustRecord {
	var r trustRecord
	if l := v.Latest(trustPath); l != nil && l.Op == vaultlog.OpPut {
		_ = json.Unmarshal(l.Content, &r)
	}
	if r.Accounts == nil {
		r.Accounts = map[string]string{}
	}
	if r.Projects == nil {
		r.Projects = map[string]trustedProject{}
	}
	return r
}

// trusts is what this machine trusts, as trustRecord would say it.
func (e *Engine) trusts() (trustRecord, error) {
	r := trustRecord{Accounts: map[string]string{}, Projects: map[string]trustedProject{}}
	ps, err := e.Home.Peers()
	if err != nil {
		return r, err
	}
	for _, p := range ps {
		if p.Inviter {
			r.Accounts[p.Account] = p.Name
		}
	}
	for id, owner := range e.Config.Owners {
		if owner == "" || owner == e.Config.AccountID {
			continue
		}
		r.Projects[id] = trustedProject{Owner: owner, Via: e.Config.InvitedBy[id], Runners: e.Config.TeamProjects[id].Runners}
	}
	return r, nil
}

// noteTrust takes over what another of this account's machines wrote in v.
func (e *Engine) noteTrust(v *Vault) error {
	if !v.Mine() || v.Kind != kindAccount && !v.Personal() || v.Latest(trustPath) == nil {
		return nil
	}
	r := v.trustRecord()
	changed := false
	if v.Kind == kindAccount {
		for account, name := range r.Accounts {
			if account == e.Config.AccountID || e.trustsOwner(account) {
				continue
			}
			p, err := e.Home.LoadPeer(account)
			if err != nil {
				return err
			}
			if p == nil {
				p = &home.Peer{Account: account}
			}
			p.Inviter = true
			if p.Name == "" {
				p.Name = name
			}
			if err := e.Home.SavePeer(p); err != nil {
				return err
			}
		}
	}
	for id, t := range r.Projects {
		if t.Owner == "" || t.Owner == e.Config.AccountID || v.Personal() && id != v.Shared {
			continue
		}
		if t.Via != "" && e.Config.InvitedBy[id] == "" {
			if e.Config.InvitedBy == nil {
				e.Config.InvitedBy = map[string]string{}
			}
			e.Config.InvitedBy[id] = t.Via
			changed = true
		}
		cur := e.Config.TeamProjects[id]
		if cur.Owner != "" && cur.Owner != t.Owner {
			continue // a vault has one owner: the first word stands
		}
		next := home.TeamProject{Owner: t.Owner, Runners: sorted(append(slices.Clone(cur.Runners), t.Runners...))}
		if cur.Owner == next.Owner && slices.Equal(cur.Runners, next.Runners) || e.trustsOwner(t.Owner) && len(t.Runners) == 0 {
			continue
		}
		if e.Config.TeamProjects == nil {
			e.Config.TeamProjects = map[string]home.TeamProject{}
		}
		e.Config.TeamProjects[id] = next
		changed = true
	}
	if !changed {
		return nil
	}
	return e.Home.SaveConfig(e.Config)
}

// ShareTrust writes what this machine trusts where the account's other
// machines find it (its recovery kit included, which brings back a machine
// that knows nothing). vs are the vaults it has open. An account with one
// device has no one to tell.
func (e *Engine) ShareTrust(ctx context.Context, vs []*Vault) error {
	return e.shareTrust(ctx, vs, true)
}

// shareTrust is ShareTrust; without create it makes no account vault.
func (e *Engine) shareTrust(ctx context.Context, vs []*Vault, create bool) error {
	if len(e.Chain.Devices()) < 2 {
		return nil
	}
	mine, err := e.trusts()
	if err != nil || len(mine.Accounts)+len(mine.Projects) == 0 {
		return err
	}
	for _, v := range vs {
		if t, ok := mine.Projects[v.Shared]; ok && v.Mine() && v.Personal() {
			if err := v.addTrust(ctx, trustRecord{Projects: map[string]trustedProject{v.Shared: t}}); err != nil {
				return err
			}
		}
	}
	av := accountVaultOf(vs)
	if av == nil {
		limited := false
		if av, limited, err = e.accountVault(ctx); err != nil || limited {
			return err // a machine given chosen projects only: it can't tell the others
		}
	}
	if av == nil && !create {
		return nil
	}
	if av == nil {
		// Making one changes nothing about who gets new projects: without
		// it, that's every machine too.
		var to []string
		for _, d := range e.Chain.Devices() {
			to = append(to, d.ID)
		}
		if av, err = e.createVault(ctx, projectMeta{Kind: kindAccount}, to); err != nil {
			return err
		}
	}
	return av.addTrust(ctx, mine)
}

// addTrust adds what r has and v's record doesn't.
func (v *Vault) addTrust(ctx context.Context, r trustRecord) error {
	for try := 0; ; try++ {
		cur := v.trustRecord()
		next := trustRecord{Accounts: maps.Clone(cur.Accounts), Projects: maps.Clone(cur.Projects)}
		for a, name := range r.Accounts {
			if next.Accounts[a] == "" {
				next.Accounts[a] = name
			}
		}
		for id, t := range r.Projects {
			had, ok := next.Projects[id]
			if !ok {
				had.Owner = t.Owner
			}
			if had.Owner != t.Owner {
				continue
			}
			if had.Via == "" {
				had.Via = t.Via
			}
			had.Runners = sorted(append(slices.Clone(had.Runners), t.Runners...))
			next.Projects[id] = had
		}
		was, _ := json.Marshal(cur)
		b, err := json.Marshal(next)
		if err != nil || string(was) == string(b) {
			return err
		}
		var base uint64
		if l := v.Latest(trustPath); l != nil {
			base = l.Seq
		}
		_, err = v.write(ctx, vaultlog.OpPut, trustPath, b, base)
		if errors.Is(err, ErrMoved) && try < maxTries {
			if err := v.refresh(ctx); err != nil {
				return err
			}
			continue
		}
		return err
	}
}
