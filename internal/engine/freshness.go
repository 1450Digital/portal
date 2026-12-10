package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mohamed-aalabou/portal/internal/relayclient"
	"github.com/mohamed-aalabou/portal/internal/vaultlog"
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
	refetched := false
	for i := range rs {
		r := &rs[i]
		if vaultlog.VerifyReceipt(r, v.ID, v.e.Chain) != nil {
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
	if v.head.Seq <= v.seen[me] && !stale {
		return nil
	}
	// 409: the relay holds a newer receipt from us (another process on
	// this machine got there first). Nothing to do.
	err := v.e.Client.PutReceipt(ctx, vaultlog.SignReceipt(v.e.Device, v.ID, v.head, v.e.Now()))
	var api *relayclient.APIError
	if err != nil && !(errors.As(err, &api) && api.Status == 409) {
		return err
	}
	v.seen[me] = v.head.Seq
	if v.receipts != nil {
		v.receipts[me] = vaultlog.Receipt{VaultID: v.ID, DeviceID: me, Seq: v.head.Seq, Hash: v.head.Hash, IssuedAt: v.e.Now().Unix()}
	}
	return nil
}

// ReceiptHeartbeat is how old this machine's receipt may get before a sync
// republishes it unchanged.
const ReceiptHeartbeat = 5 * time.Minute

func isUnreachable(err error) bool { return relayclient.IsUnreachable(err) }
