package home

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// ErrBusy means another portal process held the lock until ctx ended.
var ErrBusy = errors.New("another portal command (or the daemon) is busy with this machine's state; try again")

// Lock takes the machine-wide lock that serialises every change to local
// sync state (checkouts, files on disk), so the daemon and CLI commands
// never interleave. It waits until ctx ends. The OS releases it if the
// process dies.
func (h *Home) Lock(ctx context.Context) (release func(), err error) {
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(h.Dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for wait := 5 * time.Millisecond; ; wait = min(wait*2, 200*time.Millisecond) {
		ok, err := tryLock(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		if ok {
			return func() { unlock(f); f.Close() }, nil
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ErrBusy
		case <-time.After(wait):
		}
	}
}
