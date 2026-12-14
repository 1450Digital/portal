package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/pairing"
	"github.com/spf13/cobra"
)

// Teams (SYNC-RULES.md §4): a project shared with other accounts.

func newTeamCommand() *cobra.Command {
	var project string
	cmd := &cobra.Command{
		Use:   "team",
		Short: "Who this project is shared with",
		Long: `Show who this project is shared with, and their roles.

A project belongs to the account that put it on Portal. Its owner can share
it with other people's accounts:

  portal team invite --role writer   # shows a code to send a teammate
  portal team accept <code>          # on the teammate's machine
  portal team role <name> reader     # writers share edits, readers only receive
  portal team remove <name>          # moves the project to a new key they don't get

On a shared project your edits reach your own machines at once, and the team
when you run ` + "`portal share`" + `.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), project)
			if err != nil {
				return err
			}
			v := s.Shared
			members := v.Members()
			if len(members) == 0 {
				fmt.Fprintf(out, "%s isn't shared with anyone. To share it: portal team invite --role writer\n", s.Project.Name())
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
			owner := v.OwnerName()
			if v.Mine() {
				owner += " (you)"
			}
			fmt.Fprintf(tw, "  %s\towner\t\n", strings.TrimSpace(owner))
			me := s.Engine().Config.AccountID
			for _, m := range members {
				name := m.Name
				if m.Account == me {
					name += " (you)"
				}
				fmt.Fprintf(tw, "  %s\t%s\t%s\n", name, m.Role, m.Account[:8])
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			if n := unsharedCount(s); n > 0 {
				fmt.Fprintf(out, "\n%s.\n", unsharedNote(n))
			}
			return nil
		},
	}
	cmd.PersistentFlags().StringVar(&project, "name", "", "project name, if the repo has no git remote")
	cmd.AddCommand(newTeamInviteCommand(&project), newTeamAcceptCommand(), newTeamRoleCommand(&project), newTeamRemoveCommand(&project))
	return cmd
}

// personName is what this person is called by default: git's user.name.
func personName() string {
	if out, err := exec.Command("git", "config", "--get", "user.name").Output(); err == nil {
		if n := strings.TrimSpace(string(out)); n != "" {
			return n
		}
	}
	return os.Getenv("USER")
}

func newTeamInviteCommand(project *string) *cobra.Command {
	var role, name string
	cmd := &cobra.Command{
		Use:   "invite",
		Short: "Share this project with someone else's account",
		Long: `Show a code to send a teammate. They run ` + "`portal team accept <code>`" + ` on
one of their machines (they need a Portal account of their own), and every
one of their machines gets the project.

The code works once, for 10 minutes. Send it over a channel you trust: whoever
enters it first joins. A new member reads the project from now on, not its
history, and never your machines' own values.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), *project)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Minute)
			defer cancel()
			m, err := s.Engine().Invite(ctx, s.Shared, engine.InviteOptions{
				Role: role, Name: name,
				ShowCode: func(code string) {
					fmt.Fprintf(out, "Send this to your teammate:\n\n  portal team accept %s --relay %s\n\nThey don't need an account first: this makes one. Waiting for them (up to 10 minutes)…\n", code, s.Engine().Config.Relay)
				},
			})
			if errors.Is(err, engine.ErrNoAnswer) {
				return errors.New("no one entered the code in time: run `portal team invite` again")
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "\n%s joined %s as a %s. Edits reach them when someone runs `portal share`.\n", m.Name, s.Project.Name(), m.Role)
			return nil
		},
	}
	cmd.Flags().StringVar(&role, "role", engine.RoleWriter, "writer (shares edits) or reader (only receives)")
	cmd.Flags().StringVar(&name, "as", personName(), "your name, as the team sees it")
	return cmd
}

func newTeamAcceptCommand() *cobra.Command {
	var name, relayURL, machine string
	var yes bool
	cmd := &cobra.Command{
		Use:   "accept <code>",
		Short: "Join a project someone shared with you",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			in := bufio.NewReader(cmd.InOrStdin())
			opts := engine.AcceptOptions{
				Name: name,
				Decide: func(i pairing.Invite) bool {
					fmt.Fprintf(out, "\n  project   %s\n  from      %s\n  role      %s\n\n", i.Project, i.Name, i.Role)
					return yes || confirm(out, in, "Join it?")
				},
			}
			if relayURL == "" {
				relayURL = os.Getenv(EnvRelay)
			}
			code := strings.Join(args, "-")
			h, err := home.Open()
			if err != nil {
				return err
			}
			var e *engine.Engine
			var inv pairing.Invite
			newAccount := false
			if cfg, cerr := h.LoadConfig(); errors.Is(cerr, home.ErrNotLoggedIn) {
				// No account here yet: the invite brings one.
				if relayURL == "" {
					return fmt.Errorf("this machine has no Portal account yet: pass the --relay your teammate sent with the code (or set $%s)", EnvRelay)
				}
				e, inv, err = engine.AcceptInviteNew(cmd.Context(), h, relayURL, machine, code, opts)
				newAccount = err == nil
			} else {
				if cerr == nil && relayURL != "" && strings.TrimRight(relayURL, "/") != strings.TrimRight(cfg.Relay, "/") {
					return fmt.Errorf("this machine is on the relay %s, and the invite is on %s: accept it on a machine of yours that uses that relay", cfg.Relay, relayURL)
				}
				if e, err = loadEngine(cmd.Context()); err != nil {
					return err
				}
				inv, err = e.AcceptInvite(cmd.Context(), code, opts)
			}
			if errors.Is(err, engine.ErrDeclined) {
				fmt.Fprintln(out, "Declined.")
				return nil
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Accepted. Waiting for %s to add you…\n", inv.Name)
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()
			if _, err := e.AwaitProject(ctx, inv); err != nil {
				if errors.Is(err, engine.ErrNoAnswer) {
					return fmt.Errorf("%s hasn't added you yet: once they have, run `portal pull` in your clone of %s", inv.Name, inv.Project)
				}
				return err
			}
			fmt.Fprintf(out, "You're in %s as a %s. In your clone of it, run `portal pull`.\n", inv.Project, inv.Role)
			if newAccount {
				fmt.Fprintf(out, "\nThis made your own Portal account; this machine is %s.\n", e.Device.Public().Name)
				kit, err := e.NewRecoveryKit(cmd.Context())
				if err != nil {
					fmt.Fprintf(out, "\nWARNING: couldn't make your recovery kit (%v). Run `portal recovery-kit new` before you rely on this account.\n", err)
					return nil
				}
				printKit(out, kit)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "as", personName(), "your name, as the team sees it")
	cmd.Flags().StringVar(&relayURL, "relay", "", "the relay the invite is on, if this machine has no account yet")
	cmd.Flags().StringVar(&machine, "name", "", "name for this machine, if it has no account yet (default: hostname)")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "join without asking")
	return cmd
}

func newTeamRoleCommand(project *string) *cobra.Command {
	return &cobra.Command{
		Use:   "role <name> writer|reader",
		Short: "Change what a member may do",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSession(cmd.Context(), *project)
			if err != nil {
				return err
			}
			m, err := s.Engine().SetRole(cmd.Context(), s.Shared, args[0], args[1])
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is a %s in %s.\n", m.Name, m.Role, s.Project.Name())
			return nil
		},
	}
}

func newTeamRemoveCommand(project *string) *cobra.Command {
	return &cobra.Command{
		Use:   "remove <name>",
		Short: "Take someone out of this project",
		Long: `Take a member out of this project. Their account loses access on the relay
and the project moves to a new key their machines don't get, so they see
nothing written from now on. What they could already read, they keep: change
those secrets where they're issued.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), *project)
			if err != nil {
				return err
			}
			m, keys, err := s.Engine().RemoveMember(cmd.Context(), s.Shared, args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "%s is out of %s, and it has a new key.\n", m.Name, s.Project.Name())
			if len(keys) > 0 {
				fmt.Fprintf(out, "\nThey could read %s. Change %s where %s issued.\n",
					keyList(keys), plural(len(keys), "it", "them"), plural(len(keys), "it's", "they're"))
			}
			return nil
		},
	}
}

func newShareCommand() *cobra.Command {
	var project string
	cmd := &cobra.Command{
		Use:   "share [KEY|FILE...]",
		Short: "Send your edits to the team",
		Long: `On a project shared with other accounts, your edits reach your own machines
at once and the team when you share them. With no arguments, shares every
key that differs from the team's; name keys (or files) to share only those.

  portal share                  # everything
  portal share STRIPE_KEY PORT  # just these keys
  portal share config.json      # a whole file`,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), project)
			if err != nil {
				return err
			}
			changes, err := s.Share(cmd.Context(), args)
			if err != nil {
				return err
			}
			if len(changes) == 0 {
				fmt.Fprintln(out, "Nothing to share: the team has your values.")
				return nil
			}
			printChanges(out, changes)
			if n := unsharedCount(s); n > 0 {
				fmt.Fprintf(out, "\n%s.\n", unsharedNote(n))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&project, "name", "", "project name, if the repo has no git remote")
	return cmd
}

func unsharedCount(s *engine.Session) int {
	n := 0
	for _, keys := range s.Unshared() {
		n += len(keys)
	}
	return n
}

func unsharedNote(n int) string {
	return plural(n, "1 key isn't", fmt.Sprintf("%d keys aren't", n)) + " shared with the team: `portal share` sends " + plural(n, "it", "them")
}

// printTeamLine says whose project this is, for status.
func printTeamLine(out io.Writer, s *engine.Session) {
	v := s.Shared
	if !s.Team() {
		return
	}
	var names []string
	for _, m := range v.Members() {
		names = append(names, m.Name)
	}
	sort.Strings(names)
	switch {
	case v.Mine() && len(names) == 0:
		fmt.Fprintln(out, "Shared with no one now: your edits reach your machines; `portal share` sends them to the project.")
	case v.Mine():
		fmt.Fprintf(out, "Shared with %s.\n", strings.Join(names, ", "))
	default:
		fmt.Fprintf(out, "%s's project: you're a %s.\n", v.OwnerName(), v.MyRole())
	}
}
