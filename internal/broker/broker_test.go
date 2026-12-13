package broker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/1450digital/portal/internal/home"
)

const (
	stripe = "sk_live_51HxQabcdefghijklmnop"
	dbURL  = "postgres://app:hunter2hunter2@db.internal:5432/app"
)

func secrets(context.Context, *Session) (map[string]string, []string, error) {
	return map[string]string{"STRIPE_KEY": stripe, "DATABASE_URL": dbURL, "PUBLIC_URL": "https://acme.dev", "PORT": "3000"}, []string{".env"}, nil
}

func newAgent(t *testing.T, s Session, ttl time.Duration) (*Agent, *Store, *Session) {
	t.Helper()
	st := Open(home.At(t.TempDir()))
	s.ProjectID, s.VaultID, s.Files = "github.com/acme/api", "v1", []string{".env"}
	sess, token, err := st.Create(context.Background(), s, ttl)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, "pst_") || len(token) < 40 {
		t.Fatalf("token %q", token)
	}
	return &Agent{Store: st, Token: token, Secrets: secrets, Env: []string{"PATH=" + os.Getenv("PATH")}}, st, sess
}

func call(t *testing.T, a *Agent, tool string, args any) (string, error) {
	t.Helper()
	b, _ := json.Marshal(args)
	for _, tl := range a.Tools() {
		if tl.Name == tool {
			return tl.Handle(context.Background(), b)
		}
	}
	t.Fatalf("no tool %s", tool)
	return "", nil
}

// Nothing Portal writes for a session, nor anything list returns, holds a
// value.
func noValues(t *testing.T, where, s string) {
	t.Helper()
	for _, v := range []string{stripe, dbURL, "hunter2"} {
		if strings.Contains(s, v) {
			t.Fatalf("%s holds a secret value:\n%s", where, s)
		}
	}
}

func TestUseWithoutSeeing(t *testing.T) {
	a, st, sess := newAgent(t, Session{Name: "claude", Reveal: []string{"PUBLIC_URL"}}, 0)

	out, err := call(t, a, "list_secrets", map[string]any{})
	if err != nil || !strings.Contains(out, "STRIPE_KEY (use with run_with_secrets)") || !strings.Contains(out, "PUBLIC_URL (can be revealed") {
		t.Fatalf("list: %v\n%s", err, out)
	}
	noValues(t, "list_secrets", out)

	if _, err := call(t, a, "get_secret", map[string]string{"key": "STRIPE_KEY"}); !errors.Is(err, ErrNoReveal) {
		t.Fatalf("revealed a use-only key: %v", err)
	}
	if v, err := call(t, a, "get_secret", map[string]string{"key": "PUBLIC_URL"}); err != nil || v != "https://acme.dev" {
		t.Fatalf("reveal: %q %v", v, err)
	}

	out, err = call(t, a, "run_with_secrets", map[string]any{"command": `echo "key=$STRIPE_KEY"; echo "db=$DATABASE_URL" >&2; test -n "$PORT"; exit 3`})
	if err != nil || !strings.Contains(out, "exit code 3") || !strings.Contains(out, "key=[secret STRIPE_KEY]") || !strings.Contains(out, "db=[secret DATABASE_URL]") {
		t.Fatalf("run: %v\n%s", err, out)
	}
	noValues(t, "run output", out)

	// Only the keys asked for, and only the session's.
	out, _ = call(t, a, "run_with_secrets", map[string]any{"command": `echo "[${STRIPE_KEY:-unset}]"`, "keys": []string{"PORT"}})
	if !strings.Contains(out, "[unset]") {
		t.Fatalf("keys filter: %s", out)
	}
	if _, err := call(t, a, "run_with_secrets", map[string]any{"command": "true", "keys": []string{"AWS_SECRET"}}); !errors.Is(err, ErrNotInSession) {
		t.Fatalf("unknown key: %v", err)
	}
	// The session token never reaches the commands.
	a.Env = append(a.Env, EnvToken+"=x")
	t.Setenv(EnvToken, a.Token)
	for _, kv := range BaseEnv() {
		if strings.HasPrefix(kv, EnvToken+"=") {
			t.Fatal("token in the base environment")
		}
	}

	// The log and the sessions file hold names and commands, never values
	// or the token.
	logged, _ := os.ReadFile(st.logPath())
	stored, _ := os.ReadFile(st.path())
	noValues(t, "broker.log", string(logged))
	noValues(t, "sessions.json", string(stored))
	if strings.Contains(string(stored), a.Token) || strings.Contains(string(logged), a.Token) {
		t.Fatal("the token is stored")
	}
	evs, _ := st.Events(sess.ID)
	var acts []string
	for _, e := range evs {
		acts = append(acts, e.Action)
	}
	if got := strings.Join(acts, ","); got != "created,list,refused,reveal,run,run,refused" {
		t.Fatalf("log: %s", got)
	}
	if fi, _ := os.Stat(st.path()); fi.Mode().Perm() != 0o600 {
		t.Fatalf("sessions.json mode %v", fi.Mode())
	}
}

func TestRevokeAndExpiry(t *testing.T) {
	a, st, sess := newAgent(t, Session{Name: "codex", Keys: []string{"PORT"}}, time.Hour)
	if out, _ := call(t, a, "list_secrets", nil); strings.Contains(out, "STRIPE_KEY") {
		t.Fatalf("session limited to PORT lists more:\n%s", out)
	}
	if _, err := call(t, a, "get_secret", map[string]string{"key": "STRIPE_KEY"}); !errors.Is(err, ErrNotInSession) {
		t.Fatalf("key outside the session: %v", err)
	}
	if _, _, err := st.Create(context.Background(), Session{Name: "codex"}, 0); err == nil {
		t.Fatal("two active sessions with one name")
	}
	if n, err := st.Revoke(context.Background(), "codex", false); err != nil || n != 1 {
		t.Fatalf("revoke: %d %v", n, err)
	}
	if _, err := call(t, a, "run_with_secrets", map[string]any{"command": "true"}); !errors.Is(err, ErrRevoked) {
		t.Fatalf("revoked session still runs: %v", err)
	}

	b, _, _ := newAgent(t, Session{}, time.Hour)
	b.Store.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, err := call(t, b, "list_secrets", nil); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired session: %v", err)
	}
	b.Token = "pst_" + strings.Repeat("a", 52)
	if _, err := call(t, b, "list_secrets", nil); !errors.Is(err, ErrBadToken) {
		t.Fatalf("made-up token: %v", err)
	}
	if _, _, err := Open(home.At(t.TempDir())).Create(context.Background(), Session{}, MaxTTL+time.Hour); err == nil {
		t.Fatal("session longer than the maximum")
	}
	if _, _, err := Open(home.At(t.TempDir())).Create(context.Background(), Session{Keys: []string{"A"}, Reveal: []string{"B"}}, 0); err == nil {
		t.Fatal("reveal outside the session's keys")
	}
	_ = sess
}

// A command that runs too long is stopped, with whatever it started.
func TestRunTimeout(t *testing.T) {
	a, _, _ := newAgent(t, Session{}, 0)
	marker := filepath.Join(t.TempDir(), "still-running")
	start := time.Now()
	out, err := call(t, a, "run_with_secrets", map[string]any{
		"command":         "(sleep 3; touch " + marker + ") & sleep 30",
		"timeout_seconds": 1,
	})
	if err != nil || !strings.Contains(out, "exit code -1") || !strings.Contains(out, "stopped after") || time.Since(start) > 10*time.Second {
		t.Fatalf("timeout: %v %s (%s)", err, out, time.Since(start))
	}
	time.Sleep(3500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a child of the timed-out command kept running")
	}
}

func TestMask(t *testing.T) {
	env := map[string]string{"A": "abcd", "AB": "abcdef", "SHORT": "on"}
	if got := Mask("x abcdef y abcd z on", env); got != "x [secret AB] y [secret A] z on" {
		t.Fatal(got)
	}
}
