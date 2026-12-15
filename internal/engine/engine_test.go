package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/keystore"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/relay"
)

func startRelay(t *testing.T) string { return startRelayWith(t, nil) }

// startRelayWith runs a relay behind wrap, which can tamper with traffic
// to play a malicious relay.
func startRelayWith(t *testing.T, wrap func(http.Handler) http.Handler) string {
	t.Helper()
	store, err := relay.OpenSQLite(filepath.Join(t.TempDir(), "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	var h http.Handler = relay.NewServer(store, relay.Config{
		OpenRegistration: true,
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if wrap != nil {
		h = wrap(h)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); store.Close() })
	return srv.URL
}

// repo makes a git checkout with the given origin remote.
func repo(t *testing.T, remote string) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", remote}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	writeFile(t, dir, ".gitignore", ".env\n.env.local\n")
	return dir
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type machine struct {
	t    *testing.T
	e    *Engine
	h    *home.Home
	root string
}

func (m *machine) session(ctx context.Context) *Session {
	m.t.Helper()
	p, err := project.Detect(m.root, "")
	if err != nil {
		m.t.Fatal(err)
	}
	s, err := m.e.OpenProject(ctx, p)
	if err != nil {
		m.t.Fatal(err)
	}
	return s
}

func actions(cs []Change) string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Path+":"+c.Action)
	}
	return strings.Join(out, ",")
}

func status(t *testing.T, s *Session, path string) FileStatus {
	t.Helper()
	st, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range st {
		if f.Path == path {
			return f
		}
	}
	t.Fatalf("%s not in status", path)
	return FileStatus{}
}

const laptopEnv = `# storefront-api
DATABASE_URL=postgres://localhost/dev
STRIPE_KEY=sk_test_1
PORT=3000
`

// newPair: a laptop that created the account and initialised a project, and
// a VPS that joined by card and has its own clone (via HTTPS, not SSH).
func newPair(t *testing.T, ctx context.Context) (laptop, vps *machine) {
	t.Helper()
	return newPairAt(t, ctx, startRelay(t))
}

func newPairAt(t *testing.T, ctx context.Context, relayURL string) (laptop, vps *machine) {
	t.Helper()
	laptop = newLaptopAt(t, ctx, relayURL)
	vps = &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal")), root: repo(t, "https://github.com/Acme/storefront-api.git")}
	e, card, err := Join(ctx, vps.h, relayURL, laptop.e.Config.AccountID, "hetzner-agents-1")
	if err != nil || e != nil || !strings.HasPrefix(card, "portal-device:") {
		t.Fatalf("join before approval: e=%v card=%q err=%v", e, card, err)
	}
	if _, err := Load(ctx, vps.h); !errors.Is(err, ErrPending) {
		t.Fatalf("pending machine loaded: %v", err)
	}
	d, granted, err := laptop.e.AddDevice(ctx, card)
	if err != nil || d.Name != "hetzner-agents-1" || granted != 1 {
		t.Fatalf("approve: %+v %d %v", d, granted, err)
	}
	if vps.e, err = Load(ctx, vps.h); err != nil {
		t.Fatal(err)
	}
	return laptop, vps
}

// newLaptop: the machine that created the account and added .env to a project.
func newLaptop(t *testing.T, ctx context.Context) (laptop *machine, relayURL string) {
	t.Helper()
	relayURL = startRelay(t)
	return newLaptopAt(t, ctx, relayURL), relayURL
}

func newLaptopAt(t *testing.T, ctx context.Context, relayURL string) (laptop *machine) {
	t.Helper()
	t.Setenv(keystore.EnvBackend, "file")

	laptop = &machine{t: t, h: home.At(filepath.Join(t.TempDir(), "portal")), root: repo(t, "git@github.com:acme/storefront-api.git")}
	var err error
	if laptop.e, err = CreateAccount(ctx, laptop.h, relayURL, "macbook-pro", ""); err != nil {
		t.Fatal(err)
	}
	writeFile(t, laptop.root, ".env", laptopEnv)
	p, _ := project.Detect(laptop.root, "")
	s, created, err := laptop.e.InitProject(ctx, p)
	if err != nil || !created {
		t.Fatalf("init: created=%v %v", created, err)
	}
	cands, _ := project.Candidates(p.Root)
	if ch, err := s.Add(ctx, cands); err != nil || actions(ch) != ".env:added" {
		t.Fatalf("add: %v %v", actions(ch), err)
	}
	return laptop
}

// M3 exit criterion, at the engine level: laptop ↔ VPS stay in sync, and a
// conflict is detected and resolved.
func TestLaptopAndVPSStayInSync(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	laptop, vps := newPair(t, ctx)

	// First pull on the VPS creates the file, private by default.
	vs := vps.session(ctx)
	if f := status(t, vs, ".env"); f.State != New || f.By != "macbook-pro" {
		t.Fatalf("vps status: %+v", f)
	}
	if ch, err := vs.Pull(ctx); err != nil || actions(ch) != ".env:pulled" {
		t.Fatalf("pull: %v %v", actions(ch), err)
	}
	if readFile(t, vps.root, ".env") != laptopEnv {
		t.Fatal("vps .env differs")
	}
	if fi, _ := os.Stat(filepath.Join(vps.root, ".env")); fi.Mode().Perm() != 0o600 {
		t.Errorf("new secret file mode %#o", fi.Mode().Perm())
	}

	// Disjoint edits merge: laptop rotates Stripe, VPS adds an agent key.
	ls := laptop.session(ctx)
	writeFile(t, laptop.root, ".env", strings.Replace(laptopEnv, "sk_test_1", "sk_test_2", 1))
	writeFile(t, vps.root, ".env", laptopEnv+"OPENAI_API_KEY=sk-agent\n")
	if f := status(t, ls, ".env"); f.State != Modified {
		t.Fatalf("laptop: %+v", f)
	}
	if ch, _ := ls.Push(ctx); actions(ch) != ".env:pushed" {
		t.Fatalf("laptop push: %v", actions(ch))
	}
	vs = vps.session(ctx)
	if ch, _ := vs.Push(ctx); actions(ch) != ".env:behind" {
		t.Fatalf("vps push while behind: %v", actions(ch))
	}
	if ch, _ := vs.Pull(ctx); actions(ch) != ".env:merged" {
		t.Fatalf("vps pull: %v", actions(ch))
	}
	if ch, _ := vs.Push(ctx); actions(ch) != ".env:pushed" {
		t.Fatalf("vps push after merge: %v", actions(ch))
	}
	ls = laptop.session(ctx)
	if ch, _ := ls.Pull(ctx); actions(ch) != ".env:pulled" {
		t.Fatalf("laptop pull: %v", actions(ch))
	}
	both := readFile(t, laptop.root, ".env")
	if !strings.Contains(both, "sk_test_2") || !strings.Contains(both, "OPENAI_API_KEY=sk-agent") {
		t.Fatalf("merge lost an edit:\n%s", both)
	}
	if readFile(t, vps.root, ".env") != both {
		t.Fatal("machines disagree after sync")
	}

	// Same-key conflict: both change PORT.
	writeFile(t, laptop.root, ".env", strings.Replace(both, "PORT=3000", "PORT=4000", 1))
	vpsEdit := strings.Replace(both, "PORT=3000", "PORT=8080", 1)
	writeFile(t, vps.root, ".env", vpsEdit)
	ls.Push(ctx)
	vs = vps.session(ctx)
	ch, _ := vs.Pull(ctx)
	if actions(ch) != ".env:conflict" || strings.Join(ch[0].Keys, ",") != "PORT" {
		t.Fatalf("want PORT conflict: %+v", ch)
	}
	if readFile(t, vps.root, ".env") != vpsEdit {
		t.Fatal("the conflicting key must keep this machine's value")
	}
	if f := status(t, vs, ".env"); f.State != Conflict || !f.Held || strings.Join(f.Keys, ",") != "PORT" {
		t.Fatalf("status: %+v", f)
	}
	if ch, _ := vs.Push(ctx); actions(ch) != ".env:conflict" || ch[0].Detail != "kept at this machine's value, not pushed" {
		t.Fatalf("a held key must not be pushed: %+v", ch)
	}
	cs, _ := vs.Conflicts(".env")
	if len(cs) != 1 || *cs[0].Mine != "8080" || *cs[0].Theirs != "4000" {
		t.Fatalf("conflict detail: %+v", cs)
	}
	if _, err := vs.Resolve(context.Background(), ".env", func(string) envfile.Side { return envfile.Unresolved }); err == nil {
		t.Fatal("resolve without a choice should fail")
	}
	if _, err := vs.Resolve(context.Background(), ".env", func(string) envfile.Side { return envfile.Mine }); err != nil {
		t.Fatal(err)
	}
	if ch, _ := vs.Push(ctx); actions(ch) != ".env:pushed" {
		t.Fatalf("push after resolve: %v", actions(ch))
	}
	ls = laptop.session(ctx)
	ls.Pull(ctx)
	if !strings.Contains(readFile(t, laptop.root, ".env"), "PORT=8080") {
		t.Fatal("resolution did not reach the laptop")
	}
	if f := status(t, ls, ".env"); f.State != Synced {
		t.Fatalf("laptop should be synced: %+v", f)
	}

	// Injected env comes from the vault: the VPS deletes its file, and
	// `portal run` still gets the values without writing them back.
	os.Remove(filepath.Join(vps.root, ".env"))
	vs = vps.session(ctx)
	env, used, err := vs.Env(nil)
	if err != nil || env["PORT"] != "8080" || env["OPENAI_API_KEY"] != "sk-agent" || strings.Join(used, ",") != ".env" {
		t.Fatalf("env: %v %v %v", env, used, err)
	}
	if _, err := os.Stat(filepath.Join(vps.root, ".env")); !os.IsNotExist(err) {
		t.Fatal("Env must not write to disk")
	}
	if f := status(t, vs, ".env"); f.State != Missing {
		t.Fatalf("deleted locally: %+v", f)
	}
}

func TestAddRules(t *testing.T) {
	ctx := context.Background()
	laptop, vps := newPair(t, ctx)
	s := laptop.session(ctx)

	writeFile(t, laptop.root, "config/.env.staging", "A=1\n") // not ignored
	cmd := exec.Command("git", "add", ".gitignore")
	cmd.Dir = laptop.root
	cmd.Run()

	ch, err := s.Add(ctx, []string{"config/.env.staging", ".gitignore", ".env"})
	if err != nil {
		t.Fatal(err)
	}
	if actions(ch) != "config/.env.staging:added,.gitignore:skipped,.env:skipped" {
		t.Fatalf("add: %v", actions(ch))
	}
	// An un-ignored secret file goes into .gitignore, so it isn't committed.
	if !strings.Contains(ch[0].Detail, "added to .gitignore") || !project.Ignored(laptop.root, "config/.env.staging") {
		t.Fatalf("not ignored after add: %+v", ch[0])
	}
	if gi := readFile(t, laptop.root, ".gitignore"); !strings.Contains(gi, "\n# Secrets synced by Portal: never commit them\n/config/.env.staging\n") {
		t.Fatalf(".gitignore:\n%s", gi)
	}
	// Pulled on a machine whose .gitignore doesn't have it: added there too.
	ch, err = vps.session(ctx).Pull(ctx)
	if err != nil || !strings.Contains(actions(ch), "config/.env.staging:gitignore") || !project.Ignored(vps.root, "config/.env.staging") {
		t.Fatalf("pull: %s %v", actions(ch), err)
	}
	for _, bad := range []string{"../outside", "/etc/passwd", ".portal/project.json"} {
		if _, err := s.Add(ctx, []string{bad}); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestRefusesToWriteThroughSymlinks(t *testing.T) {
	ctx := context.Background()
	laptop, vps := newPair(t, ctx)
	_ = laptop
	outside := t.TempDir()
	// On the VPS, .env is a symlink to a file outside the repo.
	os.Symlink(filepath.Join(outside, "target"), filepath.Join(vps.root, ".env"))
	s := vps.session(ctx)
	if _, err := s.Pull(ctx); err == nil {
		t.Fatal("pull wrote through a symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "target")); !os.IsNotExist(err) {
		t.Fatal("file written outside the project")
	}
}

func TestTamperedLocalCacheIsRebuilt(t *testing.T) {
	ctx := context.Background()
	laptop, _ := newPair(t, ctx)
	s := laptop.session(ctx)
	path := filepath.Join(laptop.h.Dir, "vaults", s.Vault.ID+".json")
	orig, _ := os.ReadFile(path)
	head := s.Vault.Head()

	flipSig := func(b []byte) []byte {
		i := strings.Index(string(b), `"sig": "`) + len(`"sig": "`)
		out := append([]byte{}, b...)
		if out[i] == 'A' {
			out[i] = 'B'
		} else {
			out[i] = 'A'
		}
		return out
	}
	for name, damaged := range map[string][]byte{
		"valid JSON, forged signature": flipSig(orig),
		"not JSON at all":              []byte("{garbage"),
	} {
		os.WriteFile(path, damaged, 0o600)
		s = laptop.session(ctx)
		if s.Vault.Head() != head || strings.Join(s.Vault.Paths(), ",") != ".env" {
			t.Fatalf("%s: head=%d paths=%v", name, s.Vault.Head(), s.Vault.Paths())
		}
	}
}

func TestDeviceCards(t *testing.T) {
	if _, err := ParseCard("hello"); err == nil {
		t.Error("garbage accepted")
	}
	if _, err := ParseCard("portal-device:aaaa"); err == nil {
		t.Error("damaged card accepted")
	}
}

// A sign-up the relay refused (no registration token) leaves keys behind;
// signing up again with a name gives the machine that name, not the one
// the first try took from the hostname.
func TestSignUpAgainTakesTheName(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	t.Setenv(keystore.EnvBackend, "file")
	store, err := relay.OpenSQLite(filepath.Join(t.TempDir(), "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(relay.NewServer(store, relay.Config{RegistrationToken: "t0ken", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}))
	t.Cleanup(func() { srv.Close(); store.Close() })
	h := home.At(filepath.Join(t.TempDir(), "portal"))
	if _, err := CreateAccount(ctx, h, srv.URL, "", ""); err == nil {
		t.Fatal("signed up without the token")
	}
	e, err := CreateAccount(ctx, h, srv.URL, "mo-macbook", "t0ken")
	if err != nil {
		t.Fatal(err)
	}
	if n := e.Device.Public().Name; n != "mo-macbook" {
		t.Fatalf("machine name %q", n)
	}
	if d, ok := e.Chain.Device(e.Device.ID()); !ok || d.Name != "mo-macbook" {
		t.Fatalf("on the chain: %+v", d)
	}
	e, err = Load(ctx, h)
	if err != nil || e.Device.Public().Name != "mo-macbook" {
		t.Fatalf("reloaded: %v", err)
	}
}
