// Package cli wires the portal command tree. The same binary is the CLI,
// the background daemon (`portal daemon`) and the self-hostable relay
// (`portal relay`); see docs/ARCHITECTURE.md.
package cli

import (
	"fmt"

	"github.com/1450digital/portal/internal/version"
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
		newRecoverCommand(),
		newDoctorCommand(),
		newUpdateCommand(),
		newRecoveryKitCommand(),
		newVersionCommand(),
		newLoginCommand(),
		newJoinCommand(),
		newApproveCommand(),
		newInitCommand(),
		newMoveCommand(),
		newAccessCommand(),
		newDeleteCommand(),
		newAddCommand(),
		newStatusCommand(),
		newPullCommand(),
		newPushCommand(),
		newShareCommand(),
		newTeamCommand(),
		newTeamsCommand(),
		newResolveCommand(),
		newKeepCommand(),
		newEnvCommand(),
		newUnkeepCommand(),
		newUndoCommand(),
		newLogCommand(),
		newRunCommand(),
		newGetCommand(),
		newSessionCommand(),
		newMCPCommand(),
		newDeviceCommand(),
		newDaemonCommand(),
		newHookCommand(),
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
