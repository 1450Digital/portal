package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
)

func newJoinCommand() *cobra.Command {
	var relayURL, name string
	var injectOnly, follower, source, asJSON bool
	var wait time.Duration
	cmd := &cobra.Command{
		Use:   "join",
		Short: "Add this machine to your account with a pairing code",
		Long: `Add this machine to your account. It shows a code like 7-guitar-ocean;
type it on a machine that's already logged in with ` + "`portal approve`" + `.

  portal join --relay https://relay.example.com
  portal join --relay https://relay.example.com --inject-only   # agent boxes

An inject-only machine never writes secrets to disk: ` + "`portal run`" + ` decrypts
them into the command's environment, and ` + "`pull`" + ` is refused.

A --follower machine (a VPS, an agent box) receives every change but keeps
its own edits until you run ` + "`portal push`" + ` there. The install script joins
as a follower unless you pass --source.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			h, err := home.Open()
			if err != nil {
				return err
			}
			if relayURL == "" {
				relayURL = os.Getenv(EnvRelay)
			}
			if relayURL == "" {
				return fmt.Errorf("which relay? pass --relay <url> (or set $%s)", EnvRelay)
			}
			if follower && source {
				return errors.New("a machine is either --follower or --source")
			}
			mode := engine.ModeFiles
			if injectOnly {
				mode = engine.ModeInject
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), wait)
			defer cancel()
			e, reply, err := engine.PairJoin(ctx, h, engine.JoinOptions{
				Relay: relayURL, Name: name, Mode: mode,
				ShowCode: func(code string) {
					if asJSON {
						setupLine{Code: code}.print(out)
						return
					}
					fmt.Fprintf(out, "On a machine that's already logged in, run:\n\n  portal approve %s\n\nWaiting… (Ctrl-C to cancel)\n", code)
				},
			})
			if err != nil {
				return err
			}
			if follower {
				e.Config.Role = home.RoleFollower
				if err := h.SaveConfig(e.Config); err != nil {
					return err
				}
			}
			if asJSON {
				l := setupIdentity(e)
				l.Approver, l.Projects = reply.Approver, &reply.Projects
				return l.print(out)
			}
			fmt.Fprintf(out, "\n✓ Approved by %s. This machine (%s) can read %d %s.\n",
				reply.Approver, e.Device.Public().Name, reply.Projects, plural(reply.Projects, "project", "projects"))
			if follower {
				fmt.Fprintln(out, "It's a follower: it receives every change and keeps its own edits until `portal push`.")
			}
			if e.Config.InjectOnly() {
				fmt.Fprintln(out, "\nInject-only: in a checkout, run `portal run -- <command>`.")
			} else {
				fmt.Fprintln(out, "\nIn a checkout, run `portal pull` (or `portal run -- <command>`).")
			}
			fmt.Fprintln(out, "To keep this machine in sync from now on: portal daemon install")
			return nil
		},
	}
	cmd.Flags().StringVar(&relayURL, "relay", "", "relay URL (default $"+EnvRelay+")")
	cmd.Flags().StringVar(&name, "name", "", "name for this machine (default: hostname)")
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonUsage)
	cmd.Flags().BoolVar(&injectOnly, "inject-only", false, "never write secrets to this machine's disk")
	cmd.Flags().BoolVar(&follower, "follower", false, "receive changes, and keep this machine's edits until `portal push`")
	cmd.Flags().BoolVar(&source, "source", false, "send this machine's edits on their own (the default)")
	cmd.Flags().DurationVar(&wait, "wait", 10*time.Minute, "how long to wait for approval")
	return cmd
}

func newApproveCommand() *cobra.Command {
	var yes bool
	var only []string
	cmd := &cobra.Command{
		Use:   "approve <code>",
		Short: "Approve a machine that is running `portal join`",
		Long: `Approve a machine by the code it shows (like 7-guitar-ocean).

You'll see the machine's name, OS and mode before anything is shared.
An approved machine can read every project's secrets, and gets every new
project. With --only, it gets just the projects you name (by repo, like
acme/api, or its full name), and none of the new ones.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			var vaults []string
			question := "Give it access to every project?"
			if len(only) > 0 {
				if vaults, err = projectVaults(cmd.Context(), e, only); err != nil {
					return err
				}
				question = fmt.Sprintf("Give it access to %s only?", strings.Join(only, ", "))
			}
			in := bufio.NewReader(cmd.InOrStdin())
			d, n, err := e.ApprovePairingWith(cmd.Context(), strings.Join(args, "-"), func(r engine.JoinRequest) engine.Decision {
				mode := "files"
				if r.Mode == engine.ModeInject {
					mode = "inject-only"
				}
				fmt.Fprintf(out, "\n  machine   %s\n  system    %s/%s, host %s\n  mode      %s\n  address   %s (as the relay reports it)\n\n",
					r.Device.Name, r.OS, r.Arch, r.Hostname, mode, r.PeerIP)
				return engine.Decision{Approve: yes || confirm(out, in, question), Vaults: vaults}
			})
			if errors.Is(err, engine.ErrDeclined) {
				fmt.Fprintln(out, "Declined. Nothing was shared.")
				return nil
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "✓ Approved %s (%s). It can now read %d %s.\n", d.Name, d.ID[:8], n, plural(n, "project", "projects"))
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "approve without asking (the code still has to match)")
	cmd.Flags().StringArrayVar(&only, "only", nil, "give it just this project (repeatable)")
	return cmd
}

// projectVaults finds the vault of each named project: its full name
// (github.com/acme/api), or the end of it (acme/api, api) if that is unique.
func projectVaults(ctx context.Context, e *engine.Engine, names []string) ([]string, error) {
	vs, err := e.ReadableVaults(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range names {
		var found []*engine.Vault
		for _, v := range vs {
			if v.ProjectID == n || strings.HasSuffix(v.ProjectID, "/"+strings.Trim(n, "/")) {
				found = append(found, v)
			}
		}
		switch len(found) {
		case 0:
			return nil, fmt.Errorf("no project %q on Portal that this machine can read", n)
		case 1:
			out = append(out, found[0].ID)
		default:
			return nil, fmt.Errorf("%q could be %s or %s: give more of the name", n, found[0].ProjectID, found[1].ProjectID)
		}
	}
	return out, nil
}

// confirm asks a yes/no question; anything but y/yes (including EOF) is no.
func confirm(out io.Writer, in *bufio.Reader, q string) bool {
	fmt.Fprintf(out, "%s [y/N] ", q)
	line, _ := in.ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}
