package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// M5 exit criterion, end to end: with `portal daemon run` going, a new
// worktree gets its .env with no command run, and the CLI, the daemon and
// the shell hook agree on what is happening.
func TestDaemonFillsNewWorktree(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary and runs a relay")
	}
	tmp, bin, url := startCLIRelay(t)
	laptop := newCLIMachine(t, bin, tmp, "laptop", "git@github.com:acme/storefront-api.git")
	gitIn(t, laptop.repo, "add", ".gitignore")
	gitIn(t, laptop.repo, "commit", "-q", "-m", "init")
	laptop.ok("login", "--relay", url, "--name", "macbook-pro")
	env := "STRIPE_KEY=sk_test_1\nPORT=3000\n"
	laptop.write(".env", env)
	laptop.ok("init")

	if _, se, err := laptop.run("daemon", "status"); err == nil || !strings.Contains(se, "not running") {
		t.Fatalf("status with no daemon: %v %s", err, se)
	}
	if out, _, _ := laptop.run("hook", "check"); out != "" {
		t.Fatalf("hook with no daemon should be silent: %q", out)
	}

	ctx, cancel := context.WithCancel(context.Background())
	daemon := exec.CommandContext(ctx, bin, "daemon", "run")
	daemon.Dir = laptop.repo
	daemon.Env = laptop.env()
	var log bytes.Buffer
	daemon.Stdout, daemon.Stderr = &log, &log
	daemon.Cancel = func() error { return daemon.Process.Signal(syscall.SIGTERM) }
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		if daemon.ProcessState == nil {
			daemon.Wait()
		}
		if t.Failed() {
			t.Logf("daemon log:\n%s", log.String())
		}
	}()
	waitFor(t, "the daemon", func() bool {
		out, _, err := laptop.run("daemon", "status")
		return err == nil && strings.Contains(out, "storefront-api")
	})
	if _, se, err := laptop.run("daemon", "run"); err == nil || !strings.Contains(se, "already running") {
		t.Fatalf("second daemon: %v %s", err, se)
	}

	wt := filepath.Join(tmp, "storefront-api-feature")
	gitIn(t, laptop.repo, "worktree", "add", "-q", "-b", "feature", wt)
	waitFor(t, "the worktree's .env", func() bool {
		b, err := os.ReadFile(filepath.Join(wt, ".env"))
		return err == nil && string(b) == env
	})

	// The daemon records a pull just after it writes the file.
	var out string
	waitFor(t, "the pull in daemon status", func() bool {
		out = laptop.ok("daemon", "status")
		return strings.Contains(out, "pulled")
	})
	for _, want := range []string{"running (pid", "macbook-pro (files)", "storefront-api-feature"} {
		if !strings.Contains(out, want) {
			t.Fatalf("daemon status missing %q:\n%s", want, out)
		}
	}
	// The CLI and daemon share the lock: a command run now still works.
	laptop.write(".env", env+"NEW_KEY=1\n")
	if out := laptop.ok("push"); !strings.Contains(out, "pushed") && !strings.Contains(out, "Nothing") && out != "" {
		t.Logf("push raced the daemon (fine): %s", out)
	}
	waitFor(t, "the edit to reach the worktree", func() bool {
		b, _ := os.ReadFile(filepath.Join(wt, ".env"))
		return strings.Contains(string(b), "NEW_KEY=1")
	})

	cancel()
	daemon.Wait()
	if code := daemon.ProcessState.ExitCode(); code != 0 || !strings.Contains(log.String(), "portal daemon stopped") {
		t.Fatalf("daemon didn't stop cleanly on SIGTERM (exit %d)", code)
	}
}
