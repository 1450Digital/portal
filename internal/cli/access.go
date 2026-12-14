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
	var name string
	cmd := &cobra.Command{
		Use:   "access [add|remove <machine>]",
		Short: "See or change which machines can read this project",
		Long: `List the machines that can read this project, or change them:

  portal access                  who can read it
  portal access add vps          give a machine this project, history included
  portal access remove vps       take it away

A machine you remove keeps what it could already read, but sees nothing
written from now on: the project moves to a new key it doesn't get. Change
secrets it has seen where they come from.`,
		Args: cobra.RangeArgs(0, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			s, err := openSession(ctx, name)
			if err != nil {
				return err
			}
			e := s.Engine()
			if len(args) == 0 {
				has := s.Vault.Access()
				tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
				for _, d := range e.Chain.Devices() {
					mark, note := "–", ""
					if slices.Contains(has, d.ID) {
						mark = "✓"
					}
					switch {
					case d.ID == e.Device.ID():
						note = "this machine"
					case engine.IsRecoveryKit(d):
						note = "recovery kit"
					}
					fmt.Fprintf(tw, "  %s %s\t%s\t%s\n", mark, d.Name, d.ID[:8], note)
				}
				fmt.Fprintf(out, "%s can be read by:\n", s.Project.Name())
				return tw.Flush()
			}
			if len(args) != 2 || (args[0] != "add" && args[0] != "remove") {
				return errors.New("use `portal access add <machine>` or `portal access remove <machine>`")
			}
			d, err := e.FindDevice(args[1])
			if err != nil {
				return err
			}
			has := slices.Contains(s.Vault.Access(), d.ID)
			if args[0] == "add" {
				if has {
					fmt.Fprintf(out, "%s can already read %s.\n", d.Name, s.Project.Name())
					return nil
				}
				if err := e.GiveAccess(ctx, s.Vault, d); err != nil {
					return err
				}
				fmt.Fprintf(out, "✓ %s can now read %s, and its history.\n", d.Name, s.Project.Name())
				return nil
			}
			if !has {
				fmt.Fprintf(out, "%s can't read %s: nothing to remove.\n", d.Name, s.Project.Name())
				return nil
			}
			if err := e.RemoveAccess(ctx, s.Vault, d); err != nil {
				return err
			}
			fmt.Fprintf(out, "✓ %s no longer gets %s. It keeps what it could already read: change those secrets where they come from if that matters.\n", d.Name, s.Project.Name())
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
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
			files := s.Vault.Paths()
			if !yes && !confirm(out, bufio.NewReader(cmd.InOrStdin()),
				fmt.Sprintf("Delete %s from Portal for all your machines (%d %s: %s)?", s.Project.ID, len(files), plural(len(files), "file", "files"), strings.Join(files, ", "))) {
				return errors.New("nothing deleted")
			}
			if err := s.Engine().DeleteProject(ctx, s.Vault); err != nil {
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
	return &cobra.Command{
		Use:   "role [source|follower]",
		Short: "Show or set whether this machine sends its edits on its own",
		Long: `A source machine (a laptop) sends its edits to your other machines as soon
as you save. A follower (a VPS, an agent box) receives every change but
keeps its own edits until you run ` + "`portal push`" + ` there, and never stops
syncing because of a conflict.

  portal device role              this machine's role
  portal device role follower

Run it on the machine itself. Worktrees and clones the daemon fills in keep
their edits on any machine; ` + "`portal init`" + ` in one makes it send.`,
		Args:      cobra.MaximumNArgs(1),
		ValidArgs: []string{home.RoleSource, home.RoleFollower},
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			h, err := home.Open()
			if err != nil {
				return err
			}
			cfg, err := h.LoadConfig()
			if err != nil {
				return err
			}
			if len(args) == 1 {
				switch args[0] {
				case home.RoleSource, home.RoleFollower:
				default:
					return fmt.Errorf("a role is source or follower, not %q", args[0])
				}
				if args[0] == home.RoleSource && cfg.InjectOnly() {
					return errors.New("this machine is inject-only: it has no files to send edits from")
				}
				cfg.Role = args[0]
				if err := h.SaveConfig(cfg); err != nil {
					return err
				}
			}
			fmt.Fprintln(out, describeRole(cfg))
			return nil
		},
	}
}

func describeRole(cfg *home.Config) string {
	switch {
	case cfg.InjectOnly():
		return "This machine is inject-only: no files on disk, so nothing to send."
	case cfg.Follower():
		return "This machine is a follower: it receives every change and keeps its own edits until `portal push`."
	}
	return "This machine is a source: its edits go to your other machines as soon as they're saved."
}
