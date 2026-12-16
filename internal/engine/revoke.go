package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	pcrypto "github.com/1450digital/portal/internal/crypto"
	"github.com/1450digital/portal/internal/relayclient"
	"github.com/1450digital/portal/internal/vault"
	"github.com/1450digital/portal/internal/vaultlog"
)

// rotatePayload is a rotate entry's content: the new epoch's key sealed to
// every device still on the account. Carrying it in the log makes claiming
// the epoch and handing out its key one atomic append (PROTOCOL.md §5.3).
type rotatePayload struct {
	Grants []vault.Grant `json:"grants"`
	// Chains is the head of each account's chain the rotating machine had
	// verified: where the epoch began, per account (PROTOCOL.md §5.7).
	Chains map[string]uint64 `json:"chains,omitempty"`
}

// ErrSelf is returned when asked to remove the machine doing the removing.
var ErrSelf = errors.New("this is the machine you're on: remove it from another machine")

// EpochKeys returns the vault's keys this machine holds, oldest epoch first.
func (v *Vault) EpochKeys() []*vault.Key {
	out := make([]*vault.Key, 0, len(v.keys))
	for _, k := range v.keys {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Epoch < out[j].Epoch })
	return out
}

// NeedsRotation reports whether a device was revoked after the current epoch
// began, so the key it may hold still encrypts new writes.
func (v *Vault) NeedsRotation() bool {
	if v.head.Seq == 0 {
		return false
	}
	for _, st := range v.e.chains() {
		if !slices.Contains(v.accounts(), st.AccountID) {
			continue
		}
		start, ok := v.epochStarts[st.AccountID]
		if !ok && st.AccountID == v.e.Config.AccountID {
			start = v.epochStart
		}
		if st.LastRevoke() > start {
			return true
		}
	}
	return false
}

// RotateIfNeeded moves the vault to a fresh key if a device was revoked since
// its epoch began. Any machine holding the vault does it; if two race, the
// relay accepts one rotate and the other sees it's no longer needed.
func (v *Vault) RotateIfNeeded(ctx context.Context) (bool, error) {
	if !v.Manages() {
		return false, nil // the owner's and admins' machines rotate a team project
	}
	return v.rotate(ctx, v.NeedsRotation, v.Access)
}

// rotate moves the vault to a fresh key, sealed to the devices to returns
// (and this one), while need says so. need and to are asked again after a
// race, against the vault as it then stands.
func (v *Vault) rotate(ctx context.Context, need func() bool, to func() []string) (bool, error) {
	for attempt := 0; ; attempt++ {
		if !need() {
			return false, nil
		}
		k, err := v.currentKey()
		if err != nil {
			return false, err
		}
		next, err := k.Rotate()
		if err != nil {
			return false, err
		}
		p := rotatePayload{Chains: map[string]uint64{}}
		for _, st := range v.e.chains() {
			if slices.Contains(v.accounts(), st.AccountID) {
				p.Chains[st.AccountID] = st.Seq
			}
		}
		for _, d := range v.e.devices(append(v.sealTo(to()), v.e.Device.ID())) {
			g, err := next.GrantTo(v.e.Device, d)
			if err != nil {
				return false, err
			}
			p.Grants = append(p.Grants, g)
		}
		body, err := json.Marshal(p)
		if err != nil {
			return false, err
		}
		en := vaultlog.Sign(v.e.Device, v.ID, v.head, v.e.Chain.Seq,
			vaultlog.Draft{Op: vaultlog.OpRotate, Epoch: next.Epoch, Ciphertext: body}, v.e.Now())
		err = v.e.Client.Append(ctx, en)
		if _, conflict := relayclient.IsConflict(err); conflict && attempt < maxTries {
			if err := v.refresh(ctx); err != nil {
				return false, err
			}
			continue
		}
		if err != nil {
			return false, err
		}
		if err := v.apply(&en); err != nil {
			return false, err
		}
		// Only the winner of the log append publishes the grants separately,
		// so the relay never holds two different keys for one epoch.
		if err := v.e.Client.PutGrants(ctx, v.ID, p.Grants); err != nil {
			return true, err
		}
		for _, g := range p.Grants {
			if g.RecipientID == v.e.Device.ID() {
				v.grants = append(v.grants, g)
			}
		}
		_ = v.publishReceipt(ctx)
		return true, v.saveCache()
	}
}

// FindDevice resolves a device by name or ID among active devices.
func (e *Engine) FindDevice(nameOrID string) (pcrypto.DevicePublic, error) {
	var found []pcrypto.DevicePublic
	for _, d := range e.Chain.Devices() {
		if d.ID == nameOrID || strings.EqualFold(d.Name, nameOrID) {
			found = append(found, d)
		}
	}
	switch len(found) {
	case 0:
		return pcrypto.DevicePublic{}, fmt.Errorf("no machine called %q on this account (see `portal device ls`)", nameOrID)
	case 1:
		return found[0], nil
	}
	return pcrypto.DevicePublic{}, fmt.Errorf("%d machines are called %q: use the id from `portal device ls`", len(found), nameOrID)
}

// RevokeResult says what a revocation did.
type RevokeResult struct {
	Device  pcrypto.DevicePublic `json:"-"`
	Name    string               `json:"name"`
	Rotated []string             `json:"rotated"` // projects moved to a new key from this machine
	// Exposed lists, per project, the env keys the removed machine could read:
	// the real secrets to change at their source.
	Exposed map[string][]string `json:"exposed"`
}

// RevokeDevice removes a machine from the account and moves every vault this
// machine holds to a new key. Vaults this machine can't open are rotated by
// the next machine that syncs them (daemons check on every sync).
func (e *Engine) RevokeDevice(ctx context.Context, id string) (*RevokeResult, error) {
	d, ok := e.Chain.Device(id)
	if !ok {
		return nil, fmt.Errorf("no active machine with id %s", id)
	}
	if d.ID == e.Device.ID() {
		return nil, ErrSelf
	}
	// What it could read, before the vaults move on: for the rotate prompt.
	res := &RevokeResult{Device: d, Name: d.Name, Exposed: map[string][]string{}}
	vs, err := e.ReadableVaults(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range vs {
		if !slices.Contains(v.Access(), d.ID) {
			continue // it never had this one
		}
		name := v.ProjectID
		for _, p := range v.Paths() {
			if strings.HasPrefix(p, ReservedPrefix) {
				continue
			}
			for _, k := range v.Keys(p) {
				res.Exposed[name] = append(res.Exposed[name], k.Key)
			}
		}
	}
	for attempt := 0; ; attempt++ {
		l, err := e.Chain.NewRevoke(e.Device, d.ID, e.Now())
		if err != nil {
			return nil, err
		}
		err = e.Client.AppendLink(ctx, l)
		if _, conflict := relayclient.IsConflict(err); conflict && attempt < 2 {
			if err := e.SyncChain(ctx); err != nil {
				return nil, err
			}
			if _, still := e.Chain.Device(d.ID); !still {
				break // someone else removed it
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		break
	}
	if err := e.SyncChain(ctx); err != nil {
		return nil, err
	}
	if vs, err = e.openVaults(ctx); err != nil {
		return res, err
	}
	for _, v := range vs {
		rotated, err := v.RotateIfNeeded(ctx)
		if err != nil {
			return res, fmt.Errorf("rotating %s: %w", v.ProjectID, err)
		}
		if rotated && v.Kind == "" && !v.Deleted {
			res.Rotated = append(res.Rotated, v.ProjectID)
		}
	}
	return res, nil
}
