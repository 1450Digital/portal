package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/1450digital/portal/internal/vaultlog"
)

// Who does what in a project (SYNC-RULES.md §4.8, A1).
//
// A project's policy says which machines are followers (they receive every
// change but keep their own edits until `portal push`) and which may settle
// a conflict with their own value. It is a file in the project's vault,
// policyPath, so it is signed by the machine that wrote it and every reader
// works out the same answer from the log.
//
// The machines that aren't followers are the project's admins. A version of
// the policy counts only if an admin under the version before it wrote it,
// or if it only makes its writer a follower: a machine can always step down,
// never step up. So a VPS made a follower from the laptop can't make itself
// a source again, and if a changed build writes that anyway, every machine
// (the VPS included) ignores it.
//
// Within one account every machine still holds the project's key and the
// account's device chain, so this binds machines that run Portal as built;
// T1's member roles are what bind another person.

const policyPath = ".portal/policy.json"

// Policy is a project's rules. The zero value: every machine is a source
// and may settle conflicts.
type Policy struct {
	Followers []string `json:"followers,omitempty"`
	// Settlers may settle a conflict with their own value. Empty: every
	// machine that isn't a follower.
	Settlers []string `json:"settlers,omitempty"`
}

// Follower reports whether the policy makes id a follower.
func (p Policy) Follower(id string) bool { return slices.Contains(p.Followers, id) }

// Admin reports whether id may change the policy and who reads the project.
func (p Policy) Admin(id string) bool { return !p.Follower(id) }

// MaySettle reports whether id may settle a conflict with its own value.
// Anyone may take the shared value, or keep its own as a machine value.
func (p Policy) MaySettle(id string) bool {
	return p.Admin(id) && (len(p.Settlers) == 0 || slices.Contains(p.Settlers, id))
}

func (p Policy) clone() Policy {
	return Policy{Followers: slices.Clone(p.Followers), Settlers: slices.Clone(p.Settlers)}
}

func (p Policy) equal(q Policy) bool {
	return slices.Equal(sorted(p.Followers), sorted(q.Followers)) && slices.Equal(sorted(p.Settlers), sorted(q.Settlers))
}

// stepsDown reports whether next differs from prev only by making id a
// follower (and so no longer a settler).
func stepsDown(prev, next Policy, id string) bool {
	want := Policy{Followers: append(slices.Clone(prev.Followers), id), Settlers: slices.DeleteFunc(slices.Clone(prev.Settlers), func(s string) bool { return s == id })}
	return next.equal(want) || next.equal(Policy{Followers: want.Followers, Settlers: prev.Settlers})
}

// policyState is the policy as the log so far makes it.
type policyState struct {
	p         Policy
	by        string
	at        time.Time
	mentioned map[string]bool // machines a counted version made followers
	ignored   []*Version      // versions written without the right to
}

// apply replays a version of the policy, and reports whether it counts.
func (st *policyState) apply(ver *Version, byAdmin bool) bool {
	var next Policy
	if ver.Op == vaultlog.OpPut && json.Unmarshal(ver.Content, &next) != nil {
		st.ignored = append(st.ignored, ver)
		return false
	}
	// Only the owner's and admins' machines set a project's rules (T1,
	// T2); any machine may step down.
	if !(byAdmin && st.p.Admin(ver.Author)) && !stepsDown(st.p, next, ver.Author) {
		st.ignored = append(st.ignored, ver)
		return false
	}
	st.p, st.by, st.at = next, ver.Author, ver.At
	if st.mentioned == nil {
		st.mentioned = map[string]bool{}
	}
	for _, id := range next.Followers {
		st.mentioned[id] = true
	}
	return true
}

// Policy returns the project's rules as the log makes them.
func (v *Vault) Policy() Policy { return v.pol.p.clone() }

// PolicySetBy returns the machine that wrote the policy in force, and when.
// Empty if it was never set.
func (v *Vault) PolicySetBy() (string, time.Time) { return v.pol.by, v.pol.at }

// IgnoredPolicy returns the versions of the policy that didn't count: each
// was written by a follower trying to change more than its own role.
func (v *Vault) IgnoredPolicy() []*Version { return slices.Clone(v.pol.ignored) }

// Follows reports whether this machine follows in v: it receives every
// change but keeps its own edits until `portal push`. The project's policy
// decides; for a project whose policy never named this machine, its own
// setting does (`portal join --follower`, SYNC-RULES.md R1) until the
// daemon records it there (RecordRole).
func (e *Engine) Follows(v *Vault) bool {
	if e.Config.InjectOnly() {
		return true
	}
	if v.pol.mentioned[e.Device.ID()] {
		return v.pol.p.Follower(e.Device.ID())
	}
	return e.Config.Follower()
}

// MaySettle reports whether this machine may settle v's conflicts with its
// own value.
func (e *Engine) MaySettle(v *Vault) bool {
	return !e.Follows(v) && v.pol.p.MaySettle(e.Device.ID())
}

// ErrNotAdmin: a follower asked to change who does what.
var ErrNotAdmin = errors.New("this machine is a follower in this project, so it can't change who reads it or who sends: do it from a machine that sends (`portal device role`, or the app)")

// ErrSettle: a machine that may not settle conflicts picked its own value.
var ErrSettle = errors.New("this machine may not settle conflicts in this project with its own value: take the shared value, or keep yours on this machine only (`portal resolve --each`). An admin chooses who settles (`portal access settle`)")

// ErrNotOwner: the project belongs to a teammate, who manages it.
type ErrNotOwner struct{ Owner, Role string }

func (e *ErrNotOwner) Error() string {
	return fmt.Sprintf("%s manages this project: you're a %s in it, so ask them", e.Owner, e.Role)
}

// mayAdmin returns ErrNotAdmin if this machine follows in v, and
// ErrNotOwner if v belongs to another account.
func (e *Engine) mayAdmin(v *Vault) error {
	if !v.Mine() {
		return &ErrNotOwner{Owner: v.accountName(v.owner()), Role: v.MyRole()}
	}
	if e.Follows(v) {
		return ErrNotAdmin
	}
	return nil
}

// RecordRole writes this machine's own follower setting into v's policy, if
// the policy has never named it: a follower steps down, which any machine
// may do. Afterwards the policy decides, so an admin can make it a source.
func (e *Engine) RecordRole(ctx context.Context, v *Vault) error {
	self := e.Device.ID()
	if v.Kind != "" || v.Deleted || !e.Config.Follower() || v.pol.mentioned[self] {
		return nil
	}
	return e.setPolicy(ctx, v, func(p Policy) Policy {
		p.Followers = append(p.Followers, self)
		p.Settlers = slices.DeleteFunc(p.Settlers, func(s string) bool { return s == self })
		return p
	})
}

// SetFollower makes id a follower in v, or a source.
func (e *Engine) SetFollower(ctx context.Context, v *Vault, id string, follower bool) error {
	if err := e.MaySetFollower(v, id, follower); err != nil {
		return err
	}
	return e.setPolicy(ctx, v, func(p Policy) Policy { return withFollower(p, id, follower) })
}

func withFollower(p Policy, id string, follower bool) Policy {
	p.Followers = slices.DeleteFunc(p.Followers, func(s string) bool { return s == id })
	if follower {
		p.Followers = append(p.Followers, id)
		p.Settlers = slices.DeleteFunc(p.Settlers, func(s string) bool { return s == id })
	}
	return p
}

// MaySetFollower says whether SetFollower would be refused, without
// writing anything: so a change to every project can be checked first,
// and made in none if any refuses it.
func (e *Engine) MaySetFollower(v *Vault, id string, follower bool) error {
	ds := e.devices([]string{id})
	if len(ds) == 0 {
		return errors.New("no active machine with that id")
	}
	if IsRecoveryKit(ds[0]) {
		return errors.New("the recovery kit has no files: it neither sends nor follows")
	}
	self := e.Device.ID()
	if !follower && id == self && e.Follows(v) {
		return ErrNotAdmin
	}
	if !(follower && id == self) {
		// Anyone may step down; the rest is the owner's and admins'.
		if err := e.mayRun(v); err != nil {
			return err
		}
	}
	if follower && !e.hasAdmin(v, withFollower(v.Policy(), id, true)) {
		return errNoSender(v)
	}
	return nil
}

func errNoSender(v *Vault) error {
	if v.everShared() {
		return errors.New("no machine of the project's owner or admins would send any more, and only one of theirs could change that: keep one that sends")
	}
	return errors.New("every machine that reads this project would be a follower, and then none could change that: keep one that sends")
}

// SetSettlers chooses which machines may settle v's conflicts with their
// own value. None: every machine that isn't a follower.
func (e *Engine) SetSettlers(ctx context.Context, v *Vault, ids []string) error {
	if err := e.mayRun(v); err != nil {
		return err
	}
	for _, id := range ids {
		if len(e.devices([]string{id})) == 0 {
			return errors.New("no active machine with that id")
		}
	}
	return e.setPolicy(ctx, v, func(p Policy) Policy {
		p.Settlers = ids
		return p
	})
}

// setPolicy writes v's policy as change(current) returns it, retrying on a
// race with another writer.
func (e *Engine) setPolicy(ctx context.Context, v *Vault, change func(Policy) Policy) error {
	self := e.Device.ID()
	for try := 0; ; try++ {
		cur := v.Policy()
		next := change(cur.clone())
		next.Followers = e.inChainOrder(next.Followers)
		next.Settlers = e.inChainOrder(next.Settlers)
		for _, f := range next.Followers {
			next.Settlers = slices.DeleteFunc(next.Settlers, func(s string) bool { return s == f })
		}
		if next.equal(cur) && v.Latest(policyPath) != nil {
			return nil
		}
		if !cur.Admin(self) && !stepsDown(cur, next, self) {
			return ErrNotAdmin
		}
		if !e.hasAdmin(v, next) {
			return errNoSender(v)
		}
		var base uint64
		if l := v.Latest(policyPath); l != nil {
			base = l.Seq
		}
		b, _ := json.Marshal(next)
		_, err := v.write(ctx, vaultlog.OpPut, policyPath, b, base)
		if errors.Is(err, ErrMoved) && try < 3 {
			if err := v.refresh(ctx); err != nil {
				return err
			}
			continue
		}
		return err
	}
}

// hasAdmin reports whether some machine that reads v, other than a
// recovery kit, is not a follower under p and belongs to an account that
// runs v (its owner or an admin). Only such a machine can make a follower
// a source again: a teammate's machine that sends can't, so it doesn't
// count.
func (e *Engine) hasAdmin(v *Vault, p Policy) bool {
	for _, d := range e.devices(v.Access()) {
		if !IsRecoveryKit(d) && p.Admin(d.ID) && v.manages(v.accountOf(d.ID)) {
			return true
		}
	}
	return false
}

// followersElsewhere returns the machines that follow in any project this
// machine reads, other than v.
func (e *Engine) followersElsewhere(ctx context.Context, v *Vault) ([]string, error) {
	vs, err := e.ReadableVaults(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, o := range vs {
		if o.ID != v.ID && o.Kind == "" && !o.Deleted {
			out = append(out, o.Policy().Followers...)
		}
	}
	return sorted(out), nil
}

// inheritFollowers makes the machines that follow elsewhere followers in v
// too (a new project, or one just given to them), so a machine an admin
// made a follower doesn't send from the next project it gets.
func (e *Engine) inheritFollowers(ctx context.Context, v *Vault, only string) error {
	fs, err := e.followersElsewhere(ctx, v)
	if err != nil || len(fs) == 0 || e.Follows(v) {
		return err
	}
	return e.setPolicy(ctx, v, func(p Policy) Policy {
		for _, id := range fs {
			if (only == "" || id == only) && id != e.Device.ID() && !p.Follower(id) {
				p.Followers = append(p.Followers, id)
			}
		}
		return p
	})
}
