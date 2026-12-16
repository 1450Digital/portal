package cli

import (
	"bufio"
	"cmp"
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
	"github.com/1450digital/portal/internal/project"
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
when you run ` + "`portal share`" + `.

To give the same people several projects, make a team: see ` + "`portal teams`" + `.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), project)
			if err != nil {
				return err
			}
			v := s.Dev
			members := v.Members()
			if len(members) == 0 && len(v.GivenTo()) == 0 {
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
			through := v.Through()
			for _, m := range members {
				name := m.Name
				if m.Account == me {
					name += " (you)"
				}
				role := m.Role
				if m.Service {
					role = "service"
				}
				if len(m.Envs) > 0 {
					role += " · " + strings.Join(m.Envs, ", ")
				}
				fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", name, role, m.Account[:8], throughNote(through, m.Account))
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			printProjectTeams(out, v)
			if n := unsharedCount(s); n > 0 {
				fmt.Fprintf(out, "\n%s.\n", unsharedNote(n))
			}
			return nil
		},
	}
	cmd.PersistentFlags().StringVar(&project, "name", "", "project name, if the repo has no git remote")
	cmd.AddCommand(newTeamInviteCommand(&project), newTeamAcceptCommand(), newTeamRoleCommand(&project), newTeamRemoveCommand(&project),
		newTeamAskCommand(&project), newTeamRequestsCommand(), newTeamAnswerCommand(true), newTeamAnswerCommand(false))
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

// needName refuses to go on without a name for the team to see: with no
// git user.name and no $USER, it would reach teammates blank.
func needName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("say who you are, as your team will see it: --as \"Your Name\" (or set git's user.name)")
	}
	return nil
}

func newTeamInviteCommand(project *string) *cobra.Command {
	var role, name string
	var service bool
	var envs []string
	cmd := &cobra.Command{
		Use:   "invite",
		Short: "Share this project with someone else's account",
		Long: `Show a code to send a teammate. They run ` + "`portal team accept <code>`" + ` on
one of their machines, and every one of their machines gets the project. If
they have no Portal account yet, accepting makes one.

The code works once, for 10 minutes. Send it over a channel you trust: whoever
enters it first joins. A new member reads the project from now on, not its
history, and never your machines' own values.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			if err := needName(name); err != nil && !service {
				return err
			}
			s, err := openSession(cmd.Context(), *project)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Minute)
			defer cancel()
			m, err := s.Engine().Invite(ctx, s.Dev, engine.InviteOptions{
				Role: role, Name: name, Service: service, Envs: envs,
				ShowCode: func(code string) {
					if service {
						fmt.Fprintf(out, "On the machine (a CI runner, an agent box), with Portal installed and no account:\n\n  portal team accept %s --relay %s --yes\n\nIt gets an account of its own and reads this project only, without secrets on its disk. Waiting for it (up to 10 minutes)…\n", code, s.Engine().Config.Relay)
						return
					}
					fmt.Fprintf(out, "Send this to your teammate:\n\n  portal team accept %s --relay %s\n\nThey don't need an account first: this makes one. Waiting for them (up to 10 minutes)…\n", code, s.Engine().Config.Relay)
				},
			})
			if errors.Is(err, engine.ErrNoAnswer) {
				return errors.New("no one entered the code in time: run `portal team invite` again")
			}
			if err != nil {
				return err
			}
			if m.Service {
				reads := s.Project.Name()
				if len(m.Envs) > 0 {
					reads += " (development and " + strings.Join(m.Envs, ", ") + ")"
				}
				fmt.Fprintf(out, "\n%s reads %s now, for the team. `portal team remove %s` takes it out with a new key.\n", m.Name, reads, m.Name)
				return nil
			}
			fmt.Fprintf(out, "\n%s joined %s as a %s. Edits reach them when someone runs `portal share`.\n", m.Name, s.Project.Name(), m.Role)
			return nil
		},
	}
	cmd.Flags().StringVar(&role, "role", engine.RoleWriter, "writer (shares edits) or reader (only receives)")
	cmd.Flags().BoolVar(&service, "service", false, "add a team-owned machine (a CI runner, an agent box) as a reader that only injects")
	cmd.Flags().StringSliceVar(&envs, "env", nil, "with --service: the environments it reads besides development (default: every open one). With one, it uses that one whatever the branch")
	cmd.Flags().StringVar(&name, "as", personName(), "your name, as the team sees it")
	return cmd
}

func newTeamAcceptCommand() *cobra.Command {
	var name, relayURL, machine string
	var yes, inject bool
	cmd := &cobra.Command{
		Use:   "accept <code>",
		Short: "Join a project, or a team, with the code someone sent you",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			in := bufio.NewReader(cmd.InOrStdin())
			if err := needName(name); err != nil && !yes {
				return err
			}
			opts := engine.AcceptOptions{
				Name: name, Inject: inject,
				Decide: func(i pairing.Invite) bool {
					role := i.Role
					if i.Service {
						role = "reader, team-owned machine (inject-only)"
					}
					from := i.Name
					if strings.TrimSpace(from) == "" {
						from = "(no name given) account " + i.Account[:min(8, len(i.Account))]
					}
					if i.ToTeam() {
						printTeamInvite(out, i, from)
						return yes || confirm(out, in, "Join it?")
					}
					fmt.Fprintf(out, "\n  project   %s\n  from      %s\n  role      %s\n\n", i.Project, from, role)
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
				if errors.Is(err, engine.ErrNoAnswer) && inv.ToTeam() {
					return fmt.Errorf("%s hasn't let you in yet: once they have, `portal teams` lists %s", inv.Name, inv.Team)
				}
				if errors.Is(err, engine.ErrNoAnswer) {
					return fmt.Errorf("%s hasn't added you yet: once they have, run `portal pull` in your clone of %s", inv.Name, inv.Project)
				}
				return err
			}
			if inv.Service {
				fmt.Fprintf(out, "This machine reads %s for the team, as %s. Secrets never go on its disk: in its clone, run commands with `portal run -- <command>`.\n", inv.Project, e.Device.Public().Name)
				fmt.Fprintln(out, "It has no recovery kit: if it's lost, a teammate removes it (`portal team remove`) and adds a new one.")
				return nil
			}
			if inv.ToTeam() {
				fmt.Fprintf(out, "You're in %s. Its projects reach you as their owners' machines let you in: run `portal pull` in your clones.\n`portal teams show %s` says what it reaches.\n", inv.Team, argOf(inv.Team))
			} else {
				fmt.Fprintf(out, "You're in %s as a %s. In your clone of it, run `portal pull`.\n", inv.Project, inv.Role)
			}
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
	cmd.Flags().BoolVar(&inject, "inject", false, "if this makes a new account: keep secrets off this machine's disk (`portal run`)")
	return cmd
}

func newTeamRoleCommand(project *string) *cobra.Command {
	return &cobra.Command{
		Use:   "role <name> admin|writer|reader",
		Short: "Change what a member may do",
		Long: `Change what a member may do:

  writer   shares edits with the team
  reader   receives the team's values, keeps edits to itself
  admin    a writer who also invites, removes and changes writers and
           readers, and sets who follows and who settles conflicts

Only the project's owner makes or unmakes admins.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSession(cmd.Context(), *project)
			if err != nil {
				return err
			}
			m, err := s.Engine().SetRole(cmd.Context(), s.Dev, args[0], args[1])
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
			m, keys, err := s.Engine().RemoveMember(cmd.Context(), s.Dev, args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "%s is out of %s, and it has a new key.\n", m.Name, s.Project.Name())
			for _, t := range s.Dev.Through() {
				if t.Account == m.Account && t.Out {
					fmt.Fprintf(out, "They stay out while their team has it: `portal teams let-in %s` lets them back in.\n", argOf(m.Name))
				}
			}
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
	var mine, theirs []string
	cmd := &cobra.Command{
		Use:   "share [KEY|FILE...]",
		Short: "Send your edits to the team",
		Long: `On a project shared with other accounts, your edits reach your own machines
at once and the team when you share them. With no arguments, shares every
key that differs from the team's; name keys (or files) to share only those.

  portal share                  # everything
  portal share STRIPE_KEY PORT  # just these keys
  portal share config.json      # a whole file

A key a teammate changed for the team since you set your own value is held
back until you choose:

  portal share --mine PORT      # send yours over theirs
  portal share --theirs PORT    # take theirs; your machines get it too`,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), project)
			if err != nil {
				return err
			}
			changes, err := s.Share(cmd.Context(), engine.ShareOptions{Only: args, Mine: mine, Theirs: theirs})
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
	cmd.Flags().StringSliceVar(&mine, "mine", nil, "for keys a teammate changed since: send yours over theirs")
	cmd.Flags().StringSliceVar(&theirs, "theirs", nil, "for keys a teammate changed since: take theirs")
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
	v := s.Dev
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
	case v.MyRole() == engine.RoleAdmin:
		fmt.Fprintf(out, "%s's project: you're an admin.\n", v.OwnerName())
	default:
		fmt.Fprintf(out, "%s's project: you're a %s.\n", v.OwnerName(), v.MyRole())
	}
}

func clashArg(c engine.Change) string {
	if len(c.Keys) == 0 {
		return c.Path
	}
	return strings.Join(c.Keys, ",")
}

// printClashes lists keys a teammate changed while this account, or this
// machine, had a value of its own.
func printClashes(out io.Writer, s *engine.Session) {
	var lines []string
	for _, c := range s.Clashes() {
		name := c.Key
		if name == "" {
			name = c.Path
		}
		by := s.ChangedBy(c)
		switch c.Machine {
		case "":
			lines = append(lines, fmt.Sprintf("  %s changed %s for the team; yours isn't shared.\n    portal share --mine %s   or   --theirs %s", by, name, name, name))
		case s.Engine().Device.ID():
			lines = append(lines, fmt.Sprintf("  %s changed %s for the team; this machine keeps its own.\n    portal unkeep %s drops yours; portal keep %s keeps it", by, name, name, name))
		}
	}
	if len(lines) > 0 {
		fmt.Fprintf(out, "\n%s\n", strings.Join(lines, "\n"))
	}
}

func newTeamAskCommand(projectName *string) *cobra.Command {
	var name string
	var yes bool
	var wait time.Duration
	cmd := &cobra.Command{
		Use:   "ask",
		Short: "Ask your teammates for this project",
		Long: `In a clone of a project that isn't on Portal for you, ask the people you
already share a project with for it. Whoever runs it (its owner or an admin)
sees the request in ` + "`portal team requests`" + ` or the app, and approves or declines.

Portal waits for an answer, then shows who approved and whose project it is
before using it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			if err := needName(name); err != nil {
				return err
			}
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			p, err := project.Detect(".", *projectName)
			if err != nil {
				return err
			}
			asked, err := e.AskAccess(cmd.Context(), p.ID, name)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Asked %s for %s.\n", strings.Join(asked, ", "), p.ID)
			if wait <= 0 {
				fmt.Fprintln(out, "Once someone answers, run `portal team ask --check` here.")
				return nil
			}
			fmt.Fprintf(out, "Waiting for an answer (up to %s; Ctrl-C to stop, `portal team ask --check` later)…\n", wait)
			return awaitAnswer(cmd, e, p.ID, wait, yes)
		},
	}
	var check bool
	cmd.Flags().StringVar(&name, "as", personName(), "your name, as the team sees it")
	cmd.Flags().DurationVar(&wait, "wait", 10*time.Minute, "how long to wait for an answer (0: don't)")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "use an approval without asking")
	cmd.Flags().BoolVar(&check, "check", false, "look for an answer to an earlier ask, without asking again")
	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if !check {
			return run(cmd, args)
		}
		e, err := loadEngine(cmd.Context())
		if err != nil {
			return err
		}
		p, err := project.Detect(".", *projectName)
		if err != nil {
			return err
		}
		return awaitAnswer(cmd, e, p.ID, 0, yes)
	}
	return cmd
}

// awaitAnswer looks for answers to an ask for projectID, for up to wait,
// and uses an approval once its person confirms it.
func awaitAnswer(cmd *cobra.Command, e *engine.Engine, projectID string, wait time.Duration, yes bool) error {
	out := cmd.OutOrStdout()
	in := bufio.NewReader(cmd.InOrStdin())
	deadline := time.Now().Add(wait)
	for {
		answers, err := e.Answers(cmd.Context())
		if err != nil {
			return err
		}
		for _, a := range answers {
			if a.Project != projectID {
				continue
			}
			if !a.Accepted {
				fmt.Fprintf(out, "%s said not now.\n", a.FromName)
				return e.UseAnswer(cmd.Context(), a)
			}
			owner := cmp.Or(a.OwnerName, a.FromName)
			fmt.Fprintf(out, "\n  project   %s\n  owner     %s\n  added by  %s\n  role      %s\n\n", a.Project, owner, a.FromName, a.Role)
			if !yes && !confirm(out, in, "Use it?") {
				return e.DropAnswer(cmd.Context(), a)
			}
			if err := e.UseAnswer(cmd.Context(), a); err != nil {
				return err
			}
			fmt.Fprintf(out, "You're in %s as a %s. Run `portal pull` here.\n", a.Project, a.Role)
			return nil
		}
		if time.Now().After(deadline) {
			if wait > 0 {
				fmt.Fprintln(out, "No answer yet. `portal team ask --check` looks again.")
			} else {
				fmt.Fprintln(out, "No answer yet.")
			}
			return nil
		}
		select {
		case <-cmd.Context().Done():
			return cmd.Context().Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func newTeamRequestsCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "requests",
		Short: "List teammates asking for projects you run",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			reqs, err := e.CheckRequests(cmd.Context())
			if err != nil {
				return err
			}
			if len(reqs) == 0 {
				fmt.Fprintln(out, "No one is asking for a project you run.")
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
			for _, r := range reqs {
				fmt.Fprintf(tw, "  %s\t%s\t%s\n", r.Name, r.Project, r.At.Local().Format("Jan 2 15:04"))
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			fmt.Fprintln(out, "\nportal team approve <name> [--role reader]   or   portal team decline <name>")
			return nil
		},
	}
}

func newTeamAnswerCommand(approve bool) *cobra.Command {
	var role, project string
	use, short := "decline <name>", "Say no to someone asking for a project"
	if approve {
		use, short = "approve <name>", "Let someone asking for a project in"
	}
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			if _, err := e.CheckRequests(cmd.Context()); err != nil {
				return err
			}
			r, err := e.FindRequest(args[0], project)
			if err != nil {
				return err
			}
			if !approve {
				role = ""
			}
			if _, err := e.AnswerRequest(cmd.Context(), r, role); err != nil {
				return err
			}
			if approve {
				fmt.Fprintf(out, "%s is in %s as a %s.\n", r.Name, r.Project, role)
			} else {
				fmt.Fprintf(out, "Told %s not now.\n", r.Name)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&project, "project", "", "which project, if they asked for more than one")
	if approve {
		cmd.Flags().StringVar(&role, "role", engine.RoleWriter, "writer or reader")
	}
	return cmd
}
