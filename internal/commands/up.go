package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/basecamp/cli/output"
	"github.com/spf13/cobra"

	"github.com/sabha-co/sabha-cli/internal/cable"
	"github.com/sabha-co/sabha-cli/internal/config"
	"github.com/sabha-co/sabha-cli/internal/credential"
	"github.com/sabha-co/sabha-cli/internal/pairing"
	"github.com/sabha-co/sabha-cli/internal/runtimes"
	"github.com/sabha-co/sabha-cli/internal/service"
	"github.com/sabha-co/sabha-cli/internal/version"
)

type upCommand struct {
	cmd            *cobra.Command
	env            *Env
	folders        []string
	name           string
	installService bool
	service        bool
}

func newUpCommand(env *Env) *upCommand {
	up := &upCommand{env: env}
	up.cmd = &cobra.Command{
		Use:   "up [workspace-url]",
		Short: "Pair this computer with a workspace and wait for tasks",
		Long: `Pairs this computer with a Sabha workspace the first time, then stays
connected so Sabha's agent can hand it coding tasks. Run it inside the repository
tasks should work on, or name folders with --folder; naming others later offers
those instead, for its owner to tick in Sabha.

Once paired, --install-service keeps it running in the background.`,
		Example: "  sabha up https://sabha.example.com\n  sabha up https://sabha.example.com --folder ~/code/app --folder ~/code/api\n  sabha up --install-service",
		Args:    cobra.MaximumNArgs(1),
		RunE:    up.run,
	}
	up.cmd.Flags().StringArrayVar(&up.folders, "folder", nil, "A repository tasks may run in (repeatable; defaults to the current one)")
	up.cmd.Flags().StringVar(&up.name, "name", "", "What to call this computer in Sabha")
	up.cmd.Flags().BoolVar(&up.installService, "install-service", false, "Keep sabha up running in the background, starting at login")
	up.cmd.Flags().BoolVar(&up.service, "service", false, "Run as the background service")
	_ = up.cmd.Flags().MarkHidden("service") // the flag exists

	return up
}

func (c *upCommand) run(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	settings, err := config.Load(c.env.ConfigDir)
	if err != nil {
		return unexpected(err)
	}
	store := credential.Open(c.env.ConfigDir)

	workspace, secret, err := c.paired(settings, store, args)
	if errors.Is(err, errNotPaired) {
		if c.installService || c.service {
			return &output.Error{Code: output.CodeAuth, Message: "This computer isn't paired with a workspace yet.", Hint: "Pair it first: sabha up <workspace-url>, then sabha up --install-service."}
		}
		workspace, secret, err = c.pair(ctx, settings, store, args)
	}
	if err != nil {
		return err
	}

	if c.installService {
		return c.install(ctx, workspace)
	}

	return c.serve(ctx, settings, store, workspace, secret)
}

var errNotPaired = errors.New("not paired")

// paired finds the workspace this run serves, if this computer is paired with it.
func (c *upCommand) paired(settings *config.Config, store *credential.Store, args []string) (config.Workspace, string, error) {
	var workspace config.Workspace
	if len(args) == 1 {
		url, err := config.NormalizeURL(args[0])
		if err != nil {
			return workspace, "", output.ErrUsage(err.Error())
		}
		found, ok := settings.Find(url)
		if !ok {
			return config.Workspace{URL: url}, "", errNotPaired
		}
		workspace = found
	} else {
		only, err := settings.Only()
		if errors.Is(err, config.ErrNotPaired) {
			return workspace, "", errNotPaired
		} else if err != nil {
			return workspace, "", output.ErrUsage(err.Error())
		}
		workspace = only
	}

	secret, err := store.Load(workspace.URL)
	if err != nil {
		return workspace, "", errNotPaired
	}
	if len(c.folders) > 0 {
		folders, err := c.resolveFolders()
		if err != nil {
			return workspace, "", err
		}
		if !slices.Equal(folders, workspace.Folders) {
			workspace.Folders = folders
			settings.Put(workspace)
			if err := settings.Save(); err != nil {
				return workspace, "", unexpected(err)
			}
			c.env.say("Offering %s. Tick the new ones on this computer's page in Sabha before tasks can use them.", strings.Join(folders, ", "))
		}
	}

	return workspace, secret, nil
}

// pair asks the workspace to take this computer on and waits for its member to
// approve it in Sabha.
func (c *upCommand) pair(ctx context.Context, settings *config.Config, store *credential.Store, args []string) (config.Workspace, string, error) {
	url := ""
	if len(args) == 1 {
		url, _ = config.NormalizeURL(args[0])
	} else if only, err := settings.Only(); err == nil {
		url = only.URL
	}
	if url == "" {
		return config.Workspace{}, "", output.ErrUsageHint("Name the workspace to pair with.", "sabha up https://sabha.example.com")
	}

	folders, err := c.resolveFolders()
	if err != nil {
		return config.Workspace{}, "", err
	}

	found := c.env.Detector.Detect(ctx)
	reported := runtimes.Report(found)
	if len(reported) == 0 {
		return config.Workspace{}, "", &output.Error{Code: output.CodeNotFound, Message: "Neither Claude Code nor Codex is installed here.", Hint: "Install one and sign in, then run sabha up again."}
	}

	installID, err := credential.InstallID(c.env.ConfigDir)
	if err != nil {
		return config.Workspace{}, "", unexpected(err)
	}
	name := strings.TrimSpace(c.name)
	if name == "" {
		name = c.env.ComputerName()
	}

	client := pairing.New(url)
	client.HTTP = c.env.HTTP
	if c.env.PollInterval > 0 {
		client.MinInterval = c.env.PollInterval
	}

	opened, err := client.Open(ctx, pairing.Request{Name: name, Runtimes: reported, Folders: folders, InstallID: installID})
	if err != nil {
		return config.Workspace{}, "", err
	}

	c.env.say("To connect %s, open\n\n  %s\n\nand enter the code %s\n", name, opened.ApprovalURL, opened.Code)
	c.env.say("Waiting for you to approve it in Sabha… (Ctrl-C to cancel)")

	waiting, stop := context.WithDeadline(ctx, opened.ExpiresAt.Add(30*time.Second))
	defer stop()
	approved, err := client.Wait(waiting, opened)
	if errors.Is(err, context.DeadlineExceeded) {
		return config.Workspace{}, "", &output.Error{Code: output.CodeAuth, Message: "This pairing ended before it was approved.", Hint: "Run sabha up again for a new code."}
	} else if err != nil {
		return config.Workspace{}, "", err
	}

	cableURL, err := pairing.ResolveCableURL(url, approved.CableURL)
	if err != nil {
		return config.Workspace{}, "", unexpected(err)
	}

	workspace := config.Workspace{URL: url, DeviceID: approved.Device.ID, DeviceName: approved.Device.Name, CableURL: cableURL, Folders: folders}
	if err := store.Save(url, approved.Credential); err != nil {
		return config.Workspace{}, "", unexpected(err)
	}
	if warning := store.Warning(); warning != "" {
		c.env.say("Note: %s.", warning)
	}
	settings.Put(workspace)
	if err := settings.Save(); err != nil {
		return config.Workspace{}, "", unexpected(err)
	}

	c.env.say("Approved: Sabha knows this computer as %s.", workspace.DeviceName)
	return workspace, approved.Credential, nil
}

// resolveFolders checks each folder is a repository and names it the way the
// member reads it, with ~ for their home folder.
func (c *upCommand) resolveFolders() ([]string, error) {
	candidates := c.folders
	if len(candidates) == 0 {
		here, err := c.env.Getwd()
		if err != nil {
			return nil, unexpected(err)
		}
		candidates = []string{here}
	}

	home, _ := os.UserHomeDir()
	folders := []string{}
	for _, candidate := range candidates {
		absolute, err := filepath.Abs(expandHome(candidate, home))
		if err != nil {
			return nil, output.ErrUsage(fmt.Sprintf("%s isn't a folder", candidate))
		}
		root, err := exec.Command("git", "-C", absolute, "rev-parse", "--show-toplevel").Output() //nolint:gosec,noctx // an argument list, never a shell; the folder is the member's own
		if err != nil {
			hint := "Run sabha up inside a repository, or name one with --folder."
			return nil, output.ErrUsageHint(candidate+" isn't inside a git repository.", hint)
		}
		folder := displayPath(strings.TrimSpace(string(root)), home)
		if !slices.Contains(folders, folder) {
			folders = append(folders, folder)
		}
	}

	return folders, nil
}

func (c *upCommand) install(ctx context.Context, workspace config.Workspace) error {
	executable, err := c.env.Executable()
	if err != nil {
		return unexpected(err)
	}

	unit := service.Unit{Executable: executable, WorkspaceURL: workspace.URL, LogPath: filepath.Join(c.env.DataDir, "sabha.log"), Path: c.env.Getenv("PATH")}
	notes, err := c.env.Service.Install(ctx, unit)
	if errors.Is(err, service.ErrUnsupported) {
		return &output.Error{Code: output.CodeUsage, Message: err.Error(), Hint: "Keep sabha up running another way, such as in a terminal multiplexer."}
	} else if err != nil {
		return unexpected(err)
	}

	path, _ := c.env.Service.Path()
	lines := []string{
		fmt.Sprintf("sabha up now runs in the background for %s, and starts when you log in.", workspace.URL),
		"Its log is " + unit.LogPath + ". sabha service remove stops it.",
	}
	lines = append(lines, notes...)
	return c.env.ok(map[string]any{"workspace": workspace.URL, "unit": path, "log": unit.LogPath, "notes": notes}, lines[0], lines...)
}

// serve holds the socket until the run is stopped or Sabha refuses the computer.
func (c *upCommand) serve(ctx context.Context, settings *config.Config, store *credential.Store, workspace config.Workspace, secret string) error {
	logger := c.env.logger()
	var socket *cable.Socket
	tasks := c.env.NewTasks(TaskSetup{Logger: logger, Workspace: workspace, Report: func(ctx context.Context, action string, data map[string]any) error {
		return socket.Perform(ctx, action, data)
	}})

	socket = cable.New(cable.Options{
		URL:        workspace.CableURL,
		Credential: secret,
		Version:    version.Version,
		Folders:    workspace.Folders,
		Runtimes:   func(ctx context.Context) []runtimes.Reported { return runtimes.Report(c.env.Detector.Detect(ctx)) },
		Running:    tasks.Running,
		OnFrame:    func(frame cable.Frame) { tasks.Handle(ctx, frame) },
		OnOnline: func(reconnected bool) {
			go tasks.Online(ctx)
			if reconnected {
				logger.Info("Back online")
			} else {
				c.env.say("Online: Sabha can hand tasks to %s. (Ctrl-C to stop)", workspace.DeviceName)
			}
		},
		Heartbeat:     c.env.Heartbeat,
		Logger:        logger,
		ClientOptions: c.env.CableOptions,
	})

	if !c.service {
		c.env.say("Connecting to %s…", workspace.URL)
	}
	err := socket.Run(ctx)

	var outdated *cable.OutdatedError
	switch {
	case err == nil:
		tasks.Close()
		return nil
	case errors.Is(err, cable.ErrRefused):
		tasks.Abandon()
		settings.Remove(workspace.URL)
		_ = store.Delete(workspace.URL) // the credential is dead either way
		if saveErr := settings.Save(); saveErr != nil {
			logger.Warn("forgetting the workspace", "error", saveErr)
		}
		return c.final(&output.Error{Code: output.CodeAuth, Message: workspace.URL + " no longer accepts this computer.", Hint: "It was disconnected in Sabha. Run sabha up " + workspace.URL + " to pair it again."})
	case errors.As(err, &outdated):
		tasks.Abandon()
		return c.final(&output.Error{Code: output.CodeForbidden, Message: outdated.Message, Hint: "Run sabha upgrade, then sabha up."})
	default:
		tasks.Close()
		return &output.Error{Code: output.CodeNetwork, Message: "Lost the connection to " + workspace.URL, Hint: err.Error(), Retryable: true, Cause: err}
	}
}

// final reports a refusal retrying won't fix. Under the service it exits
// cleanly after logging it, since launchd and systemd restart only a failure.
func (c *upCommand) final(failure *output.Error) error {
	if !c.service {
		return failure
	}
	c.env.say("%s %s", failure.Message, failure.Hint)
	return nil
}

func expandHome(path, home string) string {
	if path == "~" {
		return home
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home, path[2:])
	}
	return path
}

func displayPath(path, home string) string {
	if home != "" && (path == home || strings.HasPrefix(path, home+string(filepath.Separator))) {
		return "~" + strings.TrimPrefix(path, home)
	}
	return path
}
