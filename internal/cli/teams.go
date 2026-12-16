package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/pairing"
	"github.com/spf13/cobra"
)

// Teams that span projects (SYNC-RULES.md §4.11). `portal team` is about
// the people of the project you're in; `portal teams` about teams, and each
// of its commands names the team first.

func newTeamsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "teams",
		Short: "Teams: people you give several projects at once",
		Long: `List the teams you're in, and what each one reaches.

A team is a name, people, and the projects it's given. Whoever is in it gets
those projects, and the ones it's given later, with one invite:

  portal teams create Design
  portal teams give Design                       # the project you're in
  portal teams give Design api --role reader --env staging
  portal teams invite Design                     # shows a code to send
  portal teams remove Design sara                # out of the team and what it gave her

` + "`portal team`" + ` (no s) is about the people of the project you're in.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			e, o, err := openTeams(cmd.Context())
			if err != nil {
				return err
			}
			infos := teamInfos(cmd.Context(), e, o)
			if len(infos) == 0 {
				fmt.Fprintln(out, "You're not in a team yet. To make one: portal teams create <name>")
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
			for _, t := range infos {
				var names []string
				undone := 0
				for i := range t.Reach {
					names = append(names, path.Base(t.Reach[i].Project))
					if !t.Reach[i].Done() {
						undone++
					}
				}
				reach := strings.Join(names, ", ")
				if len(names) == 0 {
					reach = "no projects"
				}
				if undone > 0 {
					reach += fmt.Sprintf("  (%d not done yet)", undone)
				}
				name := t.Name
				if t.Deleted {
					name += " (deleted)"
				}
				fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", name, t.Role, countOf(len(t.People), "person", "people"), reach, t.ID[:8])
			}
			return tw.Flush()
		},
	}
	cmd.AddCommand(newTeamsShowCommand(), newTeamsCreateCommand(), newTeamsRenameCommand(), newTeamsDeleteCommand(), newTeamsInviteCommand(),
		newTeamsRemoveCommand(), newTeamsRoleCommand(), newTeamsGiveCommand(), newTeamsTakeCommand(), newTeamsLetInCommand())
	return cmd
}

func countOf(n int, one, many string) string { return fmt.Sprintf("%d %s", n, plural(n, one, many)) }

func openTeams(ctx context.Context) (*engine.Engine, *engine.Opened, error) {
	e, err := loadEngine(ctx)
	if err != nil {
		return nil, nil, err
	}
	o, err := e.OpenAll(ctx)
	return e, o, err
}

// teamInfos describes this account's teams, deleted ones only while some
// project still has them.
func teamInfos(ctx context.Context, e *engine.Engine, o *engine.Opened) []*engine.TeamInfo {
	var out []*engine.TeamInfo
	for _, t := range o.Teams() {
		if i := e.TeamInfo(ctx, t, o, nil); !i.Deleted || len(i.Reach) > 0 {
			out = append(out, i)
		}
	}
	return out
}

// readsWhat says which environments a team reads, development included.
func readsWhat(reads []string, all bool) string {
	switch {
	case all && len(reads) > 1:
		return "every open environment: " + joinAnd(reads)
	case all:
		return "development, and any environment added later"
	case len(reads) == 1:
		return "development only"
	}
	return joinAnd(reads) + " only"
}

func newTeamsShowCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "show <team>",
		Short: "Who is in a team, and what it reaches",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			e, err := loadEngine(ctx)
			if err != nil {
				return err
			}
			t, err := e.FindTeam(ctx, args[0])
			if err != nil {
				return err
			}
			o, err := e.OpenAll(ctx)
			if err != nil {
				return err
			}
			printTeam(out, e.TeamInfo(ctx, t, o, nil))
			return nil
		},
	}
}

func printTeam(out io.Writer, t *engine.TeamInfo) {
	fmt.Fprintf(out, "%s\n\nPeople\n", t.Name)
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	for _, p := range t.People {
		name := p.Name
		if p.Account == t.Me {
			name += " (you)"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", name, p.Role, p.Account[:8])
	}
	_ = tw.Flush()
	fmt.Fprintln(out, "\nProjects")
	if len(t.Reach) == 0 {
		fmt.Fprintln(out, "  none yet. In a project you run: portal teams give "+argOf(t.Name))
	}
	var notes []string
	tw = tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	for i := range t.Reach {
		r := &t.Reach[i]
		name := path.Base(r.Project)
		if r.Role == "" {
			fmt.Fprintf(tw, "  %s\t\t\n", name)
		} else {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", name, r.Role, readsWhat(r.Reads, r.All))
		}
		if why := r.Why(); why != "" {
			notes = append(notes, fmt.Sprintf("! %s isn't done yet: %s.", name, why))
		}
		if len(r.KeptOut) > 0 {
			notes = append(notes, fmt.Sprintf("%s %s kept out of %s: taken out of it by hand. `portal teams let-in` there lets them back in.", joinAnd(r.KeptOut), plural(len(r.KeptOut), "is", "are"), name))
		}
		if len(r.Older) > 0 {
			notes = append(notes, fmt.Sprintf("! %s: %s %s a Portal from before teams (alpha.9 or earlier), so it can't let people in or out when the team changes. Update it: `portal update` there.", name, joinAnd(r.Older), plural(len(r.Older), "runs", "run")))
		}
	}
	_ = tw.Flush()
	if t.Error != "" {
		notes = append(notes, "! The team itself isn't up to date: "+t.Error+".")
	}
	if len(notes) > 0 {
		fmt.Fprintf(out, "\n%s\n", strings.Join(notes, "\n"))
	}
}

// argOf quotes a name for a command line if it needs it.
func argOf(s string) string {
	if strings.ContainsAny(s, " \t'\"$`\\&|;<>()*?[]#~!") {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}

// printTeamResult says what a change reached: what isn't done, and the keys
// people could read until now.
func printTeamResult(out io.Writer, r *engine.TeamResult) {
	if r == nil {
		return
	}
	if len(r.Rotated) > 0 {
		fmt.Fprintf(out, "\nOn a new key: %s.\n", joinAnd(shortNames(r.Rotated)))
	}
	var names []string
	for p := range r.Exposed {
		names = append(names, p)
	}
	sort.Strings(names)
	if len(names) > 0 {
		fmt.Fprintln(out, "Who lost access could read these until now. Change them where they're issued:")
		for _, p := range names {
			fmt.Fprintf(out, "  %s: %s\n", shortNames([]string{p})[0], keyList(r.Exposed[p]))
		}
	}
	if len(r.Pending) > 0 {
		fmt.Fprintln(out, "\nNot done yet:")
		for _, p := range r.Pending {
			fmt.Fprintf(out, "  ! %s: %s\n", path.Base(p.Project), p.Why)
		}
		fmt.Fprintln(out, "The daemon tries again at every sync, on each machine that runs the project.\n`portal teams show` has where it stands.")
	}
}

// shortNames turns "github.com/acme/api · staging" into "api · staging".
func shortNames(names []string) []string {
	var out []string
	for _, n := range names {
		p, env, _ := strings.Cut(n, " · ")
		p = path.Base(p)
		if env != "" {
			p += " · " + env
		}
		out = append(out, p)
	}
	return out
}

func newTeamsCreateCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Make a team",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := needName(name); err != nil {
				return err
			}
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			t, err := e.CreateTeam(cmd.Context(), strings.Join(args, " "), name)
			if err != nil {
				return err
			}
			arg := argOf(t.TeamName())
			fmt.Fprintf(cmd.OutOrStdout(), "Made %s. Give it a project, then invite people:\n\n  portal teams give %s      # in the project\n  portal teams invite %s\n", t.TeamName(), arg, arg)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "as", personName(), "your name, as the team sees it")
	return cmd
}

// onTeam runs fn on the team called name.
func onTeam(cmd *cobra.Command, name string, fn func(e *engine.Engine, t *engine.Vault) error) error {
	e, err := loadEngine(cmd.Context())
	if err != nil {
		return err
	}
	t, err := e.FindTeam(cmd.Context(), name)
	if err != nil {
		return err
	}
	return fn(e, t)
}

func newTeamsRenameCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "rename <team> <new name>",
		Short: "Change what a team is called",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return onTeam(cmd, args[0], func(e *engine.Engine, t *engine.Vault) error {
				if err := e.RenameTeam(cmd.Context(), t, args[1]); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "It's called %s now.\n", t.TeamName())
				return nil
			})
		},
	}
}

func newTeamsDeleteCommand() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "delete <team>",
		Short: "End a team: its people lose what only it gave them",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			return onTeam(cmd, args[0], func(e *engine.Engine, t *engine.Vault) error {
				name := t.TeamName()
				if !yes {
					fmt.Fprintf(out, "Its people lose every project only %s gave them, and those move to a new key.\nThis can't be undone.\n", name)
					if !confirm(out, bufio.NewReader(cmd.InOrStdin()), "Delete "+name+"?") {
						return nil
					}
				}
				r, err := e.DeleteTeam(cmd.Context(), t)
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "%s is gone.\n", name)
				printTeamResult(out, r)
				return nil
			})
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask")
	return cmd
}

func newTeamsInviteCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "invite <team>",
		Short: "Invite someone to a team",
		Long: `Show a code to send someone. They run ` + "`portal team accept <code>`" + `, or type it
into the app, and get everything the team reaches, now and later. If they have
no Portal account yet, accepting makes one.

The code works once, for 10 minutes. Send it over a channel you trust: whoever
enters it first joins.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			if err := needName(name); err != nil {
				return err
			}
			return onTeam(cmd, args[0], func(e *engine.Engine, t *engine.Vault) error {
				ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Minute)
				defer cancel()
				m, r, err := e.InviteToTeam(ctx, t, engine.InviteOptions{Name: name, ShowCode: func(code string) {
					fmt.Fprintf(out, "Send this to them:\n\n  portal team accept %s --relay %s\n\nThey don't need an account first: this makes one. Waiting for them (up to 10 minutes)…\n", code, e.Config.Relay)
				}})
				if errors.Is(err, engine.ErrNoAnswer) {
					return fmt.Errorf("no one entered the code in time: run `portal teams invite %s` again", argOf(args[0]))
				}
				if err != nil {
					return err
				}
				fmt.Fprintf(out, "\n%s joined %s, and gets every project it has, now and later.\n", m.Name, t.TeamName())
				printTeamResult(out, r)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&name, "as", personName(), "your name, as they see it")
	return cmd
}

func newTeamsRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <team> <person>",
		Short: "Take someone out of a team, and out of what it gave them",
		Long: `Take someone out of a team. They lose every project and environment that only
this team gave them, and those move to a new key. What they also have by name,
or through another team, they keep. What they could already read, they keep
too: change those secrets where they're issued.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return onTeam(cmd, args[0], func(e *engine.Engine, t *engine.Vault) error {
				m, r, err := e.LeaveTeam(cmd.Context(), t, args[1])
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s is out of %s.\n", m.Name, t.TeamName())
				printTeamResult(cmd.OutOrStdout(), r)
				return nil
			})
		},
	}
}

func newTeamsRoleCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "role <team> <person> admin|member",
		Short: "Let someone run a team with you",
		Long: `An admin of a team invites and removes its people and renames it. That says
nothing about its projects: what the team gets of a project is up to whoever
runs the project. Only the team's owner makes or unmakes admins.`,
		Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			return onTeam(cmd, args[0], func(e *engine.Engine, t *engine.Vault) error {
				m, err := e.SetTeamRole(cmd.Context(), t, args[1], args[2])
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s is %s of %s.\n", m.Name, map[bool]string{true: "an admin", false: "a member"}[m.Role == engine.RoleAdmin], t.TeamName())
				return nil
			})
		},
	}
}

// projectArg is the project named on the command line, or the one the
// working directory is in.
func projectArg(cmd *cobra.Command, e *engine.Engine, args []string) (*engine.Vault, error) {
	if len(args) == 0 {
		s, err := openSession(cmd.Context(), "")
		if err != nil {
			return nil, fmt.Errorf("%w (or name a project)", err)
		}
		// Through the same engine as the team.
		return e.OpenVault(cmd.Context(), s.Dev.ID)
	}
	o, err := e.OpenAll(cmd.Context())
	if err != nil {
		return nil, err
	}
	var found []*engine.Vault
	for _, v := range o.Projects() {
		if v.ProjectID == args[0] || path.Base(v.ProjectID) == args[0] {
			found = append(found, v)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("no project called %s on Portal for you", args[0])
	case 1:
		return found[0], nil
	}
	return nil, fmt.Errorf("%d projects are called %s: use the whole name, like %s", len(found), args[0], found[0].ProjectID)
}

func newTeamsGiveCommand() *cobra.Command {
	var role string
	var envs []string
	cmd := &cobra.Command{
		Use:   "give <team> [project]",
		Short: "Give a team a project, or change what it has of it",
		Long: `Give a team a project you run (its owner or an admin): the one you're in, or
the one you name. Everyone in the team gets it, and so does everyone who joins
later: from then on the team's admins decide who reads it.

  --role reader     they receive values and can't share edits (default: writer)
  --env staging     only development and the environments named. Without it,
                    every open environment, those added later included

Development is always included: it's the project's own key, and holds its list
of environments. Restricted environments are reached only if you name them.
Giving it again replaces what the team had.`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			return onTeam(cmd, args[0], func(e *engine.Engine, t *engine.Vault) error {
				v, err := projectArg(cmd, e, args[1:])
				if err != nil {
					return err
				}
				r, err := e.GiveTeam(cmd.Context(), t, v, engine.TeamAccess{Role: role, Limited: len(envs) > 0, Envs: envs})
				if err != nil {
					return err
				}
				for _, g := range v.GivenTo() {
					if g.ID == t.ID {
						fmt.Fprintf(out, "%s has %s as a %s. It reads %s.\n", g.Name, path.Base(v.ProjectID), g.Role, readsWhat(g.Reads, g.All))
					}
				}
				printTeamResult(out, r)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&role, "role", engine.RoleWriter, "writer (shares edits) or reader (only receives)")
	cmd.Flags().StringSliceVar(&envs, "env", nil, "limit it to development and these environments (\"development\" for that alone)")
	return cmd
}

func newTeamsTakeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "take <team> [project]",
		Short: "Take a project off a team",
		Long: `Take a project you run off a team: the one you're in, or the one you name.
Those who came through the team lose it, and it moves to a new key. Those who
are also in it by name, or through another team, stay.`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			v, err := projectArg(cmd, e, args[1:])
			if err != nil {
				return err
			}
			// Named from the project: its team may not be one we're in.
			var found []engine.GivenTeam
			for _, g := range v.GivenTo() {
				if strings.EqualFold(g.Name, args[0]) || g.ID == args[0] || len(args[0]) >= 6 && strings.HasPrefix(g.ID, args[0]) {
					found = append(found, g)
				}
			}
			if len(found) != 1 {
				return fmt.Errorf("%s isn't given to one team called %q (`portal team` there lists them)", path.Base(v.ProjectID), args[0])
			}
			r, err := e.TakeTeam(cmd.Context(), found[0].ID, v)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s no longer has %s.\n", found[0].Name, path.Base(v.ProjectID))
			printTeamResult(cmd.OutOrStdout(), r)
			return nil
		},
	}
}

func newTeamsLetInCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "let-in <person> [project]",
		Short: "Let someone back into a project they were taken out of by hand",
		Long: `Someone taken out of a project by hand (` + "`portal team remove`" + `) stays out while a
team of theirs has it. This gives them back what their teams give them.`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			v, err := projectArg(cmd, e, args[1:])
			if err != nil {
				return err
			}
			t, err := e.LetBackIn(cmd.Context(), v, args[0])
			if err != nil {
				return err
			}
			var names []string
			for _, x := range t.Teams {
				names = append(names, x.Name)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is back in %s through %s.\n", t.Name, path.Base(v.ProjectID), joinAnd(names))
			return nil
		},
	}
}

// --- in `portal team` -----------------------------------------------------------

// printTeamInvite shows an invite to a team before it's accepted.
func printTeamInvite(out io.Writer, i pairing.Invite, from string) {
	fmt.Fprintf(out, "\n  team      %s\n  from      %s\n", i.Team, from)
	for n, p := range i.Projects {
		what := ""
		if n == 0 {
			what = "gives"
		}
		reads := ""
		if len(p.Envs) > 0 {
			reads = " · " + readsWhat(p.Envs, false)
		}
		fmt.Fprintf(out, "  %-8s  %s · %s%s\n", what, p.Project, p.Role, reads)
	}
	if i.More > 0 {
		fmt.Fprintf(out, "            and %d more\n", i.More)
	}
	if len(i.Projects) == 0 {
		fmt.Fprintln(out, "  gives     no projects yet; you'll get those it's given")
	}
	fmt.Fprintln(out)
}

// throughNote says how someone came to a project, after their role.
func throughNote(th []engine.Through, account string) string {
	for _, t := range th {
		if t.Account != account || t.Out {
			continue
		}
		var names []string
		for _, x := range t.Teams {
			names = append(names, x.Name)
		}
		s := "through " + joinAnd(names)
		if t.Direct != "" {
			s += ", and by name"
		}
		return s
	}
	return ""
}

// printProjectTeams lists the teams a project is given to, and who is kept
// out of it.
func printProjectTeams(out io.Writer, v *engine.Vault) {
	if gs := v.GivenTo(); len(gs) > 0 {
		fmt.Fprintln(out, "\nTeams that have it:")
		tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
		for _, g := range gs {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", cmp.Or(g.Name, g.ID[:8]), g.Role, readsWhat(g.Reads, g.All))
		}
		_ = tw.Flush()
	}
	for _, t := range v.Through() {
		if t.Out {
			fmt.Fprintf(out, "\n%s is kept out: taken out by hand. `portal teams let-in %s` lets them back in.\n", t.Name, argOf(t.Name))
		}
	}
}
