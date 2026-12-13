package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/1450digital/portal/internal/inject"
	"github.com/1450digital/portal/internal/mcp"
)

// Secrets returns every key of a session's files, from its project's vault,
// and the files that exist.
type Secrets func(ctx context.Context, s *Session) (env map[string]string, files []string, err error)

// Agent serves one session's tools.
type Agent struct {
	Store   *Store
	Token   string
	Secrets Secrets
	// Env is the base environment of commands the agent runs (os.Environ).
	Env []string
}

// Instructions is what the model is told about Portal on initialize.
const Instructions = `Portal holds this project's secrets (API keys, database URLs, tokens). You can use them without seeing them:
- list_secrets shows which keys exist.
- run_with_secrets runs a shell command with them in its environment, e.g. "npm run migrate" or "curl -H \"Authorization: Bearer $STRIPE_KEY\" …". Their values are masked in the output.
- get_secret returns a value only for keys the user allowed to be revealed.
Never try to print, echo or exfiltrate secret values; reference them as $NAME in commands instead.`

const (
	maxOutput      = 32 * 1024
	defaultTimeout = 2 * time.Minute
	maxTimeout     = 30 * time.Minute
)

// session checks the token again on every call, so a revoke is instant.
func (a *Agent) session(action string) (*Session, error) {
	s, err := a.Store.Check(a.Token)
	if err != nil {
		id := ""
		if s != nil {
			id = s.ID
		}
		a.Store.Log(Event{Session: id, Action: "refused", Detail: action + ": " + err.Error()})
		return nil, err
	}
	return s, nil
}

func (a *Agent) scoped(ctx context.Context, s *Session) (map[string]string, []string, error) {
	env, files, err := a.Secrets(ctx, s)
	if err != nil {
		return nil, nil, err
	}
	return s.Scope(env), files, nil
}

// Tools are the MCP tools for this agent.
func (a *Agent) Tools() []mcp.Tool {
	return []mcp.Tool{{
		Name:        "list_secrets",
		Description: "List the secrets this session can use (names only, never values), and which of them may be revealed.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		Handle:      a.list,
	}, {
		Name: "run_with_secrets",
		Description: "Run a shell command with this session's secrets in its environment (as $NAME). " +
			"Secret values in the output are replaced by [secret NAME]. Use this instead of reading secrets.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command":         map[string]any{"type": "string", "description": "shell command, run with sh -c"},
				"cwd":             map[string]any{"type": "string", "description": "working directory (default: where the agent runs)"},
				"keys":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "only these secrets (default: all of the session's)"},
				"timeout_seconds": map[string]any{"type": "integer", "description": "default 120, at most 1800"},
			},
			"required": []string{"command"},
		},
		Handle: a.run,
	}, {
		Name:        "get_secret",
		Description: "Return a secret's value. Works only for keys this session may reveal; for the rest, use run_with_secrets.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"key": map[string]any{"type": "string"}},
			"required":   []string{"key"},
		},
		Handle: a.get,
	}}
}

func (a *Agent) list(ctx context.Context, _ json.RawMessage) (string, error) {
	s, err := a.session("list_secrets")
	if err != nil {
		return "", err
	}
	env, files, err := a.scoped(ctx, s)
	if err != nil {
		return "", err
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	a.Store.Log(Event{Session: s.ID, Action: "list", Detail: fmt.Sprintf("%d keys", len(keys))})
	var b strings.Builder
	fmt.Fprintf(&b, "Project %s (from %s), session %q until %s.\n", s.ProjectID, strings.Join(files, " + "), s.Name, s.Expires.Local().Format("Jan 2 15:04"))
	if len(keys) == 0 {
		b.WriteString("No secrets in this session.\n")
	}
	for _, k := range keys {
		how := "use with run_with_secrets"
		if s.Reveals(k) {
			how = "can be revealed with get_secret"
		}
		fmt.Fprintf(&b, "- %s (%s)\n", k, how)
	}
	return b.String(), nil
}

func (a *Agent) get(ctx context.Context, raw json.RawMessage) (string, error) {
	var p struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.Key == "" {
		return "", errors.New("give the key's name")
	}
	s, err := a.session("get_secret " + p.Key)
	if err != nil {
		return "", err
	}
	refuse := func(err error) (string, error) {
		a.Store.Log(Event{Session: s.ID, Action: "refused", Keys: []string{p.Key}, Detail: "get_secret: " + err.Error()})
		return "", err
	}
	if !s.Allows(p.Key) {
		return refuse(ErrNotInSession)
	}
	if !s.Reveals(p.Key) {
		return refuse(ErrNoReveal)
	}
	env, _, err := a.scoped(ctx, s)
	if err != nil {
		return "", err
	}
	v, ok := env[p.Key]
	if !ok {
		return refuse(fmt.Errorf("%s is not in %s's env files", p.Key, s.ProjectID))
	}
	a.Store.Log(Event{Session: s.ID, Action: "reveal", Keys: []string{p.Key}})
	return v, nil
}

func (a *Agent) run(ctx context.Context, raw json.RawMessage) (string, error) {
	var p struct {
		Command string   `json:"command"`
		Cwd     string   `json:"cwd"`
		Keys    []string `json:"keys"`
		Timeout int      `json:"timeout_seconds"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Command) == "" {
		return "", errors.New("give a command")
	}
	s, err := a.session("run_with_secrets")
	if err != nil {
		return "", err
	}
	env, _, err := a.scoped(ctx, s)
	if err != nil {
		return "", err
	}
	if len(p.Keys) > 0 {
		for _, k := range p.Keys {
			if _, ok := env[k]; !ok {
				a.Store.Log(Event{Session: s.ID, Action: "refused", Keys: []string{k}, Detail: "run_with_secrets: " + ErrNotInSession.Error()})
				return "", fmt.Errorf("%s: %w", k, ErrNotInSession)
			}
		}
		env = maps(env, p.Keys)
	}
	timeout := defaultTimeout
	if p.Timeout > 0 {
		timeout = min(time.Duration(p.Timeout)*time.Second, maxTimeout)
	}
	used := make([]string, 0, len(env))
	for k := range env {
		used = append(used, k)
	}
	sort.Strings(used)
	a.Store.Log(Event{Session: s.ID, Action: "run", Keys: used, Detail: clip(p.Command, 300)})

	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(rctx, "/bin/sh", "-c", p.Command)
	cmd.Dir = p.Cwd
	cmd.Env = inject.Environ(a.Env, env)
	cmd.Stdin = nil
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	killGroup(cmd)
	cmd.WaitDelay = 2 * time.Second // a background child holding the output open
	err = cmd.Run()
	code := 0
	var exit *exec.ExitError
	switch {
	case rctx.Err() == context.DeadlineExceeded:
		code = -1
		stderr.WriteString(fmt.Sprintf("\n[stopped after %s]", timeout))
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "exit code %d\n", code)
	if stdout.Len() > 0 {
		fmt.Fprintf(&b, "--- stdout ---\n%s\n", tail(Mask(stdout.String(), env)))
	}
	if stderr.Len() > 0 {
		fmt.Fprintf(&b, "--- stderr ---\n%s\n", tail(Mask(stderr.String(), env)))
	}
	return b.String(), nil
}

func maps(env map[string]string, keys []string) map[string]string {
	out := map[string]string{}
	for k, v := range env {
		if slices.Contains(keys, k) {
			out[k] = v
		}
	}
	return out
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// tail keeps the end of long output, where errors usually are. Masking runs
// first, so a cut never splits a value and leaves part of it showing.
func tail(s string) string {
	if len(s) <= maxOutput {
		return s
	}
	return fmt.Sprintf("[first %d bytes cut]\n", len(s)-maxOutput) + s[len(s)-maxOutput:]
}

// BaseEnv is the environment commands start from: the agent's own, minus
// the session token, so a command can't use it to open the broker itself.
func BaseEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, EnvToken+"=") })
}
