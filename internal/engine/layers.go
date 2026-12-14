package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/vaultlog"
)

// Machine values (SYNC-RULES.md R4). A machine can keep its own value for a
// key of a .env file: the key then takes that value on this machine only,
// and edits to it stay here. The values a machine keeps for a file are its
// machine layer, a small env file in the project's vault at
//
//	.portal/machine/<device id>/<path>
//
// so every machine that reads the project sees which keys a machine keeps
// (and the app can show it), the project's access list and key rotation
// cover them, and a machine's new worktrees get them. Only the machine
// itself writes its layer: a layer written by any other device is ignored.
//
// On disk there is still one file, the shared version with this machine's
// values rendered in. What is pushed is that file with the kept keys set
// back to their shared values.
const machinePrefix = ReservedPrefix + "machine/"

func machinePath(device, path string) string { return machinePrefix + device + "/" + path }

// splitMachinePath parses a machine layer's path.
func splitMachinePath(p string) (device, path string, ok bool) {
	rest, ok := strings.CutPrefix(p, machinePrefix)
	if !ok {
		return "", "", false
	}
	device, path, ok = strings.Cut(rest, "/")
	return device, path, ok && device != "" && path != ""
}

// layerAt returns device's machine layer for path at version seq (0: the
// newest), or nil if there is none or it was written by another device.
func (v *Vault) layerAt(device, path string, seq uint64) *Version {
	var l *Version
	if seq == 0 {
		l = v.latest[machinePath(device, path)]
	} else if l = v.At(seq); l != nil && l.Path != machinePath(device, path) {
		return nil
	}
	if l == nil || l.Op != vaultlog.OpPut || l.Author != device {
		return nil
	}
	return l
}

// layer is this machine's newest layer for path.
func (v *Vault) layer(path string) *Version { return v.layerAt(v.e.Device.ID(), path, 0) }

// Layers returns every machine's newest layer for path, by device id.
func (v *Vault) Layers(path string) map[string]*Version {
	out := map[string]*Version{}
	for p := range v.latest {
		if dev, file, ok := splitMachinePath(p); ok && file == path {
			if l := v.layerAt(dev, path, 0); l != nil {
				out[dev] = l
			}
		}
	}
	return out
}

func layerKeys(l *Version) []string {
	if l == nil {
		return nil
	}
	return envfile.Parse(l.Content).Keys()
}

// layerSeq is a layer's version, or 0 for none (a deleted layer is none).
func layerSeq(l *Version) uint64 {
	if l == nil || l.Op != vaultlog.OpPut {
		return 0
	}
	return l.Seq
}

// render is shared content with a machine layer's values in it.
func render(shared []byte, l *Version) []byte {
	if l == nil {
		return shared
	}
	return envfile.Revert(shared, l.Content, layerKeys(l))
}

// writeLayer replaces this machine's layer for path with content (an env
// file of its kept keys), or deletes it when content has none.
func (s *Session) writeLayer(ctx context.Context, path string, content []byte) (*Version, error) {
	p := machinePath(s.e.Device.ID(), path)
	for attempt := 0; ; attempt++ {
		var base uint64
		if l := s.Vault.Latest(p); l != nil {
			base = l.Seq
		}
		var ver *Version
		var err error
		if len(envfile.Parse(content).Keys()) == 0 {
			if base == 0 || s.Vault.Latest(p).Op == vaultlog.OpDelete {
				return nil, nil
			}
			ver, err = s.Vault.write(ctx, vaultlog.OpDelete, p, nil, base)
		} else {
			ver, err = s.Vault.write(ctx, vaultlog.OpPut, p, content, base)
		}
		if errors.Is(err, ErrMoved) && attempt < 3 {
			if err := s.Vault.refresh(ctx); err != nil {
				return nil, err
			}
			continue
		}
		return ver, err
	}
}

// setLayer returns the layer content with keys set to their values in doc
// (dropping those doc lacks) and every key in drop removed.
func setLayer(l *Version, doc []byte, keys, drop []string) []byte {
	var cur []byte
	if l != nil {
		cur = l.Content
	}
	d := envfile.Parse(cur)
	src := envfile.Parse(doc)
	for _, k := range keys {
		if v, ok := src.Get(k); ok {
			d.Set(k, v, rawLine(src, k))
		} else {
			d.Delete(k)
		}
	}
	for _, k := range drop {
		d.Delete(k)
	}
	return d.Bytes()
}

// rawLine is key's exact line in d, so quoting survives the trip.
func rawLine(d *envfile.Doc, key string) string {
	raw := ""
	for _, l := range d.Lines {
		if l.Key == key {
			raw = strings.TrimLeft(l.Raw, " \t")
			raw = strings.TrimPrefix(raw, "export ")
		}
	}
	return raw
}

// Kept lists the keys of path this machine keeps its own values for.
func (s *Session) Kept(path string) []string {
	if !project.IsEnvFormat(path) {
		return nil
	}
	return layerKeys(s.Vault.layer(path))
}

// Keep makes keys of path this machine's own (R4): from now on they keep the
// value they have here, which other machines' changes leave alone and edits
// here don't send. A value in values sets the key as well (KEY=VALUE).
// Keeping a key held in a conflict settles it: this machine keeps its value,
// the others the shared one.
func (s *Session) Keep(ctx context.Context, path string, keys []string, values map[string]string) (Change, error) {
	if !project.IsEnvFormat(path) {
		return Change{}, fmt.Errorf("%s isn't an env file: only keys of env files can be kept", path)
	}
	if len(keys) == 0 {
		return Change{}, errors.New("name the keys to keep")
	}
	if !s.InjectOnly() {
		// Start from the newest values, so what this machine keeps is what
		// it runs with.
		if _, err := s.Pull(ctx); err != nil {
			return Change{}, err
		}
	}
	release, err := s.lock(ctx)
	if err != nil {
		return Change{}, err
	}
	defer release()
	if err := s.refresh(ctx); err != nil {
		return Change{}, err
	}
	in, err := s.inspect(path)
	if err != nil {
		return Change{}, err
	}
	var doc []byte
	switch {
	case s.InjectOnly() || in == nil || !in.onDisk:
		if l := s.Vault.Latest(path); l != nil && l.Op == vaultlog.OpPut {
			doc = render(l.Content, s.Vault.layer(path))
		}
	default:
		doc = in.disk
	}
	d := envfile.Parse(doc)
	for _, k := range keys {
		if v, ok := values[k]; ok {
			if err := d.Set(k, v, ""); err != nil {
				return Change{}, err
			}
		} else if _, ok := d.Get(k); !ok {
			return Change{}, fmt.Errorf("%s isn't in %s here: give it a value, like `portal keep %s=…`", k, path, k)
		}
	}
	want := d.Bytes()
	ver, err := s.writeLayer(ctx, path, setLayer(s.Vault.layer(path), want, keys, nil))
	if err != nil {
		return Change{}, err
	}
	if in != nil && in.onDisk && !s.InjectOnly() {
		if len(values) > 0 && !slices.Equal(want, in.disk) {
			if err := s.write(in, want); err != nil {
				return Change{}, editedWhile(path, err)
			}
		}
		if in.st != nil {
			in.st.Machine = layerSeq(ver)
			for _, k := range keys {
				delete(in.st.Held, k) // kept here, shared there: settled
			}
			if len(in.st.Held) == 0 {
				in.st.Held = nil
			}
		}
		if err := s.save(); err != nil {
			return Change{}, err
		}
	}
	// Keeping it again keeps it on purpose: a notice that a teammate
	// changed it is answered.
	me := s.e.Device.ID()
	if err := s.dismiss(ctx, func(c Clash) bool { return c.Machine == me && c.Path == path && slices.Contains(keys, c.Key) }); err != nil {
		return Change{}, err
	}
	sort.Strings(keys)
	return Change{Path: path, Action: "kept", Keys: keys, Detail: "this machine keeps its own value; other machines keep the shared one"}, nil
}

// Unkeep gives keys of path back to the shared value on this machine.
func (s *Session) Unkeep(ctx context.Context, path string, keys []string) (Change, error) {
	if !s.InjectOnly() {
		if _, err := s.Pull(ctx); err != nil {
			return Change{}, err
		}
	}
	release, err := s.lock(ctx)
	if err != nil {
		return Change{}, err
	}
	defer release()
	if err := s.refresh(ctx); err != nil {
		return Change{}, err
	}
	l := s.Vault.layer(path)
	kept := layerKeys(l)
	for _, k := range keys {
		if !slices.Contains(kept, k) {
			return Change{}, fmt.Errorf("this machine doesn't keep its own %s in %s", k, path)
		}
	}
	ver, err := s.writeLayer(ctx, path, setLayer(l, nil, nil, keys))
	if err != nil {
		return Change{}, err
	}
	if s.InjectOnly() {
		return Change{Path: path, Action: "unkept", Keys: keys, Detail: "takes the shared value again"}, nil
	}
	in, err := s.inspect(path)
	if err != nil {
		return Change{}, err
	}
	if in != nil && in.onDisk && in.st != nil {
		if err := s.write(in, envfile.Revert(in.disk, in.base, keys)); err != nil {
			return Change{}, editedWhile(path, err)
		}
		in.st.Machine = layerSeq(ver)
		if err := s.save(); err != nil {
			return Change{}, err
		}
	}
	return Change{Path: path, Action: "unkept", Keys: keys, Detail: "takes the shared value again"}, nil
}

func editedWhile(path string, err error) error {
	if errors.Is(err, errEdited) {
		return fmt.Errorf("%s was edited meanwhile, so nothing was changed: try again", path)
	}
	return err
}

// keptSet is a set of key names.
func keptSet(keys []string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}
