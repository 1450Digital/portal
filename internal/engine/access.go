package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/devicechain"
	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

// Who can read what.
//
// The relay shows each machine only its own keys, so every vault records who
// holds its current key: the newest of an access list (accessPath, written
// when a vault is made or a machine is given it) and a rotate entry (whose
// grants name every holder). A key rotation follows that record, so a
// machine never gains a project by someone else being removed.
//
// The account vault holds no files. Its holders are the machines that get
// every new project; a machine left out of it (`portal device new-projects
// <machine> off`, or approved for chosen projects only) gets only the
// projects it is given. Since only those machines can read it, a machine
// that was limited can't undo its own limit.

const accessPath = ".portal/access.json"

const kindAccount = "account"

type accessList struct {
	Devices []string `json:"devices"`
}

// Access returns the active devices that hold the vault's current key, as
// recorded in the vault, oldest on the account first. On a team project the
// record covers the owner's machines, and every active machine of each
// member holds the project too, after the owner's.
func (v *Vault) Access() []string {
	own := v.e.chains().Account(v.owner())
	if own == nil {
		return nil
	}
	out := v.ownerAccess(own)
	for _, m := range v.mem.list.Members {
		if st := v.e.chains().Account(m.Account); st != nil {
			for _, d := range st.Devices() {
				out = append(out, d.ID)
			}
		}
	}
	return out
}

// ownerAccess is Access for the owner's machines (own is its chain).
func (v *Vault) ownerAccess(own *devicechain.State) []string {
	var ids []string
	var since uint64 // chain seq the record was written at
	rec := v.Latest(accessPath)
	rot := v.lastRotate()
	switch {
	case rot != nil && (rec == nil || rot.Seq > rec.Seq):
		var p rotatePayload
		if json.Unmarshal(rot.Ciphertext, &p) == nil {
			for _, g := range p.Grants {
				ids = append(ids, g.RecipientID)
			}
		}
		since = rot.ChainSeq
	case rec != nil && rec.Op == vaultlog.OpPut:
		var l accessList
		if json.Unmarshal(rec.Content, &l) == nil {
			ids = l.Devices
		}
		since = v.entries[rec.Seq-1].ChainSeq
	default:
		// Made before access was recorded: it was granted to every device.
		for _, d := range own.Devices() {
			ids = append(ids, d.ID)
		}
	}
	if rec != nil && v.accountOf(rec.Author) != own.AccountID {
		since = 0 // the chain seq is on another account's chain
	}
	var out []string
	for _, d := range own.Devices() {
		// A device added to the account after the record was written was
		// given the vault by a build that keeps no record (alpha.3 and
		// earlier): count it in. Approving a machine for chosen projects
		// rewrites the record of every other vault, so it is never one.
		if slices.Contains(ids, d.ID) || (since > 0 && own.AddedAt(d.ID) > since) {
			out = append(out, d.ID)
		}
	}
	return out
}

func (v *Vault) lastRotate() *vaultlog.Entry {
	for i := len(v.entries) - 1; i >= 0; i-- {
		if v.entries[i].Op == vaultlog.OpRotate {
			return &v.entries[i]
		}
	}
	return nil
}

// setAccess records the vault's holders as change(current) returns them,
// retrying on a race with another writer.
func (v *Vault) setAccess(ctx context.Context, change func([]string) []string) error {
	if !v.Mine() {
		return nil // the owner keeps the record of its own machines
	}
	for try := 0; ; try++ {
		cur := v.ownerAccess(v.e.Chain)
		next := slices.Clone(change(cur))
		if !slices.Contains(next, v.e.Device.ID()) {
			next = append(next, v.e.Device.ID())
		}
		var base uint64
		if l := v.Latest(accessPath); l != nil {
			base = l.Seq
			if slices.Equal(sorted(cur), sorted(next)) {
				return nil
			}
		}
		next = slices.DeleteFunc(next, func(id string) bool { _, ok := v.e.Chain.Device(id); return !ok })
		b, _ := json.Marshal(accessList{Devices: v.e.inChainOrder(next)})
		_, err := v.write(ctx, vaultlog.OpPut, accessPath, b, base)
		if errors.Is(err, ErrMoved) && try < 3 {
			if err := v.refresh(ctx); err != nil {
				return err
			}
			continue
		}
		return err
	}
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return slices.Compact(s)
}

// devices returns the active devices among ids, this account's first, each
// account's in chain order.
func (e *Engine) devices(ids []string) []pcrypto.DevicePublic {
	var out []pcrypto.DevicePublic
	for _, st := range e.chains() {
		for _, d := range st.Devices() {
			if slices.Contains(ids, d.ID) {
				out = append(out, d)
			}
		}
	}
	return out
}

func (e *Engine) inChainOrder(ids []string) []string {
	var out []string
	for _, d := range e.devices(ids) {
		out = append(out, d.ID)
	}
	return out
}

// GiveAccess hands d every key of the vault this machine holds, so it can
// read the history too, and records it as a holder.
func (e *Engine) GiveAccess(ctx context.Context, v *Vault, d pcrypto.DevicePublic) error {
	if _, ok := e.Chain.Device(d.ID); !ok {
		return fmt.Errorf("no active machine with id %s", d.ID)
	}
	if v.everShared() || !v.Mine() {
		// This account's copy goes with a team project.
		pv, err := e.personalVault(ctx, v, false)
		if err != nil {
			return err
		}
		if pv != nil {
			if err := e.GiveAccess(ctx, pv, d); err != nil {
				return err
			}
		}
	}
	if !v.Mine() {
		// A teammate's project: every machine of a member holds it, and
		// the environments the member reads.
		if err := e.grantKeys(ctx, v, d); err != nil {
			return err
		}
		return e.eachEnv(ctx, v, func(ev *Vault) error {
			if slices.Contains(ev.Access(), d.ID) {
				return nil
			}
			return e.GiveAccess(ctx, ev, d)
		})
	}
	if err := e.mayAdmin(v); err != nil {
		return err
	}
	if err := e.grantKeys(ctx, v, d); err != nil {
		return err
	}
	if err := v.setAccess(ctx, func(cur []string) []string { return append(cur, d.ID) }); err != nil {
		return err
	}
	if err := e.inheritFollowers(ctx, v, d.ID); err != nil {
		return err
	}
	return e.eachEnv(ctx, v, func(ev *Vault) error {
		if slices.Contains(ev.Access(), d.ID) || (v.Environments().entry(ev.Environment).Restricted && !IsRecoveryKit(d)) {
			return nil // a restricted one goes to the machines chosen (`--env`), and the recovery kit
		}
		return e.GiveAccess(ctx, ev, d)
	})
}

// eachEnv runs fn on every environment of the project v (none if v is
// itself an environment's vault).
func (e *Engine) eachEnv(ctx context.Context, v *Vault, fn func(*Vault) error) error {
	if v.Kind != "" {
		return nil
	}
	for _, en := range v.Environments().Envs {
		ev, err := e.EnvVault(ctx, v, en.Name)
		if errors.Is(err, ErrNoAccess) {
			continue // a machine that runs it moves it along
		}
		if err != nil {
			return err
		}
		if err := fn(ev); err != nil {
			return err
		}
	}
	return nil
}

// grantKeys hands d every key of v this machine holds.
func (e *Engine) grantKeys(ctx context.Context, v *Vault, d pcrypto.DevicePublic) error {
	var gs []vault.Grant
	for _, k := range v.EpochKeys() {
		g, err := k.GrantTo(e.Device, d)
		if err != nil {
			return err
		}
		gs = append(gs, g)
	}
	if len(gs) == 0 {
		return ErrNoAccess
	}
	return e.Client.PutGrants(ctx, v.ID, gs)
}

// RemoveAccess moves the vault to a new key that d doesn't get. d keeps what
// it could already read; it sees nothing written from now on.
func (e *Engine) RemoveAccess(ctx context.Context, v *Vault, d pcrypto.DevicePublic) error {
	if d.ID == e.Device.ID() {
		return ErrSelf
	}
	if IsRecoveryKit(d) {
		return errors.New("the recovery kit holds every project, so it can bring them all back: replace it with `portal recovery-kit new` instead")
	}
	if err := e.mayAdmin(v); err != nil {
		return err
	}
	if v.everShared() {
		if pv, err := e.personalVault(ctx, v, false); err != nil {
			return err
		} else if pv != nil {
			if err := e.RemoveAccess(ctx, pv, d); err != nil {
				return err
			}
		}
	}
	if err := e.eachEnv(ctx, v, func(ev *Vault) error {
		if !slices.Contains(ev.Access(), d.ID) {
			return nil
		}
		return e.RemoveAccess(ctx, ev, d)
	}); err != nil {
		return err
	}
	_, err := v.rotate(ctx,
		func() bool { return slices.Contains(v.Access(), d.ID) },
		func() []string { return slices.DeleteFunc(v.Access(), func(id string) bool { return id == d.ID }) })
	return err
}

// --- which machines get new projects ---------------------------------------

// ErrLimited: this machine gets only the projects it is given, so it can't
// see or change which machines get new ones.
var ErrLimited = errors.New("this machine only gets the projects it's given, so it can't change this: use a machine that gets every new project")

// accountVault opens the account vault. Nil if there is none, or this
// machine can't read it (limited is then true if there seems to be one).
func (e *Engine) accountVault(ctx context.Context) (av *Vault, limited bool, err error) {
	o, err := e.OpenAll(ctx)
	if err != nil {
		return nil, false, err
	}
	for _, id := range sortedKeys(o.Failed) {
		// A teammate's that can't be opened says nothing about this account's.
		if e.Client.Owner(id) == e.Config.AccountID {
			return nil, false, o.Failed[id]
		}
	}
	vs := o.Vaults
	if av := accountVaultOf(vs); av != nil {
		return av, false, nil
	}
	// Unreadable vaults: one of them may be the account vault.
	infos, err := e.Client.Vaults(ctx)
	own := 0
	for _, i := range infos {
		if i.Owner == "" || i.Owner == e.Config.AccountID {
			own++
		}
	}
	mine := 0
	for _, v := range vs {
		if v.Mine() {
			mine++
		}
	}
	if err == nil && own > mine {
		limited = true
	}
	return nil, limited, nil
}

// accountVaultOf returns the account vault among vs, or nil. Two machines
// may have made one at once: the lowest ID wins.
func accountVaultOf(vs []*Vault) (av *Vault) {
	for _, v := range vs {
		if v.Kind == kindAccount && v.Mine() && (av == nil || v.ID < av.ID) {
			av = v
		}
	}
	return av
}

// NewProjectMachines returns the devices a new project is granted to: this
// machine, every recovery kit, and the machines that get new projects.
func (e *Engine) NewProjectMachines(ctx context.Context) ([]string, error) {
	out := []string{e.Device.ID()}
	for _, d := range e.Chain.Devices() {
		if IsRecoveryKit(d) {
			out = append(out, d.ID)
		}
	}
	av, limited, err := e.accountVault(ctx)
	if err != nil {
		return nil, err
	}
	switch {
	case av != nil:
		out = append(out, av.Access()...)
	case limited:
		// This machine was limited, so it can't read who gets new projects.
		// Give it to those that can read everything it can: never to a
		// machine that was itself limited from one of them.
		vs, err := e.ReadableVaults(ctx)
		if err != nil {
			return nil, err
		}
		for _, d := range e.Chain.Devices() {
			all := true
			for _, v := range vs {
				all = all && slices.Contains(v.Access(), d.ID)
			}
			if all {
				out = append(out, d.ID)
			}
		}
	default:
		for _, d := range e.Chain.Devices() {
			out = append(out, d.ID)
		}
	}
	return e.inChainOrder(out), nil
}

// GetsNewProjects reports, per active device, whether it gets new projects.
func (e *Engine) GetsNewProjects(ctx context.Context) (map[string]bool, error) {
	ids, err := e.NewProjectMachines(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, d := range e.Chain.Devices() {
		out[d.ID] = slices.Contains(ids, d.ID)
	}
	return out, nil
}

// SetGetsNewProjects chooses whether d gets every new project. Turning it off
// changes nothing about the projects d already has.
func (e *Engine) SetGetsNewProjects(ctx context.Context, d pcrypto.DevicePublic, on bool) error {
	if _, ok := e.Chain.Device(d.ID); !ok {
		return fmt.Errorf("no active machine with id %s", d.ID)
	}
	if IsRecoveryKit(d) {
		return errors.New("the recovery kit always gets every project")
	}
	if d.ID == e.Device.ID() && !on {
		return errors.New("turn this off from another machine: this one would lose the right to turn it back on")
	}
	av, limited, err := e.accountVault(ctx)
	switch {
	case err != nil:
		return err
	case limited:
		return ErrLimited
	case e.Config.Follower():
		return errors.New("this machine is a follower, so it can't choose which machines get new projects: do it from a machine that sends")
	case av == nil && on:
		return nil // no account vault yet: every machine gets new projects
	case av == nil:
		var to []string
		for _, x := range e.Chain.Devices() {
			if x.ID != d.ID {
				to = append(to, x.ID)
			}
		}
		_, err := e.createVault(ctx, projectMeta{Kind: kindAccount}, to)
		return err
	case on:
		if slices.Contains(av.Access(), d.ID) {
			return nil
		}
		return e.GiveAccess(ctx, av, d)
	}
	return e.RemoveAccess(ctx, av, d)
}
