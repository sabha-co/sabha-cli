package commands

import (
	"errors"
	"net"
	"strconv"

	"github.com/basecamp/cli/output"
	"github.com/spf13/cobra"

	"github.com/sabha-co/sabha-cli/internal/upgrade"
	"github.com/sabha-co/sabha-cli/internal/version"
)

type upgradeCommand struct {
	cmd   *cobra.Command
	env   *Env
	check bool
}

func newUpgradeCommand(env *Env) *upgradeCommand {
	c := &upgradeCommand{env: env}
	c.cmd = &cobra.Command{
		Use:   "upgrade",
		Short: "Update sabha to its latest release",
		Long: `Update sabha to its latest release, in place. The download is checked
against the release's checksums first, and nothing changes if it doesn't match.
A running background service is restarted onto the new version.`,
		Args: cobra.NoArgs,
		RunE: c.run,
	}
	c.cmd.Flags().BoolVar(&c.check, "check", false, "Only say whether a newer release is out")
	return c
}

func (c *upgradeCommand) run(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	executable, err := c.env.Executable()
	if err != nil {
		return unexpected(err)
	}

	latest, err := c.env.Upgrade.Latest(ctx)
	if err != nil {
		return c.failed(err)
	}
	result := map[string]any{"version": version.Version, "latest": latest, "upgraded": false}
	if !upgrade.Newer(latest, version.Version) {
		line := "sabha " + version.Version + " is the latest release."
		return c.env.ok(result, line, line)
	}
	if c.check {
		line := "sabha " + latest + " is out; you have " + version.Version + ". Run sabha upgrade to update."
		return c.env.ok(result, line, line)
	}
	if manager := upgrade.Managed(executable); manager != "" {
		return &output.Error{Code: output.CodeUsage, Message: "sabha " + latest + " is out, and this sabha was installed with " + manager + ".",
			Hint: hintFor(manager)}
	}

	c.env.say("Downloading sabha %s…", latest)
	binary, err := c.env.Upgrade.Fetch(ctx, latest)
	if err != nil {
		return c.failed(err)
	}
	if err := upgrade.Replace(executable, binary); err != nil {
		return &output.Error{Code: output.CodeForbidden, Message: "Couldn't replace " + executable + ": " + err.Error(),
			Hint: "Run the install script again, or move sabha to a folder you can write to.", Cause: err}
	}
	result["upgraded"] = true

	lines := []string{"Upgraded sabha " + version.Version + " to " + latest + "."}
	if status, err := c.env.Service.Status(ctx); err == nil && status.Running {
		if err := c.env.Service.Restart(ctx); err != nil {
			lines = append(lines, "Restart the background service yourself: "+err.Error())
		} else {
			lines = append(lines, "Restarted the background service.")
		}
	}

	return c.env.ok(result, lines[0], lines...)
}

func (c *upgradeCommand) failed(err error) *output.Error {
	var status *upgrade.StatusError
	var network net.Error
	switch {
	case errors.Is(err, upgrade.ErrChecksum):
		return &output.Error{Code: output.CodeAPI, Message: "The download didn't match its release's checksum, so nothing was changed.",
			Hint: "Try again later; if it keeps happening, tell the Sabha team.", Cause: err}
	case errors.As(err, &status):
		return &output.Error{Code: output.CodeAPI, Message: "GitHub didn't hand over sabha's latest release (HTTP " + strconv.Itoa(status.Status) + ").",
			Hint: "Try again in a few minutes.", Retryable: true, Cause: err}
	case errors.As(err, &network):
		return &output.Error{Code: output.CodeNetwork, Message: "Couldn't reach GitHub for sabha's latest release.", Retryable: true, Cause: err}
	}
	return &output.Error{Code: output.CodeAPI, Message: err.Error(), Cause: err}
}

func hintFor(manager string) string {
	if manager == "Homebrew" {
		return "Run brew upgrade --cask sabha."
	}
	return "Update the sabha package with " + manager + "."
}
