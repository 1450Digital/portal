package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
)

// EnvRecoveryKey supplies the recovery key to `portal recover` without a
// prompt (for scripts). Never a flag: flags end up in shell history.
const EnvRecoveryKey = "PORTAL_RECOVERY_KEY"

func printKit(out io.Writer, kit *engine.RecoveryKit) {
	line := strings.Repeat("─", 72)
	fmt.Fprintf(out, "\n%s\n%s%s\n", line, kit, line)
	fmt.Fprintln(out, "This is shown once. Save it now: Portal keeps no copy.")
}

func newRecoveryKitCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "recovery-kit",
		Short: "Manage the paper key that gets your projects back if every machine is lost",
	}
	var asJSON bool
	newKit := &cobra.Command{
		Use:   "new",
		Short: "Make a new recovery kit and retire the old one",
		Long: `Make a new recovery kit. The old one stops working, and every project
moves to a new key (the old paper may be anywhere).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			kit, err := e.NewRecoveryKit(cmd.Context())
			if kit != nil && asJSON {
				l := setupIdentity(e)
				l.Kit = kit.String()
				if perr := l.print(cmd.OutOrStdout()); perr != nil {
					return perr
				}
			} else if kit != nil {
				printKit(cmd.OutOrStdout(), kit)
			}
			return err
		},
	}
	newKit.Flags().BoolVar(&asJSON, "json", false, jsonUsage)
	cmd.AddCommand(newKit, &cobra.Command{
		Use:   "status",
		Short: "Show whether this account has a recovery kit",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			for _, d := range e.Chain.Devices() {
				if engine.IsRecoveryKit(d) {
					fmt.Fprintf(cmd.OutOrStdout(), "This account has a recovery kit (%s). Lost it? `portal recovery-kit new` replaces it.\n", d.ID[:8])
					return nil
				}
			}
			fmt.Fprintln(cmd.OutOrStdout(), "This account has no recovery kit. Make one: portal recovery-kit new")
			return nil
		},
	})
	return cmd
}

func newRecoverCommand() *cobra.Command {
	var relayURL, account, name string
	cmd := &cobra.Command{
		Use:   "recover",
		Short: "Get your projects back on this machine with your recovery kit",
		Long: `Use your recovery kit when no machine on the account is left to approve
this one. The kit approves this machine and hands it every project.

You'll be asked for the account id and the key on the kit (or set $` + EnvRecoveryKey + `).
Then remove the machines you lost (portal device revoke <name>) and make a
new kit (portal recovery-kit new).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			in := bufio.NewReader(cmd.InOrStdin())
			h, err := home.Open()
			if err != nil {
				return err
			}
			if relayURL == "" {
				relayURL = os.Getenv(EnvRelay)
			}
			if relayURL == "" {
				return fmt.Errorf("which relay? pass --relay <url> as printed on the kit")
			}
			ask := func(q string) string {
				fmt.Fprint(out, q)
				line, _ := in.ReadString('\n')
				return strings.TrimSpace(line)
			}
			if account == "" {
				account = ask("Account (from the kit): ")
			}
			key := os.Getenv(EnvRecoveryKey)
			if key == "" {
				key = ask("Recovery key: ")
			}
			if account == "" || key == "" {
				return errors.New("need both the account and the key from the kit")
			}
			e, n, err := engine.Recover(cmd.Context(), h, relayURL, account, key, name)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "\n✓ Recovered. This machine (%s) can read %d %s.\n\n", e.Device.Public().Name, n, plural(n, "project", "projects"))
			var lost []string
			for _, d := range e.Chain.Devices() {
				if d.ID != e.Device.ID() && !engine.IsRecoveryKit(d) {
					lost = append(lost, d.Name)
				}
			}
			if len(lost) > 0 {
				fmt.Fprintln(out, "Remove the machines you no longer have:")
				for _, l := range lost {
					fmt.Fprintf(out, "  portal device revoke %s\n", l)
				}
				fmt.Fprintln(out)
			}
			fmt.Fprintln(out, "Then replace the kit you just used: portal recovery-kit new")
			return nil
		},
	}
	cmd.Flags().StringVar(&relayURL, "relay", "", "relay URL, as printed on the kit (default $"+EnvRelay+")")
	cmd.Flags().StringVar(&account, "account", "", "account id, as printed on the kit")
	cmd.Flags().StringVar(&name, "name", "", "name for this machine (default: hostname)")
	return cmd
}
