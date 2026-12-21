package commands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/sabha-co/sabha-cli/internal/cable"
	"github.com/sabha-co/sabha-cli/internal/config"
	"github.com/sabha-co/sabha-cli/internal/credential"
	"github.com/sabha-co/sabha-cli/internal/runtimes"
	"github.com/sabha-co/sabha-cli/internal/version"
)

type doctorCommand struct {
	cmd *cobra.Command
	env *Env
}

// A check is one line of the doctor's report.
type check struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

const (
	pass = "pass"
	warn = "warn"
	fail = "fail"
	skip = "skip"
)

func newDoctorCommand(env *Env) *doctorCommand {
	doctor := &doctorCommand{env: env}
	doctor.cmd = &cobra.Command{
		Use:   "doctor",
		Short: "Check that this computer is ready to take tasks",
		Args:  cobra.NoArgs,
		RunE:  doctor.run,
	}
	return doctor
}

func (c *doctorCommand) run(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	found := c.env.Detector.Detect(ctx)
	checks := c.runtimeChecks(found)
	checks = append(checks, c.sandboxCheck())
	checks = append(checks, c.workspaceChecks(ctx, runtimes.Report(found))...)
	checks = append(checks, c.serviceCheck(ctx))

	failed := 0
	lines := []string{}
	for _, check := range checks {
		if check.Status == fail {
			failed++
		}
		line := fmt.Sprintf("%-4s  %s: %s", check.Status, check.Name, check.Message)
		if check.Hint != "" && check.Status != pass {
			line += "\n      " + check.Hint
		}
		lines = append(lines, line)
	}
	summary := fmt.Sprintf("%d checks, %d failed", len(checks), failed)

	return c.env.ok(map[string]any{"checks": checks, "failed": failed}, summary, append(lines, summary)...)
}

func (c *doctorCommand) runtimeChecks(detected []runtimes.Runtime) []check {
	checks := []check{}
	ready := 0
	for _, found := range detected {
		name := runtimes.DisplayName(found.Name)
		switch {
		case !found.Installed:
			checks = append(checks, check{Name: name, Status: skip, Message: "not installed"})
		case !found.SignedIn:
			checks = append(checks, check{Name: name, Status: warn, Message: found.Version + ", signed out", Hint: signInHint(found.Name)})
		default:
			ready++
			checks = append(checks, check{Name: name, Status: pass, Message: found.Version + ", signed in"})
		}
	}
	if ready == 0 {
		checks = append(checks, check{Name: "Runtimes", Status: fail, Message: "no runtime is ready for tasks", Hint: "Install Claude Code or Codex and sign in."})
	}
	return checks
}

func signInHint(name string) string {
	if name == "codex" {
		return "Run codex login."
	}
	return "Run claude, then /login."
}

// sandboxCheck looks for what the runtimes' sandboxes need: Seatbelt on macOS,
// bubblewrap and socat on Linux.
func (c *doctorCommand) sandboxCheck() check {
	switch runtime.GOOS {
	case "darwin":
		if _, err := exec.LookPath("sandbox-exec"); err != nil {
			return check{Name: "Sandbox", Status: fail, Message: "sandbox-exec is missing", Hint: "Tasks run only under macOS's sandbox."}
		}
		return check{Name: "Sandbox", Status: pass, Message: "macOS sandbox available"}
	case "linux":
		missing := []string{}
		for _, tool := range []string{"bwrap", "socat"} {
			if _, err := exec.LookPath(tool); err != nil {
				missing = append(missing, tool)
			}
		}
		if len(missing) > 0 {
			return check{Name: "Sandbox", Status: fail, Message: fmt.Sprintf("missing %v", missing), Hint: "Install bubblewrap and socat, such as sudo apt install bubblewrap socat."}
		}
		return check{Name: "Sandbox", Status: pass, Message: "bubblewrap and socat installed"}
	default:
		return check{Name: "Sandbox", Status: fail, Message: "tasks run only on macOS and Linux"}
	}
}

func (c *doctorCommand) workspaceChecks(ctx context.Context, reported []runtimes.Reported) []check {
	settings, err := config.Load(c.env.ConfigDir)
	if err != nil {
		return []check{{Name: "Pairing", Status: fail, Message: err.Error()}}
	}
	if len(settings.Workspaces) == 0 {
		return []check{{Name: "Pairing", Status: fail, Message: "not paired with a workspace", Hint: "Run sabha up <workspace-url> in a repository."}}
	}

	store := credential.Open(c.env.ConfigDir)
	checks := []check{}
	for _, workspace := range settings.Workspaces {
		checks = append(checks, c.reachable(ctx, workspace.URL))

		secret, err := store.Load(workspace.URL)
		if err != nil {
			checks = append(checks, check{Name: "Credential for " + workspace.URL, Status: fail, Message: "not saved", Hint: "Run sabha up " + workspace.URL + " to pair again."})
			continue
		}
		checks = append(checks, c.accepted(ctx, workspace, secret, reported))
	}
	return checks
}

func (c *doctorCommand) reachable(ctx context.Context, url string) check {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, url+"/up", nil)
	response, err := c.env.HTTP.Do(request)
	if err != nil {
		return check{Name: url, Status: fail, Message: "unreachable", Hint: "Check the address and this computer's connection."}
	}
	response.Body.Close()
	if response.StatusCode >= 500 {
		return check{Name: url, Status: warn, Message: "answering with " + response.Status}
	}
	return check{Name: url, Status: pass, Message: "reachable"}
}

// accepted connects once with the saved credential to see Sabha take it,
// reporting what a real connection would, since Sabha records it.
func (c *doctorCommand) accepted(ctx context.Context, workspace config.Workspace, secret string, reported []runtimes.Reported) check {
	name := "Credential for " + workspace.URL
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	online := make(chan struct{}, 1)
	socket := cable.New(cable.Options{
		URL: workspace.CableURL, Credential: secret, Version: version.Version, Folders: workspace.Folders,
		Runtimes:      func(context.Context) []runtimes.Reported { return reported },
		Running:       func() []int64 { return nil },
		OnFrame:       func(cable.Frame) {},
		OnOnline:      func(bool) { online <- struct{}{}; cancel() },
		ClientOptions: c.env.CableOptions,
	})
	err := socket.Run(ctx)

	var outdated *cable.OutdatedError
	select {
	case <-online:
		return check{Name: name, Status: pass, Message: "accepted"}
	default:
	}
	switch {
	case errors.Is(err, cable.ErrRefused):
		return check{Name: name, Status: fail, Message: "refused: the computer was disconnected in Sabha", Hint: "Run sabha up " + workspace.URL + " to pair again."}
	case errors.As(err, &outdated):
		return check{Name: name, Status: fail, Message: outdated.Message, Hint: "Run sabha upgrade."}
	default:
		return check{Name: name, Status: warn, Message: "couldn't connect within 10 seconds"}
	}
}

func (c *doctorCommand) serviceCheck(ctx context.Context) check {
	status, err := c.env.Service.Status(ctx)
	switch {
	case err != nil:
		return check{Name: "Background service", Status: skip, Message: err.Error()}
	case !status.Installed:
		return check{Name: "Background service", Status: skip, Message: "not installed", Hint: "sabha up --install-service keeps it running."}
	case !status.Running:
		return check{Name: "Background service", Status: warn, Message: "installed, not running", Hint: "Its log is in " + c.env.DataDir + "."}
	default:
		return check{Name: "Background service", Status: pass, Message: "running"}
	}
}
