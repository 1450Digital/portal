package engine

// Environments on team projects (SYNC-RULES §4.10, E1b).
//
// An environment's vault has its own member list, like a project's: who
// reads it and with what role. It follows the project's team:
//
//   - an open environment is read by everyone in the project, with their
//     project role (a service machine invited to chosen environments only
//     reads those);
//   - a restricted one by the owner and the admins, and members granted by
//     name, each at most at their project role.
//
// The owner's and admins' machines keep each environment's list in line
// with the project's (syncEnvTeams): after every change to the team, and
// whenever the daemon sees the project's list move on, which also covers a
// change made by an older client that knows nothing of environments. Taking
// someone out of an environment moves it to a new key.
//
// A vault is filed on the relay under the account that made it, so on a
// shared project only the owner adds and removes environments; the admins
// map branches, restrict, grant and revoke.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/vaultlog"
)

type vouchers struct {
	mu sync.Mutex
	m  map[string][]string
}

func (e *Engine) vouchersFor(id string) []string {
	e.envAdmins.mu.Lock()
	defer e.envAdmins.mu.Unlock()
	return append(slices.Clone(e.envAdmins.m[id]), e.Config.TeamProjects[id].Runners...)
}

func (e *Engine) setVouchers(id string, admins []string) {
	e.envAdmins.mu.Lock()
	defer e.envAdmins.mu.Unlock()
	if e.envAdmins.m == nil {
		e.envAdmins.m = map[string][]string{}
	}
	e.envAdmins.m[id] = slices.Clone(admins)
}

// noteEnvs records, for each environment of project v, who its owner is
// and the project's admins: an environment's vault is read on their word
// until its own member list is in force (Vault.vouchers).
//
// Where a team is why this machine trusts the project's owner, that word
// covers the environments too, and is kept for the next run.
func (e *Engine) noteEnvs(v *Vault) error {
	if v.Kind != "" {
		return nil
	}
	changed := false
	for _, en := range v.envs.list.Envs {
		if o := v.owner(); o != e.Config.AccountID {
			e.Client.SetOwner(en.Vault, o)
			if t := e.Config.TeamProjects; t[v.ID].Owner == o && (t[en.Vault].Owner != o || !slices.Equal(t[en.Vault].Runners, v.mem.list.admins())) {
				t[en.Vault] = home.TeamProject{Owner: o, Runners: v.mem.list.admins()}
				changed = true
			}
		}
		e.setVouchers(en.Vault, v.mem.list.admins())
	}
	if !changed {
		return nil
	}
	return e.Home.SaveConfig(e.Config)
}

func roleRank(r string) int {
	switch r {
	case RoleOwner:
		return 4
	case RoleAdmin:
		return 3
	case RoleWriter:
		return 2
	case RoleReader:
		return 1
	}
	return 0
}

// serviceEnvs reports whether account is a service machine of v's project,
// and the environments it was invited to (empty: every open one).
func (v *Vault) serviceEnvs(account string) (bool, []string) {
	if m := v.mem.list.get(account); m != nil && v.isService(m) {
		return true, m.Envs
	}
	return false, nil
}

// sameTeam reports whether two member lists say the same.
func sameTeam(a, b memberList) bool {
	norm := func(l memberList) string {
		ms := slices.Clone(l.Members)
		sort.Slice(ms, func(i, j int) bool { return ms[i].Account < ms[j].Account })
		b, _ := json.Marshal(memberList{OwnerName: l.OwnerName, Members: ms})
		return string(b)
	}
	return norm(a) == norm(b)
}

func accountsOf(l memberList) map[string]bool {
	out := map[string]bool{}
	for _, m := range l.Members {
		out[m.Account] = true
	}
	return out
}

// syncEnvTeams brings every environment of dev's project this machine can
// run in line with the project's team (applyEnv). Only the owner's and
// admins' machines that send do it; for others it does nothing.
func (e *Engine) syncEnvTeams(ctx context.Context, dev *Vault) error {
	return e.syncEnvs(ctx, dev, nil)
}

// syncEnvs is syncEnvTeams with vaults already opened, by ID, to save
// opening them again. One environment failing doesn't stop the others.
func (e *Engine) syncEnvs(ctx context.Context, dev *Vault, opened *Opened) error {
	if dev.Kind != "" || dev.Deleted || !dev.everShared() || !dev.Manages() || e.Follows(dev) {
		return nil
	}
	var first error
	for _, en := range dev.Environments().Envs {
		var ev *Vault
		if opened != nil {
			ev = opened.get(en.Vault)
		}
		if ev == nil || ev.EnvOf != dev.ID || ev.Environment != en.Name {
			var err error
			ev, err = e.EnvVault(ctx, dev, en.Name)
			if errors.Is(err, ErrNoAccess) {
				continue
			}
			if err != nil {
				first = cmpOr(first, fmt.Errorf("environment %s: %w", en.Name, err))
				continue
			}
		}
		if err := e.applyEnv(ctx, dev, ev, en, nil); err != nil {
			first = cmpOr(first, fmt.Errorf("environment %s: %w", en.Name, err))
		}
	}
	return first
}

// EnvReaders lists who reads environment ev (the owner first), for display.
func (v *Vault) EnvReaders() []Member {
	out := []Member{{Account: v.owner(), Name: v.accountName(v.owner()), Role: RoleOwner}}
	return append(out, v.Members()...)
}

// --- restricting, granting, revoking -----------------------------------------

func (e *Engine) restrictedEnv(ctx context.Context, dev *Vault, name string) (*EnvEntry, *Vault, error) {
	if err := e.mayChangeEnvs(dev); err != nil {
		return nil, nil, err
	}
	en := dev.Environments().entry(name)
	if en == nil {
		return nil, nil, fmt.Errorf("%s has no environment called %s", dev.ProjectID, name)
	}
	if !en.Restricted {
		return nil, nil, fmt.Errorf("%s is open: everyone in the project reads it. `portal env restrict %s` keeps it to the admins and those you grant", name, name)
	}
	if !dev.everShared() {
		return nil, nil, fmt.Errorf("%s isn't shared with anyone yet: invite them to the project first (`portal team invite`)", dev.ProjectID)
	}
	ev, err := e.EnvVault(ctx, dev, name)
	if errors.Is(err, ErrNoAccess) {
		return nil, nil, fmt.Errorf("this machine can't read %s: run this on one that does", name)
	}
	return en, ev, err
}

// GrantEnv lets a member of the project read the restricted environment
// name, with role (default: their project role; never more).
func (e *Engine) GrantEnv(ctx context.Context, dev *Vault, name, who, role string) (Member, error) {
	en, ev, err := e.restrictedEnv(ctx, dev, name)
	if err != nil {
		return Member{}, err
	}
	m, err := dev.FindMember(who)
	if err != nil {
		return m, err
	}
	if m.Role == RoleAdmin {
		return m, fmt.Errorf("%s is an admin: admins read every environment", m.Name)
	}
	if m.Service {
		role = RoleReader
	}
	role = cmp.Or(role, m.Role)
	if role != RoleWriter && role != RoleReader {
		return m, fmt.Errorf("unknown role %q: writer or reader", role)
	}
	if roleRank(role) > roleRank(m.Role) {
		return m, fmt.Errorf("%s is a %s in the project: their role in %s can't be higher", m.Name, m.Role, name)
	}
	if dev.outOf(m.Account, en.Vault) {
		// Taken out of it by hand while a team still has it: no longer.
		if _, err := e.applyProject(ctx, dev, nil, func(p *teamPlan) error {
			x := p.at(m.Account)
			x.outEnvs = slices.DeleteFunc(x.outEnvs, func(id string) bool { return id == en.Vault })
			return nil
		}); err != nil {
			return m, err
		}
	}
	if err := e.applyEnv(ctx, dev, ev, *en, func(p *teamPlan) {
		p.at(m.Account).direct, p.at(m.Account).out = role, false
	}); err != nil {
		return m, err
	}
	if now := ev.mem.list.get(m.Account); now != nil {
		m.Role = now.Role // a team may give more
	}
	return m, nil
}

// outOf reports whether account was taken out of the environment with this
// vault by hand, while a team still has it.
func (v *Vault) outOf(account, env string) bool {
	p := v.teams.rec.person(account)
	return p != nil && slices.Contains(p.OutEnvs, env)
}

// RevokeEnv takes a member out of the restricted environment name: it
// moves to a new key their machines don't get. It returns the keys they
// could read until now.
func (e *Engine) RevokeEnv(ctx context.Context, dev *Vault, name, who string) (Member, []string, error) {
	en, ev, err := e.restrictedEnv(ctx, dev, name)
	if err != nil {
		return Member{}, nil, err
	}
	m, err := ev.FindMember(who)
	if err != nil {
		return m, nil, fmt.Errorf("%w in %s", err, name)
	}
	if m.Role == RoleAdmin {
		return m, nil, fmt.Errorf("%s is an admin: admins read every environment. Make them a writer first (`portal team role %s writer`)", m.Name, m.Name)
	}
	if svc, envs := dev.serviceEnvs(m.Account); svc && slices.Contains(envs, name) {
		return m, nil, fmt.Errorf("%s is a service machine invited to %s: take it out of the project (`portal team remove %s`)", m.Name, name, m.Name)
	}
	readable := ev.readable()
	var teams []string
	if in := dev.mem.list.get(m.Account); in != nil {
		_, teams = dev.envRole(in, *en, "")
	}
	if len(teams) > 0 {
		// A team brings them in: they stay out until granted again.
		if _, err := e.applyProject(ctx, dev, nil, func(p *teamPlan) error {
			if x := p.at(m.Account); !slices.Contains(x.outEnvs, en.Vault) {
				x.outEnvs = append(x.outEnvs, en.Vault)
			}
			return nil
		}); err != nil {
			return m, nil, err
		}
	}
	return m, readable, e.applyEnv(ctx, dev, ev, *en, func(p *teamPlan) { p.at(m.Account).direct = "" })
}

// RestrictEnv keeps the environment name to the owner, the admins and those
// granted from now on (restricted), or opens it to everyone in the project.
// Restricting starts with no one granted, and moves it to a new key.
func (e *Engine) RestrictEnv(ctx context.Context, dev *Vault, name string, restricted bool) error {
	if err := e.mayChangeEnvs(dev); err != nil {
		return err
	}
	if dev.Environments().entry(name) == nil {
		return fmt.Errorf("%s has no environment called %s", dev.ProjectID, name)
	}
	ev, err := e.EnvVault(ctx, dev, name)
	if errors.Is(err, ErrNoAccess) {
		return fmt.Errorf("this machine can't read %s: run this on one that does", name)
	}
	if err != nil {
		return err
	}
	if err := e.setEnvs(ctx, dev, func(l EnvList) (EnvList, error) {
		if en := l.entry(name); en != nil {
			en.Restricted = restricted
		}
		return l, nil
	}); err != nil {
		return err
	}
	en := *dev.Environments().entry(name)
	if dev.everShared() {
		if err := e.applyEnv(ctx, dev, ev, en, func(p *teamPlan) {
			for _, x := range p.people {
				if restricted {
					x.direct = "" // no one is granted at first
				}
			}
		}); err != nil {
			return err
		}
	}
	if restricted {
		return nil
	}
	// Open: it goes to the machines of this account that read the project.
	for _, id := range dev.Access() {
		if e.accountOf(id) != e.Config.AccountID || slices.Contains(ev.Access(), id) {
			continue
		}
		if d, ok := e.Chain.Device(id); ok {
			if err := e.GiveAccess(ctx, ev, d); err != nil {
				return err
			}
		}
	}
	return nil
}

// RemoveEnv takes an environment out of the project: checkouts on it go
// back to development (once nothing would be lost), and its branch rules
// go. Only the owner does it, as only the owner deletes a project.
func (e *Engine) RemoveEnv(ctx context.Context, dev *Vault, name string) error {
	if err := e.mayChangeEnvs(dev); err != nil {
		return err
	}
	if !dev.Mine() {
		return fmt.Errorf("only %s removes environments", dev.accountName(dev.owner()))
	}
	return e.setEnvs(ctx, dev, func(l EnvList) (EnvList, error) {
		if l.entry(name) == nil {
			return l, fmt.Errorf("%s has no environment called %s", dev.ProjectID, name)
		}
		l.Envs = slices.DeleteFunc(l.Envs, func(x EnvEntry) bool { return x.Name == name })
		l.Branches = slices.DeleteFunc(l.Branches, func(r BranchRule) bool { return r.Env == name })
		return l, nil
	})
}

// --- editing another environment ----------------------------------------------

// EditEnvFile shares new content for path in environment name of dev's
// project, without a checkout on it: `portal env edit`. base is the
// version the edit started from (ErrMoved if another came since).
func (e *Engine) EditEnvFile(ctx context.Context, dev *Vault, name, path string, content []byte, base uint64) (*Version, error) {
	ev, err := e.EnvVault(ctx, dev, name)
	if errors.Is(err, ErrNoAccess) {
		return nil, fmt.Errorf("this machine can't read %s", name)
	}
	if err != nil {
		return nil, err
	}
	if ev.everShared() && !ev.MayShare() {
		return nil, fmt.Errorf("you read %s but don't write it", name)
	}
	if strings.HasPrefix(path, ReservedPrefix) {
		return nil, fmt.Errorf("%s is Portal's own", path)
	}
	return ev.write(ctx, vaultlog.OpPut, path, content, base)
}

// EnvFile returns the newest version of path in environment name (nil if
// it has none), for editing.
func (e *Engine) EnvFile(ctx context.Context, dev *Vault, name, path string) (*Version, error) {
	ev, err := e.EnvVault(ctx, dev, name)
	if errors.Is(err, ErrNoAccess) {
		return nil, fmt.Errorf("this machine can't read %s", name)
	}
	if err != nil {
		return nil, err
	}
	l := ev.Latest(path)
	if l == nil || l.Op != vaultlog.OpPut {
		return nil, nil
	}
	return l, nil
}

// ownDevices are the devices of this account among ids.
func (e *Engine) ownDevices(ids []string) []string {
	var out []string
	for _, id := range ids {
		if _, ok := e.Chain.Device(id); ok {
			out = append(out, id)
		}
	}
	return out
}

// --- for the app ---------------------------------------------------------------

// MayChangeEnvs reports whether this machine may map branches, restrict,
// open, grant and revoke dev's environments: the owner's or an admin's,
// and not following there.
func (e *Engine) MayChangeEnvs(dev *Vault) bool { return e.mayChangeEnvs(dev) == nil }

// StillCopied lists the keys of environment ev's env files that still have
// the values they were copied with from the environment it started from.
// Names only.
func (e *Engine) StillCopied(ctx context.Context, dev, ev *Vault) []string {
	en := dev.Environments().entry(ev.Environment)
	if en == nil || en.From == "" {
		return nil
	}
	src, err := e.EnvVault(ctx, dev, en.From)
	if err != nil {
		return nil
	}
	var out []string
	for _, d := range diffVaults(src, ev) {
		if project.IsEnvFormat(d.Path) {
			out = append(out, d.Same...)
		}
	}
	return out
}
