package commands

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sabha-co/sabha-cli/internal/config"
	"github.com/sabha-co/sabha-cli/internal/credential"
	"github.com/sabha-co/sabha-cli/internal/runtimes"
	"github.com/sabha-co/sabha-cli/internal/service"
	"github.com/sabha-co/sabha-cli/internal/version"
)

type statusCommand struct {
	cmd *cobra.Command
	env *Env
}

type workspaceStatus struct {
	URL        string   `json:"url"`
	DeviceID   int64    `json:"device_id"`
	DeviceName string   `json:"device_name"`
	Folders    []string `json:"folders"`
	Credential bool     `json:"credential_saved"`
}

type runtimeStatus struct {
	Name      string `json:"name"`
	Version   string `json:"version,omitempty"`
	Installed bool   `json:"installed"`
	SignedIn  bool   `json:"signed_in"`
}

func newStatusCommand(env *Env) *statusCommand {
	status := &statusCommand{env: env}
	status.cmd = &cobra.Command{
		Use:   "status",
		Short: "Show the workspaces, runtimes and service on this computer",
		Args:  cobra.NoArgs,
		RunE:  status.run,
	}
	return status
}

func (c *statusCommand) run(cmd *cobra.Command, _ []string) error {
	settings, err := config.Load(c.env.ConfigDir)
	if err != nil {
		return unexpected(err)
	}
	store := credential.Open(c.env.ConfigDir)

	workspaces := []workspaceStatus{}
	for _, workspace := range settings.Workspaces {
		_, loadErr := store.Load(workspace.URL)
		workspaces = append(workspaces, workspaceStatus{URL: workspace.URL, DeviceID: workspace.DeviceID, DeviceName: workspace.DeviceName, Folders: workspace.Folders, Credential: loadErr == nil})
	}

	found := c.env.Detector.Detect(cmd.Context())
	runtimeStatuses := make([]runtimeStatus, 0, len(found))
	for _, runtime := range found {
		runtimeStatuses = append(runtimeStatuses, runtimeStatus{Name: runtime.Name, Version: runtime.Version, Installed: runtime.Installed, SignedIn: runtime.SignedIn})
	}

	serviceStatus, err := c.env.Service.Status(cmd.Context())
	if err != nil {
		serviceStatus = service.Status{}
	}

	lines := []string{"sabha " + version.Version}
	if len(workspaces) == 0 {
		lines = append(lines, "Not paired with a workspace. Run sabha up <workspace-url> in a repository.")
	}
	for _, workspace := range workspaces {
		line := fmt.Sprintf("%s → %s, serving %s", workspace.DeviceName, workspace.URL, strings.Join(workspace.Folders, ", "))
		if !workspace.Credential {
			line += " (credential missing: run sabha up " + workspace.URL + ")"
		}
		lines = append(lines, line)
	}
	for _, runtime := range found {
		lines = append(lines, runtimeLine(runtime))
	}
	lines = append(lines, serviceLine(serviceStatus))

	data := map[string]any{"version": version.Version, "workspaces": workspaces, "runtimes": runtimeStatuses, "service": serviceStatus}
	return c.env.ok(data, fmt.Sprintf("%d workspace(s) paired", len(workspaces)), lines...)
}

func runtimeLine(runtime runtimes.Runtime) string {
	name := runtimes.DisplayName(runtime.Name)
	switch {
	case !runtime.Installed:
		return name + ": not installed"
	case !runtime.SignedIn:
		return fmt.Sprintf("%s %s: signed out", name, runtime.Version)
	default:
		return fmt.Sprintf("%s %s: signed in", name, runtime.Version)
	}
}

func serviceLine(status service.Status) string {
	switch {
	case !status.Installed:
		return "Background service: not installed (sabha up --install-service)"
	case status.Running:
		return "Background service: running"
	default:
		return "Background service: installed, not running"
	}
}
