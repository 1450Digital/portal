package engine

import (
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/vaultlog"
)

// ConflictView describes a conflict for display, values masked.
type ConflictView struct {
	Root      string        `json:"root"`
	Path      string        `json:"path"`
	Project   string        `json:"project"`
	Me        string        `json:"me"`
	Them      string        `json:"them"` // who wrote the file's conflicting version (each key has its own)
	ThemAt    time.Time     `json:"them_at"`
	BaseAt    time.Time     `json:"base_at"`
	Keys      []ConflictKey `json:"keys"`   // need a decision
	Merged    []MergedKey   `json:"merged"` // resolved automatically
	Unchanged int           `json:"unchanged"`
	// Held: the keys keep this machine's value while the rest syncs, and
	// can be settled by letting each machine keep its own (side "own").
	Held bool `json:"held,omitempty"`
	// Settles: this machine may settle with its own value (§4.8). If not,
	// it can take theirs, or (held keys) keep its own here.
	Settles bool `json:"settles"`
}

// ConflictKey is one key both sides changed. Values are masked; Absent
// means the side deleted the key.
type ConflictKey struct {
	Key    string `json:"key"`
	Base   string `json:"base"`
	Mine   string `json:"mine"`
	Theirs string `json:"theirs"`
	// Them is who gave the key its shared value, and when: not always who
	// wrote the file last (ConflictView.Them).
	Them   string    `json:"them"`
	ThemAt time.Time `json:"them_at"`
	// HostLike: the key looks like it belongs to one machine (a port, a
	// host, a URL to this machine), so "each keeps its own" is suggested.
	HostLike bool `json:"host_like,omitempty"`
}

// hostLike reports whether a key looks like a per-machine setting (R3).
func hostLike(key string, values ...*string) bool {
	k := strings.ToUpper(key)
	if k == "PORT" || k == "HOST" || k == "HOSTNAME" || strings.HasSuffix(k, "_PORT") || strings.HasSuffix(k, "_HOST") {
		return true
	}
	if strings.HasSuffix(k, "_URL") || strings.HasSuffix(k, "_URI") {
		for _, v := range values {
			if v != nil && (strings.Contains(*v, "localhost") || strings.Contains(*v, "127.0.0.1") || strings.Contains(*v, "0.0.0.0")) {
				return true
			}
		}
	}
	return false
}

// MergedKey is a key only one side changed.
type MergedKey struct {
	Key  string `json:"key"`
	How  string `json:"how"`  // added, changed, removed
	From string `json:"from"` // device name
}

func maskPtr(v *string) string {
	if v == nil {
		return "(not set)"
	}
	return Mask(*v)
}

// maskFor is maskPtr for a conflict on key. A port or a host name is config,
// not a secret (as in Mask's URLs), and masked it is all dots on both sides:
// nothing to choose by. So those are shown.
func maskFor(key string, v *string) string {
	if v == nil {
		return maskPtr(v)
	}
	k := strings.ToUpper(key)
	switch {
	case k == "PORT" || strings.HasSuffix(k, "_PORT"):
		if n, err := strconv.ParseUint(*v, 10, 16); err == nil && n > 0 {
			return *v
		}
	case k == "HOST" || k == "HOSTNAME" || strings.HasSuffix(k, "_HOST"):
		if *v == "localhost" || net.ParseIP(*v) != nil {
			return *v
		}
	}
	return Mask(*v)
}

// keyChange is the version of path, up to seq, that gave key the value it
// has there (or removed it). Nil if no version did.
func (v *Vault) keyChange(path, key string, seq uint64) *Version {
	var last *Version
	var val string
	var set bool
	for _, ver := range v.versions {
		if ver.Seq > seq {
			break
		}
		if ver.Path != path || ver.Ignored {
			continue
		}
		var now string
		var ok bool
		if ver.Op == vaultlog.OpPut {
			now, ok = envfile.Parse(ver.Content).Get(key)
		}
		if ok != set || now != val {
			last, val, set = ver, now, ok
		}
	}
	return last
}

// conflictKey describes one key both sides changed; theirs is the version
// this machine's value conflicts with.
func (s *Session) conflictKey(path string, c envfile.Conflict, theirs *Version) ConflictKey {
	k := ConflictKey{Key: c.Key, Base: maskFor(c.Key, c.Base), Mine: maskFor(c.Key, c.Mine), Theirs: maskFor(c.Key, c.Theirs)}
	if theirs == nil {
		return k
	}
	if c.Key != "" {
		if ver := s.Vault.keyChange(path, c.Key, theirs.Seq); ver != nil {
			theirs = ver
		}
	}
	k.Them, k.ThemAt = s.Vault.DeviceName(theirs.Author), theirs.At
	return k
}

// ConflictView explains a conflicted file, or returns nil if path has none.
func (s *Session) ConflictView(path string) (*ConflictView, error) {
	in, err := s.inspect(path)
	if err != nil || in == nil || in.State != Conflict {
		return nil, err
	}
	if in.Held {
		return s.heldView(in), nil
	}
	theirs := s.Vault.At(in.st.Conflict)
	if theirs == nil {
		return nil, nil
	}
	cv := &ConflictView{
		Root: s.Project.Root, Path: path, Project: s.Project.ID,
		Me: s.e.Device.Public().Name, Them: s.Vault.DeviceName(theirs.Author), ThemAt: theirs.At,
		Settles: s.e.MaySettle(s.Shared),
	}
	if b := s.Vault.At(in.st.Seq); b != nil {
		cv.BaseAt = b.At
	}
	_, cs := merge(path, in.base, in.disk, theirs.Content, nil)
	conflicted := map[string]bool{}
	for _, c := range cs {
		conflicted[c.Key] = true
		k := s.conflictKey(path, c, theirs)
		if k.Key == "" {
			k.Key = "(whole file)"
		}
		cv.Keys = append(cv.Keys, k)
	}
	if !project.IsEnvFormat(path) {
		return cv, nil
	}
	base := envfile.Parse(in.base).Map()
	mine := envfile.Parse(in.disk).Map()
	them := envfile.Parse(theirs.Content).Map()
	keys := map[string]bool{}
	for _, m := range []map[string]string{base, mine, them} {
		for k := range m {
			keys[k] = true
		}
	}
	how := func(k string, side map[string]string) string {
		b, inBase := base[k]
		v, inSide := side[k]
		switch {
		case !inBase && inSide:
			return "added"
		case inBase && !inSide:
			return "removed"
		case b != v:
			return "changed"
		}
		return ""
	}
	for k := range keys {
		if conflicted[k] {
			continue
		}
		hm, ht := how(k, mine), how(k, them)
		switch {
		case hm == "" && ht == "":
			cv.Unchanged++
		case ht != "":
			cv.Merged = append(cv.Merged, MergedKey{Key: k, How: ht, From: cv.Them})
		default:
			cv.Merged = append(cv.Merged, MergedKey{Key: k, How: hm, From: cv.Me})
		}
	}
	sort.Slice(cv.Merged, func(i, j int) bool { return cv.Merged[i].Key < cv.Merged[j].Key })
	return cv, nil
}

// heldView explains held keys. The rest of the file is synced, so there is
// nothing merged to list.
func (s *Session) heldView(in *inspection) *ConflictView {
	cv := &ConflictView{Root: s.Project.Root, Path: in.Path, Project: s.Project.ID, Me: s.e.Device.Public().Name, Held: true, Settles: s.e.MaySettle(s.Shared)}
	shared := s.Vault.At(in.st.Seq)
	if shared != nil {
		cv.Them, cv.ThemAt = s.Vault.DeviceName(shared.Author), shared.At
	}
	for _, c := range s.heldConflicts(in) {
		k := s.conflictKey(in.Path, c, shared)
		k.HostLike = hostLike(c.Key, c.Mine, c.Theirs, c.Base)
		cv.Keys = append(cv.Keys, k)
		if b := s.Vault.At(in.st.Held[c.Key]); b != nil && (cv.BaseAt.IsZero() || b.At.Before(cv.BaseAt)) {
			cv.BaseAt = b.At
		}
	}
	cv.Unchanged = len(envfile.Parse(in.disk).Map()) - len(cv.Keys)
	return cv
}
