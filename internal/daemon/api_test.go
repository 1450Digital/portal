package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/project"
)

type api struct {
	t   *testing.T
	url string
}

func newAPI(t *testing.T, d *Daemon) *api {
	srv := httptest.NewServer(d.handler())
	t.Cleanup(srv.Close)
	return &api{t: t, url: srv.URL}
}

func (a *api) call(method, path string, in, out any) int {
	a.t.Helper()
	var body bytes.Buffer
	if in != nil {
		json.NewEncoder(&body).Encode(in)
	}
	req, _ := http.NewRequest(method, a.url+path, &body)
	req.Header.Set(HeaderClient, "test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func waitModel(t *testing.T, d *Daemon, ok func(*Model) bool) *Model {
	t.Helper()
	var m *Model
	eventually(t, "the app model", func() bool {
		m = d.Model()
		return m != nil && ok(m)
	})
	return m
}

func TestWritesNeedTheClientHeader(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	a := newAPI(t, start(t, r.laptop))
	resp, err := http.Post(a.url+"/v1/sync", "text/plain", nil)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST without header: %v %v", resp.StatusCode, err)
	}
	req, _ := http.NewRequest("GET", a.url+"/v1/model", nil)
	req.Header.Set("Origin", "https://evil.example")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin GET: %v", resp.StatusCode)
	}
}

// The app's whole flow against one daemon: the model with its sync map,
// approving a machine with chosen projects and mode, then resolving a
// conflict that machine causes.
func TestAppFlow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	// A second project the new machine won't get.
	other := repo(t, r.code, "landing-site", "git@github.com:acme/landing-site.git")
	os.WriteFile(filepath.Join(other, ".env"), []byte("RESEND_KEY=re_1\n"), 0o600)
	cfg, _ := r.laptop.LoadConfig()
	cfg.Roots = []string{r.code}
	r.laptop.SaveConfig(cfg)
	d := start(t, r.laptop)
	a := newAPI(t, d)

	var cands struct {
		Files []ImportCandidate `json:"files"`
	}
	a.call("GET", "/v1/import", nil, &cands)
	var found *ImportCandidate
	for i, c := range cands.Files {
		if c.Root == other {
			found = &cands.Files[i]
		}
		if c.Root == r.root && !c.Known {
			t.Fatalf("already-imported file not marked known: %+v", c)
		}
	}
	if found == nil || found.Vars != 1 || found.Project != "github.com/acme/landing-site" {
		t.Fatalf("scan: %+v", cands.Files)
	}
	if code := a.call("POST", "/v1/import", map[string]any{"files": []ImportFile{{Root: other, Path: ".env"}}}, nil); code != 200 {
		t.Fatalf("import: %d", code)
	}

	m := waitModel(t, d, func(m *Model) bool { return len(m.Projects) == 2 })
	sf := m.Projects[1]
	if sf.Name != "storefront-api" || sf.Secrets != 2 || sf.Files[0].Keys[0].Key != "STRIPE_KEY" || strings.Contains(sf.Files[0].Keys[0].Masked, "test_1") {
		t.Fatalf("project: %+v", sf)
	}
	if sf.Sync[m.Me].State != "synced" || len(m.Machines) != 1 || len(m.History) == 0 {
		t.Fatalf("model: %+v", m)
	}

	// Pairing from the app: only storefront-api, inject-only.
	vpsHome := home.At(filepath.Join(t.TempDir(), "portal"))
	codes := make(chan string, 1)
	joined := make(chan error, 1)
	go func() {
		_, _, err := engine.PairJoin(ctx, vpsHome, engine.JoinOptions{Relay: r.relayURL, Name: "hetzner-agents-3", ShowCode: func(c string) { codes <- c }})
		joined <- err
	}()
	var req PairingRequest
	if code := a.call("POST", "/v1/pairings", map[string]string{"code": <-codes}, &req); code != 200 || req.Name != "hetzner-agents-3" || req.Mode != "files" {
		t.Fatalf("begin pairing: %d %+v", code, req)
	}
	var res PairingResult
	a.call("POST", "/v1/pairings/"+req.ID, PairingDecision{Approve: true, Vaults: []string{sf.VaultID}, Mode: engine.ModeInject}, &res)
	if !res.Approved || res.Projects != 1 {
		t.Fatalf("decide: %+v", res)
	}
	if err := <-joined; err != nil {
		t.Fatal(err)
	}
	cfg, _ = vpsHome.LoadConfig()
	if !cfg.InjectOnly() {
		t.Fatal("approver's mode choice not applied")
	}
	ve, err := engine.Load(ctx, vpsHome)
	if err != nil {
		t.Fatal(err)
	}
	vs, _ := ve.ReadableVaults(ctx)
	if len(vs) != 1 || vs[0].ProjectID != "github.com/acme/storefront-api" {
		t.Fatalf("new machine can read %d vaults", len(vs))
	}

	// The sync map shows the new machine once it has synced.
	m = waitModel(t, d, func(m *Model) bool {
		for _, p := range m.Projects {
			if p.Name == "storefront-api" && len(m.Machines) == 2 {
				for id, c := range p.Sync {
					if id != m.Me && c.State == "synced" {
						return true
					}
				}
			}
		}
		return false
	})
	for _, p := range m.Projects {
		for id, c := range p.Sync {
			if p.Name == "landing-site" && id != m.Me && c.State != "none" {
				t.Fatalf("new machine shows on a project it can't read: %+v", c)
			}
		}
	}

	// A conflict: the other machine pushes PORT=4000 while this one has
	// PORT=5000 on disk.
	vp, _ := project.Detect(r.root, "")
	theirs := "STRIPE_KEY=sk_test_1\nPORT=4000\nNEW=1\n"
	// Write "theirs" as the VPS would, straight to the vault.
	writeFromOther(t, ctx, ve, vp.ID, theirs)
	os.WriteFile(filepath.Join(r.root, ".env"), []byte("STRIPE_KEY=sk_test_1\nPORT=5000\n"), 0o600)
	m = waitModel(t, d, func(m *Model) bool { return len(m.Conflicts) == 1 })
	c := m.Conflicts[0]
	var cv engine.ConflictView
	if code := a.call("GET", "/v1/conflict?root="+c.Root+"&path=.env", nil, &cv); code != 200 {
		t.Fatalf("conflict view: %d", code)
	}
	if len(cv.Keys) != 1 || cv.Keys[0].Key != "PORT" || cv.Them != "hetzner-agents-3" || cv.Unchanged != 2 {
		t.Fatalf("conflict view: %+v", cv)
	}
	// Only PORT waits: the rest of the file synced, and PORT kept this
	// machine's value meanwhile.
	if got, _ := os.ReadFile(filepath.Join(r.root, ".env")); string(got) != "STRIPE_KEY=sk_test_1\nPORT=5000\nNEW=1\n" {
		t.Fatalf("while PORT is held:\n%s", got)
	}
	if code := a.call("POST", "/v1/resolve", ResolveRequest{Root: c.Root, Path: ".env", Keep: map[string]string{"PORT": "theirs"}}, nil); code != 200 {
		t.Fatalf("resolve: %d", code)
	}
	eventually(t, "the resolved file", fileIs(filepath.Join(r.root, ".env"), theirs))
}

// writeFromOther pushes content for .env from another machine (no checkout).
func writeFromOther(t *testing.T, ctx context.Context, e *engine.Engine, projectID, content string) {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	git(t, root, "init", "-q")
	os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".env\n"), 0o644)
	s, err := e.OpenProject(ctx, &project.Project{ID: projectID, Root: root})
	if err != nil {
		t.Fatal(err)
	}
	// Start from the shared version, then edit and push, as a person would.
	os.WriteFile(filepath.Join(root, ".env"), s.Vault.Latest(".env").Content, 0o600)
	if _, err := s.Add(ctx, []string{".env"}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, ".env"), []byte(content), 0o600)
	if cs, err := s.Push(ctx); err != nil || len(cs) != 1 || cs[0].Action != "pushed" {
		t.Fatalf("push from other machine: %+v %v", cs, err)
	}
}

// Removing a machine from the app: it's locked out, the vault moves to a new
// key, and the app learns what the machine could read.
func TestRevokeFromApp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	d := start(t, r.laptop)
	a := newAPI(t, d)

	vpsHome := home.At(filepath.Join(t.TempDir(), "portal"))
	codes := make(chan string, 1)
	joined := make(chan error, 1)
	go func() {
		_, _, err := engine.PairJoin(ctx, vpsHome, engine.JoinOptions{Relay: r.relayURL, Name: "old-vps", ShowCode: func(c string) { codes <- c }})
		joined <- err
	}()
	var req PairingRequest
	a.call("POST", "/v1/pairings", map[string]string{"code": <-codes}, &req)
	a.call("POST", "/v1/pairings/"+req.ID, PairingDecision{Approve: true}, nil)
	if err := <-joined; err != nil {
		t.Fatal(err)
	}
	ve, err := engine.Load(ctx, vpsHome)
	if err != nil {
		t.Fatal(err)
	}

	var res engine.RevokeResult
	if code := a.call("POST", "/v1/devices/"+d.e.Device.ID()+"/revoke", nil, nil); code != 400 {
		t.Fatalf("revoking the daemon's own machine: %d", code)
	}
	if code := a.call("POST", "/v1/devices/"+ve.Device.ID()+"/revoke", nil, &res); code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	if res.Name != "old-vps" || len(res.Rotated) != 1 || len(res.Exposed["github.com/acme/storefront-api"]) != 2 {
		t.Fatalf("result: %+v", res)
	}
	if _, err := engine.Load(ctx, vpsHome); !errors.Is(err, engine.ErrRemoved) {
		t.Fatalf("removed machine still loads: %v", err)
	}
	waitModel(t, d, func(m *Model) bool { return len(m.Machines) == 1 })
}

// Projects kept outside the usual code folders (on the Desktop) are found
// once the app adds their folder, and the folder is remembered.
func TestAddRootFromApp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	desk := t.TempDir()
	site := repo(t, desk, "landing-site", "git@github.com:acme/landing-site.git")
	os.WriteFile(filepath.Join(site, ".env"), []byte("RESEND_KEY=re_1\nFROM=hi@acme.dev\n"), 0o600)
	d := start(t, r.laptop)
	d.ScanHome = t.TempDir() // no default code folders
	a := newAPI(t, d)

	type scan struct {
		Files []ImportCandidate `json:"files"`
		Roots []string          `json:"roots"`
		Error string            `json:"error"`
	}
	var before scan
	a.call("GET", "/v1/import", nil, &before)
	for _, f := range before.Files {
		if f.Root == site {
			t.Fatalf("found before its folder was added: %+v", before)
		}
	}

	var after scan
	if code := a.call("POST", "/v1/roots", map[string]string{"path": desk}, &after); code != 200 {
		t.Fatalf("add root: %d %s", code, after.Error)
	}
	var found *ImportCandidate
	for i, f := range after.Files {
		if f.Root == site {
			found = &after.Files[i]
		}
	}
	if found == nil || found.Vars != 2 || found.Project != "github.com/acme/landing-site" || !slices.Contains(after.Roots, desk) {
		t.Fatalf("scan after adding %s: %+v", desk, after)
	}
	// Adding it again changes nothing; the config keeps it once.
	a.call("POST", "/v1/roots", map[string]string{"path": desk + "/"}, nil)
	if cfg, _ := r.laptop.LoadConfig(); len(cfg.Roots) != 1 || cfg.Roots[0] != desk {
		t.Fatalf("saved roots: %v", cfg.Roots)
	}

	for _, bad := range []string{"relative/dir", "/", filepath.Join(site, ".env"), filepath.Join(desk, "missing")} {
		var e scan
		if code := a.call("POST", "/v1/roots", map[string]string{"path": bad}, &e); code != 400 || e.Error == "" {
			t.Errorf("%q: %d %q, want a 400 with a reason", bad, code, e.Error)
		}
	}
}
