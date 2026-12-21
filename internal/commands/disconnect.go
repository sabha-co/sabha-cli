package commands

import (
	"errors"
	"fmt"

	"github.com/basecamp/cli/output"
	"github.com/spf13/cobra"

	"github.com/sabha-co/sabha-cli/internal/config"
	"github.com/sabha-co/sabha-cli/internal/credential"
)

type disconnectCommand struct {
	cmd *cobra.Command
	env *Env
}

func newDisconnectCommand(env *Env) *disconnectCommand {
	disconnect := &disconnectCommand{env: env}
	disconnect.cmd = &cobra.Command{
		Use:   "disconnect [workspace-url]",
		Short: "Forget a workspace on this computer",
		Long: `Deletes the workspace's credential and settings from this computer, and
stops the background service if it runs for that workspace. Disconnect the
computer in Sabha too, so it no longer shows there.`,
		Args: cobra.MaximumNArgs(1),
		RunE: disconnect.run,
	}
	return disconnect
}

func (c *disconnectCommand) run(cmd *cobra.Command, args []string) error {
	settings, err := config.Load(c.env.ConfigDir)
	if err != nil {
		return unexpected(err)
	}

	var workspace config.Workspace
	if len(args) == 1 {
		url, err := config.NormalizeURL(args[0])
		if err != nil {
			return output.ErrUsage(err.Error())
		}
		found, ok := settings.Find(url)
		if !ok {
			return output.ErrNotFoundHint("workspace", url, "sabha status lists the workspaces this computer is paired with.")
		}
		workspace = found
	} else if workspace, err = settings.Only(); errors.Is(err, config.ErrNotPaired) {
		return &output.Error{Code: output.CodeNotFound, Message: "This computer isn't paired with a workspace."}
	} else if err != nil {
		return output.ErrUsage(err.Error())
	}

	if c.env.Service.Serves(workspace.URL) {
		if _, err := c.env.Service.Remove(cmd.Context()); err != nil {
			return unexpected(err)
		}
	}
	if err := credential.Open(c.env.ConfigDir).Delete(workspace.URL); err != nil {
		return unexpected(err)
	}
	settings.Remove(workspace.URL)
	if err := settings.Save(); err != nil {
		return unexpected(err)
	}

	page := fmt.Sprintf("%s/users/me/connections/devices/%d", workspace.URL, workspace.DeviceID)
	return c.env.ok(map[string]any{"workspace": workspace.URL, "device_page": page},
		"Forgot "+workspace.URL,
		"This computer has forgotten "+workspace.URL+".",
		"To remove it from Sabha too, open "+page+" and choose Disconnect.")
}
