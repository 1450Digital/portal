package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/envfile"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/inject"
	"github.com/1450digital/portal/internal/project"
)

// openSession binds the current directory's project to its vault.
func openSession(ctx context.Context, name string) (*engine.Session, error) {
	e, err := loadEngine(ctx)
	if err != nil {
		return nil, err
	}
	p, err := project.Detect(".", name)
	if err != nil {
		return nil, err
	}
	s, err := e.OpenProject(ctx, p)
	if err == nil && s.Remote != "" {
		fmt.Fprintf(os.Stderr, "portal: this repo's git remote is now %s, but it's on Portal as %s. If the repo moved, run `portal move` to follow it.\n", s.Remote, s.Project.ID)
	}
	if err == nil && e.Offline != nil {
		fmt.Fprintf(os.Stderr, "portal: offline (%v); using this machine's verified cached copy\n", e.Offline)
	}
	if err == nil {
		for _, l := range s.Vault.Withheld {
			fmt.Fprintf(os.Stderr, "portal: WARNING: %s. Its view may be out of date; if this persists, the relay is misbehaving.\n", l)
		}
	}
	return s, err
}

// rootRelative turns paths given relative to the working directory into
// project-root-relative, slash-separated paths.
func rootRelative(root string, args []string) ([]string, error) {
	out := make([]string, 0, len(args))
	for _, a := range args {
		abs, err := filepath.Abs(a)
		if err != nil {
			return nil, err
		}
		if real, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
			abs = filepath.Join(real, filepath.Base(abs))
		}
		rel, err := filepath.Rel(root, abs)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("%s is outside the project (%s)", a, root)
		}
		out = append(out, filepath.ToSlash(rel))
	}
	return out, nil
}

func newInitCommand() *cobra.Command {
	var name string
	var separate bool
	cmd := &cobra.Command{
		Use:   "init [files...]",
		Short: "Put this project's env files on Portal",
		Long: `Put this project on Portal. The project is identified by its git remote,
so every clone and worktree of the repo, on any machine, is the same project.

With no files, Portal finds the env files git doesn't track (.env, .env.*,
.dev.vars; templates like .env.example are skipped). If the project is
already on Portal from another machine, init pulls its files instead.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			e, err := loadEngine(ctx)
			if err != nil {
				return err
			}
			p, err := project.Detect(".", name)
			if err != nil {
				return err
			}
			initProject := e.InitProject
			if separate {
				initProject = e.InitSeparate
			}
			s, created, err := initProject(ctx, p)
			if err != nil {
				return err
			}
			files, err := rootRelative(p.Root, args)
			if err != nil {
				return err
			}
			if created {
				fmt.Fprintf(out, "%s is now on Portal (%s).\n", p.Name(), p.ID)
				if len(files) == 0 {
					if files, err = project.Candidates(p.Root); err != nil {
						return err
					}
				}
				if len(files) == 0 {
					fmt.Fprintln(out, "No env files found. Add some with `portal add <file>`.")
					return nil
				}
			} else {
				fmt.Fprintf(out, "%s is already on Portal; syncing this checkout.\n", p.Name())
				changes, err := s.Pull(ctx)
				if err != nil {
					return err
				}
				printChanges(out, changes)
			}
			if len(files) > 0 {
				changes, err := s.Add(ctx, files)
				if err != nil {
					return err
				}
				printChanges(out, changes)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	cmd.Flags().BoolVar(&separate, "separate", false, "this checkout was synced as another project: make its new remote a project of its own instead of moving that one")
	return cmd
}

func newMoveCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "move",
		Short: "Follow a repo that moved to a new git remote",
		Long: `Rename this checkout's project on Portal after its repo moved (transferred
to another owner, renamed, or a new host). The project is named after the
checkout's current git remote, or --name.

Every machine follows on its next sync. The old name is kept as an alias,
so clones that still use the old remote keep working.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			e, err := loadEngine(ctx)
			if err != nil {
				return err
			}
			p, err := project.Detect(".", name)
			if err != nil {
				return err
			}
			s, err := e.OpenProject(ctx, p)
			if err != nil {
				return err
			}
			if s.Remote == "" {
				if s.Project.ID == p.ID {
					fmt.Fprintf(out, "%s is already on Portal as %s: nothing to move.\n", s.Project.Name(), p.ID)
				} else {
					fmt.Fprintf(out, "%s is a former name of %s, which this checkout already uses: nothing to move.\n", p.ID, s.Project.ID)
				}
				return nil
			}
			from := s.Project.ID
			if err := e.MoveProject(ctx, s, p.ID); err != nil {
				return err
			}
			fmt.Fprintf(out, "Moved %s → %s.\nYour other machines follow on their next sync; clones that still use the old remote keep working.\n", from, p.ID)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "the project's new name, if the repo has no git remote")
	return cmd
}

func newAddCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "add <files...>",
		Short: "Start syncing more files",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSession(cmd.Context(), name)
			if err != nil {
				return err
			}
			files, err := rootRelative(s.Project.Root, args)
			if err != nil {
				return err
			}
			changes, err := s.Add(cmd.Context(), files)
			printChanges(cmd.OutOrStdout(), changes)
			return err
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	return cmd
}

func newPullCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "pull",
		Short: "Bring this checkout up to date, merging local edits",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := openSession(cmd.Context(), name)
			if err != nil {
				return err
			}
			changes, err := s.Pull(cmd.Context())
			if len(changes) == 0 && err == nil {
				fmt.Fprintln(cmd.OutOrStdout(), "Already up to date.")
			}
			printChanges(cmd.OutOrStdout(), changes)
			return err
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	return cmd
}

func newPushCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "push",
		Short: "Share local edits with your other machines",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := openSession(cmd.Context(), name)
			if err != nil {
				return err
			}
			changes, err := s.Push(cmd.Context())
			if len(changes) == 0 && err == nil {
				fmt.Fprintln(cmd.OutOrStdout(), "Nothing to push.")
			}
			printChanges(cmd.OutOrStdout(), changes)
			return err
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	return cmd
}

func newStatusCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show what's synced, changed or conflicting",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), name)
			if err != nil {
				return err
			}
			files, err := s.Status()
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "%s  %s\n", s.Project.Name(), s.Project.ID)
			printTeamLine(out, s)
			printEnvLine(out, s)
			fmt.Fprintln(out)
			if len(files) == 0 {
				fmt.Fprintln(out, "No files yet. Add some with `portal add <file>`.")
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
			unsent := false
			for _, f := range files {
				if s.InjectOnly() {
					fmt.Fprintf(tw, "  %s\tin vault\tv%d by %s\n", f.Path, f.RemoteVersion, f.By)
					continue
				}
				hint := statusHint(f)
				if !project.Ignored(s.Project.Root, f.Path) {
					hint += " · NOT in .gitignore: add it before you commit"
				}
				fmt.Fprintf(tw, "  %s\t%s\t%s\n", f.Path, f.State, hint)
				unsent = unsent || f.Unsent
			}
			for _, m := range s.Mirrors() {
				fmt.Fprintf(tw, "  %s\tmirror\t%s\n", m.To, mirrorHint(m))
			}
			defer printClashes(out, s)
			switch {
			case s.InjectOnly():
				defer fmt.Fprintln(out, "\nInject-only machine: files stay off disk. `portal run -- <command>` injects them.")
			case !s.Sends() && unsent:
				defer fmt.Fprintf(out, "\nEdits here stay here (%s) until you run `portal push`.\n", keepsWhy(s))
			case s.Team() && s.Shared.Team() && s.Shared.MayShare():
				if n := unsharedCount(s); n > 0 {
					defer fmt.Fprintf(out, "\n%s.\n", unsharedNote(n))
				}
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	return cmd
}

func statusHint(f engine.FileStatus) string {
	switch f.State {
	case engine.Synced:
		if len(f.Kept) > 0 {
			return fmt.Sprintf("v%d · keeps its own %s", f.LocalVersion, strings.Join(f.Kept, ", "))
		}
		return fmt.Sprintf("v%d", f.LocalVersion)
	case engine.Modified:
		return "→ portal push"
	case engine.Behind, engine.New:
		return fmt.Sprintf("v%d by %s → portal pull", f.RemoteVersion, f.By)
	case engine.Diverged:
		return fmt.Sprintf("v%d by %s → portal pull merges", f.RemoteVersion, f.By)
	case engine.Conflict:
		if f.Held {
			return keyList(f.Keys) + " kept at this machine's value; the rest syncs → portal resolve " + f.Path
		}
		return keyList(f.Keys) + " → portal resolve " + f.Path
	case engine.Missing:
		return "→ portal pull restores it"
	}
	return ""
}

func keyList(keys []string) string {
	if len(keys) == 1 && keys[0] == "" {
		return "whole file"
	}
	return strings.Join(keys, ", ")
}

func printChanges(out io.Writer, changes []engine.Change) {
	if len(changes) == 0 {
		return
	}
	for _, c := range changes {
		switch c.Action {
		case "switched":
			fmt.Fprintf(out, "  Now %s.\n", c.Detail)
		case "held":
			fmt.Fprintf(out, "  Not switched: %s.\n", c.Detail)
		}
	}
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	for _, c := range changes {
		if c.Action == "switched" || c.Action == "held" {
			continue
		}
		detail := c.Detail
		if c.Action == "clash" {
			detail = keyList(c.Keys) + ": " + c.Detail + " → portal share --mine or --theirs " + clashArg(c)
		}
		if c.Action == "conflict" {
			detail = keyList(c.Keys) + " changed on both sides → portal resolve " + c.Path
			if c.Detail != "" {
				detail = keyList(c.Keys) + " changed on both sides: " + c.Detail + " → portal resolve " + c.Path
			}
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", c.Path, c.Action, detail)
	}
	tw.Flush()
}

func newResolveCommand() *cobra.Command {
	var name string
	var mine, theirs, each, show bool
	var keep []string
	cmd := &cobra.Command{
		Use:   "resolve <file>",
		Short: "Settle a conflict, key by key",
		Long: `Settle a conflict left by ` + "`portal pull`" + `. With no choice, shows what conflicts.

  portal resolve .env                      # show the conflicting keys
  portal resolve .env --mine               # keep this machine's values
  portal resolve .env --theirs             # take the other machine's values
  portal resolve .env --each               # each machine keeps its own value
  portal resolve .env --keep PORT=each --keep STRIPE_KEY=theirs

Values are masked unless you add --show. Then run ` + "`portal push`" + `.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), name)
			if err != nil {
				return err
			}
			paths, err := rootRelative(s.Project.Root, args)
			if err != nil {
				return err
			}
			path := paths[0]
			if (mine && theirs) || (each && (mine || theirs)) {
				return fmt.Errorf("choose one of --mine, --theirs and --each")
			}
			choices := map[string]envfile.Side{}
			for _, k := range keep {
				key, side, ok := strings.Cut(k, "=")
				switch {
				case ok && side == "mine":
					choices[key] = envfile.Mine
				case ok && side == "theirs":
					choices[key] = envfile.Theirs
				case ok && side == "each":
					choices[key] = envfile.Own
				default:
					return fmt.Errorf("--keep %q: use KEY=mine, KEY=theirs or KEY=each", k)
				}
			}
			if !mine && !theirs && !each && len(choices) == 0 {
				cs, err := s.Conflicts(path)
				if err != nil {
					return err
				}
				if len(cs) == 0 {
					fmt.Fprintf(out, "%s has no conflict.\n", path)
					return nil
				}
				return showConflicts(out, path, cs, show)
			}
			ch, err := s.Resolve(cmd.Context(), path, func(key string) envfile.Side {
				if side, ok := choices[key]; ok {
					return side
				}
				if mine {
					return envfile.Mine
				}
				if theirs {
					return envfile.Theirs
				}
				if each {
					return envfile.Own
				}
				return envfile.Unresolved
			})
			if err != nil {
				return err
			}
			printChanges(out, []engine.Change{ch})
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	cmd.Flags().BoolVar(&mine, "mine", false, "keep this machine's version of every conflicting key")
	cmd.Flags().BoolVar(&theirs, "theirs", false, "take the other machine's version of every conflicting key")
	cmd.Flags().BoolVar(&each, "each", false, "each machine keeps its own value (this one keeps it as its own; see `portal keep`)")
	cmd.Flags().StringArrayVar(&keep, "keep", nil, "KEY=mine or KEY=theirs (repeatable)")
	cmd.Flags().BoolVar(&show, "show", false, "show values unmasked")
	return cmd
}

func showConflicts(out io.Writer, path string, cs []engine.ConflictDetail, show bool) error {
	view := mask
	if show {
		view = reveal
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].Key < cs[j].Key })
	fmt.Fprintf(out, "%s: %d %s changed on both machines\n\n", path, len(cs), plural(len(cs), "key", "keys"))
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, "  key\tmine\ttheirs\twas")
	for _, c := range cs {
		key := c.Key
		if key == "" {
			key = "(whole file)"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", key, view(c.Mine), view(c.Theirs), view(c.Base))
	}
	tw.Flush()
	if !show {
		fmt.Fprintf(out, "\nValues are masked; add --show to see them.")
	}
	fmt.Fprintf(out, "\nKeep one side with --mine / --theirs, let each machine keep its own with --each, or choose per key with --keep KEY=mine.\n")
	return nil
}

func reveal(v *string) string {
	if v == nil {
		return "(deleted)"
	}
	return strconv.Quote(*v)
}

// mask shows enough of a secret to tell values apart, never all of it.
func mask(v *string) string {
	switch {
	case v == nil:
		return "(deleted)"
	case *v == "":
		return `""`
	case len(*v) <= 6:
		return strings.Repeat("•", len(*v))
	default:
		return (*v)[:4] + "…" + fmt.Sprintf(" (%d chars)", len(*v))
	}
}

// runExec replaces the process with the child; tests swap it out.
var runExec = inject.Exec

func newRunCommand() *cobra.Command {
	var name string
	var files []string
	var quiet bool
	var envName string
	cmd := &cobra.Command{
		Use:   "run [--file .env]... -- <command> [args...]",
		Short: "Run a command with the project's secrets in its environment",
		Long: `Run a command with the project's env files injected into its environment.
Secrets are decrypted in memory and never written to disk, so this works on
machines that only ever run agents:

  portal run -- claude
  portal run --file .env.production -- npm start

Defaults to .env, then .env.local on top. Values from the files override
the current environment.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSession(cmd.Context(), name)
			if err != nil {
				return err
			}
			rel, err := rootRelative(s.Project.Root, files)
			if err != nil {
				return err
			}
			var env map[string]string
			var used []string
			from := ""
			if envName != "" {
				env, used, err = s.EnvValues(cmd.Context(), envName, rel)
				from = envName + " "
			} else {
				// The environment the branch gives, read when the command
				// starts: switch first if nothing would be lost.
				if err := s.EnvErr(); err != nil {
					return err
				}
				if s.NeedsSwitch() {
					var held *engine.EnvHeldError
					if _, serr := s.SwitchEnv(cmd.Context(), false); errors.As(serr, &held) {
						fmt.Fprintf(cmd.ErrOrStderr(), "portal: still %s values: %v\n", s.EnvName(), held)
					} else if serr != nil {
						return serr
					}
				}
				if s.HasEnvs() {
					from = s.EnvName() + " "
				}
				env, used, err = s.Env(rel)
			}
			if err != nil {
				return err
			}
			if !quiet {
				fmt.Fprintf(cmd.ErrOrStderr(), "portal: %d %s from %s%s\n", len(env), plural(len(env), "variable", "variables"), from, strings.Join(used, " + "))
			}
			return runExec(args, env, os.Environ())
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	cmd.Flags().StringArrayVarP(&files, "file", "f", nil, "env file to inject (repeatable; later files win)")
	cmd.Flags().StringVar(&envName, "env", "", "use this environment's values, not the checkout's (read from the vault)")
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "don't print the injection summary")
	return cmd
}

// keepsWhy says why a checkout keeps its edits instead of sending them.
func keepsWhy(s *engine.Session) string {
	switch {
	case s.Engine().Follows(s.Shared):
		return "this machine is a follower in this project"
	case s.Origin() == home.OriginFilled:
		return "Portal filled in this checkout; `portal init` here makes it send"
	}
	return "it's a git worktree; `portal init` here makes it send"
}
