package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
)

// init prepares the parts the LocalAPI uses; safe to call more than once.
func (d *Daemon) init() {
	d.pairMu.Lock()
	defer d.pairMu.Unlock()
	if d.ops == nil {
		d.ops = make(chan func(context.Context))
	}
	if d.pairings == nil {
		d.pairings = map[string]*pendingPairing{}
	}
	if d.joins == nil {
		d.joins = map[string]*pendingJoin{}
	}
}

// do runs fn on the sync loop, so actions never race a sync.
func (d *Daemon) do(ctx context.Context, fn func(context.Context) error) error {
	done := make(chan error, 1)
	select {
	case d.ops <- func(lctx context.Context) { done <- fn(lctx) }:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Model returns the last built app model (nil before the first sync).
func (d *Daemon) Model() *Model {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.model
}

func (d *Daemon) checkoutSession(ctx context.Context, root string) (*engine.Session, error) {
	co, err := d.Home.LoadCheckout(root)
	if err != nil {
		return nil, err
	}
	if co == nil {
		return nil, fmt.Errorf("%s is not a checkout on this machine", root)
	}
	return d.session(ctx, co)
}

// Conflict explains a conflicted file.
func (d *Daemon) Conflict(ctx context.Context, root, path string) (*engine.ConflictView, error) {
	var cv *engine.ConflictView
	err := d.do(ctx, func(ctx context.Context) error {
		s, err := d.checkoutSession(ctx, root)
		if err != nil {
			return err
		}
		cv, err = s.ConflictView(path)
		if err == nil && cv == nil {
			err = errors.New("that file has no conflict (anymore)")
		}
		return err
	})
	return cv, err
}

// KeepRequest makes keys of a file in a checkout this machine's own, or
// (Keep false) gives them back to the shared value.
type KeepRequest struct {
	Root string   `json:"root"`
	Path string   `json:"path"`
	Keys []string `json:"keys"`
	Keep bool     `json:"keep"`
}

// Keep applies a KeepRequest.
func (d *Daemon) Keep(ctx context.Context, r KeepRequest) (engine.Change, error) {
	var c engine.Change
	err := d.do(ctx, func(ctx context.Context) error {
		s, err := d.checkoutSession(ctx, r.Root)
		if err != nil {
			return err
		}
		if r.Keep {
			c, err = s.Keep(ctx, r.Path, r.Keys, nil)
		} else {
			c, err = s.Unkeep(ctx, r.Path, r.Keys)
		}
		if err == nil {
			d.record(r.Root, []engine.Change{c})
			d.Kick()
		}
		return err
	})
	return c, err
}

// UndoRequest takes back one version of a project's file.
type UndoRequest struct {
	VaultID string `json:"vault_id"`
	Seq     uint64 `json:"seq"`
}

// Undo reverts a version, keeping later changes (engine.Revert).
func (d *Daemon) Undo(ctx context.Context, r UndoRequest) (engine.Change, error) {
	var c engine.Change
	err := d.do(ctx, func(ctx context.Context) error {
		v, err := d.e.OpenVault(ctx, r.VaultID)
		if err != nil {
			return err
		}
		if c, err = d.e.Revert(ctx, v, r.Seq); err != nil {
			return err
		}
		d.Kick()
		return nil
	})
	return c, err
}

// ResolveRequest picks a side for a whole file or per key.
type ResolveRequest struct {
	Root string            `json:"root"`
	Path string            `json:"path"`
	Side string            `json:"side,omitempty"` // mine, theirs or own, for every key
	Keep map[string]string `json:"keep,omitempty"` // key -> mine, theirs or own
}

// Resolve applies a resolution, then pushes it.
func (d *Daemon) Resolve(ctx context.Context, r ResolveRequest) error {
	side := func(s string) (envfile.Side, error) {
		switch s {
		case "mine":
			return envfile.Mine, nil
		case "theirs":
			return envfile.Theirs, nil
		case "own":
			return envfile.Own, nil
		}
		return envfile.Unresolved, fmt.Errorf("side must be mine, theirs or own, not %q", s)
	}
	all := envfile.Unresolved
	if r.Side != "" {
		s, err := side(r.Side)
		if err != nil {
			return err
		}
		all = s
	}
	keep := map[string]envfile.Side{}
	for k, v := range r.Keep {
		s, err := side(v)
		if err != nil {
			return err
		}
		if k == "(whole file)" {
			k = ""
		}
		keep[k] = s
	}
	return d.do(ctx, func(ctx context.Context) error {
		s, err := d.checkoutSession(ctx, r.Root)
		if err != nil {
			return err
		}
		c, err := s.Resolve(ctx, r.Path, func(k string) envfile.Side {
			if s, ok := keep[k]; ok {
				return s
			}
			return all
		})
		if err != nil {
			return err
		}
		d.record(r.Root, []engine.Change{c})
		cs, err := s.Push(ctx)
		d.record(r.Root, cs)
		d.Kick()
		return err
	})
}

// rotateAfterRevoke moves every vault this machine holds to a new key when a
// machine was removed since its epoch began, whoever removed it: the machine
// that revoked may not hold every vault (PROTOCOL.md §5.3).
func (d *Daemon) rotateAfterRevoke(ctx context.Context) {
	last := d.e.Chain.LastRevoke()
	if last <= d.rotatedThrough {
		return
	}
	vs, err := d.e.KeyedVaults(ctx)
	if err != nil {
		d.Log.Warn("rotating after a revoke", "err", err)
		return
	}
	for _, v := range vs {
		rotated, err := v.RotateIfNeeded(ctx)
		if err != nil {
			d.Log.Warn("rotating after a revoke", "vault", v.ID, "err", err)
			return // try again next sync
		}
		if rotated {
			d.record("", []engine.Change{{Action: "rotated", Detail: "new key for " + v.ProjectID + " after a machine was removed"}})
		}
	}
	d.rotatedThrough = last
}

// Revoke removes a machine from the account (the app's Remove machine).
func (d *Daemon) Revoke(ctx context.Context, id string) (*engine.RevokeResult, error) {
	var res *engine.RevokeResult
	err := d.do(ctx, func(ctx context.Context) error {
		var err error
		res, err = d.e.RevokeDevice(ctx, id)
		if err == nil {
			d.rotatedThrough = d.e.Chain.LastRevoke()
			d.Kick()
		}
		return err
	})
	return res, err
}

// --- pairing: the app approves a machine running `portal join` ---------------

const pairingDecisionWait = 2 * time.Minute

type pendingPairing struct {
	request  chan engine.JoinRequest
	decision chan engine.Decision
	result   chan PairingResult
}

// PairingRequest is what the app shows before approving.
type PairingRequest struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Hostname string `json:"hostname"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Mode     string `json:"mode"`
	Address  string `json:"address"` // as the relay reports it
}

// PairingResult is the outcome.
type PairingResult struct {
	Approved bool   `json:"approved"`
	Machine  string `json:"machine,omitempty"`
	Projects int    `json:"projects,omitempty"`
	Error    string `json:"error,omitempty"`
}

// BeginPairing answers a code shown by `portal join` and waits for the
// machine's authenticated request. Nothing is granted until DecidePairing.
func (d *Daemon) BeginPairing(ctx context.Context, code string) (PairingRequest, error) {
	d.init()
	e, err := engine.Load(ctx, d.Home) // its own engine: pairing waits on a person
	if err != nil {
		return PairingRequest{}, err
	}
	b := make([]byte, 8)
	rand.Read(b)
	id := hex.EncodeToString(b)
	p := &pendingPairing{request: make(chan engine.JoinRequest, 1), decision: make(chan engine.Decision, 1), result: make(chan PairingResult, 1)}
	failed := make(chan error, 1)
	go func() {
		pctx, cancel := context.WithTimeout(context.Background(), 2*pairingDecisionWait)
		defer cancel()
		dev, n, err := e.ApprovePairingWith(pctx, code, func(r engine.JoinRequest) engine.Decision {
			p.request <- r
			select {
			case dec := <-p.decision:
				return dec
			case <-time.After(pairingDecisionWait):
				return engine.Decision{}
			}
		})
		switch {
		case err == nil:
			p.result <- PairingResult{Approved: true, Machine: dev.Name, Projects: n}
			d.Kick()
		case errors.Is(err, engine.ErrDeclined):
			p.result <- PairingResult{}
		default:
			failed <- err
			p.result <- PairingResult{Error: err.Error()}
		}
		d.pairMu.Lock()
		delete(d.pairings, id)
		d.pairMu.Unlock()
	}()
	select {
	case r := <-p.request:
		d.pairMu.Lock()
		d.pairings[id] = p
		d.pairMu.Unlock()
		return PairingRequest{ID: id, Name: r.Device.Name, Hostname: r.Hostname, OS: r.OS, Arch: r.Arch, Mode: r.Mode, Address: r.PeerIP}, nil
	case err := <-failed:
		return PairingRequest{}, err
	case <-ctx.Done():
		return PairingRequest{}, ctx.Err()
	}
}

// PairingDecision is the app's answer.
type PairingDecision struct {
	Approve bool     `json:"approve"`
	Vaults  []string `json:"vaults"` // nil: every project
	Mode    string   `json:"mode,omitempty"`
}

// DecidePairing approves or declines a pending pairing and waits for the
// outcome.
func (d *Daemon) DecidePairing(ctx context.Context, id string, dec PairingDecision) (PairingResult, error) {
	d.pairMu.Lock()
	p := d.pairings[id]
	d.pairMu.Unlock()
	if p == nil {
		return PairingResult{}, errors.New("no pairing in progress with that id (it may have timed out)")
	}
	p.decision <- engine.Decision{Approve: dec.Approve, Vaults: dec.Vaults, Mode: dec.Mode}
	select {
	case r := <-p.result:
		return r, nil
	case <-ctx.Done():
		return PairingResult{}, ctx.Err()
	}
}

// --- onboarding import -------------------------------------------------------

// ImportCandidate is an env file found on this machine.
type ImportCandidate struct {
	Root    string `json:"root"`
	Path    string `json:"path"`
	Project string `json:"project"`
	Vars    int    `json:"vars"`
	Ignored bool   `json:"ignored"` // git ignores it (safe); false: warn
	Known   bool   `json:"known"`   // already on Portal
}

// ImportRoots are where the scan looks, under the user's home, plus any
// configured roots.
var ImportRoots = []string{"code", "dev", "src", "projects", "work", "Developer", "repos", "git", "sites"}

// AddRoot adds dir to the folders the import scan and the new-clone watch
// look in, for projects kept somewhere the defaults miss (the Desktop).
func (d *Daemon) AddRoot(ctx context.Context, dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("%q is not an absolute path", dir)
	}
	dir = filepath.Clean(dir)
	if dir == string(filepath.Separator) {
		return errors.New("pick a folder with your projects in it, not the whole disk")
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	return d.do(ctx, func(context.Context) error {
		for _, r := range d.e.Config.Roots {
			if r == dir {
				return nil
			}
		}
		d.e.Config.Roots = append(d.e.Config.Roots, dir)
		d.noteSettings(nil)
		return d.e.Home.SaveConfig(d.e.Config)
	})
}

// ScanImports finds env files in git checkouts under the import roots.
func (d *Daemon) ScanImports(ctx context.Context) ([]ImportCandidate, []string, error) {
	var roots []string
	h, err := d.ScanHome, error(nil)
	if h == "" {
		h, err = os.UserHomeDir()
	}
	if err == nil {
		for _, r := range ImportRoots {
			if fi, err := os.Stat(filepath.Join(h, r)); err == nil && fi.IsDir() {
				roots = append(roots, filepath.Join(h, r))
			}
		}
	}
	var out []ImportCandidate
	err = d.do(ctx, func(ctx context.Context) error {
		for _, r := range d.e.Config.Roots {
			if !slices.Contains(roots, r) {
				roots = append(roots, r)
			}
		}
		seen := map[string]bool{}
		for _, r := range roots {
			for _, repo := range project.FindRepos(r, 3) {
				if seen[repo] {
					continue
				}
				seen[repo] = true
				p, err := project.Detect(repo, "")
				if err != nil {
					continue
				}
				files, err := project.Candidates(p.Root)
				if err != nil {
					continue
				}
				co, _ := d.Home.LoadCheckout(p.Root)
				for _, f := range files {
					b, err := os.ReadFile(filepath.Join(p.Root, filepath.FromSlash(f)))
					if err != nil {
						continue
					}
					known := co != nil && co.Files[f] != nil
					out = append(out, ImportCandidate{
						Root: p.Root, Path: f, Project: p.ID, Vars: len(envfile.Parse(b).Keys()),
						Ignored: project.Ignored(p.Root, f), Known: known,
					})
				}
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].Known != out[j].Known {
			return !out[i].Known // new files first
		}
		if out[i].Root != out[j].Root {
			return out[i].Root < out[j].Root
		}
		return out[i].Path < out[j].Path
	})
	return out, roots, err
}

// ImportFile names one file to import.
type ImportFile struct {
	Root string `json:"root"`
	Path string `json:"path"`
}

// Import puts the chosen files on Portal, creating projects as needed.
func (d *Daemon) Import(ctx context.Context, files []ImportFile) ([]engine.Change, error) {
	byRoot := map[string][]string{}
	for _, f := range files {
		byRoot[f.Root] = append(byRoot[f.Root], f.Path)
	}
	var out []engine.Change
	err := d.do(ctx, func(ctx context.Context) error {
		for root, paths := range byRoot {
			p, err := project.Detect(root, "")
			if err != nil {
				return fmt.Errorf("%s: %w", root, err)
			}
			if p.Root != root {
				return fmt.Errorf("%s is not the top of its git checkout", root)
			}
			s, _, err := d.e.InitProject(ctx, p)
			if err != nil {
				return err
			}
			cs, err := s.Add(ctx, paths)
			d.record(root, cs)
			out = append(out, cs...)
			if err != nil {
				return err
			}
			d.sessions[root] = s
		}
		d.Kick()
		return nil
	})
	return out, err
}

// ShareRequest sends this account's own values in a team project to the
// team: every unshared key, or only Keys (keys or file paths). Mine and
// Theirs settle keys a teammate changed since (engine.ShareOptions).
type ShareRequest struct {
	VaultID string   `json:"vault_id"`
	Keys    []string `json:"keys,omitempty"`
	Mine    []string `json:"mine,omitempty"`
	Theirs  []string `json:"theirs,omitempty"`
}

// Share applies a ShareRequest from one of the project's checkouts here, so
// edits on disk go with it.
func (d *Daemon) Share(ctx context.Context, r ShareRequest) ([]engine.Change, error) {
	var cs []engine.Change
	err := d.do(ctx, func(ctx context.Context) error {
		cos, err := d.e.Home.Checkouts()
		if err != nil {
			return err
		}
		for _, co := range cos {
			if co.VaultID != r.VaultID {
				continue
			}
			s, err := d.checkoutSession(ctx, co.Root)
			if err != nil {
				return err
			}
			if cs, err = s.Share(ctx, engine.ShareOptions{Only: r.Keys, Mine: r.Mine, Theirs: r.Theirs}); err == nil {
				d.record(co.Root, cs)
				d.Kick()
			}
			return err
		}
		return errors.New("this project has no checkout on this machine: share from one that has it")
	})
	return cs, err
}

// MemberRequest changes a member of a team project: their role, or with
// Remove, takes them out.
type MemberRequest struct {
	VaultID string `json:"vault_id"`
	Member  string `json:"member"` // account ID or name
	Role    string `json:"role,omitempty"`
	Remove  bool   `json:"remove,omitempty"`
}

// MemberResult says what changed; Readable lists what a removed member
// could read.
type MemberResult struct {
	Member   engine.Member `json:"member"`
	Readable []string      `json:"readable,omitempty"`
}

// SetMember applies a MemberRequest.
// AnswerRequest lets someone asking for a project in with Role, or with
// Decline, says not now.
type AnswerRequest struct {
	VaultID string `json:"vault_id"`
	Account string `json:"account"`
	Role    string `json:"role,omitempty"`
	Decline bool   `json:"decline,omitempty"`
}

// Answer applies an AnswerRequest.
func (d *Daemon) Answer(ctx context.Context, r AnswerRequest) (engine.Member, error) {
	var m engine.Member
	err := d.do(ctx, func(ctx context.Context) error {
		i := slices.IndexFunc(d.requests, func(x home.AccessRequest) bool { return x.Vault == r.VaultID && x.Account == r.Account })
		if i < 0 {
			return errors.New("no such request: it may have been answered on another machine")
		}
		role := r.Role
		if r.Decline {
			role = ""
		} else if role == "" {
			role = engine.RoleWriter
		}
		var err error
		if m, err = d.e.AnswerRequest(ctx, d.requests[i], role); err == nil {
			d.requests = slices.Delete(d.requests, i, i+1)
			d.Kick()
		}
		return err
	})
	return m, err
}

func (d *Daemon) SetMember(ctx context.Context, r MemberRequest) (MemberResult, error) {
	var res MemberResult
	err := d.do(ctx, func(ctx context.Context) error {
		v, err := d.e.OpenVault(ctx, r.VaultID)
		if err != nil {
			return err
		}
		if r.Remove {
			res.Member, res.Readable, err = d.e.RemoveMember(ctx, v, r.Member)
		} else {
			res.Member, err = d.e.SetRole(ctx, v, r.Member, r.Role)
		}
		if err == nil {
			d.Kick()
		}
		return err
	})
	return res, err
}
