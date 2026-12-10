// Package cli wires the portal command tree. The same binary is the CLI,
// the background daemon (`portal daemon`) and the self-hostable relay
// (`portal relay`); see docs/ARCHITECTURE.md.
package cli

import (
	"fmt"

	"github.com/mohamed-aalabou/portal/internal/version"
	"github.com/spf13/cobra"
)

// NewRootCommand builds the `portal` command and all its subcommands.
func NewRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "portal",
		Short:         "Your dev environment, on every machine.",
		Long:          "Portal keeps env files, secrets and agent config in sync across every machine your agents run on, end-to-end encrypted.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       version.Version,
	}
	root.SetVersionTemplate(version.String() + "\n")

	root.AddCommand(
		newVersionCommand(),
		newLoginCommand(),
		newJoinCommand(),
		newApproveCommand(),
		newInitCommand(),
		newAddCommand(),
		newStatusCommand(),
		newPullCommand(),
		newPushCommand(),
		newResolveCommand(),
		newRunCommand(),
		newDeviceCommand(),
		notYet("daemon", "Run the background sync service", "M5"),
		newRelayCommand(),
	)
	return root
}

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the portal version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), version.String())
			return err
		},
	}
}

// notYet registers a command that exists in the plan but is not built yet,
// so the command tree matches the architecture from day one.
func notYet(use, short, milestone string) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short + " (coming in " + milestone + ")",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			return fmt.Errorf("portal %s is not implemented yet (planned for %s)", use, milestone)
		},
	}
}
