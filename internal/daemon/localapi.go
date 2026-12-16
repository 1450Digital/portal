package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
)

// The LocalAPI is HTTP over a unix socket that only this user can open
// (0600 socket in a 0700 directory). It carries status, never secrets.
//
//	GET  /v1/status  → Status
//	POST /v1/sync    → 202, a full sync starts
//
// ErrRunning means a daemon already serves this home.
var ErrRunning = errors.New("a portal daemon is already running for this machine")

// ErrNotRunning means nothing answers on the socket.
var ErrNotRunning = errors.New("the portal daemon is not running (start it with `portal daemon install`, or `portal daemon run` in a terminal)")

// HeaderClient must be on every request that changes something. A web page
// can't send a custom header to another origin without a CORS preflight,
// which nothing here answers, so even a dev proxy can't be driven by one.
const HeaderClient = "Portal-Client"

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(v)
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v)
}

func (d *Daemon) handler() http.Handler {
	d.init()
	m := http.NewServeMux()
	m.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("from") == "hook" {
			d.mu.Lock()
			d.hookSeen = time.Now()
			d.mu.Unlock()
		}
		reply(w, d.Snapshot(), nil)
	})
	m.HandleFunc("GET /v1/settings", func(w http.ResponseWriter, r *http.Request) {
		s, err := d.Settings(r.Context())
		reply(w, s, err)
	})
	m.HandleFunc("POST /v1/settings", func(w http.ResponseWriter, r *http.Request) {
		var req SettingsRequest
		err := readJSON(r, &req)
		if err == nil {
			err = d.ChangeSettings(r.Context(), req)
		}
		reply(w, map[string]bool{"ok": err == nil}, err)
	})
	m.HandleFunc("POST /v1/update", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Install bool `json:"install"`
		}
		var res SettingsUpdate
		err := readJSON(r, &req)
		if err == nil {
			res, err = d.CheckUpdate(r.Context(), req.Install)
		}
		reply(w, res, err)
	})
	m.HandleFunc("POST /v1/roots/remove", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Path string `json:"path"`
		}
		err := readJSON(r, &req)
		if err == nil {
			err = d.RemoveRoot(r.Context(), req.Path)
		}
		reply(w, map[string]bool{"ok": err == nil}, err)
	})
	m.HandleFunc("GET /v1/model", func(w http.ResponseWriter, _ *http.Request) {
		m := d.Model()
		if m == nil {
			m = &Model{}
		}
		reply(w, m, nil)
	})
	m.HandleFunc("POST /v1/sync", func(w http.ResponseWriter, _ *http.Request) {
		d.Kick()
		w.WriteHeader(http.StatusAccepted)
	})
	m.HandleFunc("GET /v1/conflict", func(w http.ResponseWriter, r *http.Request) {
		cv, err := d.Conflict(r.Context(), r.URL.Query().Get("root"), r.URL.Query().Get("path"))
		reply(w, cv, err)
	})
	m.HandleFunc("POST /v1/resolve", func(w http.ResponseWriter, r *http.Request) {
		var req ResolveRequest
		err := readJSON(r, &req)
		if err == nil {
			err = d.Resolve(r.Context(), req)
		}
		reply(w, map[string]bool{"ok": err == nil}, err)
	})
	m.HandleFunc("POST /v1/keep", func(w http.ResponseWriter, r *http.Request) {
		var req KeepRequest
		var c engine.Change
		err := readJSON(r, &req)
		if err == nil {
			c, err = d.Keep(r.Context(), req)
		}
		reply(w, c, err)
	})
	m.HandleFunc("POST /v1/share", func(w http.ResponseWriter, r *http.Request) {
		var req ShareRequest
		var cs []engine.Change
		err := readJSON(r, &req)
		if err == nil {
			cs, err = d.Share(r.Context(), req)
		}
		if cs == nil {
			cs = []engine.Change{}
		}
		reply(w, cs, err)
	})
	m.HandleFunc("POST /v1/invite", func(w http.ResponseWriter, r *http.Request) {
		var req InviteRequest
		var res TeamInvite
		err := readJSON(r, &req)
		if err == nil {
			res, err = d.Invite(r.Context(), req)
		}
		reply(w, res, err)
	})
	m.HandleFunc("POST /v1/invite/cancel", func(w http.ResponseWriter, r *http.Request) {
		var req InviteRequest
		err := readJSON(r, &req)
		if err == nil {
			d.CancelInvite(req.VaultID)
		}
		reply(w, struct{}{}, err)
	})
	m.HandleFunc("POST /v1/answer", func(w http.ResponseWriter, r *http.Request) {
		var req AnswerRequest
		var res engine.Member
		err := readJSON(r, &req)
		if err == nil {
			res, err = d.Answer(r.Context(), req)
		}
		reply(w, res, err)
	})
	m.HandleFunc("POST /v1/member", func(w http.ResponseWriter, r *http.Request) {
		var req MemberRequest
		var res MemberResult
		err := readJSON(r, &req)
		if err == nil {
			res, err = d.SetMember(r.Context(), req)
		}
		reply(w, res, err)
	})
	m.HandleFunc("POST /v1/envs", func(w http.ResponseWriter, r *http.Request) {
		var req EnvRequest
		var res EnvResult
		err := readJSON(r, &req)
		if err == nil {
			res, err = d.ChangeEnvs(r.Context(), req)
		}
		reply(w, res, err)
	})
	m.HandleFunc("POST /v1/teams", func(w http.ResponseWriter, r *http.Request) {
		var req TeamChange
		var res TeamChanged
		err := readJSON(r, &req)
		if err == nil {
			res, err = d.ChangeTeam(r.Context(), req)
		}
		reply(w, res, err)
	})
	m.HandleFunc("POST /v1/joins", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Code string `json:"code"`
			Name string `json:"name"`
		}
		var res JoinOffer
		err := readJSON(r, &req)
		if err == nil {
			res, err = d.BeginJoin(r.Context(), req.Code, req.Name)
		}
		reply(w, res, err)
	})
	m.HandleFunc("POST /v1/joins/{id}", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Accept bool `json:"accept"`
		}
		err := readJSON(r, &req)
		if err == nil {
			err = d.DecideJoin(r.Context(), r.PathValue("id"), req.Accept)
		}
		reply(w, map[string]bool{"ok": err == nil}, err)
	})
	m.HandleFunc("POST /v1/undo", func(w http.ResponseWriter, r *http.Request) {
		var req UndoRequest
		var c engine.Change
		err := readJSON(r, &req)
		if err == nil {
			c, err = d.Undo(r.Context(), req)
		}
		reply(w, c, err)
	})
	m.HandleFunc("POST /v1/pairings", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Code string `json:"code"`
		}
		var pr PairingRequest
		err := readJSON(r, &req)
		if err == nil {
			pr, err = d.BeginPairing(r.Context(), req.Code)
		}
		reply(w, pr, err)
	})
	m.HandleFunc("POST /v1/pairings/{id}", func(w http.ResponseWriter, r *http.Request) {
		var dec PairingDecision
		var res PairingResult
		err := readJSON(r, &dec)
		if err == nil {
			res, err = d.DecidePairing(r.Context(), r.PathValue("id"), dec)
		}
		reply(w, res, err)
	})
	m.HandleFunc("POST /v1/access", func(w http.ResponseWriter, r *http.Request) {
		var req AccessRequest
		err := readJSON(r, &req)
		if err == nil {
			err = d.SetAccess(r.Context(), req)
		}
		reply(w, map[string]bool{"ok": err == nil}, err)
	})
	m.HandleFunc("POST /v1/policy", func(w http.ResponseWriter, r *http.Request) {
		var req PolicyRequest
		err := readJSON(r, &req)
		if err == nil {
			err = d.SetPolicy(r.Context(), req)
		}
		reply(w, map[string]bool{"ok": err == nil}, err)
	})
	m.HandleFunc("POST /v1/devices/{id}/new-projects", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			On bool `json:"on"`
		}
		err := readJSON(r, &req)
		if err == nil {
			err = d.SetNewProjects(r.Context(), r.PathValue("id"), req.On)
		}
		reply(w, map[string]bool{"ok": err == nil}, err)
	})
	m.HandleFunc("POST /v1/projects/{vault}/delete", func(w http.ResponseWriter, r *http.Request) {
		err := d.DeleteProject(r.Context(), r.PathValue("vault"))
		reply(w, map[string]bool{"ok": err == nil}, err)
	})
	m.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, _ *http.Request) {
		ss, err := d.Sessions()
		reply(w, ss, err)
	})
	m.HandleFunc("POST /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		var req NewSessionRequest
		var res *NewSession
		err := readJSON(r, &req)
		if err == nil {
			res, err = d.CreateSession(r.Context(), req)
		}
		reply(w, res, err)
	})
	m.HandleFunc("POST /v1/sessions/{id}/revoke", func(w http.ResponseWriter, r *http.Request) {
		err := d.RevokeSession(r.Context(), r.PathValue("id"))
		reply(w, map[string]bool{"ok": err == nil}, err)
	})
	m.HandleFunc("POST /v1/devices/{id}/revoke", func(w http.ResponseWriter, r *http.Request) {
		res, err := d.Revoke(r.Context(), r.PathValue("id"))
		reply(w, res, err)
	})
	m.HandleFunc("GET /v1/import", func(w http.ResponseWriter, r *http.Request) {
		cands, roots, err := d.ScanImports(r.Context())
		home := d.ScanHome
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		reply(w, map[string]any{"files": cands, "roots": roots, "home": home}, err)
	})
	// Adds a folder to scan (the app's "Choose a folder…"), then answers
	// with a fresh scan, like GET /v1/import.
	m.HandleFunc("POST /v1/roots", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Path string `json:"path"`
		}
		err := readJSON(r, &req)
		if err == nil {
			err = d.AddRoot(r.Context(), req.Path)
		}
		if err != nil {
			reply(w, nil, err)
			return
		}
		cands, roots, err := d.ScanImports(r.Context())
		home := d.ScanHome
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		reply(w, map[string]any{"files": cands, "roots": roots, "home": home}, err)
	})
	m.HandleFunc("POST /v1/import", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Files []ImportFile `json:"files"`
		}
		var cs any
		err := readJSON(r, &req)
		if err == nil {
			cs, err = d.Import(r.Context(), req.Files)
		}
		reply(w, map[string]any{"changes": cs}, err)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Header.Get(HeaderClient) == "" {
			http.Error(w, "missing "+HeaderClient+" header", http.StatusForbidden)
			return
		}
		if r.Header.Get("Origin") != "" && r.Header.Get(HeaderClient) == "" {
			http.Error(w, "cross-origin requests are not allowed", http.StatusForbidden)
			return
		}
		m.ServeHTTP(w, r)
	})
}

// prepareSocketDir makes sure the socket's directory exists, is a real
// directory owned by this user, and is 0700.
func prepareSocketDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to another user; refusing to put the daemon socket there", dir)
	}
	if fi.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

// Listen claims the socket. It fails with ErrRunning if a daemon answers on
// it; a stale socket from a crashed daemon is replaced.
func Listen(h *home.Home) (net.Listener, error) {
	path := h.SocketPath()
	if err := prepareSocketDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(path); err == nil {
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			c.Close()
			return nil, ErrRunning
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// Serve answers LocalAPI requests on ln until ctx ends.
func (d *Daemon) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: d.handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Client talks to a running daemon.
type Client struct {
	http *http.Client
}

// Dial returns a client for this home's daemon. It does not connect yet.
func Dial(h *home.Home) *Client {
	path := h.SocketPath()
	return &Client{http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}}}
}

func (c *Client) do(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://portal"+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set(HeaderClient, "cli")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrNotRunning
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("daemon: %s", resp.Status)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// Status fetches the daemon's state.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	err := c.do(ctx, http.MethodGet, "/v1/status", &s)
	return s, err
}

// HookStatus is Status for the shell hook: the daemon notes that the hook
// is set up, for the app's Settings.
func (c *Client) HookStatus(ctx context.Context) (Status, error) {
	var s Status
	err := c.do(ctx, http.MethodGet, "/v1/status?from=hook", &s)
	return s, err
}

// Sync asks the daemon to sync now.
func (c *Client) Sync(ctx context.Context) error { return c.do(ctx, http.MethodPost, "/v1/sync", nil) }
