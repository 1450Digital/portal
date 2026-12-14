package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/vaultlog"
)

// Revert undoes the change that version seq made to a project's file
// (SYNC-RULES.md R6), keeping every change made after it: the step from the
// version before to seq is taken back out of the newest version, key by key
// for env files. If a key it changed has changed again since, nothing is
// written. The undo is a new version, so it can be undone in turn.
func (e *Engine) Revert(ctx context.Context, v *Vault, seq uint64) (Change, error) {
	for attempt := 0; ; attempt++ {
		c, err := e.revert(ctx, v, seq)
		if errors.Is(err, ErrMoved) && attempt < 3 {
			if err := v.refresh(ctx); err != nil {
				return Change{}, err
			}
			continue
		}
		return c, err
	}
}

func (e *Engine) revert(ctx context.Context, v *Vault, seq uint64) (Change, error) {
	ver := v.At(seq)
	if ver == nil || strings.HasPrefix(ver.Path, ReservedPrefix) || (ver.Op != vaultlog.OpPut && ver.Op != vaultlog.OpDelete) {
		return Change{}, fmt.Errorf("there is no change to a file at version %d", seq)
	}
	path := ver.Path
	label := fmt.Sprintf("v%d by %s", v.FileVersion(path, seq), v.DeviceName(ver.Author))
	var prev *Version
	for i := seq - 1; i >= 1 && prev == nil; i-- {
		if p := v.At(i); p != nil && p.Path == path {
			prev = p
		}
	}
	exists := func(x *Version) bool { return x != nil && x.Op == vaultlog.OpPut }
	content := func(x *Version) []byte {
		if exists(x) {
			return x.Content
		}
		return nil
	}
	latest := v.Latest(path)
	var result []byte
	keep := exists(prev) // whether the file exists after the undo
	switch {
	case latest.Seq == seq:
		result = content(prev)
	case exists(prev) && exists(ver) && exists(latest) && project.IsEnvFormat(path):
		merged, cs := envfile.Merge(ver.Content, latest.Content, prev.Content, nil)
		if cs != nil {
			return Change{Path: path, Action: "conflict", Keys: envfile.ConflictKeys(cs)},
				fmt.Errorf("can't undo %s of %s: %s changed again since", label, path, strings.Join(envfile.ConflictKeys(cs), ", "))
		}
		result = merged
	default:
		return Change{}, fmt.Errorf("can't undo %s of %s: the file changed again since. Undo the newer change first", label, path)
	}
	if keep == exists(latest) && (!keep || bytes.Equal(result, latest.Content)) {
		return Change{}, fmt.Errorf("%s of %s is already undone", label, path)
	}
	var err error
	if keep {
		_, err = v.write(ctx, vaultlog.OpPut, path, result, latest.Seq)
	} else {
		_, err = v.write(ctx, vaultlog.OpDelete, path, nil, latest.Seq)
	}
	if err != nil {
		return Change{}, err
	}
	c := Change{Path: path, Action: "undone", Detail: "undid " + label}
	if project.IsEnvFormat(path) {
		before, after := content(latest), result
		keys := unionKeys(before, after)
		c.Keys = envfile.Differ(before, after, keys)
	}
	return c, nil
}

func unionKeys(docs ...[]byte) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range docs {
		for _, k := range envfile.Parse(d).Keys() {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	return out
}

// LastChange is the newest version this machine wrote to a file of the
// project (path "" for any file), or 0.
func (s *Session) LastChange(path string) uint64 {
	me := s.e.Device.ID()
	for i := s.Vault.Head(); i >= 1; i-- {
		ver := s.Vault.At(i)
		if ver == nil || ver.Author != me || strings.HasPrefix(ver.Path, ReservedPrefix) ||
			(ver.Op != vaultlog.OpPut && ver.Op != vaultlog.OpDelete) || (path != "" && ver.Path != path) {
			continue
		}
		return ver.Seq
	}
	return 0
}

// Undo takes back the newest change this machine sent to the project (to
// path, if given), keeping later changes, and pulls the result here. Run it
// again to redo.
func (s *Session) Undo(ctx context.Context, path string) ([]Change, error) {
	if err := s.Vault.refresh(ctx); err != nil {
		return nil, err
	}
	seq := s.LastChange(path)
	if seq == 0 {
		if path != "" {
			return nil, fmt.Errorf("this machine hasn't sent a change to %s", path)
		}
		return nil, errors.New("this machine hasn't sent a change to this project")
	}
	c, err := s.e.Revert(ctx, s.Vault, seq)
	if err != nil {
		return nil, err
	}
	out := []Change{c}
	if s.InjectOnly() {
		return out, nil
	}
	cs, err := s.Pull(ctx)
	return append(out, cs...), err
}
