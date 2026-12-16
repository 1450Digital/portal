package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/1450digital/portal/internal/relayclient"
	"github.com/1450digital/portal/internal/update"
	"github.com/1450digital/portal/internal/vaultlog"
	"github.com/1450digital/portal/internal/version"
)

// ErrForked means another machine has verified a different history for a
// vault than the relay is showing this one: the relay is lying to one of
// them.
var ErrForked = errors.New("SECURITY: another machine has seen a different history for this vault than the relay is showing this one")

// Lag is a machine that has verified more of a vault's log than the relay
// is giving this one: the relay is withholding entries.
type Lag struct {
	Device string // display name
	Seq    uint64 // what that machine has seen
	Have   uint64 // what this machine got
}

func (l Lag) String() string {
	return fmt.Sprintf("the relay is holding back %d %s that %s has seen", l.Seq-l.Have, plural(int(l.Seq-l.Have), "change", "changes"), l.Device)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// crossCheck compares this machine's verified log with every other machine's
// signed head receipt (PROTOCOL.md §5.6), then publishes its own.
//
//   - A receipt at or below our head must name the same entry hash: anything
//     else is a fork (ErrForked).
//   - A receipt above our head after a refetch means entries are withheld
//     from us; recorded in v.Withheld, not fatal.
//   - A device's receipt never goes backwards: an older one than we've seen
//     before means the relay is replaying it (also withholding).
func (v *Vault) crossCheck(ctx context.Context) error {
	rs, err := v.e.Client.Receipts(ctx, v.ID)
	if err != nil {
		return err
	}
	if v.seen == nil {
		v.seen = map[string]uint64{}
	}
	me := v.e.Device.ID()
	v.Withheld = nil
	v.receipts = map[string]vaultlog.Receipt{}
	v.machineVersions = map[string]string{}
	refetched := false
	for i := range rs {
		r := &rs[i]
		if vaultlog.VerifyReceipt(r, v.ID, v.e.chains()) != nil {
			continue // unsigned junk proves nothing either way
		}
		claimed := max(r.Seq, v.seen[r.DeviceID])
		if r.Seq > 0 && r.Seq <= v.head.Seq {
			if !bytes.Equal(v.entries[r.Seq-1].Hash(), r.Hash) {
				return fmt.Errorf("%w (%s, entry %d)", ErrForked, v.DeviceName(r.DeviceID), r.Seq)
			}
		}
		if claimed > v.head.Seq && !refetched {
			refetched = true
			if err := v.fetch(ctx); err != nil {
				return err
			}
			if r.Seq > 0 && r.Seq <= v.head.Seq && !bytes.Equal(v.entries[r.Seq-1].Hash(), r.Hash) {
				return fmt.Errorf("%w (%s, entry %d)", ErrForked, v.DeviceName(r.DeviceID), r.Seq)
			}
		}
		if claimed > v.head.Seq && r.DeviceID != me {
			v.Withheld = append(v.Withheld, Lag{Device: v.DeviceName(r.DeviceID), Seq: claimed, Have: v.head.Seq})
		}
		v.seen[r.DeviceID] = claimed
		v.receipts[r.DeviceID] = *r
		if ver := r.VerifiedVersion(v.e.chains()); ver != "" {
			v.machineVersions[r.DeviceID] = ver
			v.versionsServed = true
		}
	}
	return v.publishReceipt(ctx)
}

// publishReceipt signs and publishes this machine's head, if it is newer
// than the last one published.
func (v *Vault) publishReceipt(ctx context.Context) error {
	if v.seen == nil {
		v.seen = map[string]uint64{}
	}
	me := v.e.Device.ID()
	// Republish an unchanged head now and then: the receipt's time is how
	// other machines know this one is still around (the app's "offline 3h").
	mine, ok := v.receipts[me]
	stale := ok && v.e.Now().Unix()-mine.IssuedAt > int64(ReceiptHeartbeat/time.Second)
	// A receipt from another version (before an update) is republished at
	// once, so other machines see this one's version.
	moved := ok && mine.Version != version.Version
	if v.head.Seq <= v.seen[me] && !stale && !moved {
		return nil
	}
	r := vaultlog.SignReceipt(v.e.Device, v.ID, v.head, v.e.Now())
	r.SignVersion(v.e.Device, version.Version)
	// 409: the relay holds a newer receipt from us (another process on
	// this machine got there first). Nothing to do.
	err := v.e.Client.PutReceipt(ctx, r)
	var api *relayclient.APIError
	if err != nil && !(errors.As(err, &api) && api.Status == 409) {
		return err
	}
	v.seen[me] = v.head.Seq
	if v.receipts != nil {
		v.receipts[me] = r
	}
	return nil
}

// MachineVersions returns the Portal version each machine's receipt on v
// reports (machines from before alpha.7 report none), and whether the
// relay passes versions on: if not, nothing can be said either way.
func (v *Vault) MachineVersions() (map[string]string, bool) {
	return maps.Clone(v.machineVersions), v.versionsServed
}

// OlderMachines lists the machines with access to v whose receipts report
// no version: they run Portal from before environments (alpha.6 or
// earlier), and a revocation from them moves only the project's own vault
// to a new key (SYNC-RULES §4.10). Nil when the relay doesn't pass
// versions on. Machines that never synced v aren't listed.
func (v *Vault) OlderMachines() []string {
	if !v.versionsServed {
		return nil
	}
	var out []string
	for _, id := range v.Access() {
		if _, ok := v.receipts[id]; ok && v.machineVersions[id] == "" {
			out = append(out, id)
		}
	}
	return out
}

// teamsSince is the first release that knows teams that span projects.
const teamsSince = "v0.1.0-alpha.10"

// OlderForTeams lists the machines that run the project v (its owner's and
// admins' that send) on a Portal from before teams: they can't bring the
// project in line when a team changes, and may rewrite its member list
// (SYNC-RULES §4.11). Nil when the relay doesn't pass versions on.
func (v *Vault) OlderForTeams() []string {
	if !v.versionsServed {
		return nil
	}
	var out []string
	for _, id := range v.Access() {
		if _, ok := v.receipts[id]; !ok || !v.manages(v.e.accountOf(id)) || !v.pol.p.Admin(id) {
			continue
		}
		if ver := v.machineVersions[id]; ver == "" || update.Before(ver, teamsSince) {
			out = append(out, id)
		}
	}
	return out
}

// ReceiptHeartbeat is how old this machine's receipt may get before a sync
// republishes it unchanged.
const ReceiptHeartbeat = 5 * time.Minute

func isUnreachable(err error) bool { return relayclient.IsUnreachable(err) }
