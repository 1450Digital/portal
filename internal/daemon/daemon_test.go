package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/keystore"
	"github.com/1450digital/portal/internal/project"
	"github.com/1450digital/portal/internal/relay"
)

var fast = Intervals{Files: 50 * time.Millisecond, Worktrees: 100 * time.Millisecond, Roots: 200 * time.Millisecond, Sync: time.Second}

const env1 = "STRIPE_KEY=sk_test_1\nPORT=3000\n"

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
}

// repo makes a committed checkout whose .gitignore covers .env.
func repo(t *testing.T, parent, name, remote string) string {
	t.Helper()
	dir := filepath.Join(parent, name)
	os.MkdirAll(dir, 0o755)
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "remote", "add", "origin", remote)
	os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".env\n"), 0o644)
	git(t, dir, "add", ".gitignore")
	git(t, dir, "commit", "-q", "-m", "init")
	real, _ := filepath.EvalSymlinks(dir)
	return real
}

type rig struct {
	relayURL string
	laptop   *home.Home
	e        *engine.Engine
	code     string // parent of every checkout
	root     string // the laptop's main checkout
}

func newRig(t *testing.T, ctx context.Context) *rig {
	t.Helper()
	t.Setenv(keystore.EnvBackend, "file")
	store, err := relay.OpenSQLite(filepath.Join(t.TempDir(), "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(relay.NewServer(store, relay.Config{OpenRegistration: true, Logger: quiet()}))
	t.Cleanup(func() { srv.Close(); store.Close() })

	r := &rig{relayURL: srv.URL, laptop: home.At(filepath.Join(t.TempDir(), "portal")), code: t.TempDir()}
	if r.e, err = engine.CreateAccount(ctx, r.laptop, srv.URL, "macbook-pro", ""); err != nil {
		t.Fatal(err)
	}
	r.root = repo(t, r.code, "storefront-api", "git@github.com:acme/storefront-api.git")
	os.WriteFile(filepath.Join(r.root, ".env"), []byte(env1), 0o600)
	p, _ := project.Detect(r.root, "")
	s, _, err := r.e.InitProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, []string{".env"}); err != nil {
		t.Fatal(err)
	}
	return r
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func start(t *testing.T, h *home.Home) *Daemon {
	t.Helper()
	// ScanHome: the onboarding scan never looks at the real home directory.
	return run(t, &Daemon{Home: h, Log: quiet(), Every: fast, ScanHome: t.TempDir()})
}

// run runs d until the test ends.
func run(t *testing.T, d *Daemon) *Daemon {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("daemon: %v", err)
		}
	})
	return d
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func fileIs(path, want string) func() bool {
	return func() bool {
		b, err := os.ReadFile(path)
		return err == nil && string(b) == want
	}
}

// M5 exit criterion: a new worktree gets its .env with no command run.
func TestNewWorktreeIsFilled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	start(t, r.laptop)

	wt := filepath.Join(r.code, "storefront-api-feature")
	git(t, r.root, "worktree", "add", "-q", "-b", "feature", wt)
	eventually(t, "the worktree's .env", fileIs(filepath.Join(wt, ".env"), env1))
	if fi, _ := os.Stat(filepath.Join(wt, ".env")); fi.Mode().Perm() != 0o600 {
		t.Fatalf(".env mode %v", fi.Mode().Perm())
	}
}

func TestNewCloneNextToKnownCheckoutIsFilled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	start(t, r.laptop)
	clone := repo(t, r.code, "storefront-api-2", "https://github.com/acme/storefront-api.git")
	eventually(t, "the clone's .env", fileIs(filepath.Join(clone, ".env"), env1))

	// A clone of an unknown project is left alone.
	other := repo(t, r.code, "other", "git@github.com:acme/other.git")
	time.Sleep(4 * fast.Roots)
	if _, err := os.Stat(filepath.Join(other, ".env")); err == nil {
		t.Fatal("wrote into an unrelated repo")
	}
}

func TestNeverWritesAFileGitWouldCommit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	d := start(t, r.laptop)
	// A clone whose .gitignore doesn't cover .env.
	clone := filepath.Join(r.code, "careless")
	os.MkdirAll(clone, 0o755)
	git(t, clone, "init", "-q")
	git(t, clone, "remote", "add", "origin", "git@github.com:acme/storefront-api.git")
	real, _ := filepath.EvalSymlinks(clone)
	eventually(t, "the skip to be reported", func() bool {
		for _, a := range d.Snapshot().Activity {
			if a.Root == real && a.Action == "skipped" {
				return true
			}
		}
		return false
	})
	if _, err := os.Stat(filepath.Join(clone, ".env")); err == nil {
		t.Fatal(".env written where git would commit it")
	}
}

// Two daemons keep a laptop and a VPS in sync both ways, live.
func TestLiveSyncBothWays(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRig(t, ctx)

	vpsHome := home.At(filepath.Join(t.TempDir(), "portal"))
	_, card, err := engine.Join(ctx, vpsHome, r.relayURL, r.e.Config.AccountID, "hetzner-agents-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.e.AddDevice(ctx, card); err != nil {
		t.Fatal(err)
	}
	vpsRoot := repo(t, t.TempDir(), "storefront-api", "https://github.com/acme/storefront-api")
	ve, err := engine.Load(ctx, vpsHome)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := project.Detect(vpsRoot, "")
	vs, err := ve.OpenProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vs.Pull(ctx); err != nil {
		t.Fatal(err)
	}

	start(t, r.laptop)
	vd := start(t, vpsHome)
	eventually(t, "the VPS daemon to go live", func() bool { return vd.Snapshot().Live })

	// Laptop edit → VPS file, no commands.
	env2 := strings.Replace(env1, "sk_test_1", "sk_test_2", 1)
	os.WriteFile(filepath.Join(r.root, ".env"), []byte(env2), 0o600)
	eventually(t, "the edit to reach the VPS", fileIs(filepath.Join(vpsRoot, ".env"), env2))

	// VPS edit → laptop.
	env3 := env2 + "OPENAI_API_KEY=sk-agent\n"
	os.WriteFile(filepath.Join(vpsRoot, ".env"), []byte(env3), 0o600)
	eventually(t, "the edit to reach the laptop", fileIs(filepath.Join(r.root, ".env"), env3))

	st := vd.Snapshot()
	if len(st.Checkouts) != 1 || st.Checkouts[0].Files[0].State != engine.Synced {
		t.Fatalf("vps daemon status: %+v", st.Checkouts)
	}
}

func TestLocalAPI(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	c := Dial(r.laptop)
	if _, err := c.Status(ctx); err != ErrNotRunning {
		t.Fatalf("status with no daemon: %v", err)
	}

	dctx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- (&Daemon{Home: r.laptop, Log: quiet(), Every: fast}).Start(dctx) }()
	var st Status
	eventually(t, "the LocalAPI", func() bool {
		var err error
		st, err = c.Status(ctx)
		return err == nil && len(st.Checkouts) == 1
	})
	if st.Machine != "macbook-pro" || st.Checkouts[0].Root != r.root || st.PID != os.Getpid() {
		t.Fatalf("status: %+v", st)
	}
	if err := c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	// One daemon per machine.
	if err := (&Daemon{Home: r.laptop, Log: quiet(), Every: fast}).Start(ctx); err != ErrRunning {
		t.Fatalf("second daemon: %v", err)
	}
	fi, err := os.Stat(r.laptop.SocketPath())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode: %v %v", fi.Mode(), err)
	}
	if di, _ := os.Stat(filepath.Dir(r.laptop.SocketPath())); di.Mode().Perm() != 0o700 {
		t.Fatalf("socket dir mode: %v", di.Mode())
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// A stale socket left behind is replaced, not fatal.
	ln, err := Listen(r.laptop)
	if err != nil {
		t.Fatalf("relisten after stop: %v", err)
	}
	ln.Close()
}

// A project added by a command while the daemon runs is watched right away,
// not from the next full sync; so is a checkout that changes projects.
func TestNewProjectIsWatchedAtOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	dctx, stop := context.WithCancel(context.Background())
	every := fast
	every.Sync = time.Hour // only noticing it can help
	d := &Daemon{Home: r.laptop, Log: quiet(), Every: every, ScanHome: t.TempDir()}
	done := make(chan error, 1)
	go func() { done <- d.Run(dctx) }()
	t.Cleanup(func() { stop(); <-done })
	eventually(t, "the daemon to be live", func() bool { s := d.Snapshot(); return s.Live && len(s.Checkouts) == 1 })
	time.Sleep(4 * fast.Files)

	// The CLI is another process with its own engine.
	cli, err := engine.Load(ctx, r.laptop)
	if err != nil {
		t.Fatal(err)
	}
	root := repo(t, t.TempDir(), "admin", "git@github.com:acme/admin.git")
	env := filepath.Join(root, ".env")
	onRelay := func(id, want string) func() bool {
		return func() bool {
			v, err := cli.FindVault(ctx, id)
			return err == nil && v != nil && v.Latest(".env") != nil && string(v.Latest(".env").Content) == want
		}
	}
	os.WriteFile(env, []byte("A=1\n"), 0o600)
	p, _ := project.Detect(root, "")
	s, _, err := cli.InitProject(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, []string{".env"}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(env, []byte("A=22\n"), 0o600)
	eventually(t, "the first edit on the relay", onRelay("github.com/acme/admin", "A=22\n"))

	// Same folder, new project: edits go there, and only there.
	git(t, root, "remote", "set-url", "origin", "git@github.com:acme/console.git")
	p, _ = project.Detect(root, "")
	if s, _, err = cli.InitSeparate(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, []string{".env"}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(env, []byte("A=333\n"), 0o600)
	eventually(t, "the edit in the new project", onRelay("github.com/acme/console", "A=333\n"))
	if !onRelay("github.com/acme/admin", "A=22\n")() {
		t.Fatal("the edit also went to the old project")
	}
	if co, err := r.laptop.LoadCheckout(root); err != nil || co.ProjectID != "github.com/acme/console" {
		t.Fatalf("checkout state: %+v %v", co, err)
	}
}

// A project deleted on another machine: the daemon stops syncing it and
// leaves its files alone.
func TestProjectDeletedElsewhere(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRig(t, ctx)
	d := start(t, r.laptop)
	eventually(t, "the daemon to be live", func() bool { s := d.Snapshot(); return s.Live && len(s.Checkouts) == 1 })

	otherHome := home.At(filepath.Join(t.TempDir(), "portal"))
	_, card, err := engine.Join(ctx, otherHome, r.relayURL, r.e.Config.AccountID, "desk")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.e.AddDevice(ctx, card); err != nil {
		t.Fatal(err)
	}
	other, err := engine.Load(ctx, otherHome)
	if err != nil {
		t.Fatal(err)
	}
	v, err := other.FindVault(ctx, "github.com/acme/storefront-api")
	if err != nil || v == nil {
		t.Fatalf("find: %v %v", v, err)
	}
	if err := other.DeleteProject(ctx, v); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the checkout forgotten", func() bool { cos, _ := r.laptop.Checkouts(); return len(cos) == 0 })
	head := v.Head()
	os.WriteFile(filepath.Join(r.root, ".env"), []byte(env1+"AFTER=1\n"), 0o600)
	time.Sleep(10 * fast.Files)
	if v2, err := other.OpenVault(ctx, v.ID); err != nil || v2.Head() != head {
		t.Fatalf("an edit reached the deleted project: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.root, ".env")); string(b) != env1+"AFTER=1\n" {
		t.Fatalf("the file changed: %q", b)
	}
	if vs, _ := other.ReadableVaults(ctx); len(vs) != 0 {
		t.Fatalf("deleted project still listed: %d", len(vs))
	}
}
