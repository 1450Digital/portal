package project

import (
	"os"
	"path/filepath"
	"strings"
)

// GitDir returns the git directory of the checkout at root: root/.git, or
// for a linked worktree the directory its .git file points to. "" if root
// isn't a git checkout. Read from disk, without running git, so the daemon
// can look every second.
func GitDir(root string) string {
	dot := filepath.Join(root, ".git")
	fi, err := os.Stat(dot)
	if err != nil {
		return ""
	}
	if fi.IsDir() {
		return dot
	}
	b, err := os.ReadFile(dot)
	if err != nil {
		return ""
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return ""
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	return filepath.Clean(dir)
}

// Branch returns the branch checked out at root. detached is true for a
// detached HEAD (during a rebase, or a commit checked out); ok is false if
// root isn't a git checkout.
func Branch(root string) (branch string, detached, ok bool) {
	dir := GitDir(root)
	if dir == "" {
		return "", false, false
	}
	b, err := os.ReadFile(filepath.Join(dir, "HEAD"))
	if err != nil {
		return "", false, false
	}
	head := strings.TrimSpace(string(b))
	if ref, isRef := strings.CutPrefix(head, "ref:"); isRef {
		return strings.TrimPrefix(strings.TrimSpace(ref), "refs/heads/"), false, true
	}
	return "", true, true
}

// GitBusy reports whether git is in the middle of something at root: a
// rebase, merge, cherry-pick, revert or bisect, or holds the index lock.
// Environments don't switch until it's done.
func GitBusy(root string) bool {
	dir := GitDir(root)
	if dir == "" {
		return false
	}
	for _, name := range []string{"rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG", "index.lock"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

// DefaultBranch guesses the repository's main branch: what origin/HEAD
// points to, else main or master if one exists. "" if none.
func DefaultBranch(root string) string {
	if ref, err := git(root, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil && ref != "" {
		return strings.TrimPrefix(ref, "origin/")
	}
	for _, b := range []string{"main", "master"} {
		if _, err := git(root, "rev-parse", "--verify", "--quiet", "refs/heads/"+b); err == nil {
			return b
		}
	}
	return ""
}
