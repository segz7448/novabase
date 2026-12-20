package cmd

import (
	"errors"

	"github.com/segz7448/novabase/core"
	"github.com/spf13/cobra"
)

// ErrSelfUpdateDisabled is returned when the legacy update command is invoked.
var ErrSelfUpdateDisabled = errors.New("automatic updates are disabled until NovaBase has a signed release channel; back up your data and use a verified release from https://github.com/segz7448/novabase/releases")

// NewDisabledUpdateCommand keeps the old command name without accessing the network,
// initializing the database, prompting, or writing an executable or backup.
func NewDisabledUpdateCommand() *cobra.Command {
	command := &cobra.Command{
		Use:          "update",
		Short:        "Automatic updates are disabled",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Annotations:  map[string]string{core.SkipBootstrapAnnotation: "true"},
		RunE: func(command *cobra.Command, args []string) error {
			return ErrSelfUpdateDisabled
		},
	}
	command.Flags().Bool("backup", true, "Legacy option; no backup is created by this disabled command")
	return command
}
