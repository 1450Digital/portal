package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sort"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/vaultlog"
)

// Clashes on team projects (SYNC-RULES.md §4.5, §4.9, T2).
//
// A teammate can change a key for the team while this account has a value
// of its own for it: unshared in its personal copy, or kept by one of its
// machines (layers.go). The copy keeps its value either way, so nothing
// breaks, but the person should know:
//
//   - An unshared value whose key the team changed since is a *share clash*:
//     `portal share` holds that key back until they pick mine (send it over
//     the team's) or theirs (take the team's into the copy).
//   - A machine's own value whose key the team changed is a *notice*: the
//     machine keeps its value until its person drops it (`portal unkeep`)
//     or keeps it on purpose (`portal keep` again).
//
// Clashes are found when a new shared version is merged into the copy, the
// only moment both sides and their common base are at hand, and recorded in
// the personal copy (clashesPath), so all of the account's machines see the
// same list and any of them can settle it.

const clashesPath = ReservedPrefix + "clashes.json"

// Clash is one key a teammate changed while this account had its own value.
type Clash struct {
	Path string `json:"path"`
	Key  string `json:"key"` // "" for a whole file that isn't a .env file
	// Seq is the shared version that changed it.
	Seq uint64 `json:"seq"`
	// Machine is the device that keeps its own value for the key; empty
	// for this account's unshared value.
	Machine string `json:"machine,omitempty"`
}

func (c Clash) same(o Clash) bool {
	return c.Path == o.Path && c.Key == o.Key && c.Machine == o.Machine
}

func (v *Vault) clashes() []Clash {
	var out []Clash
	if l := v.Latest(clashesPath); l != nil && l.Op == vaultlog.OpPut {
		_ = json.Unmarshal(l.Content, &out)
	}
	return out
}

func (v *Vault) setClashes(ctx context.Context, cs []Clash) error {
	sort.Slice(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Machine < b.Machine
	})
	if cs == nil {
		cs = []Clash{}
	}
	body, _ := json.Marshal(cs)
	l := v.Latest(clashesPath)
	if l == nil && len(cs) == 0 {
		return nil
	}
	var base uint64
	if l != nil {
		base = l.Seq
		if l.Op == vaultlog.OpPut && bytes.Equal(l.Content, body) {
			return nil
		}
	}
	_, err := v.write(ctx, vaultlog.OpPut, clashesPath, body, base)
	return err
}

// found lists the clashes a new shared version (theirs) makes with what the
// copy holds (mine), against the version the copy was based on.
func found(pv *Vault, path string, base, mine, theirs []byte, seq uint64) []Clash {
	var out []Clash
	if !project.IsEnvFormat(path) {
		if !bytes.Equal(base, theirs) && !bytes.Equal(mine, base) && !bytes.Equal(mine, theirs) {
			out = append(out, Clash{Path: path, Seq: seq})
		}
		return out
	}
	team := envfile.Changed(base, theirs)
	if len(team) == 0 {
		return nil
	}
	for _, k := range envfile.Differ(base, mine, team) {
		if len(envfile.Differ(mine, theirs, []string{k})) > 0 {
			out = append(out, Clash{Path: path, Key: k, Seq: seq})
		}
	}
	theirsMap := envfile.Parse(theirs).Map()
	for dev, l := range pv.Layers(path) {
		own := envfile.Parse(l.Content).Map()
		for _, k := range team {
			if v, kept := own[k]; kept && v != theirsMap[k] {
				out = append(out, Clash{Path: path, Key: k, Seq: seq, Machine: dev})
			}
		}
	}
	return out
}

// stillOpen drops clashes that settled themselves: the copy (or the
// machine) now has the team's value, or no value of its own for the key.
func stillOpen(pv, shared *Vault, cs []Clash) []Clash {
	return slices.DeleteFunc(cs, func(c Clash) bool {
		theirs := contentOf(shared.Latest(c.Path))
		if c.Machine != "" {
			l := pv.layerAt(c.Machine, c.Path, 0)
			if l == nil {
				return true
			}
			v, kept := envfile.Parse(l.Content).Map()[c.Key]
			tv, ok := envfile.Parse(theirs).Map()[c.Key]
			return !kept || ok && v == tv
		}
		mine := contentOf(pv.Latest(c.Path))
		if c.Key == "" {
			return bytes.Equal(mine, theirs)
		}
		return len(envfile.Differ(mine, theirs, []string{c.Key})) == 0
	})
}

// addClashes merges new clashes into cs: a newer change to the same key
// replaces the older record.
func addClashes(cs, add []Clash) []Clash {
	for _, a := range add {
		i := slices.IndexFunc(cs, a.same)
		if i < 0 {
			cs = append(cs, a)
		} else {
			cs[i] = a
		}
	}
	return cs
}

// Clashes lists this account's open clashes on a team project: keys a
// teammate changed while it, or one of its machines, had a value of its own.
func (s *Session) Clashes() []Clash {
	if !s.Team() {
		return nil
	}
	return stillOpen(s.Vault, s.Shared, s.Vault.clashes())
}

// ClashesOf is Session.Clashes for a project with no checkout open.
func (e *Engine) ClashesOf(ctx context.Context, v *Vault) ([]Clash, error) {
	if !v.everShared() {
		return nil, nil
	}
	pv, err := e.personalVault(ctx, v, false)
	if err != nil || pv == nil {
		return nil, err
	}
	return stillOpen(pv, v, pv.clashes()), nil
}

// Notices lists the clashes that concern this machine's own values.
func (s *Session) Notices() []Clash {
	var out []Clash
	for _, c := range s.Clashes() {
		if c.Machine == s.e.Device.ID() {
			out = append(out, c)
		}
	}
	return out
}

// dismiss drops the clashes matching keep from the record.
func (s *Session) dismiss(ctx context.Context, drop func(Clash) bool) error {
	if !s.Team() {
		return nil
	}
	cs := s.Vault.clashes()
	n := len(cs)
	cs = slices.DeleteFunc(cs, drop)
	if len(cs) == n {
		return nil
	}
	return s.Vault.setClashes(ctx, cs)
}

// ChangedBy names who made a clash's shared version ("Sara · sara-mbp").
func (s *Session) ChangedBy(c Clash) string { return s.Shared.ChangedBy(c) }

// ChangedBy names who made a clash's version of this shared vault.
func (v *Vault) ChangedBy(c Clash) string {
	if ver := v.At(c.Seq); ver != nil {
		return v.Person(ver.Author)
	}
	return "a teammate"
}
