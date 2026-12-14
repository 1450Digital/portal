package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/vaultlog"
)

// Personal copies of team projects (SYNC-RULES.md §4, T1).
//
// On a project shared with other accounts, each account keeps its own copy
// of every file in a vault only its own machines can read: its personal
// vault (kind "personal"). That copy is what its checkouts sync with, so an
// edit reaches the account's other machines at once and the team only when
// someone runs `portal share`. The account's machine values (layers.go) live
// there too, so teammates never see them.
//
// The copy follows the team's files: when a shared file moves on, the new
// version is merged into the copy, key by key, against the shared version
// the copy was last based on (basesPath). A key changed on both sides keeps
// this account's value: it was never shared, so it isn't the team's yet.
//
// Sharing writes the copy's values for the chosen keys into the shared file.

const kindPersonal = "personal"

// basesPath records, per file, the shared version the personal copy is
// based on.
const basesPath = ReservedPrefix + "bases.json"

func (v *Vault) bases() map[string]uint64 {
	out := map[string]uint64{}
	if l := v.Latest(basesPath); l != nil && l.Op == vaultlog.OpPut {
		_ = json.Unmarshal(l.Content, &out)
	}
	return out
}

// Personal reports whether this is a personal vault.
func (v *Vault) Personal() bool { return v.Kind == kindPersonal }

// personalVault finds this account's personal vault for a team project,
// making it if create is set and there is none.
func (e *Engine) personalVault(ctx context.Context, shared *Vault, create bool) (*Vault, error) {
	if id := e.Config.Personal[shared.ID]; id != "" {
		pv, err := e.OpenVault(ctx, id)
		if err == nil && pv.Personal() && pv.Shared == shared.ID {
			return pv, nil
		}
		if err != nil && !errors.Is(err, ErrNoAccess) {
			return nil, err
		}
	}
	infos, err := e.Client.Vaults(ctx)
	if err != nil {
		return nil, err
	}
	// Two machines may have made one at once: the lowest ID wins.
	sort.Slice(infos, func(i, j int) bool { return infos[i].VaultID < infos[j].VaultID })
	var found *Vault
	for _, info := range infos {
		if info.Owner != "" && info.Owner != e.Config.AccountID || info.VaultID == shared.ID {
			continue
		}
		if _, known := e.Config.Vaults[info.VaultID]; known {
			continue
		}
		pv, err := e.OpenVault(ctx, info.VaultID)
		if errors.Is(err, ErrNoAccess) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if pv.Personal() && pv.Shared == shared.ID {
			found = pv
			break
		}
	}
	if found == nil && create {
		var to []string
		for _, id := range shared.Access() {
			if _, ok := e.Chain.Device(id); ok {
				to = append(to, id)
			}
		}
		if found, err = e.createVault(ctx, projectMeta{Kind: kindPersonal, ProjectID: shared.ProjectID, Shared: shared.ID}, e.inChainOrder(to)); err != nil {
			return nil, err
		}
	}
	if found == nil {
		return nil, nil
	}
	if e.Config.Personal == nil {
		e.Config.Personal = map[string]string{}
	}
	if e.Config.Personal[shared.ID] != found.ID {
		e.Config.Personal[shared.ID] = found.ID
		if err := e.Home.SaveConfig(e.Config); err != nil {
			return nil, err
		}
	}
	return found, nil
}

// syncPersonal brings the personal copy pv up to date with the shared
// vault: new shared versions are merged in, and this machine's values move
// over from the shared vault the first time.
func (e *Engine) syncPersonal(ctx context.Context, shared, pv *Vault) error {
	for attempt := 0; ; attempt++ {
		err := e.syncPersonalOnce(ctx, shared, pv)
		if errors.Is(err, ErrMoved) && attempt < 3 {
			if err := pv.refresh(ctx); err != nil {
				return err
			}
			continue
		}
		return err
	}
}

func (e *Engine) syncPersonalOnce(ctx context.Context, shared, pv *Vault) error {
	b := pv.bases()
	changed := false
	var add []Clash
	var paths []string
	for p := range shared.latest {
		if !strings.HasPrefix(p, ReservedPrefix) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		sv := shared.Latest(p)
		if b[p] == sv.Seq {
			continue
		}
		theirs := contentOf(sv)
		cur := pv.Latest(p)
		mine := contentOf(cur)
		var next []byte
		base := shared.At(b[p])
		if b[p] != 0 {
			add = append(add, found(pv, p, contentOf(base), mine, theirs, sv.Seq)...)
		}
		switch {
		case b[p] == 0 && cur == nil:
			next = theirs // first copy
		case bytes.Equal(mine, contentOf(base)) && (cur == nil || cur.Op == vaultlog.OpDelete) == (base == nil || base.Op == vaultlog.OpDelete):
			next = theirs // nothing of this account's own: follow the team
		default:
			next, _ = merge(p, contentOf(base), mine, theirs, func(string) envfile.Side { return envfile.Mine })
			if sv.Op == vaultlog.OpDelete && bytes.Equal(next, mine) && len(envfile.Parse(next).Keys()) == 0 && project.IsEnvFormat(p) {
				next = nil
			}
		}
		del := next == nil && sv.Op == vaultlog.OpDelete
		if err := pv.writeIfChanged(ctx, p, next, del); err != nil {
			return err
		}
		b[p] = sv.Seq
		changed = true
	}
	// This machine's values for the project's files move over once.
	for p := range shared.latest {
		dev, file, ok := splitMachinePath(p)
		if !ok || dev != e.Device.ID() || pv.Latest(p) != nil {
			continue
		}
		if l := shared.layerAt(dev, file, 0); l != nil {
			if _, err := pv.write(ctx, vaultlog.OpPut, p, l.Content, 0); err != nil {
				return err
			}
		}
	}
	// Clashes first: if recording them fails, the merge runs again and
	// finds them again; once the bases move on, it wouldn't.
	if err := pv.setClashes(ctx, stillOpen(pv, shared, addClashes(pv.clashes(), add))); err != nil {
		return err
	}
	if !changed {
		return nil
	}
	return pv.setBases(ctx, b)
}

func contentOf(v *Version) []byte {
	if v == nil || v.Op != vaultlog.OpPut {
		return nil
	}
	return v.Content
}

// writeIfChanged puts content at path (or deletes it), unless it is
// already so.
func (v *Vault) writeIfChanged(ctx context.Context, path string, content []byte, del bool) error {
	cur := v.Latest(path)
	var base uint64
	if cur != nil {
		base = cur.Seq
	}
	switch {
	case del && (cur == nil || cur.Op == vaultlog.OpDelete):
		return nil
	case del:
		_, err := v.write(ctx, vaultlog.OpDelete, path, nil, base)
		return err
	case cur != nil && cur.Op == vaultlog.OpPut && bytes.Equal(cur.Content, content):
		return nil
	}
	_, err := v.write(ctx, vaultlog.OpPut, path, content, base)
	return err
}

func (v *Vault) setBases(ctx context.Context, b map[string]uint64) error {
	body, _ := json.Marshal(b)
	var base uint64
	if l := v.Latest(basesPath); l != nil {
		base = l.Seq
		if bytes.Equal(l.Content, body) {
			return nil
		}
	}
	_, err := v.write(ctx, vaultlog.OpPut, basesPath, body, base)
	return err
}

// --- sessions on team projects ---------------------------------------------

// Team reports whether the session syncs with this account's personal copy:
// its project is, or was, shared with other accounts. Once shared, a
// project keeps each account's copy, so a checkout never has to move back.
func (s *Session) Team() bool { return s.Vault != s.Shared }

// everShared reports whether the project has had a member list.
func (v *Vault) everShared() bool { return v.Latest(membersPath) != nil }

// enterTeam moves the session onto this account's personal copy once its
// project is shared. A checkout synced with the shared vault before keeps
// its state where the copy has the same content.
func (s *Session) enterTeam(ctx context.Context) error {
	if !s.Shared.everShared() || s.Team() {
		return nil
	}
	pv, err := s.e.personalVault(ctx, s.Shared, true)
	if err != nil {
		return err
	}
	if err := s.e.syncPersonal(ctx, s.Shared, pv); err != nil {
		return err
	}
	s.Vault = pv
	if s.co.Personal == pv.ID {
		return nil
	}
	files := map[string]*home.FileState{}
	for path, st := range s.co.Files {
		if st.Conflict != 0 {
			continue // merged again from the copy
		}
		ver := pv.sameAs(path, contentOf(s.Shared.At(st.Seq)))
		if ver == nil {
			continue
		}
		next := &home.FileState{Seq: ver.Seq}
		if st.Machine != 0 {
			if l := pv.layer(path); l != nil {
				next.Machine = l.Seq
			}
		}
		for k := range st.Held {
			if next.Held == nil {
				next.Held = map[string]uint64{}
			}
			next.Held[k] = ver.Seq
		}
		files[path] = next
	}
	s.co.Files, s.co.Personal = files, pv.ID
	return s.e.Home.SaveCheckout(s.co)
}

// sameAs returns the newest version of path with this content.
func (v *Vault) sameAs(path string, content []byte) *Version {
	if content == nil {
		return nil
	}
	for i := len(v.versions) - 1; i >= 0; i-- {
		ver := v.versions[i]
		if ver.Path == path && ver.Op == vaultlog.OpPut && bytes.Equal(ver.Content, content) {
			return ver
		}
	}
	return nil
}

// refresh fetches new entries; on a team project it also brings the
// personal copy up to date with the team's files.
func (s *Session) refresh(ctx context.Context) error {
	if s.Dev != nil && s.Dev != s.Shared {
		if err := s.Dev.refresh(ctx); err != nil {
			return err
		}
	}
	if s.envVaults != nil {
		clear(s.envVaults)
		defer func() { _ = s.chooseEnv(ctx) }()
	}
	if !s.Team() {
		if err := s.Vault.refresh(ctx); err != nil {
			return err
		}
		return s.enterTeam(ctx)
	}
	if err := s.Shared.refresh(ctx); err != nil {
		err = s.e.outOfTeam(s.Shared.ID, err)
		if !s.Shared.IsEnvironment() || !(errors.Is(err, ErrOutOfTeam) || isNotFound(err)) {
			return err
		}
		// Taken out of this environment, not the project: the checkout
		// goes back to development (chooseEnv, then SwitchEnv).
		s.envLost = true
	}
	if err := s.Vault.refresh(ctx); err != nil {
		return err
	}
	return s.e.syncPersonal(ctx, s.Shared, s.Vault)
}

// Unshared lists, per file, the keys whose value in this account's copy is
// not the team's: "" stands for a whole file that isn't a .env file.
func (s *Session) Unshared() map[string][]string {
	if !s.Team() {
		return nil
	}
	return unshared(s.Vault, s.Shared)
}

// Unshared is Session.Unshared for a project with no checkout open: this
// account's copy against the team's files, as last synced.
func (e *Engine) Unshared(ctx context.Context, v *Vault) (map[string][]string, error) {
	if !v.everShared() {
		return nil, nil
	}
	pv, err := e.personalVault(ctx, v, false)
	if err != nil || pv == nil {
		return nil, err
	}
	return unshared(pv, v), nil
}

func unshared(pv, shared *Vault) map[string][]string {
	out := map[string][]string{}
	for _, p := range pv.Paths() {
		mine, theirs := contentOf(pv.Latest(p)), contentOf(shared.Latest(p))
		if bytes.Equal(mine, theirs) {
			continue
		}
		if !project.IsEnvFormat(p) {
			out[p] = []string{""}
			continue
		}
		keys := envfile.Changed(theirs, mine)
		if len(keys) > 0 {
			out[p] = keys
		}
	}
	return out
}

// ErrMayNotShare: this account reads the project but doesn't write it.
var ErrMayNotShare = errors.New("you're a reader in this project: your edits stay yours, and only writers share with the team")

// ErrNotTeam: share needs a project shared with other accounts.
var ErrNotTeam = errors.New("this project isn't shared with a team: edits already reach all your machines")

// ShareOptions says what Share sends. Names are keys, or a file's path for
// every key in it.
type ShareOptions struct {
	// Only shares just these; empty shares everything unshared.
	Only []string
	// Mine and Theirs settle share clashes (keys a teammate changed since
	// this account's copy took its own value): Mine sends this account's
	// value over the team's, Theirs takes the team's into the copy.
	Mine, Theirs []string
}

func named(names []string, path, key string) bool {
	return slices.Contains(names, path) || key != "" && slices.Contains(names, key)
}

// Share sends this account's own values to the team. A key a teammate
// changed since is held back (an Action "clash" change) unless opts settles
// it. Local edits are pushed to the personal copy first.
func (s *Session) Share(ctx context.Context, opts ShareOptions) ([]Change, error) {
	if !s.Team() {
		return nil, ErrNotTeam
	}
	if !s.Shared.MayShare() {
		return nil, ErrMayNotShare
	}
	if s.e.Follows(s.Shared) {
		return nil, errors.New("this machine is a follower in this project, so it doesn't send: share from a machine that sends")
	}
	if _, err := s.Push(ctx); err != nil {
		return nil, err
	}
	out, tookTheirs, err := s.share(ctx, opts)
	if err == nil && tookTheirs {
		// Bring the team's values onto disk here.
		_, err = s.Pull(ctx)
	}
	return out, err
}

func (s *Session) share(ctx context.Context, opts ShareOptions) (out []Change, tookTheirs bool, err error) {
	release, err := s.lock(ctx)
	if err != nil {
		return nil, false, err
	}
	defer release()
	for attempt := 0; ; attempt++ {
		if err := s.refresh(ctx); err != nil {
			return nil, false, err
		}
		out, tookTheirs = out[:0], false
		clashes := map[string]map[string]Clash{}
		for _, c := range s.Clashes() {
			if c.Machine == "" {
				if clashes[c.Path] == nil {
					clashes[c.Path] = map[string]Clash{}
				}
				clashes[c.Path][c.Key] = c
			}
		}
		var err error
		var settled []Clash
		paths := s.Unshared()
		for _, p := range sortedKeys(paths) {
			var send, take, held []string
			for _, k := range paths[p] {
				c, clash := clashes[p][k]
				switch {
				case clash && named(opts.Theirs, p, k):
					take = append(take, k)
					settled = append(settled, c)
				case len(opts.Only) > 0 && !named(opts.Only, p, k) && !named(opts.Mine, p, k):
				case clash && named(opts.Mine, p, k):
					send = append(send, k)
					settled = append(settled, c)
				case clash:
					held = append(held, k)
				default:
					send = append(send, k)
				}
			}
			if len(held) > 0 {
				c := clashes[p][held[0]]
				out = append(out, Change{Path: p, Action: "clash", Keys: wholeFileKeys(held), Detail: s.ChangedBy(c) + " changed it for the team since"})
			}
			if len(take) > 0 {
				if err = s.takeTheirs(ctx, p, take); err != nil {
					break
				}
				tookTheirs = true
				out = append(out, Change{Path: p, Action: "took theirs", Keys: wholeFileKeys(take)})
			}
			if len(send) > 0 {
				var c *Change
				if c, err = s.shareFile(ctx, p, send); err != nil {
					break
				}
				out = append(out, *c)
			}
		}
		if err == nil && len(settled) > 0 {
			err = s.dismiss(ctx, func(c Clash) bool { return slices.ContainsFunc(settled, c.same) })
		}
		if errors.Is(err, ErrMoved) && attempt < 3 {
			continue
		}
		if err != nil {
			return out, tookTheirs, err
		}
		return out, tookTheirs, nil
	}
}

func wholeFileKeys(keys []string) []string {
	if len(keys) == 1 && keys[0] == "" {
		return nil
	}
	return keys
}

func sortedKeys[T any](m map[string]T) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// takeTheirs sets keys of path in this account's copy to the team's values.
func (s *Session) takeTheirs(ctx context.Context, path string, keys []string) error {
	theirs := s.Shared.Latest(path)
	next := contentOf(theirs)
	if project.IsEnvFormat(path) && keys[0] != "" {
		next = envfile.Revert(contentOf(s.Vault.Latest(path)), next, keys)
	}
	gone := theirs == nil || theirs.Op == vaultlog.OpDelete
	return s.Vault.writeIfChanged(ctx, path, next, gone && (!project.IsEnvFormat(path) || keys[0] == ""))
}

func (s *Session) shareFile(ctx context.Context, path string, keys []string) (*Change, error) {
	cur := s.Shared.Latest(path)
	mine := s.Vault.Latest(path)
	next := contentOf(mine)
	if project.IsEnvFormat(path) {
		next = envfile.Revert(contentOf(cur), contentOf(mine), keys)
	}
	var base uint64
	if cur != nil {
		base = cur.Seq
	}
	op := vaultlog.OpPut
	if mine == nil || mine.Op == vaultlog.OpDelete {
		op, next = vaultlog.OpDelete, nil
	}
	ver, err := s.Shared.write(ctx, op, path, next, base)
	if err != nil {
		return nil, err
	}
	b := s.Vault.bases()
	if b[path] == base {
		// The copy already has what was just shared: it is now based on it.
		b[path] = ver.Seq
		if err := s.Vault.setBases(ctx, b); err != nil {
			return nil, err
		}
	}
	if keys[0] == "" {
		keys = nil
	}
	return &Change{Path: path, Action: "shared", Keys: keys}, nil
}
