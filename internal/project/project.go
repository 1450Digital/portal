// Package project works out which project a directory belongs to and which
// files in it are worth syncing (ARCHITECTURE.md §7).
package project

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ErrNoIdentity means the directory has no git remote and no name was given.
var ErrNoIdentity = errors.New("project: no git remote to identify this project; pass --name")

// Project is a checkout of a project on this machine.
type Project struct {
	ID   string // e.g. github.com/acme/storefront-api
	Root string // absolute path of the checkout (git toplevel, or the directory)
}

// Name is the last path segment of the ID, for display.
func (p *Project) Name() string { return path.Base(p.ID) }

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(/[a-zA-Z0-9._-]+)*$`)

// ValidateID checks a project ID given by hand.
func ValidateID(id string) error {
	if len(id) > 200 || !idPattern.MatchString(id) {
		return fmt.Errorf("project: invalid project name %q (use e.g. acme/api or github.com/acme/api)", id)
	}
	return nil
}

// Detect finds the project for dir. With name set it is used as the ID and
// dir's git toplevel (or dir itself) as the root. Git worktrees resolve to
// their own toplevel and share the main checkout's remote, so every worktree
// of a repo is the same project.
func Detect(dir, name string) (*Project, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	root := abs
	if top, err := git(abs, "rev-parse", "--show-toplevel"); err == nil {
		root = top
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	if name != "" {
		if err := ValidateID(name); err != nil {
			return nil, err
		}
		return &Project{ID: name, Root: root}, nil
	}
	remote, err := git(root, "remote", "get-url", "origin")
	if err != nil {
		// No origin: take the first remote, if any.
		remotes, rerr := git(root, "remote")
		if rerr != nil || remotes == "" {
			return nil, ErrNoIdentity
		}
		if remote, err = git(root, "remote", "get-url", strings.Fields(remotes)[0]); err != nil {
			return nil, ErrNoIdentity
		}
	}
	id, err := NormalizeRemote(remote)
	if err != nil {
		return nil, err
	}
	return &Project{ID: id, Root: root}, nil
}

var scpLike = regexp.MustCompile(`^(?:[^@/]+@)?([^:/]+):(.+)$`)

// caseInsensitiveHosts compare repository paths without case.
var caseInsensitiveHosts = map[string]bool{"github.com": true, "gitlab.com": true, "bitbucket.org": true}

// NormalizeRemote turns any git remote URL into host/path: scheme, user,
// credentials, port and ".git" are dropped, so HTTPS and SSH clones of one
// repo get the same ID.
func NormalizeRemote(remote string) (string, error) {
	r := strings.TrimSpace(remote)
	var host, p string
	if strings.Contains(r, "://") {
		u, err := url.Parse(r)
		if err != nil {
			return "", fmt.Errorf("project: unparseable remote: %w", err)
		}
		if u.Scheme == "file" || u.Host == "" {
			return "", fmt.Errorf("project: local remote %q has no stable identity; pass --name", r)
		}
		host, p = u.Hostname(), u.Path
	} else if m := scpLike.FindStringSubmatch(r); m != nil && !strings.HasPrefix(r, "/") && !strings.HasPrefix(r, ".") {
		host, p = m[1], m[2]
	} else {
		return "", fmt.Errorf("project: local remote %q has no stable identity; pass --name", r)
	}
	host = strings.ToLower(host)
	p = strings.Trim(p, "/")
	p = strings.TrimSuffix(p, ".git")
	if caseInsensitiveHosts[host] {
		p = strings.ToLower(p)
	}
	if host == "" || p == "" {
		return "", fmt.Errorf("project: cannot identify remote %q; pass --name", r)
	}
	id := host + "/" + p
	if err := ValidateID(id); err != nil {
		return "", fmt.Errorf("project: remote %q gives an unusable id; pass --name", r)
	}
	return id, nil
}

// IsEnvFormat reports whether a path is a dotenv-style file, merged key by key.
func IsEnvFormat(p string) bool {
	b := path.Base(p)
	return b == ".env" || strings.HasPrefix(b, ".env.") || strings.HasSuffix(b, ".env") || b == ".dev.vars"
}

// templateSuffixes mark committed templates, not secrets.
var templateSuffixes = []string{".example", ".sample", ".template", ".tmpl", ".defaults", ".dist"}

func isTemplate(p string) bool {
	for _, s := range templateSuffixes {
		if strings.HasSuffix(p, s) {
			return true
		}
	}
	return false
}

// skipDirs are never searched for env files.
var skipDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true, ".venv": true, "venv": true,
	"dist": true, "build": true, "target": true, ".next": true, ".turbo": true, ".terraform": true,
}

const maxDepth = 4

// Candidates finds env files under root worth syncing: dotenv-style, not a
// template, and not tracked by git (tracked files are already shared).
// Paths are relative and slash-separated.
func Candidates(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable dirs are skipped, not fatal
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			if p != root && (skipDirs[d.Name()] || strings.Count(rel, string(filepath.Separator)) >= maxDepth) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if IsEnvFormat(rel) && !isTemplate(rel) {
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	tracked := Tracked(root, out)
	kept := out[:0]
	for _, p := range out {
		if !tracked[p] {
			kept = append(kept, p)
		}
	}
	sort.Strings(kept)
	return kept, nil
}

// Tracked returns which of paths are tracked by git. Outside a git repo,
// nothing is tracked.
func Tracked(root string, paths []string) map[string]bool {
	out := map[string]bool{}
	if len(paths) == 0 {
		return out
	}
	args := append([]string{"ls-files", "-z", "--"}, paths...)
	res, err := gitRaw(root, args...)
	if err != nil {
		return out
	}
	for _, p := range bytes.Split(res, []byte{0}) {
		if len(p) > 0 {
			out[string(p)] = true
		}
	}
	return out
}

// Worktrees lists every worktree of the repository containing root,
// including the main one. Empty outside git.
func Worktrees(root string) []string {
	out, err := git(root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil
	}
	var dirs []string
	for _, line := range strings.Split(out, "\n") {
		if d, ok := strings.CutPrefix(line, "worktree "); ok {
			if real, err := filepath.EvalSymlinks(d); err == nil {
				dirs = append(dirs, real)
			}
		}
	}
	return dirs
}

// FindRepos returns git checkouts under dir, at most depth levels down,
// skipping dependency and build directories.
func FindRepos(dir string, depth int) []string {
	var out []string
	var walk func(string, int)
	walk = func(d string, left int) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			if real, err := filepath.EvalSymlinks(d); err == nil {
				out = append(out, real)
			}
			return
		}
		if left == 0 {
			return
		}
		ents, err := os.ReadDir(d)
		if err != nil {
			return
		}
		for _, e := range ents {
			if e.IsDir() && !skipDirs[e.Name()] && !strings.HasPrefix(e.Name(), ".") {
				walk(filepath.Join(d, e.Name()), left-1)
			}
		}
	}
	walk(dir, depth)
	return out
}

// Ignore adds rel (relative to root, slash-separated) to the repository's
// .gitignore at root, so the secret file it names isn't committed by
// accident. It creates .gitignore if there is none, and does nothing
// outside a git repository or when git already ignores rel.
func Ignore(root, rel string) (bool, error) {
	if Ignored(root, rel) {
		return false, nil
	}
	f := filepath.Join(root, ".gitignore")
	b, err := os.ReadFile(f)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	line := "/" + strings.TrimPrefix(rel, "/")
	for l := range strings.Lines(string(b)) {
		if strings.TrimSpace(l) == line {
			// Listed, and still not ignored: git tracks the file. Adding
			// it again wouldn't help; `git rm --cached` would.
			return false, nil
		}
	}
	var add strings.Builder
	if len(b) > 0 && !bytes.HasSuffix(b, []byte("\n")) {
		add.WriteString("\n")
	}
	if !bytes.Contains(b, []byte(ignoreHeader)) {
		add.WriteString(ignoreHeader + "\n")
	}
	add.WriteString(line + "\n")
	mode := fs.FileMode(0o644)
	if fi, err := os.Stat(f); err == nil {
		mode = fi.Mode().Perm()
	}
	out, err := os.OpenFile(f, os.O_WRONLY|os.O_APPEND|os.O_CREATE, mode)
	if err != nil {
		return false, err
	}
	if _, err := out.WriteString(add.String()); err != nil {
		out.Close()
		return false, err
	}
	return true, out.Close()
}

const ignoreHeader = "# Secrets synced by Portal: never commit them"

// Ignored reports whether git ignores path (relative to root). Outside a git
// repo it reports true: there is nothing to accidentally commit to.
func Ignored(root, rel string) bool {
	if _, err := git(root, "rev-parse", "--git-dir"); err != nil {
		return true
	}
	_, err := git(root, "check-ignore", "-q", "--", rel)
	return err == nil
}

func git(dir string, args ...string) (string, error) {
	out, err := gitRaw(dir, args...)
	return strings.TrimSpace(string(out)), err
}

func gitRaw(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	return cmd.Output()
}

// IsLinkedWorktree reports whether root is a worktree made with `git
// worktree add` (its .git is a file pointing at the main checkout), as
// agents make for each task.
func IsLinkedWorktree(root string) bool {
	fi, err := os.Lstat(filepath.Join(root, ".git"))
	return err == nil && fi.Mode().IsRegular()
}
