package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/vaultlog"
)

// Mask hides a secret for display, keeping just enough to tell values apart:
// a URL keeps everything but its password (hosts and ports are config, not
// secrets); a long value keeps four characters at each end, the way payment
// dashboards show the last four digits; a short one shows nothing.
func Mask(v string) string {
	const dots = "••••"
	if u, err := url.Parse(v); err == nil && u.Scheme != "" && u.Host != "" && !strings.Contains(u.Host, "@") {
		// user:password keeps the user; a lone user (https://TOKEN@host) is
		// the secret itself. Query strings often carry keys too.
		out := u.Scheme + "://"
		if u.User != nil {
			if _, has := u.User.Password(); has {
				out += u.User.Username() + ":" + dots + "@"
			} else {
				out += dots + "@"
			}
		}
		out += u.Host + u.EscapedPath()
		if u.RawQuery != "" {
			out += "?" + dots
		}
		return out
	}
	switch {
	case v == "":
		return `""`
	case len(v) <= 8:
		return strings.Repeat("•", len(v))
	case len(v) <= 16:
		return v[:2] + dots
	default:
		return v[:4] + dots + v[len(v)-4:]
	}
}

// FileChange is one version of a file, described by key names only.
type FileChange struct {
	Seq     uint64    `json:"seq"`
	Path    string    `json:"path"`
	Op      string    `json:"op"` // put, delete
	By      string    `json:"by"` // device name
	At      time.Time `json:"at"`
	Added   []string  `json:"added,omitempty"`
	Changed []string  `json:"changed,omitempty"`
	Removed []string  `json:"removed,omitempty"`
	// Machine, if set, names the machine whose own values (R4) this changed:
	// Added are keys it started keeping, Removed keys it gave back to the
	// shared value, Changed its own values it changed. Path is the file.
	Machine string `json:"machine,omitempty"`
	// Policy, if set, is a change to who does what in the project (A1).
	// Path is empty.
	Policy *PolicyChange `json:"policy,omitempty"`
}

// PolicyChange describes one version of a project's policy, by machine name.
type PolicyChange struct {
	Followers []string `json:"followers,omitempty"` // made followers
	Sources   []string `json:"sources,omitempty"`   // made sources
	// Settlers is who may now settle conflicts with their own value, if
	// that changed (SettlersChanged); empty means every source.
	Settlers        []string `json:"settlers,omitempty"`
	SettlersChanged bool     `json:"settlers_changed,omitempty"`
	// Ignored: written by a follower with no right to; it changed nothing.
	Ignored bool `json:"ignored,omitempty"`
}

func (v *Vault) policyChange(before, after Policy, ignored bool) *PolicyChange {
	names := func(ids []string) []string {
		var out []string
		for _, id := range ids {
			out = append(out, v.DeviceName(id))
		}
		return out
	}
	c := &PolicyChange{Ignored: ignored}
	for _, id := range after.Followers {
		if !before.Follower(id) {
			c.Followers = append(c.Followers, id)
		}
	}
	for _, id := range before.Followers {
		if !after.Follower(id) {
			c.Sources = append(c.Sources, id)
		}
	}
	c.Followers, c.Sources = names(c.Followers), names(c.Sources)
	if !slices.Equal(sorted(before.Settlers), sorted(after.Settlers)) {
		c.SettlersChanged, c.Settlers = true, names(after.Settlers)
	}
	return c
}

// KeyInfo is one key of an env file as it stands, with its value masked.
type KeyInfo struct {
	Key    string    `json:"key"`
	Masked string    `json:"masked"`
	At     time.Time `json:"at"` // last changed
	By     string    `json:"by"`
	// KeptBy names the machines that keep their own value for this key.
	KeptBy []string `json:"kept_by,omitempty"`
}

// History lists every change to user files, oldest first, with the keys
// each one touched (for env files).
func (v *Vault) History() []FileChange {
	prev := map[string]map[string]string{}
	raw := map[string][]byte{}
	var out []FileChange
	var pol policyState
	for _, ver := range v.versions {
		if ver.Ignored && ver.Path != policyPath {
			continue // unreadable here, or written without the right to
		}
		if ver.Op == vaultlog.OpPut && ver.Path != policyPath {
			// The same content again (written under a new key when someone
			// joined a team): no change to show.
			old, seen := raw[ver.Path]
			raw[ver.Path] = ver.Content
			if seen && bytes.Equal(old, ver.Content) {
				continue
			}
		} else {
			delete(raw, ver.Path)
		}
		if ver.Path == policyPath && ver.Op != vaultlog.OpRotate {
			before, n := pol.p, len(pol.ignored)
			pol.apply(ver, v.manages(v.accountOf(ver.Author)))
			after := pol.p
			if ignored := len(pol.ignored) > n; ignored {
				after = Policy{}
				json.Unmarshal(ver.Content, &after)
				out = append(out, FileChange{Seq: ver.Seq, Op: string(ver.Op), By: v.Person(ver.Author), At: ver.At, Policy: v.policyChange(before, after, true)})
				continue
			}
			out = append(out, FileChange{Seq: ver.Seq, Op: string(ver.Op), By: v.Person(ver.Author), At: ver.At, Policy: v.policyChange(before, after, false)})
			continue
		}
		path, machine := ver.Path, ""
		if dev, file, ok := splitMachinePath(ver.Path); ok && dev == ver.Author {
			path, machine = file, v.DeviceName(dev)
		} else if strings.HasPrefix(ver.Path, ReservedPrefix) || ver.Op == vaultlog.OpRotate {
			continue
		}
		c := FileChange{Seq: ver.Seq, Path: path, Op: string(ver.Op), By: v.Person(ver.Author), At: ver.At, Machine: machine}
		if project.IsEnvFormat(path) {
			now := map[string]string{}
			if ver.Op == vaultlog.OpPut {
				now = envfile.Parse(ver.Content).Map()
			}
			before := prev[ver.Path]
			for k, val := range now {
				if old, ok := before[k]; !ok {
					c.Added = append(c.Added, k)
				} else if old != val {
					c.Changed = append(c.Changed, k)
				}
			}
			for k := range before {
				if _, ok := now[k]; !ok {
					c.Removed = append(c.Removed, k)
				}
			}
			sort.Strings(c.Added)
			sort.Strings(c.Changed)
			sort.Strings(c.Removed)
			prev[ver.Path] = now
		}
		out = append(out, c)
	}
	return out
}

// Keys describes the keys of an env file at its latest version: masked
// values and who last changed each.
func (v *Vault) Keys(path string) []KeyInfo {
	l := v.Latest(path)
	if l == nil || l.Op != vaultlog.OpPut || !project.IsEnvFormat(path) {
		return nil
	}
	doc := envfile.Parse(l.Content)
	last := map[string]FileChange{}
	for _, c := range v.History() {
		if c.Path != path || c.Machine != "" {
			continue
		}
		for _, k := range append(c.Added, c.Changed...) {
			last[k] = c
		}
	}
	keptBy := map[string][]string{}
	for dev, l := range v.Layers(path) {
		for _, k := range layerKeys(l) {
			keptBy[k] = append(keptBy[k], v.DeviceName(dev))
		}
	}
	var out []KeyInfo
	for _, k := range doc.Keys() {
		val, _ := doc.Get(k)
		c := last[k]
		sort.Strings(keptBy[k])
		out = append(out, KeyInfo{Key: k, Masked: Mask(val), At: c.At, By: c.By, KeptBy: keptBy[k]})
	}
	return out
}

// Versions returns every decrypted version, oldest first.
func (v *Vault) Versions() []*Version { return v.versions }

// Receipts are the verified head receipts from the last cross-check, by
// device ID (empty when offline).
func (v *Vault) Receipts() map[string]vaultlog.Receipt { return v.receipts }

// ReadableVaults opens every project this machine holds a key for: not the
// account vault, nor deleted projects.
func (e *Engine) ReadableVaults(ctx context.Context) ([]*Vault, error) {
	all, err := e.openVaults(ctx)
	var out []*Vault
	for _, v := range all {
		if v.Kind == "" && !v.Deleted {
			out = append(out, v)
		}
	}
	return out, err
}

// KeyedVaults returns the projects and environments this machine can read:
// the vaults a revocation moves to a new key (personal copies are each
// account's own, and move with its own revocations).
func (e *Engine) KeyedVaults(ctx context.Context) ([]*Vault, error) {
	all, err := e.openVaults(ctx)
	var out []*Vault
	for _, v := range all {
		if (v.Kind == "" || v.Kind == kindEnvironment) && !v.Deleted {
			out = append(out, v)
		}
	}
	return out, err
}

// openVaults opens every vault this machine holds a key for. Those shared
// by an account it has no reason to trust are left out.
func (e *Engine) openVaults(ctx context.Context) ([]*Vault, error) {
	o, err := e.OpenAll(ctx)
	if err != nil {
		return nil, err
	}
	return o.Vaults, o.first
}

// Opened is every vault this machine holds a key for, opened once, and
// those it couldn't open now.
type Opened struct {
	Vaults []*Vault
	Failed map[string]error
	first  error // the first of Failed
	// left is who still reads an environment they should be out of, per
	// environment vault (stillIn).
	left map[string][]string
}

// Err is why the first of those that couldn't be opened failed.
func (o *Opened) Err() error { return o.first }

// OpenAll opens every vault this machine holds a key for. One that can't
// be opened doesn't stop the others.
func (e *Engine) OpenAll(ctx context.Context) (*Opened, error) {
	var ids []string
	infos, err := e.Client.Vaults(ctx)
	switch {
	case err == nil:
		for _, i := range infos {
			ids = append(ids, i.VaultID)
		}
	case isUnreachable(err):
		for id := range e.Config.Vaults {
			ids = append(ids, id)
		}
		for id := range e.Config.Teams {
			ids = append(ids, id)
		}
		sort.Strings(ids)
	default:
		return nil, err
	}
	o := &Opened{Failed: map[string]error{}}
	for opened := true; opened && len(ids) > 0; {
		// A vault can need another one read first: an environment its
		// project (noteEnvs), a team's project the team (noteTeam). So those
		// that fail are tried again as long as others open.
		var again []string
		opened = false
		o.first = nil
		for _, id := range ids {
			v, err := e.OpenVault(ctx, id)
			if errors.Is(err, ErrNoAccess) {
				continue
			}
			if err != nil {
				again = append(again, id)
				o.Failed[id] = err
				if !errors.Is(err, ErrNotTrusted) {
					o.first = cmpOr(o.first, err)
				}
				continue
			}
			delete(o.Failed, id)
			opened = true
			if err := e.remember(v); err != nil {
				return nil, err
			}
			o.Vaults = append(o.Vaults, v)
		}
		ids = again
	}
	return o, nil
}

// Env merges env files from the vault (never the disk), later files winning,
// as brokered sessions see them. It returns the files it found.
func (v *Vault) Env(files []string) (map[string]string, []string) {
	env := map[string]string{}
	var used []string
	for _, f := range files {
		l := v.Latest(f)
		if l == nil || l.Op != vaultlog.OpPut {
			continue
		}
		for k, val := range envfile.Parse(render(l.Content, v.layer(f))).Map() {
			env[k] = val
		}
		used = append(used, f)
	}
	return env, used
}
