package engine

// Mirrors (SYNC-RULES §4.10, one environment into several files): a file a
// checkout has, written again at other paths in the same checkout, whole
// or only some of its keys. `.env` mirrored to `.env.local` for a tool that
// reads only that, or the `NEXT_PUBLIC_*` keys of the root `.env` to
// `apps/web/.env`.
//
// A mirror is output only. It follows the file as it is on disk in this
// checkout, whatever the environment, and Portal never reads it back: an
// edit there is neither sent nor merged. So Portal writes a mirror only
// where it wrote the last one (or the file already has exactly what it
// would write), and only if git ignores the path; otherwise it says why
// and leaves the file alone. The rules are part of the project's
// environment list, so every checkout of the project gets the same ones.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
)

// Mirror writes the file at From again at To. Keys, if set, are the only
// keys written (names or globs such as NEXT_PUBLIC_*), for .env files.
type Mirror struct {
	From string   `json:"from"`
	To   string   `json:"to"`
	Keys []string `json:"keys,omitempty"`
}

// mirrorPath checks a path a mirror names: relative to the checkout's root,
// inside it, and not Portal's or git's own.
func mirrorPath(p string) (string, error) {
	c := path.Clean(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"))
	switch {
	case p == "" || c == ".":
		return "", errors.New("a mirror needs a file path")
	case path.IsAbs(c) || c == ".." || strings.HasPrefix(c, "../"):
		return "", fmt.Errorf("%s isn't inside the project: give a path from its root", p)
	case c == ".git" || strings.HasPrefix(c, ".git/") || c == ".portal" || strings.HasPrefix(c, ".portal/"):
		return "", fmt.Errorf("%s is git's or Portal's own", p)
	}
	return c, nil
}

// MirrorFile makes every checkout of dev's project write from again at to,
// only keys if any are given. The owner's and admins' machines set mirrors.
func (e *Engine) MirrorFile(ctx context.Context, dev *Vault, from, to string, keys []string) error {
	if err := e.mayChangeEnvs(dev); err != nil {
		return err
	}
	from, err := mirrorPath(from)
	if err != nil {
		return err
	}
	if to, err = mirrorPath(to); err != nil {
		return err
	}
	if from == to {
		return errors.New("a file can't be mirrored onto itself")
	}
	keys = slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return strings.TrimSpace(k) == "" })
	if len(keys) > 0 && !project.IsEnvFormat(from) {
		return fmt.Errorf("only some keys: %s isn't a .env file", from)
	}
	for _, p := range dev.Paths() {
		if p == to {
			return fmt.Errorf("%s is synced by Portal itself: mirror to another path", to)
		}
	}
	return e.setEnvs(ctx, dev, func(l EnvList) (EnvList, error) {
		for _, m := range l.Mirrors {
			switch {
			case m.To == from:
				return l, fmt.Errorf("%s is itself a mirror of %s: mirror %s instead", from, m.From, m.From)
			case m.From == to:
				return l, fmt.Errorf("%s is mirrored to %s: it can't be a mirror too", to, m.To)
			}
		}
		l.Mirrors = slices.DeleteFunc(l.Mirrors, func(m Mirror) bool { return m.To == to })
		l.Mirrors = append(l.Mirrors, Mirror{From: from, To: to, Keys: keys})
		return l, nil
	})
}

// UnmirrorFile stops writing the mirror at to. Checkouts delete it where
// it is still what Portal wrote.
func (e *Engine) UnmirrorFile(ctx context.Context, dev *Vault, to string) error {
	if err := e.mayChangeEnvs(dev); err != nil {
		return err
	}
	to, err := mirrorPath(to)
	if err != nil {
		return err
	}
	return e.setEnvs(ctx, dev, func(l EnvList) (EnvList, error) {
		n := len(l.Mirrors)
		l.Mirrors = slices.DeleteFunc(l.Mirrors, func(m Mirror) bool { return m.To == to })
		if len(l.Mirrors) == n {
			return l, fmt.Errorf("%s isn't a mirror", to)
		}
		return l, nil
	})
}

// mirrorContent is what the mirror m of a file with content src holds.
func mirrorContent(m Mirror, src []byte) []byte {
	var b bytes.Buffer
	if project.IsEnvFormat(m.To) {
		fmt.Fprintf(&b, "# Written by Portal from %s: edit that file, not this one.\n", m.From)
	}
	if len(m.Keys) == 0 || !project.IsEnvFormat(m.From) {
		b.Write(src)
		return b.Bytes()
	}
	for _, l := range envfile.Parse(src).Lines {
		if l.IsAssignment() && slices.ContainsFunc(m.Keys, func(g string) bool { return globMatch(g, l.Key) }) {
			b.WriteString(l.Raw)
			if !strings.HasSuffix(l.Raw, "\n") {
				b.WriteByte('\n')
			}
		}
	}
	return b.Bytes()
}

func hashOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// MirrorStatus is one mirror in a checkout.
type MirrorStatus struct {
	Mirror
	// State: "written" (it has what Portal wrote), "edited" (changed here
	// since: Portal leaves it alone), "exists" (a file Portal didn't
	// write), "tracked" (git doesn't ignore the path), "no-source" (the
	// checkout has no From), "inject" (an inject-only machine writes no
	// files), or "pending" (the next sync writes it).
	State string `json:"state"`
}

// Mirrors lists the project's mirrors and how each stands in this
// checkout.
func (s *Session) Mirrors() []MirrorStatus {
	var out []MirrorStatus
	for _, m := range s.mirrorRules() {
		out = append(out, MirrorStatus{Mirror: m, State: s.mirrorState(m)})
	}
	return out
}

func (s *Session) mirrorRules() []Mirror {
	if s.Dev == nil {
		return nil
	}
	return s.Dev.Environments().Mirrors
}

// mirrorState says how mirror m stands, and why Portal won't write it.
func (s *Session) mirrorState(m Mirror) string {
	if s.e.Config.InjectOnly() {
		return "inject"
	}
	src, err := s.read(m.From)
	if err != nil {
		return "no-source"
	}
	cur, err := s.read(m.To)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return "exists"
	case bytes.Equal(cur, mirrorContent(m, src)):
		return "written"
	case s.co.Mirrors[m.To] == "":
		return "exists"
	case hashOf(cur) != s.co.Mirrors[m.To]:
		return "edited"
	}
	if !project.Ignored(s.Project.Root, m.To) {
		return "tracked"
	}
	return "pending"
}

// mirror brings this checkout's mirrors in line with its files, and
// deletes those no longer listed where they are still what Portal wrote.
// Under the checkout's lock; the caller saves.
func (s *Session) mirror() []Change {
	if s.e.Config.InjectOnly() || s.Dev == nil {
		return nil
	}
	rules := s.mirrorRules()
	var out []Change
	for to, h := range s.co.Mirrors {
		if slices.ContainsFunc(rules, func(m Mirror) bool { return m.To == to }) {
			continue
		}
		if cur, err := s.read(to); err == nil && hashOf(cur) == h {
			if full, err := s.abs(to); err == nil && os.Remove(full) == nil {
				out = append(out, Change{Path: to, Action: "removed", Detail: "no longer a mirror"})
			}
		}
		delete(s.co.Mirrors, to)
	}
	for _, m := range rules {
		if c := s.mirrorOne(m); c != nil {
			out = append(out, *c)
		}
	}
	return out
}

func (s *Session) mirrorOne(m Mirror) *Change {
	src, err := s.read(m.From)
	if err != nil {
		return nil // nothing to mirror in this checkout (or environment)
	}
	want := mirrorContent(m, src)
	full, err := s.abs(m.To)
	if err != nil {
		return &Change{Path: m.To, Action: "skipped", Detail: err.Error()}
	}
	cur, err := os.ReadFile(full)
	exists := err == nil
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return &Change{Path: m.To, Action: "skipped", Detail: err.Error()}
	case exists && bytes.Equal(cur, want):
		s.setMirror(m.To, want)
		return nil
	case exists && s.co.Mirrors[m.To] == "":
		return &Change{Path: m.To, Action: "skipped", Detail: fmt.Sprintf("a mirror of %s, but the file was already here and Portal didn't write it: delete it and Portal writes it", m.From)}
	case exists && hashOf(cur) != s.co.Mirrors[m.To]:
		return &Change{Path: m.To, Action: "skipped", Detail: fmt.Sprintf("edited here, so Portal stopped writing it: put the edits in %s, then delete it", m.From)}
	case !project.Ignored(s.Project.Root, m.To):
		return &Change{Path: m.To, Action: "skipped", Detail: "a mirror, but not in .gitignore here: add it and Portal writes it"}
	}
	mode := fs.FileMode(0o600)
	if fi, err := os.Stat(full); err == nil {
		mode = fi.Mode().Perm()
	}
	err = home.ReplaceFile(full, want, mode, 0o755, func() error {
		now, err := os.ReadFile(full)
		switch {
		case errors.Is(err, fs.ErrNotExist) && !exists:
			return nil
		case err == nil && exists && bytes.Equal(now, cur):
			return nil
		}
		return errEdited
	})
	if err != nil {
		return &Change{Path: m.To, Action: "skipped", Detail: "it changed while Portal was writing it; the next sync tries again"}
	}
	s.setMirror(m.To, want)
	return &Change{Path: m.To, Action: "mirrored", Detail: "from " + m.From}
}

func (s *Session) setMirror(to string, content []byte) {
	if s.co.Mirrors == nil {
		s.co.Mirrors = map[string]string{}
	}
	s.co.Mirrors[to] = hashOf(content)
}
