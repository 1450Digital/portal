package envfile

import (
	"bytes"
	"sort"
)

// Side picks a version when resolving a conflict.
type Side int

const (
	Unresolved Side = iota
	Mine
	Theirs
	// Own settles a key by letting each machine keep its own value: this
	// machine keeps it as one of its own (SYNC-RULES.md R4), the others keep
	// theirs. Only for keys held in a conflict; Merge treats it as
	// Unresolved.
	Own
)

// Conflict is a key both sides changed differently. A nil value means the
// key is absent on that side.
type Conflict struct {
	Key                string
	Base, Mine, Theirs *string
}

// Resolver chooses a side for a conflicting key, or Unresolved.
type Resolver func(key string) Side

// Merge performs a key-level three-way merge of .env files (ARCHITECTURE.md
// §6). Non-overlapping changes merge; a key both sides changed to different
// values is a conflict unless resolve picks a side. A key one side deleted
// and the other edited keeps the edit (SYNC-RULES.md R5): a deleted secret
// is easier to delete again than a lost one is to recover.
//
// The result keeps "mine" as the base layout, so local comments, order and
// quoting survive, and theirs' changes are applied line by line using their
// exact text. If any conflict is left unresolved, out is nil.
func Merge(base, mine, theirs []byte, resolve Resolver) (out []byte, conflicts []Conflict) {
	switch {
	case bytes.Equal(mine, theirs), bytes.Equal(theirs, base):
		return clone(mine), nil
	case bytes.Equal(mine, base):
		return clone(theirs), nil
	}

	b, m, t := Parse(base), Parse(mine), Parse(theirs)
	bm, mm, tm := b.Map(), m.Map(), t.Map()

	result := Parse(mine) // edited in place
	tRaw := rawByKey(t)

	for _, k := range unionKeys(m, t, b) {
		bv, bok := bm[k]
		mv, mok := mm[k]
		tv, tok := tm[k]
		same := func(v1 string, ok1 bool, v2 string, ok2 bool) bool { return ok1 == ok2 && v1 == v2 }

		var takeTheirs bool
		switch {
		case same(mv, mok, tv, tok): // both agree
			continue
		case same(mv, mok, bv, bok): // only theirs changed
			takeTheirs = true
		case same(tv, tok, bv, bok): // only mine changed
			continue
		case bok && !mok && tok: // I deleted it, they edited it: the edit wins
			takeTheirs = true
		case bok && mok && !tok: // they deleted it, I edited it: the edit wins
			continue
		default:
			side := Unresolved
			if resolve != nil {
				side = resolve(k)
			}
			switch side {
			case Mine:
				continue
			case Theirs:
				takeTheirs = true
			default:
				conflicts = append(conflicts, Conflict{Key: k, Base: ptr(bv, bok), Mine: ptr(mv, mok), Theirs: ptr(tv, tok)})
				continue
			}
		}
		if takeTheirs {
			if !tok {
				result.Delete(k)
			} else if _, exists := result.Get(k); exists {
				result.Set(k, tv, tRaw[k])
			} else {
				result.InsertAfter(prevKey(t, k, result), k, tv, tRaw[k])
			}
		}
	}
	if len(conflicts) > 0 {
		return nil, conflicts
	}
	return result.Bytes(), nil
}

// MergeWhole is the fallback for files that aren't .env: any change on both
// sides is one conflict on the whole file, keyed "".
func MergeWhole(base, mine, theirs []byte, resolve Resolver) ([]byte, []Conflict) {
	switch {
	case bytes.Equal(mine, theirs), bytes.Equal(theirs, base):
		return clone(mine), nil
	case bytes.Equal(mine, base):
		return clone(theirs), nil
	}
	if resolve != nil {
		switch resolve("") {
		case Mine:
			return clone(mine), nil
		case Theirs:
			return clone(theirs), nil
		}
	}
	return nil, []Conflict{{Key: ""}}
}

func clone(b []byte) []byte { return append([]byte{}, b...) }

func ptr(v string, ok bool) *string {
	if !ok {
		return nil
	}
	return &v
}

// rawByKey returns the exact text of the effective (last) assignment of each key.
func rawByKey(d *Doc) map[string]string {
	m := map[string]string{}
	for _, l := range d.Lines {
		if l.IsAssignment() {
			m[l.Key] = l.Raw
		}
	}
	return m
}

// prevKey finds the nearest key before k in theirs that already exists in
// result, so new keys land next to their neighbours.
func prevKey(theirs *Doc, k string, result *Doc) string {
	keys := theirs.Keys()
	for i, key := range keys {
		if key != k {
			continue
		}
		for j := i - 1; j >= 0; j-- {
			if _, ok := result.Get(keys[j]); ok {
				return keys[j]
			}
		}
		break
	}
	return ""
}

// unionKeys lists keys in a stable order: mine's, then theirs' new ones, then
// base-only ones (deleted on both sides, which merge trivially).
func unionKeys(docs ...*Doc) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range docs {
		for _, k := range d.Keys() {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	return out
}

// ConflictKeys returns the sorted keys of conflicts.
func ConflictKeys(cs []Conflict) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Key
	}
	sort.Strings(out)
	return out
}

// EditsOverDeletes lists the keys one side deleted and the other edited,
// which Merge settles by keeping the edit, so they can be reported.
func EditsOverDeletes(base, mine, theirs []byte) []string {
	bm, mm, tm := Parse(base).Map(), Parse(mine).Map(), Parse(theirs).Map()
	var out []string
	for k, bv := range bm {
		mv, mok := mm[k]
		tv, tok := tm[k]
		if (!mok && tok && tv != bv) || (mok && !tok && mv != bv) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// Revert sets keys in doc back to their values in base (removing those base
// lacks), keeping doc's layout for everything else. It is how a key held at
// this machine's value is left out of what gets pushed.
func Revert(doc, base []byte, keys []string) []byte {
	if len(keys) == 0 {
		return clone(doc)
	}
	d, b := Parse(doc), Parse(base)
	bm, braw := b.Map(), rawByKey(b)
	for _, k := range keys {
		v, ok := bm[k]
		switch _, exists := d.Get(k); {
		case !ok:
			d.Delete(k)
		case exists:
			d.Set(k, v, braw[k])
		default:
			d.InsertAfter(prevKey(b, k, d), k, v, braw[k])
		}
	}
	return d.Bytes()
}

// Differ lists which of keys have a different value (or presence) in a and b.
func Differ(a, b []byte, keys []string) []string {
	am, bm := Parse(a).Map(), Parse(b).Map()
	var out []string
	for _, k := range keys {
		av, aok := am[k]
		bv, bok := bm[k]
		if aok != bok || av != bv {
			out = append(out, k)
		}
	}
	return out
}

// Changed lists the keys whose value (or presence) differs between a and b.
func Changed(a, b []byte) []string {
	da, db := Parse(a), Parse(b)
	out := Differ(a, b, unionKeys(da, db))
	sort.Strings(out)
	return out
}
