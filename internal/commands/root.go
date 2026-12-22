// Package commands is sabha's command line: one file per command, each a
// struct holding its cobra.Command and flags, built against an Env so tests can
// run the real commands against a fake Sabha.
package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	actioncable "github.com/basecamp/actioncable-client/go/v2"
	"github.com/basecamp/cli/output"
	"github.com/spf13/cobra"

	"github.com/sabha-co/sabha-cli/internal/cable"
	"github.com/sabha-co/sabha-cli/internal/config"
	"github.com/sabha-co/sabha-cli/internal/folders"
	"github.com/sabha-co/sabha-cli/internal/runtimes"
	"github.com/sabha-co/sabha-cli/internal/service"
	"github.com/sabha-co/sabha-cli/internal/tasks"
	"github.com/sabha-co/sabha-cli/internal/upgrade"
	"github.com/sabha-co/sabha-cli/internal/version"
)

// Tasks runs the tasks Sabha sends. It's told every frame and each time the
// socket comes back, names what it's still running, stops its runtimes when
// sabha up ends, and abandons everything, pushing nothing, when Sabha refuses
// the computer.
type Tasks interface {
	Handle(ctx context.Context, frame cable.Frame)
	Running() []int64
	Online(ctx context.Context)
	Close()
	Abandon()
}

// TaskSetup is what a workspace's Tasks are built with.
type TaskSetup struct {
	Logger    *slog.Logger
	Workspace config.Workspace
	// Report sends an action to Sabha over the workspace's socket.
	Report func(ctx context.Context, action string, data map[string]any) error
}

// Env is everything a command reaches outside itself.
type Env struct {
	Stdout, Stderr io.Writer
	ConfigDir      string
	DataDir        string
	Detector       runtimes.Detector
	Service        service.Manager
	HTTP           *http.Client
	Getwd          func() (string, error)
	ComputerName   func() string
	Executable     func() (string, error)
	Getenv         func(string) string
	// SSHHosts names the host an SSH alias in a folder's origin stands for.
	SSHHosts folders.Hosts
	Upgrade  upgrade.Updater
	// NewTasks builds what runs a workspace's tasks.
	NewTasks func(setup TaskSetup) Tasks

	// For tests: the cable transport, a faster pairing poll and heartbeat.
	CableOptions []actioncable.Option
	PollInterval time.Duration
	Heartbeat    time.Duration

	json bool
}

// System is the Env of a real run.
func System() (*Env, error) {
	configDir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	dataDir, err := config.DataDir()
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	username := os.Getenv("USER")
	if current, err := user.Current(); err == nil {
		username = current.Username
	}

	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).CombinedOutput() //nolint:gosec // an argument list, never a shell; the service manager names launchctl or systemctl
	}

	return &Env{
		Stdout: os.Stdout, Stderr: os.Stderr,
		ConfigDir: configDir, DataDir: dataDir,
		Detector:     runtimes.System(),
		Service:      service.Manager{GOOS: runtime.GOOS, Home: home, ConfigHome: configHome, UID: os.Getuid(), User: username, Run: run},
		HTTP:         &http.Client{Timeout: 30 * time.Second},
		Getwd:        os.Getwd,
		ComputerName: computerName,
		Executable:   executable,
		Getenv:       os.Getenv,
		SSHHosts:     folders.SSHHosts,
		Upgrade:      upgrade.New(&http.Client{Timeout: 5 * time.Minute}, runtime.GOOS, runtime.GOARCH),
		NewTasks: func(setup TaskSetup) Tasks {
			return tasks.New(tasks.Options{
				Dir: config.WorkspaceDir(dataDir, setup.Workspace.URL), Folders: setup.Workspace.Folders,
				ConfigDir: configDir, CodexHome: filepath.Join(dataDir, "codex"), Home: home, GOOS: runtime.GOOS,
				Detector: runtimes.System(), Getenv: os.Getenv,
				Sandbox: func() string { return runtimes.SandboxMissing(runtime.GOOS, exec.LookPath) },
				Report:  setup.Report, Logger: setup.Logger,
			})
		},
	}, nil
}

// Execute runs sabha with args and returns its exit code.
func Execute(ctx context.Context, env *Env, args []string) int {
	root := newRootCommand(env) //nolint:contextcheck // its commands take ctx from cobra's ExecuteContext below
	root.SetArgs(args)
	root.SetOut(env.Stdout)
	root.SetErr(env.Stderr)

	err := root.ExecuteContext(ctx)
	if err == nil {
		return output.ExitOK
	}

	failure := typed(err)
	if env.styled() {
		_, _ = fmt.Fprintln(env.Stderr, "Error: "+failure.Message)
		if failure.Hint != "" {
			_, _ = fmt.Fprintln(env.Stderr, "Hint:  "+failure.Hint)
		}
	} else {
		_ = output.New(output.Options{Format: output.FormatJSON, Writer: env.Stdout}).Err(failure) // nowhere left to report a failed write
	}

	return failure.ExitCode()
}

func newRootCommand(env *Env) *cobra.Command {
	root := &cobra.Command{
		Use:           "sabha",
		Short:         "Run the tasks you ask Claude Code or Codex for in Sabha on this computer",
		Version:       version.Version,
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.PersistentFlags().BoolVar(&env.json, "json", false, "Print the JSON envelope even on a terminal")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return output.ErrUsage(err.Error()) })

	root.AddCommand(
		newUpCommand(env).cmd,
		newStatusCommand(env).cmd,
		newDoctorCommand(env).cmd,
		newServiceCommand(env).cmd,
		newDisconnectCommand(env).cmd,
		newUpgradeCommand(env).cmd,
	)

	return root
}

// styled reports whether output is for a person at a terminal.
func (e *Env) styled() bool {
	if e.json {
		return false
	}
	file, ok := e.Stdout.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// ok prints a command's result: its lines for a person, the envelope otherwise.
func (e *Env) ok(data any, summary string, lines ...string) error {
	if e.styled() {
		for _, line := range lines {
			_, _ = fmt.Fprintln(e.Stdout, line)
		}
		return nil
	}
	return output.New(output.Options{Format: output.FormatJSON, Writer: e.Stdout}).OK(data, output.WithSummary(summary))
}

// say tells the person running sabha what's happening, on stderr so stdout
// stays the command's result.
func (e *Env) say(format string, args ...any) {
	_, _ = fmt.Fprintf(e.Stderr, format+"\n", args...)
}

// reportFolders names each folder's origin, as Sabha is told them.
func (e *Env) reportFolders(ctx context.Context, paths []string) []folders.Folder {
	home, _ := os.UserHomeDir()
	return folders.Report(ctx, paths, home, e.SSHHosts)
}

func (e *Env) logger() *slog.Logger {
	level := slog.LevelInfo
	if e.Getenv("SABHA_DEBUG") != "" {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(e.Stderr, &slog.HandlerOptions{Level: level}))
}

// typed makes every failure an *output.Error. Commands return typed errors, so
// anything untyped came from cobra parsing the command line.
func typed(err error) *output.Error {
	var failure *output.Error
	if errors.As(err, &failure) {
		return failure
	}
	if errors.Is(err, context.Canceled) {
		return &output.Error{Code: output.CodeUsage, Message: "Stopped."}
	}
	return output.ErrUsage(err.Error())
}

// unexpected wraps a failure nothing more specific explains.
func unexpected(err error) *output.Error {
	return &output.Error{Code: output.CodeAPI, Message: err.Error(), Cause: err}
}

func computerName() string {
	if runtime.GOOS == "darwin" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if name, err := exec.CommandContext(ctx, "scutil", "--get", "ComputerName").Output(); err == nil && strings.TrimSpace(string(name)) != "" {
			return strings.TrimSpace(string(name))
		}
	}
	name, err := os.Hostname()
	if err != nil {
		return "This computer"
	}
	return strings.TrimSuffix(name, ".local")
}

// executable is the path a service should start: the one on PATH when it's
// this same binary, since a package manager moves the file behind it.
func executable() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if onPath, err := exec.LookPath("sabha"); err == nil {
		if same, _ := sameFile(self, onPath); same {
			if absolute, err := filepath.Abs(onPath); err == nil {
				return absolute, nil
			}
		}
	}
	return self, nil
}

func sameFile(a, b string) (bool, error) {
	first, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	second, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(first, second), nil
}
