// Package broker is brokered mode (ARCHITECTURE.md §8): an agent gets a
// session token scoped to one project's keys, and uses secrets through
// Portal's MCP server without seeing them. Values reach the commands it runs,
// not the model; a session reveals a value only for keys it names.
//
// Sessions live on the machine that made them, in $PORTAL_HOME/sessions.json
// (0600). Only a hash of each token is kept. Every use, allowed or refused,
// is appended to $PORTAL_HOME/broker.log. Each call reads the sessions file
// again, so revoking is instant for every agent on the machine.
//
// This keeps secrets out of model context and transcripts, and lets you see
// and stop what an agent uses. It is not a sandbox: a process running as you
// can read what you can.
package broker

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/1450digital/portal/internal/home"
)

// EnvToken is the environment variable an agent's MCP config sets.
const EnvToken = "PORTAL_SESSION"

const tokenPrefix = "pst_"

// DefaultTTL and MaxTTL bound how long a session lasts.
const (
	DefaultTTL = 8 * time.Hour
	MaxTTL     = 30 * 24 * time.Hour
)

// Errors a call can get. Each is also logged.
var (
	ErrBadToken     = errors.New("this Portal session token is not valid on this machine")
	ErrExpired      = errors.New("this Portal session has expired: make a new one with `portal session new`")
	ErrRevoked      = errors.New("this Portal session was revoked")
	ErrNoReveal     = errors.New("this session can use that key but not reveal it: use run_with_secrets, or make a session with --reveal for it")
	ErrNotInSession = errors.New("that key is not in this session")
)

// Session is one agent's scoped access to one project.
type Session struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	ProjectID string    `json:"project_id"`
	VaultID   string    `json:"vault_id"`
	Files     []string  `json:"files"`            // env files, later ones win
	Keys      []string  `json:"keys,omitempty"`   // the keys it may use; empty: every key in Files
	Reveal    []string  `json:"reveal,omitempty"` // keys whose value it may read
	Created   time.Time `json:"created"`
	Expires   time.Time `json:"expires"`
	Revoked   time.Time `json:"revoked,omitzero"`
	TokenHash string    `json:"token_hash"`
}

// Active reports whether the session can be used at t.
func (s *Session) Active(t time.Time) bool { return s.Revoked.IsZero() && t.Before(s.Expires) }

// State describes a session for display.
func (s *Session) State(t time.Time) string {
	switch {
	case !s.Revoked.IsZero():
		return "revoked"
	case !t.Before(s.Expires):
		return "expired"
	}
	return "active"
}

// Allows reports whether the session may use key.
func (s *Session) Allows(key string) bool { return len(s.Keys) == 0 || slices.Contains(s.Keys, key) }

// Reveals reports whether the session may read key's value.
func (s *Session) Reveals(key string) bool { return s.Allows(key) && slices.Contains(s.Reveal, key) }

// Scope narrows env (every key of the session's files) to what s may use.
func (s *Session) Scope(env map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range env {
		if s.Allows(k) {
			out[k] = v
		}
	}
	return out
}

// Store is the sessions file and audit log of one Portal home.
type Store struct {
	h   *home.Home
	Now func() time.Time
}

// Open returns h's store.
func Open(h *home.Home) *Store { return &Store{h: h, Now: time.Now} }

func (st *Store) path() string    { return filepath.Join(st.h.Dir, "sessions.json") }
func (st *Store) logPath() string { return filepath.Join(st.h.Dir, "broker.log") }

func (st *Store) load() ([]*Session, error) {
	b, err := os.ReadFile(st.path())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Session
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s is corrupt: %w", st.path(), err)
	}
	return out, nil
}

func (st *Store) save(ss []*Session) error {
	b, err := json.MarshalIndent(ss, "", "  ")
	if err != nil {
		return err
	}
	return home.WriteFileAtomic(st.path(), append(b, '\n'), 0o600, 0o700)
}

// update runs change on the sessions under the machine lock.
func (st *Store) update(ctx context.Context, change func([]*Session) ([]*Session, error)) error {
	release, err := st.h.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	ss, err := st.load()
	if err != nil {
		return err
	}
	if ss, err = change(ss); err != nil {
		return err
	}
	return st.save(ss)
}

// Create stores a new session and returns its token, which is shown once
// and never stored.
func (st *Store) Create(ctx context.Context, s Session, ttl time.Duration) (*Session, string, error) {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if ttl > MaxTTL {
		return nil, "", fmt.Errorf("a session lasts at most %s", MaxTTL)
	}
	for _, k := range s.Reveal {
		if !s.Allows(k) {
			return nil, "", fmt.Errorf("--reveal %s: not among the session's keys", k)
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", err
	}
	token := tokenPrefix + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw))
	id := make([]byte, 4)
	rand.Read(id)
	now := st.Now()
	s.ID, s.Created, s.Expires, s.TokenHash = hex.EncodeToString(id), now, now.Add(ttl), hashToken(token)
	err := st.update(ctx, func(ss []*Session) ([]*Session, error) {
		for _, o := range ss {
			if s.Name != "" && o.Name == s.Name && o.Active(now) {
				return nil, fmt.Errorf("an active session is already called %q: revoke it or pick another name", s.Name)
			}
		}
		// Forget sessions that ended over a week ago; the log keeps their story.
		ss = slices.DeleteFunc(ss, func(o *Session) bool { return !o.Active(now) && now.Sub(ended(o)) > 7*24*time.Hour })
		return append(ss, &s), nil
	})
	if err != nil {
		return nil, "", err
	}
	keys := "every key"
	if len(s.Keys) > 0 {
		keys = strings.Join(s.Keys, ",")
	}
	st.Log(Event{Session: s.ID, Action: "created", Keys: s.Reveal, Detail: fmt.Sprintf("%s: %s, until %s", s.ProjectID, keys, s.Expires.Format(time.RFC3339))})
	return &s, token, nil
}

func ended(s *Session) time.Time {
	if !s.Revoked.IsZero() {
		return s.Revoked
	}
	return s.Expires
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

// Check finds the session a token opens, as the sessions file says now.
func (st *Store) Check(token string) (*Session, error) {
	ss, err := st.load()
	if err != nil {
		return nil, err
	}
	h := hashToken(strings.TrimSpace(token))
	for _, s := range ss {
		if subtle.ConstantTimeCompare([]byte(s.TokenHash), []byte(h)) == 1 {
			switch {
			case !s.Revoked.IsZero():
				return s, ErrRevoked
			case !st.Now().Before(s.Expires):
				return s, ErrExpired
			}
			return s, nil
		}
	}
	return nil, ErrBadToken
}

// List returns every stored session, newest first.
func (st *Store) List() ([]*Session, error) {
	ss, err := st.load()
	sort.Slice(ss, func(i, j int) bool { return ss[i].Created.After(ss[j].Created) })
	return ss, err
}

// Revoke ends the sessions named or identified by which ("" with all: every
// active one). It returns how many it ended.
func (st *Store) Revoke(ctx context.Context, which string, all bool) (int, error) {
	n := 0
	now := st.Now()
	err := st.update(ctx, func(ss []*Session) ([]*Session, error) {
		for _, s := range ss {
			if s.Active(now) && (all || s.ID == which || s.Name == which) {
				s.Revoked = now
				n++
			}
		}
		if n == 0 {
			return nil, fmt.Errorf("no active session %q", which)
		}
		return ss, nil
	})
	if err == nil {
		st.Log(Event{Session: which, Action: "revoked", Detail: fmt.Sprintf("%d %s", n, map[bool]string{true: "session", false: "sessions"}[n == 1])})
	}
	return n, err
}

// Event is one line of the audit log. It never holds a value.
type Event struct {
	At      time.Time `json:"at"`
	Session string    `json:"session,omitempty"`
	Action  string    `json:"action"` // created, revoked, list, run, reveal, refused
	Keys    []string  `json:"keys,omitempty"`
	Detail  string    `json:"detail,omitempty"`
}

// Log appends an event. Best effort: a full disk must not stop an agent.
func (st *Store) Log(e Event) {
	if e.At.IsZero() {
		e.At = st.Now()
	}
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	os.MkdirAll(st.h.Dir, 0o700)
	f, err := os.OpenFile(st.logPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}

// Events returns the audit log, oldest first, for session (or all).
func (st *Store) Events(session string) ([]Event, error) {
	f, err := os.Open(st.logPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil && (session == "" || e.Session == session) {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

// Mask hides every value of env that appears in out, longest first, so a
// command's output can go back to the model. Values shorter than 4
// characters (true, 3000) are left: they'd hide too much and reveal little.
func Mask(out string, env map[string]string) string {
	type kv struct{ k, v string }
	var vs []kv
	for k, v := range env {
		if len(v) >= 4 {
			vs = append(vs, kv{k, v})
		}
	}
	sort.Slice(vs, func(i, j int) bool { return len(vs[i].v) > len(vs[j].v) })
	for _, x := range vs {
		out = strings.ReplaceAll(out, x.v, "[secret "+x.k+"]")
	}
	return out
}
