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

	"github.com/mohamed-aalabou/portal/internal/home"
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

func (d *Daemon) handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(d.Snapshot())
	})
	m.HandleFunc("POST /v1/sync", func(w http.ResponseWriter, _ *http.Request) {
		d.Kick()
		w.WriteHeader(http.StatusAccepted)
	})
	return m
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

// Sync asks the daemon to sync now.
func (c *Client) Sync(ctx context.Context) error { return c.do(ctx, http.MethodPost, "/v1/sync", nil) }
