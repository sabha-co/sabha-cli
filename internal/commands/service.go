package commands

import (
	"errors"

	"github.com/basecamp/cli/output"
	"github.com/spf13/cobra"

	"github.com/sabha-co/sabha-cli/internal/service"
)

type serviceCommand struct {
	cmd *cobra.Command
}

func newServiceCommand(env *Env) *serviceCommand {
	group := &serviceCommand{}
	group.cmd = &cobra.Command{
		Use:   "service",
		Short: "Check or remove the background service",
	}

	group.cmd.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show whether the background service is installed and running",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			status, err := env.Service.Status(cmd.Context())
			if errors.Is(err, service.ErrUnsupported) {
				return &output.Error{Code: output.CodeUsage, Message: err.Error()}
			} else if err != nil {
				return unexpected(err)
			}
			line := serviceLine(status)
			return env.ok(status, line, line)
		},
	})

	group.cmd.AddCommand(&cobra.Command{
		Use:   "remove",
		Short: "Stop the background service and delete its unit",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			removed, err := env.Service.Remove(cmd.Context())
			if errors.Is(err, service.ErrUnsupported) {
				return &output.Error{Code: output.CodeUsage, Message: err.Error()}
			} else if err != nil {
				return unexpected(err)
			}
			line := "Removed the background service."
			if !removed {
				line = "There was no background service to remove."
			}
			return env.ok(map[string]any{"removed": removed}, line, line)
		},
	})

	return group
}
