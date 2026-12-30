package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/relayclient"
)

// Environment variables the CLI reads. Secrets come from the environment,
// never flags, so they stay out of `ps` and shell history.
const (
	EnvRelay        = "PORTAL_RELAY"
	EnvRegistration = "PORTAL_REGISTRATION_TOKEN"
)

func newLoginCommand() *cobra.Command {
	var relayURL, account, name string
	var noWait, asJSON bool
	var wait time.Duration
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Connect this machine to Portal",
		Long: `Connect this machine to a relay.

The first machine creates your account:
  portal login --relay https://relay.example.com

Every other machine joins with a pairing code (see ` + "`portal join`" + `):
  portal join --relay https://relay.example.com

Without a code, a machine can join by device card instead:
  portal login --relay https://relay.example.com --account <id>

Accounts on a private relay need $` + EnvRegistration + `.`,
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

			// Already logged in (or pending): finish or show who we are.
			if cfg, err := h.LoadConfig(); err == nil && relayURL == "" && account == "" {
				if !cfg.Approved {
					return waitForApproval(cmd.Context(), out, h, cfg.Relay, cfg.AccountID, name, noWait, wait)
				}
				e, err := engine.Load(cmd.Context(), h)
				if err != nil {
					return err
				}
				printIdentity(out, e)
				return nil
			}
			if relayURL == "" {
				return fmt.Errorf("which relay? pass --relay <url> (or set $%s)", EnvRelay)
			}
			if account != "" {
				return waitForApproval(cmd.Context(), out, h, relayURL, account, name, noWait, wait)
			}
			token := os.Getenv(EnvRegistration)
			e, err := engine.CreateAccount(cmd.Context(), h, relayURL, name, token)
			var api *relayclient.APIError
			refused := errors.As(err, &api) && api.Status == http.StatusUnauthorized
			switch {
			case refused && asJSON && token == "":
				return errors.New("this relay needs a registration token to make an account: ask whoever runs it")
			case refused && asJSON:
				return errors.New("the relay refused that registration token: check it with whoever runs the relay")
			case refused && token == "":
				return fmt.Errorf("this relay needs a registration token to make an account. Ask whoever runs it, then:\n\n  %s=<token> portal login --relay %s\n\nAnother machine of an account you already have joins without one: portal join --relay %s", EnvRegistration, relayURL, relayURL)
			case refused:
				return fmt.Errorf("the relay refused that registration token (from $%s): check it with whoever runs the relay", EnvRegistration)
			case err != nil:
				return err
			}
			if asJSON {
				l := setupIdentity(e)
				if kit, err := e.NewRecoveryKit(cmd.Context()); err != nil {
					l.KitError = err.Error()
				} else {
					l.Kit = kit.String()
				}
				return l.print(out)
			}
			fmt.Fprintf(out, "Created your Portal account. This machine is %s.\n\n", e.Device.Public().Name)
			printIdentity(out, e)
			kit, err := e.NewRecoveryKit(cmd.Context())
			if err != nil {
				fmt.Fprintf(out, "\nWARNING: couldn't make your recovery kit (%v). Run `portal recovery-kit new` before you rely on this account.\n", err)
				return nil
			}
			printKit(out, kit)
			return nil
		},
	}
	cmd.Flags().StringVar(&relayURL, "relay", "", "relay URL (default $"+EnvRelay+")")
	cmd.Flags().StringVar(&account, "account", "", "join this existing account")
	cmd.Flags().StringVar(&name, "name", "", "name for this machine (default: hostname)")
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonUsage)
	cmd.MarkFlagsMutuallyExclusive("json", "account")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "print the device card and exit instead of waiting for approval")
	cmd.Flags().DurationVar(&wait, "wait", 10*time.Minute, "how long to wait for approval")
	return cmd
}

func printIdentity(out io.Writer, e *engine.Engine) {
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "machine\t%s\n", e.Device.Public().Name)
	fmt.Fprintf(tw, "account\t%s\n", e.Config.AccountID)
	fmt.Fprintf(tw, "relay\t%s\n", e.Config.Relay)
	n := 0
	for _, d := range e.Chain.Devices() {
		if !engine.IsRecoveryKit(d) {
			n++
		}
	}
	fmt.Fprintf(tw, "machines\t%d\n", n)
	if e.Config.InjectOnly() {
		fmt.Fprintf(tw, "mode\tinject-only\n")
	}
	tw.Flush()
	fmt.Fprintf(out, "\nAdd another machine: on it, run\n  portal join --relay %s\n", e.Config.Relay)
}

func waitForApproval(ctx context.Context, out io.Writer, h *home.Home, relayURL, account, name string, noWait bool, wait time.Duration) error {
	e, card, err := engine.Join(ctx, h, relayURL, account, name)
	if err != nil {
		return err
	}
	if e != nil {
		fmt.Fprintf(out, "This machine (%s) is approved.\n\n", e.Device.Public().Name)
		printIdentity(out, e)
		return nil
	}
	fmt.Fprintf(out, "This machine needs approval. On a machine that's already logged in, run:\n\n  portal device add %s\n\n", card)
	if noWait {
		fmt.Fprintln(out, "Then run `portal login` here again to finish.")
		return nil
	}
	fmt.Fprintln(out, "Waiting for approval… (Ctrl-C to stop; run `portal login` later to finish)")
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return errors.New("still not approved; run `portal login` again once it is")
		case <-tick.C:
			e, err := engine.Load(ctx, h)
			if errors.Is(err, engine.ErrPending) {
				continue
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "\nApproved. This machine (%s) is on your account.\n", e.Device.Public().Name)
			return nil
		}
	}
}

func newDeviceCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "device", Short: "Manage the machines on your account"}
	cmd.AddCommand(&cobra.Command{
		Use:   "add <card>",
		Short: "Approve a machine from its device card",
		Long: `Approve a machine. Its card is printed by ` + "`portal login --account …`" + ` on that machine.
Only approve cards you copied from the machine yourself: an approved
machine can read every project's secrets.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			d, n, err := e.AddDevice(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Approved %s (%s). It can now read %d %s.\n", d.Name, d.ID[:8], n, plural(n, "project", "projects"))
			return nil
		},
	}, &cobra.Command{
		Use:   "ls",
		Short: "List the machines on your account",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			news, err := e.GetsNewProjects(cmd.Context())
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintf(tw, "MACHINE\tID\tNEW PROJECTS\t\n")
			for _, d := range e.Chain.Devices() {
				note, gets := "", "only those given"
				switch {
				case d.ID == e.Device.ID():
					note = "this machine"
				case engine.IsRecoveryKit(d):
					note = "paper key, kept offline"
				}
				if news[d.ID] {
					gets = "all"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", d.Name, d.ID[:8], gets, note)
			}
			for _, d := range e.Chain.Revoked() {
				fmt.Fprintf(tw, "%s\t%s\t\t%s\n", d.Name, d.ID[:8], "removed")
			}
			return tw.Flush()
		},
	}, newNewProjectsCommand(), newRoleCommand(), newRevokeCommand())
	return cmd
}

func newRevokeCommand() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "revoke <name|id>",
		Short: "Remove a machine from your account (lost, sold, or compromised)",
		Long: `Remove a machine. The relay stops serving it, and every project moves to a
new key it doesn't have, so nothing written from now on reaches it.

It has already seen the secrets it could read. Portal lists them afterwards:
change those at their source (the Stripe dashboard, your database, …).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			d, err := e.FindDevice(args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if !yes && !confirm(out, bufio.NewReader(cmd.InOrStdin()), fmt.Sprintf("Remove %s (%s) from your account?", d.Name, d.ID[:8])) {
				return errors.New("nothing removed")
			}
			res, err := e.RevokeDevice(cmd.Context(), d.ID)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Removed %s. %d %s moved to a new key.\n", d.Name, len(res.Rotated), plural(len(res.Rotated), "project", "projects"))
			if engine.IsRecoveryKit(d) {
				fmt.Fprintln(out, "This account has no recovery kit now: make one with `portal recovery-kit new`.")
			}
			if len(res.Exposed) > 0 {
				fmt.Fprintf(out, "\n%s could read these. Change them where they come from:\n", d.Name)
				var names []string
				for p := range res.Exposed {
					names = append(names, p)
				}
				sort.Strings(names)
				for _, p := range names {
					fmt.Fprintf(out, "  %s  %s\n", p, strings.Join(res.Exposed[p], " "))
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "don't ask for confirmation")
	return cmd
}

func loadEngine(ctx context.Context) (*engine.Engine, error) {
	h, err := home.Open()
	if err != nil {
		return nil, err
	}
	e, err := engine.Load(ctx, h)
	if errors.Is(err, engine.ErrPending) {
		return nil, errors.New("this machine is waiting for approval: run `portal login` to see its device card")
	}
	return e, err
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
