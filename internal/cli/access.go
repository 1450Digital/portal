package cli

import (
	"bufio"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
)

func newAccessCommand() *cobra.Command {
	var name, envName string
	cmd := &cobra.Command{
		Use:   "access [add|remove <machine>] [settle all|<machine>...] [--env <environment>]",
		Short: "See or change which machines can read this project, and who settles its conflicts",
		Long: `List the machines that can read this project, or change them:

  portal access                  who can read it, sends, and settles conflicts
  portal access add vps          give a machine this project, history included
  portal access remove vps       take it away
  portal access settle laptop    only the laptop settles conflicts with its own value
  portal access settle all       every machine that sends does (the default)

A machine that may not settle can still take the shared value, or keep its
own on that machine only. Followers never settle. Only a machine that sends
can change any of this (` + "`portal device role`" + `).

A machine you remove keeps what it could already read, but sees nothing
written from now on: the project moves to a new key it doesn't get. Change
secrets it has seen where they come from.

Each environment has its own machines and rules: --env production changes
production's (by default, those of the environment this checkout has). A
restricted environment starts on the machine that made it only.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			s, err := openSession(ctx, name)
			if err != nil {
				return err
			}
			e := s.Engine()
			target, label := s.Shared, s.Project.Name()
			if envName != "" {
				if target, err = e.EnvVault(ctx, s.Dev, envName); err != nil {
					return err
				}
			}
			if target.IsEnvironment() || s.HasEnvs() {
				label += " (" + target.EnvName() + ")"
			}
			if len(args) == 0 {
				has, pol := target.Access(), target.Policy()
				tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
				for _, d := range e.Chain.Devices() {
					mark, role, note := "–", "", ""
					reads := slices.Contains(has, d.ID)
					if reads {
						mark = "✓"
					}
					switch {
					case engine.IsRecoveryKit(d):
						note = "recovery kit"
					case !reads:
					case pol.Follower(d.ID) || (d.ID == e.Device.ID() && e.Follows(target)):
						role = "follower"
					case pol.MaySettle(d.ID):
						role = "source · settles"
					default:
						role = "source"
					}
					if d.ID == e.Device.ID() {
						note = strings.TrimPrefix(note+" · this machine", " · ")
					}
					fmt.Fprintf(tw, "  %s %s\t%s\t%s\t%s\n", mark, d.Name, d.ID[:8], role, note)
				}
				fmt.Fprintf(out, "%s can be read by:\n", label)
				if err := tw.Flush(); err != nil {
					return err
				}
				if by, at := target.PolicySetBy(); by != "" {
					fmt.Fprintf(out, "Rules last set by %s, %s.\n", target.DeviceName(by), at.Local().Format("2 Jan 15:04"))
				}
				if n := len(target.IgnoredPolicy()); n > 0 {
					fmt.Fprintf(out, "Ignored %d change(s) a follower made to them without the right to.\n", n)
				}
				return nil
			}
			if args[0] == "settle" {
				var ids []string
				if !(len(args) == 2 && args[1] == "all") {
					if len(args) < 2 {
						return errors.New("say which machines settle conflicts, or `all`")
					}
					for _, a := range args[1:] {
						d, err := e.FindDevice(a)
						if err != nil {
							return err
						}
						ids = append(ids, d.ID)
					}
				}
				if err := e.SetSettlers(ctx, target, ids); err != nil {
					return err
				}
				if len(ids) == 0 {
					fmt.Fprintf(out, "✓ Every machine that sends can settle %s's conflicts.\n", label)
				} else {
					verb := "settle"
					if len(ids) == 1 {
						verb = "settles"
					}
					fmt.Fprintf(out, "✓ Only %s %s %s's conflicts with their own value.\n", strings.Join(args[1:], ", "), verb, label)
				}
				return nil
			}
			if len(args) != 2 || (args[0] != "add" && args[0] != "remove") {
				return errors.New("use `portal access add <machine>` or `portal access remove <machine>`")
			}
			d, err := e.FindDevice(args[1])
			if err != nil {
				return err
			}
			has := slices.Contains(target.Access(), d.ID)
			if args[0] == "add" {
				if has {
					fmt.Fprintf(out, "%s can already read %s.\n", d.Name, label)
					return nil
				}
				if err := e.GiveAccess(ctx, target, d); err != nil {
					return err
				}
				fmt.Fprintf(out, "✓ %s can now read %s, and its history.\n", d.Name, label)
				return nil
			}
			if !has {
				fmt.Fprintf(out, "%s can't read %s: nothing to remove.\n", d.Name, label)
				return nil
			}
			if err := e.RemoveAccess(ctx, target, d); err != nil {
				return err
			}
			fmt.Fprintf(out, "✓ %s no longer gets %s. It keeps what it could already read: change those secrets where they come from if that matters.\n", d.Name, label)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	cmd.Flags().StringVar(&envName, "env", "", "an environment of the project, not the one this checkout has")
	return cmd
}

func newNewProjectsCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "new-projects <machine> <on|off>",
		Short: "Choose whether a machine gets every new project",
		Long: `Choose whether a machine gets every project you put on Portal from now on.

Off suits a server or an agent box: it gets only the projects you give it
with ` + "`portal access add`" + `. Turning it off or on doesn't change the projects
it already has. A machine that is off can't turn itself back on.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			var on bool
			switch args[1] {
			case "on":
				on = true
			case "off":
			default:
				return fmt.Errorf("%q: use on or off", args[1])
			}
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			d, err := e.FindDevice(args[0])
			if err != nil {
				return err
			}
			if err := e.SetGetsNewProjects(cmd.Context(), d, on); err != nil {
				return err
			}
			if on {
				fmt.Fprintf(cmd.OutOrStdout(), "✓ %s gets every new project from now on.\n", d.Name)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "✓ %s gets only the projects you give it (`portal access add %s` in a project).\n", d.Name, d.Name)
			}
			return nil
		},
	}
}

func newDeleteCommand() *cobra.Command {
	var name string
	var yes bool
	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Delete this project from Portal, for every machine",
		Long: `Delete this checkout's project from Portal. No machine syncs it any more;
running ` + "`portal init`" + ` here later starts a new, empty project.

Files on disk stay as they are, on every machine. The encrypted history
stays on the relay, unreadable to it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			s, err := openSession(ctx, name)
			if err != nil {
				return err
			}
			files := s.Dev.Paths()
			if !yes && !confirm(out, bufio.NewReader(cmd.InOrStdin()),
				fmt.Sprintf("Delete %s from Portal for all your machines (%d %s: %s)?", s.Project.ID, len(files), plural(len(files), "file", "files"), strings.Join(files, ", "))) {
				return errors.New("nothing deleted")
			}
			if err := s.Engine().DeleteProject(ctx, s.Dev); err != nil {
				return err
			}
			fmt.Fprintf(out, "Deleted %s from Portal. Its files on disk stay where they are.\n", path.Base(s.Project.ID))
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	cmd.Flags().BoolVar(&yes, "yes", false, "don't ask for confirmation")
	return cmd
}

func newRoleCommand() *cobra.Command {
	var only string
	cmd := &cobra.Command{
		Use:   "role [machine] [source|follower]",
		Short: "Show or set which machines send their edits on their own",
		Long: `A source machine (a laptop) sends its edits to your other machines as soon
as you save. A follower (a VPS, an agent box) receives every change but
keeps its own edits until you run ` + "`portal push`" + ` there, and never stops
syncing because of a conflict.

  portal device role                  this machine's role in each project
  portal device role vps              the vps's
  portal device role vps follower     make the vps a follower in every project
  portal device role follower         make this machine one (any machine may)

The role is part of each project's rules, signed by the machine that set
it. Only a machine that sends can change them: a follower can't make itself
a source again, or change who reads a project. Projects a follower gets
later make it a follower too. Worktrees and clones the daemon fills in keep
their edits on any machine; ` + "`portal init`" + ` in one makes it send.`,
		Args: cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			e, err := loadEngine(ctx)
			if err != nil {
				return err
			}
			target, role := e.Device.Public(), ""
			isRole := func(s string) bool { return s == home.RoleSource || s == home.RoleFollower }
			switch {
			case len(args) == 1 && isRole(args[0]):
				role = args[0]
			case len(args) >= 1:
				if target, err = e.FindDevice(args[0]); err != nil {
					return err
				}
				if len(args) == 2 {
					if !isRole(args[1]) {
						return fmt.Errorf("a role is source or follower, not %q", args[1])
					}
					role = args[1]
				}
			}
			self := target.ID == e.Device.ID()
			if engine.IsRecoveryKit(target) {
				return errors.New("the recovery kit has no files: it neither sends nor follows")
			}
			if self && role == home.RoleSource && e.Config.InjectOnly() {
				return errors.New("this machine is inject-only: it has no files to send edits from")
			}
			all, err := e.ReadableVaults(ctx)
			if err != nil {
				return err
			}
			var vs []*engine.Vault
			for _, v := range all {
				if v.Kind == "" && !v.Deleted && slices.Contains(v.Access(), target.ID) && (only == "" || v.ProjectID == only || path.Base(v.ProjectID) == only) {
					vs = append(vs, v)
				}
			}
			if only != "" && len(vs) == 0 {
				return fmt.Errorf("%s doesn't read a project called %s", target.Name, only)
			}

			if role == "" {
				if self && e.Config.InjectOnly() {
					fmt.Fprintln(out, "This machine is inject-only: no files on disk, so nothing to send.")
					return nil
				}
				if len(vs) == 0 {
					fmt.Fprintf(out, "%s reads no projects yet.\n", target.Name)
					return nil
				}
				tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
				for _, v := range vs {
					r, note := home.RoleSource, ""
					if p := v.Policy(); p.Follower(target.ID) || (self && e.Follows(v)) {
						r = home.RoleFollower
					}
					if by, at := v.PolicySetBy(); by != "" {
						note = fmt.Sprintf("set by %s, %s", v.DeviceName(by), at.Local().Format("2 Jan 15:04"))
					} else if self && r == home.RoleFollower {
						note = "joined as a follower"
					}
					fmt.Fprintf(tw, "  %s\t%s\t%s\n", path.Base(v.ProjectID), r, note)
				}
				fmt.Fprintf(out, "%s in each project it reads:\n", target.Name)
				return tw.Flush()
			}

			follower := role == home.RoleFollower
			if self && !follower {
				// A follower never steps up by itself (SYNC-RULES §4.8).
				var where []string
				for _, v := range vs {
					if e.Follows(v) {
						where = append(where, path.Base(v.ProjectID))
					}
				}
				if len(where) > 0 {
					return fmt.Errorf("this machine follows in %s, and a follower can't make itself a source: run `portal device role %s source` on a machine that sends, or use the app there", strings.Join(where, ", "), target.Name)
				}
			}
			// Checked in every project first: a change made in some and
			// refused in others would leave the machine half one, half the
			// other (and this machine's default would follow where refused).
			var refused []string
			for _, v := range vs {
				if err := e.MaySetFollower(v, target.ID, follower); err != nil {
					refused = append(refused, fmt.Sprintf("  ✗ %s: %v", path.Base(v.ProjectID), err))
				}
			}
			if len(refused) > 0 {
				fmt.Fprintln(out, strings.Join(refused, "\n"))
				return fmt.Errorf("%s stays as it is in every project", target.Name)
			}
			failed := 0
			for _, v := range vs {
				if err := e.SetFollower(ctx, v, target.ID, follower); err != nil {
					fmt.Fprintf(out, "  ✗ %s: %v\n", path.Base(v.ProjectID), err)
					failed++
					continue
				}
				fmt.Fprintf(out, "  ✓ %s\n", path.Base(v.ProjectID))
			}
			if self && only == "" {
				// The default for projects whose rules never named it.
				h, err := home.Open()
				if err != nil {
					return err
				}
				cfg, err := h.LoadConfig()
				if err != nil {
					return err
				}
				cfg.Role = role
				if err := h.SaveConfig(cfg); err != nil {
					return err
				}
			}
			if failed > 0 {
				return fmt.Errorf("%s is not a %s in %d project(s)", target.Name, role, failed)
			}
			if follower {
				fmt.Fprintf(out, "%s is a follower: it receives every change and keeps its own edits until `portal push`.\n", target.Name)
			} else {
				fmt.Fprintf(out, "%s is a source: its edits go to your other machines as soon as they're saved.\n", target.Name)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&only, "project", "", "only this project")
	return cmd
}
