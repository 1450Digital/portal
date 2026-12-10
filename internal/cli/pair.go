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

	"github.com/mohamed-aalabou/portal/internal/engine"
	"github.com/mohamed-aalabou/portal/internal/home"
)

func newJoinCommand() *cobra.Command {
	var relayURL, name string
	var injectOnly bool
	var wait time.Duration
	cmd := &cobra.Command{
		Use:   "join",
		Short: "Add this machine to your account with a pairing code",
		Long: `Add this machine to your account. It shows a code like 7-guitar-ocean;
type it on a machine that's already logged in with ` + "`portal approve`" + `.

  portal join --relay https://relay.example.com
  portal join --relay https://relay.example.com --inject-only   # agent boxes

An inject-only machine never writes secrets to disk: ` + "`portal run`" + ` decrypts
them into the command's environment, and ` + "`pull`" + ` is refused.`,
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
			mode := engine.ModeFiles
			if injectOnly {
				mode = engine.ModeInject
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), wait)
			defer cancel()
			e, reply, err := engine.PairJoin(ctx, h, engine.JoinOptions{
				Relay: relayURL, Name: name, Mode: mode,
				ShowCode: func(code string) {
					fmt.Fprintf(out, "On a machine that's already logged in, run:\n\n  portal approve %s\n\nWaiting… (Ctrl-C to cancel)\n", code)
				},
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "\n✓ Approved by %s. This machine (%s) can read %d %s.\n",
				reply.Approver, e.Device.Public().Name, reply.Projects, plural(reply.Projects, "project", "projects"))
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
	cmd.Flags().BoolVar(&injectOnly, "inject-only", false, "never write secrets to this machine's disk")
	cmd.Flags().DurationVar(&wait, "wait", 10*time.Minute, "how long to wait for approval")
	return cmd
}

func newApproveCommand() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "approve <code>",
		Short: "Approve a machine that is running `portal join`",
		Long: `Approve a machine by the code it shows (like 7-guitar-ocean).

You'll see the machine's name, OS and mode before anything is shared.
An approved machine can read every project's secrets.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			in := bufio.NewReader(cmd.InOrStdin())
			d, n, err := e.ApprovePairing(cmd.Context(), strings.Join(args, "-"), func(r engine.JoinRequest) bool {
				mode := "files"
				if r.Mode == engine.ModeInject {
					mode = "inject-only"
				}
				fmt.Fprintf(out, "\n  machine   %s\n  system    %s/%s, host %s\n  mode      %s\n  address   %s (as the relay reports it)\n\n",
					r.Device.Name, r.OS, r.Arch, r.Hostname, mode, r.PeerIP)
				if yes {
					return true
				}
				return confirm(out, in, "Give it access to every project?")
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
	return cmd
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
