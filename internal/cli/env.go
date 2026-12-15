package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/project"
)

// portal env: environments chosen by branch (SYNC-RULES §4.10).

func newEnvCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "env",
		Short: "Environments: production, staging, development values chosen by branch",
		Long: `A project can hold several versions of its values, one per environment.
Each checkout gets the environment its git branch maps to, and development
when no rule matches:

  portal env add production          # starts as a copy of development
  portal env map main production     # checkouts on main get production values
  portal env map 'release/*' staging
  portal env use staging             # this checkout keeps staging, whatever its branch
  portal env use --branch            # follow the branch again
  portal env diff development production
  portal env mirror .env .env.local  # write .env again for a tool that reads .env.local

The daemon switches a checkout's files when its branch changes, once git is
idle, and never over edits that haven't been sent.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := openSession(cmd.Context(), name)
			if err != nil {
				return err
			}
			return printEnvs(cmd, s)
		},
	}
	cmd.PersistentFlags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	cmd.AddCommand(newEnvAddCommand(&name), newEnvMapCommand(&name, true), newEnvMapCommand(&name, false),
		newEnvUseCommand(&name), newEnvDiffCommand(&name), newEnvGrantCommand(&name), newEnvRevokeCommand(&name),
		newEnvRestrictCommand(&name, true), newEnvRestrictCommand(&name, false), newEnvEditCommand(&name), newEnvRemoveCommand(&name),
		newEnvMirrorCommand(&name), newEnvUnmirrorCommand(&name))
	return cmd
}

func printEnvs(cmd *cobra.Command, s *engine.Session) error {
	out := cmd.OutOrStdout()
	ctx := cmd.Context()
	fmt.Fprintf(out, "%s  %s\n", s.Project.Name(), s.Project.ID)
	printEnvLine(out, s)
	fmt.Fprintln(out)
	l := s.Dev.Environments()
	names := []string{engine.DefaultEnv}
	from, restricted := map[string]string{}, map[string]bool{}
	for _, en := range l.Envs {
		names = append(names, en.Name)
		from[en.Name], restricted[en.Name] = en.From, en.Restricted
	}
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, "  ENVIRONMENT\tFILES\tKEYS\t")
	for _, n := range names {
		label := n
		if restricted[n] {
			label += " (restricted)"
		}
		v, err := s.Engine().EnvVaultHere(ctx, s.Dev, n)
		if errors.Is(err, engine.ErrNoAccess) {
			fmt.Fprintf(tw, "  %s\t\t\tnot on this machine\n", label)
			continue
		}
		if err != nil {
			return err
		}
		keys := 0
		for _, p := range v.Paths() {
			keys += len(v.Keys(p))
		}
		note := ""
		if f := from[n]; f != "" {
			if d, err := s.DiffEnvs(ctx, f, n); err == nil {
				same := 0
				for _, x := range d {
					if project.IsEnvFormat(x.Path) {
						same += len(x.Same)
					}
				}
				if same > 0 {
					note = fmt.Sprintf("%d %s the same as %s", same, plural(same, "key is", "keys are"), f)
				}
			}
		}
		if restricted[n] && v.EverShared() {
			var who []string
			for _, m := range v.EnvReaders() {
				who = append(who, m.Name)
			}
			note = strings.TrimPrefix(note+"; read by "+strings.Join(who, ", "), "; ")
		}
		fmt.Fprintf(tw, "  %s\t%d\t%d\t%s\n", label, len(v.Paths()), keys, note)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(out)
	if len(l.Envs) == 0 {
		fmt.Fprintln(out, "Only development so far: `portal env add production` makes another.")
		return printMirrors(out, s)
	}
	if len(l.Branches) == 0 {
		fmt.Fprintln(out, "No branch is mapped yet, so every checkout has development values: `portal env map main production`.")
	} else {
		fmt.Fprintln(out, "Branches:")
		tw = tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
		for _, r := range l.Branches {
			fmt.Fprintf(tw, "  %s\t→ %s\n", r.Pattern, r.Env)
		}
		fmt.Fprintf(tw, "  anything else\t→ %s\n", engine.DefaultEnv)
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	printOlder(out, s.Dev)
	return printMirrors(out, s)
}

func printMirrors(out io.Writer, s *engine.Session) error {
	ms := s.Mirrors()
	if len(ms) == 0 {
		return nil
	}
	fmt.Fprintln(out, "\nMirrors, written in every checkout from its own file:")
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	for _, m := range ms {
		fmt.Fprintf(tw, "  %s\t%s\n", m.To, mirrorHint(m))
	}
	return tw.Flush()
}

// mirrorHint says what a mirror is and how it stands here.
func mirrorHint(m engine.MirrorStatus) string {
	what := "of " + m.From
	if len(m.Keys) > 0 {
		what = strings.Join(m.Keys, ", ") + " " + what
	}
	switch m.State {
	case "written":
		return what
	case "edited":
		return what + " · edited here, so Portal stopped writing it: put the edits in " + m.From + ", then delete it"
	case "exists":
		return what + " · already here and not from Portal: delete it and Portal writes it"
	case "tracked":
		return what + " · not written: add it to .gitignore"
	case "no-source":
		return what + " · this checkout has no " + m.From
	case "inject":
		return what + " · not on an inject-only machine"
	}
	return what + " → portal pull writes it"
}

func newEnvMirrorCommand(name *string) *cobra.Command {
	var keys []string
	cmd := &cobra.Command{
		Use:   "mirror <file> <copy>",
		Short: "Also write a file at another path in every checkout",
		Long: `Write a file again at another path, in every checkout of the project, with
that checkout's values: for a tool that reads another file, or a package of a
monorepo. --keys writes only some keys of a .env file.

  portal env mirror .env .env.local
  portal env mirror .env apps/web/.env --keys 'NEXT_PUBLIC_*'

A mirror is written, never read: edit the file it comes from. Portal writes it
only where git ignores the path, and never over an edit made to it.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSession(cmd.Context(), *name)
			if err != nil {
				return err
			}
			if err := s.Engine().MirrorFile(cmd.Context(), s.Dev, args[0], args[1], keys); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Every checkout now writes %s from %s.\n", args[1], args[0])
			if s.InjectOnly() {
				return nil
			}
			changes, err := s.Pull(cmd.Context())
			printChanges(out, changes)
			return err
		},
	}
	cmd.Flags().StringSliceVar(&keys, "keys", nil, "only these keys (names or globs such as NEXT_PUBLIC_*)")
	return cmd
}

func newEnvUnmirrorCommand(name *string) *cobra.Command {
	return &cobra.Command{
		Use:   "unmirror <copy>",
		Short: "Stop writing a mirror; checkouts delete it unless it was edited",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSession(cmd.Context(), *name)
			if err != nil {
				return err
			}
			if err := s.Engine().UnmirrorFile(cmd.Context(), s.Dev, args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is no longer a mirror.\n", args[0])
			if s.InjectOnly() {
				return nil
			}
			changes, err := s.Pull(cmd.Context())
			printChanges(cmd.OutOrStdout(), changes)
			return err
		},
	}
}

// printOlder warns about the project's machines that run Portal from
// before environments (SYNC-RULES §4.10, older clients).
func printOlder(out io.Writer, dev *engine.Vault) {
	older := dev.OlderMachines()
	if len(older) == 0 {
		return
	}
	var names []string
	for _, id := range older {
		names = append(names, dev.DeviceName(id))
	}
	fmt.Fprintf(out, "\n! %s %s Portal from before environments (alpha.6 or earlier).\n", joinAnd(names), plural(len(names), "runs", "run"))
	who, them := "one of them", "them: `portal update` on each"
	if len(names) == 1 {
		who, them = "it", "it: `portal update` there"
	}
	fmt.Fprintf(out, "  If %s revokes a machine or removes someone, only development moves to a new\n", who)
	fmt.Fprintf(out, "  key until a newer machine syncs. Update %s.\n", them)
}

// printEnvLine says which environment the checkout has, on projects that
// have more than one.
func printEnvLine(out io.Writer, s *engine.Session) {
	if !s.HasEnvs() {
		return
	}
	w := s.Wants()
	switch {
	case s.NeedsSwitch():
		fmt.Fprintf(out, "Environment: %s values; it should have %s (%s). `portal pull` switches it.\n", s.EnvName(), w.Name, w.Why)
	case w.Wanted != "":
		fmt.Fprintf(out, "Environment: %s. %s → %s, which isn't on this machine.\n", s.EnvName(), w.Why, w.Wanted)
	default:
		fmt.Fprintf(out, "Environment: %s (%s).\n", s.EnvName(), w.Why)
	}
}

func newEnvAddCommand(name *string) *cobra.Command {
	var from, mapTo string
	var empty, yes, noMap, restricted bool
	cmd := &cobra.Command{
		Use:   "add <environment>",
		Short: "Make a new environment, as a copy of development",
		Long: `Make a new environment of this project. It starts as a copy of development
(--from another, or --empty), and is read by the machines that read the
project. Change its values in a checkout that has it (` + "`portal env use`" + `).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), *name)
			if err != nil {
				return err
			}
			env := args[0]
			if _, err := s.Engine().AddEnv(cmd.Context(), s.Dev, env, engine.AddEnvOptions{From: from, Empty: empty, Restricted: restricted}); err != nil {
				return err
			}
			copied := "with no files"
			if !empty {
				copied = "as a copy of " + orDefault(from, engine.DefaultEnv)
			}
			fmt.Fprintf(out, "Made %s %s.\n", env, copied)
			branch := mapTo
			if branch == "" && !noMap && env == "production" {
				if b := project.DefaultBranch(s.Project.Root); b != "" {
					if _, taken := s.Dev.Environments().Match(b); taken == "" &&
						(yes || confirm(out, bufio.NewReader(cmd.InOrStdin()), fmt.Sprintf("Give checkouts on %s production values?", b))) {
						branch = b
					}
				}
			}
			if branch != "" {
				if err := s.Engine().MapBranch(cmd.Context(), s.Dev, branch, env); err != nil {
					return err
				}
				fmt.Fprintf(out, "Checkouts on %s now get %s values.\n", branch, env)
				return switchHere(cmd, s)
			}
			fmt.Fprintf(out, "No branch gets it yet: `portal env map <branch> %s`, or `portal env use %s` here.\n", env, env)
			return nil
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "the environment to copy (default development)")
	cmd.Flags().BoolVar(&empty, "empty", false, "start with no files")
	cmd.Flags().BoolVar(&restricted, "restricted", false, "read by the owner, the admins and those granted only; of your machines, this one")
	cmd.Flags().StringVar(&mapTo, "map", "", "a branch (or pattern) to give it to")
	cmd.Flags().BoolVar(&noMap, "no-map", false, "don't offer to map the default branch")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "map the default branch to production without asking")
	return cmd
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func newEnvMapCommand(name *string, add bool) *cobra.Command {
	use, short, nargs := "map <branch|pattern> <environment>", "Give checkouts on a branch an environment", 2
	if !add {
		use, short, nargs = "unmap <branch|pattern>", "Remove a branch rule", 1
	}
	return &cobra.Command{
		Use:   use,
		Short: short,
		Long: short + `. A pattern can use *, as in release/*. The first rule that matches
wins; a new rule goes first. Branches no rule matches get development.`,
		Args: cobra.ExactArgs(nargs),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), *name)
			if err != nil {
				return err
			}
			if add {
				err = s.Engine().MapBranch(cmd.Context(), s.Dev, args[0], args[1])
			} else {
				err = s.Engine().UnmapBranch(cmd.Context(), s.Dev, args[0])
			}
			if err != nil {
				return err
			}
			if add {
				fmt.Fprintf(out, "Checkouts on %s now get %s values.\n", args[0], args[1])
			} else {
				fmt.Fprintf(out, "Removed the rule for %s.\n", args[0])
			}
			return switchHere(cmd, s)
		},
	}
}

func newEnvUseCommand(name *string) *cobra.Command {
	var branch bool
	cmd := &cobra.Command{
		Use:   "use <environment> | --branch",
		Short: "Keep this checkout on one environment, whatever its branch",
		Args: func(cmd *cobra.Command, args []string) error {
			if branch == (len(args) == 1) {
				return errors.New("give an environment, or --branch to follow the branch again")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), *name)
			if err != nil {
				return err
			}
			env := ""
			if !branch {
				env = args[0]
			}
			if err := s.PinEnv(cmd.Context(), env); err != nil {
				return err
			}
			if branch {
				fmt.Fprintln(out, "This checkout follows its branch again.")
			} else {
				fmt.Fprintf(out, "This checkout keeps %s values until `portal env use --branch`.\n", env)
			}
			return switchHere(cmd, s)
		},
	}
	cmd.Flags().BoolVar(&branch, "branch", false, "follow the branch again")
	return cmd
}

// switchHere switches the current checkout if a change made it want
// another environment, and says so.
func switchHere(cmd *cobra.Command, s *engine.Session) error {
	out := cmd.OutOrStdout()
	if err := s.Rechoose(cmd.Context()); err != nil {
		return err
	}
	if !s.NeedsSwitch() {
		return nil
	}
	if s.InjectOnly() {
		_, err := s.SwitchEnv(cmd.Context(), false)
		if err == nil {
			fmt.Fprintf(out, "This checkout now uses %s values.\n", s.EnvName())
		}
		return err
	}
	c, err := s.SwitchEnv(cmd.Context(), false)
	var held *engine.EnvHeldError
	switch {
	case errors.As(err, &held):
		fmt.Fprintf(out, "Not switched yet: %v.\n", held)
		return nil
	case err != nil:
		return err
	case c == nil:
		fmt.Fprintln(out, "Not switched yet: git is in the middle of something here. The daemon switches it when git is done, or run `portal pull`.")
		return nil
	}
	fmt.Fprintf(out, "This checkout now has %s.\n", c.Detail)
	return nil
}

func newEnvDiffCommand(name *string) *cobra.Command {
	return &cobra.Command{
		Use:   "diff <environment> <environment>",
		Short: "Which keys differ between two environments (names only)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), *name)
			if err != nil {
				return err
			}
			a, b := args[0], args[1]
			diffs, err := s.DiffEnvs(cmd.Context(), a, b)
			if err != nil {
				return err
			}
			any := false
			for _, d := range diffs {
				line := func(label string, keys []string) {
					if len(keys) == 0 {
						return
					}
					any = true
					if len(keys) == 1 && keys[0] == "" {
						fmt.Fprintf(out, "  %s  %s\n", d.Path, label)
						return
					}
					fmt.Fprintf(out, "  %s  %s: %s\n", d.Path, label, strings.Join(keys, ", "))
				}
				line("differ", d.Differ)
				line("only in "+a, d.OnlyA)
				line("only in "+b, d.OnlyB)
			}
			if !any {
				fmt.Fprintf(out, "%s and %s have the same keys and values.\n", a, b)
			}
			return nil
		},
	}
}

func newEnvGrantCommand(name *string) *cobra.Command {
	var role string
	cmd := &cobra.Command{
		Use:   "grant <environment> <member>",
		Short: "Let a member of the project read a restricted environment",
		Long: `Let a member of the project read a restricted environment, with their
project role or a lower one (--role reader). Their machines that read the
project get its key, and read it from now on, not its history. The owner and
the admins read every environment.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSession(cmd.Context(), *name)
			if err != nil {
				return err
			}
			m, err := s.Engine().GrantEnv(cmd.Context(), s.Dev, args[0], args[1], role)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s reads %s now, as a %s.\n", m.Name, args[0], m.Role)
			return nil
		},
	}
	cmd.Flags().StringVar(&role, "role", "", "writer or reader (default: their role in the project)")
	return cmd
}

func newEnvRevokeCommand(name *string) *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <environment> <member>",
		Short: "Take a member out of a restricted environment",
		Long: `Take a member out of a restricted environment. It moves to a new key their
machines don't get; they keep what they could already read, so change those
secrets where they come from if that matters.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), *name)
			if err != nil {
				return err
			}
			m, keys, err := s.Engine().RevokeEnv(cmd.Context(), s.Dev, args[0], args[1])
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "%s no longer reads %s: it has a new key.\n", m.Name, args[0])
			if len(keys) > 0 {
				fmt.Fprintf(out, "They could read %s until now: change those where they come from if that matters.\n", strings.Join(keys, ", "))
			}
			return nil
		},
	}
}

func newEnvRestrictCommand(name *string, restrict bool) *cobra.Command {
	use, short := "restrict <environment>", "Keep an environment to the owner, the admins and those granted"
	if !restrict {
		use, short = "open <environment>", "Let everyone in the project read an environment"
	}
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), *name)
			if err != nil {
				return err
			}
			if err := s.Engine().RestrictEnv(cmd.Context(), s.Dev, args[0], restrict); err != nil {
				return err
			}
			if restrict {
				fmt.Fprintf(out, "%s is restricted: the owner and the admins read it, and those you grant (`portal env grant %s <member>`).\n", args[0], args[0])
				fmt.Fprintf(out, "Machines: `portal access --env %s` lists them.\n", args[0])
			} else {
				fmt.Fprintf(out, "Everyone in the project reads %s now, from now on.\n", args[0])
			}
			return nil
		},
	}
}

func newEnvRemoveCommand(name *string) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "remove <environment>",
		Short: "Take an environment out of the project",
		Long: `Take an environment out of the project, and its branch rules with it.
Checkouts on it go back to development once nothing would be lost.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), *name)
			if err != nil {
				return err
			}
			if args[0] == engine.DefaultEnv {
				return errors.New("development is the project itself: `portal delete` removes it")
			}
			if !yes && !confirm(out, bufio.NewReader(cmd.InOrStdin()), fmt.Sprintf("Remove %s from %s? Its values stay readable to those who had them, but no checkout gets them", args[0], s.Project.Name())) {
				return errors.New("not removed")
			}
			if err := s.Engine().RemoveEnv(cmd.Context(), s.Dev, args[0]); err != nil {
				return err
			}
			fmt.Fprintf(out, "Removed %s.\n", args[0])
			return switchHere(cmd, s)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask")
	return cmd
}

func newEnvEditCommand(name *string) *cobra.Command {
	return &cobra.Command{
		Use:   "edit <environment> [file]",
		Short: "Change an environment's values without switching branch",
		Long: `Open an environment's file (default .env) in $EDITOR, from a private copy
under Portal's own folder, and share it when you save and quit. The copy is
deleted afterwards. Nothing in this checkout changes.`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			s, err := openSession(ctx, *name)
			if err != nil {
				return err
			}
			env, path := args[0], ".env"
			if len(args) == 2 {
				rel, err := rootRelative(s.Project.Root, args[1:])
				if err != nil {
					return err
				}
				path = rel[0]
			}
			e := s.Engine()
			cur, err := e.EnvFile(ctx, s.Dev, env, path)
			if err != nil {
				return err
			}
			var before []byte
			var base uint64
			if cur != nil {
				before, base = cur.Content, cur.Seq
			}
			after, err := editPrivately(e.Home.Dir, filepath.Base(path), before)
			if err != nil {
				return err
			}
			if bytes.Equal(before, after) {
				fmt.Fprintln(out, "No change.")
				return nil
			}
			if _, err := e.EditEnvFile(ctx, s.Dev, env, path, after, base); err != nil {
				if errors.Is(err, engine.ErrMoved) {
					return fmt.Errorf("%s changed in %s while you edited: run `portal env edit %s %s` again", path, env, env, path)
				}
				return err
			}
			fmt.Fprintf(out, "Shared %s in %s.\n", path, env)
			return nil
		},
	}
}

// editPrivately opens content in $EDITOR from a mode-0600 copy in a private
// folder under dir, and returns what was saved. The copy is deleted.
func editPrivately(dir, base string, content []byte) ([]byte, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(dir, "edit-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	f := filepath.Join(tmp, base)
	if err := os.WriteFile(f, content, 0o600); err != nil {
		return nil, err
	}
	editor := cmp.Or(os.Getenv("VISUAL"), os.Getenv("EDITOR"), "vi")
	c := exec.Command("sh", "-c", editor+` "$1"`, "sh", f)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		return nil, fmt.Errorf("%s: %w (nothing was shared)", editor, err)
	}
	return os.ReadFile(f)
}

// joinAnd lists names as "a, b and c".
func joinAnd(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
