package relay

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// backupName matches the files Backup writes, and only those: pruning
// never touches anything else in the directory.
var backupName = regexp.MustCompile(`^relay-\d{8}T\d{6}Z\.db$`)

// Backup writes a consistent copy of the database to dir, named for the
// time, while the relay keeps serving (SQLite's VACUUM INTO), then keeps
// only the newest keep copies. It returns the new file's path.
func (s *SQLite) Backup(ctx context.Context, dir string, keep int, now time.Time) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("relay backup: %w", err)
	}
	name := "relay-" + now.UTC().Format("20060102T150405Z") + ".db"
	dst := filepath.Join(dir, name)
	tmp := dst + ".partial"
	os.Remove(tmp) // left by a backup that was cut short
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", tmp); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("relay backup: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("relay backup: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("relay backup: %w", err)
	}
	return dst, pruneBackups(dir, keep)
}

// pruneBackups removes all but the newest keep backups in dir.
func pruneBackups(dir string, keep int) error {
	if keep < 1 {
		keep = 1
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("relay backup: %w", err)
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && backupName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	// The names sort by time.
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(b, a) })
	for _, n := range names[min(keep, len(names)):] {
		if err := os.Remove(filepath.Join(dir, n)); err != nil {
			return fmt.Errorf("relay backup: %w", err)
		}
	}
	return nil
}

// RunBackups backs the database up to dir every interval, the first time
// a minute after start, until ctx ends. A failed backup is logged and
// tried again at the next interval.
func (s *SQLite) RunBackups(ctx context.Context, dir string, every time.Duration, keep int, log *slog.Logger) {
	wait := time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = every
		path, err := s.Backup(ctx, dir, keep, time.Now())
		if err != nil {
			if ctx.Err() == nil {
				log.Error("backup failed", "dir", dir, "err", err)
			}
			continue
		}
		log.Info("backed up", "file", path)
	}
}

// Healthy checks that the database answers.
func (s *SQLite) Healthy(ctx context.Context) error {
	return s.db.PingContext(ctx)
}
