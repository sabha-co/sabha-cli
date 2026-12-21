// Package runtimes finds the coding runtimes a task can run on, Claude Code and
// Codex, with their versions and whether their owner is signed in.
package runtimes

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// A Runtime is one of the runtimes Sabha knows, found on this computer or not.
type Runtime struct {
	Name      string
	Version   string
	SignedIn  bool
	Installed bool
	Path      string
}

// Reported is how a runtime is described to Sabha.
type Reported struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	SignedIn bool   `json:"signed_in"`
}

// A Detector finds runtimes through LookPath and Run, so tests can stand in
// for the real binaries.
type Detector struct {
	LookPath func(name string) (string, error)
	Run      func(ctx context.Context, path string, args ...string) ([]byte, error)
}

// Names are the runtimes Sabha can hand a task to, in the order they're shown.
var Names = []string{"claude", "codex"}

const probeTimeout = 15 * time.Second

// System finds the runtimes installed on this computer. It reads stderr too:
// codex login status says who is signed in there.
func System() Detector {
	return Detector{
		LookPath: exec.LookPath,
		Run: func(ctx context.Context, path string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, path, args...).CombinedOutput() //nolint:gosec // an argument list, never a shell; path is a runtime found on PATH
		},
	}
}

// Detect reports each known runtime, installed or not.
func (d Detector) Detect(ctx context.Context) []Runtime {
	found := make([]Runtime, 0, len(Names))
	for _, name := range Names {
		found = append(found, d.detect(ctx, name))
	}

	return found
}

// Report describes the installed runtimes the way Sabha reads them.
func Report(found []Runtime) []Reported {
	reported := []Reported{}
	for _, runtime := range found {
		if runtime.Installed {
			reported = append(reported, Reported{Name: runtime.Name, Version: runtime.Version, SignedIn: runtime.SignedIn})
		}
	}

	return reported
}

// DisplayName is a runtime's name as members know it.
func DisplayName(name string) string {
	switch name {
	case "claude":
		return "Claude Code"
	case "codex":
		return "Codex"
	default:
		return name
	}
}

func (d Detector) detect(ctx context.Context, name string) Runtime {
	runtime := Runtime{Name: name}

	path, err := d.LookPath(name)
	if err != nil {
		return runtime
	}
	runtime.Path, runtime.Installed = path, true

	if output, err := d.probe(ctx, path, "--version"); err == nil {
		runtime.Version = versionIn(string(output))
	}

	switch name {
	case "claude":
		runtime.SignedIn = d.claudeSignedIn(ctx, path)
	case "codex":
		runtime.SignedIn = d.codexSignedIn(ctx, path)
	}

	return runtime
}

// claude auth status prints JSON naming the account; only loggedIn is read,
// and nothing else it says leaves this computer.
func (d Detector) claudeSignedIn(ctx context.Context, path string) bool {
	output, err := d.probe(ctx, path, "auth", "status")
	if err != nil {
		return false
	}

	start, end := bytes.IndexByte(output, '{'), bytes.LastIndexByte(output, '}')
	if start < 0 || end < start {
		return false
	}

	var status struct {
		LoggedIn bool `json:"loggedIn"`
	}
	return json.Unmarshal(output[start:end+1], &status) == nil && status.LoggedIn
}

// codex login status exits non-zero when nobody is signed in.
func (d Detector) codexSignedIn(ctx context.Context, path string) bool {
	output, err := d.probe(ctx, path, "login", "status")
	return err == nil && strings.Contains(strings.ToLower(string(output)), "logged in")
}

func (d Detector) probe(ctx context.Context, path string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	return d.Run(ctx, path, args...)
}

var versionFormat = regexp.MustCompile(`\d+\.\d+\.\d+[0-9A-Za-z.+-]*`)

func versionIn(output string) string {
	return versionFormat.FindString(output)
}
