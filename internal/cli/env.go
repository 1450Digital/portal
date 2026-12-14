package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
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
		newEnvUseCommand(&name), newEnvDiffCommand(&name))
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
	from := map[string]string{}
	for _, en := range l.Envs {
		names = append(names, en.Name)
		from[en.Name] = en.From
	}
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, "  ENVIRONMENT\tFILES\tKEYS\t")
	for _, n := range names {
		v, err := s.Engine().EnvVaultHere(ctx, s.Dev, n)
		if errors.Is(err, engine.ErrNoAccess) {
			fmt.Fprintf(tw, "  %s\t\t\tnot on this machine\n", n)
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
		fmt.Fprintf(tw, "  %s\t%d\t%d\t%s\n", n, len(v.Paths()), keys, note)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(out)
	if len(l.Envs) == 0 {
		fmt.Fprintln(out, "Only development so far: `portal env add production` makes another.")
		return nil
	}
	if len(l.Branches) == 0 {
		fmt.Fprintln(out, "No branch is mapped yet, so every checkout has development values: `portal env map main production`.")
		return nil
	}
	fmt.Fprintln(out, "Branches:")
	tw = tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	for _, r := range l.Branches {
		fmt.Fprintf(tw, "  %s\t→ %s\n", r.Pattern, r.Env)
	}
	fmt.Fprintf(tw, "  anything else\t→ %s\n", engine.DefaultEnv)
	return tw.Flush()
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
	var empty, yes, noMap bool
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
			if _, err := s.Engine().AddEnv(cmd.Context(), s.Dev, env, engine.AddEnvOptions{From: from, Empty: empty}); err != nil {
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
