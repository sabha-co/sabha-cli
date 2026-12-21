package runtimes

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"syscall"

	"github.com/sabha-co/sabha-cli/internal/version"
)

// Minimum is the oldest version of each runtime whose strict sandbox setup has
// been checked. An older one is refused rather than run with less.
var Minimum = map[string]string{"claude": "2.1.353", "codex": "0.179.0"}

// Outdated reports whether r is older than its minimum. A version that can't
// be read isn't held against it.
func Outdated(r Runtime) bool {
	order, ok := version.Compare(r.Version, Minimum[r.Name])
	return ok && order < 0
}

// Outcome is how a runtime's run ended.
type Outcome string

const (
	Completed   Outcome = "completed"
	Interrupted Outcome = "interrupted"
	Failed      Outcome = "failed"
)

// The reasons Sabha shows for a task that failed.
const (
	ReasonSignedOut = "signed_out"
	ReasonSandbox   = "sandbox_unavailable"
	ReasonOutdated  = "runtime_outdated"
	ReasonFolder    = "folder_missing"
	ReasonFailed    = "failed"
)

// Result is how a run ended: the runtime's own summary when it completed, a
// reason Sabha knows when it failed.
type Result struct {
	Outcome Outcome
	Summary string
	Reason  string
	Detail  string
}

// Update is something a running session reports: a status line for the thread,
// or the id to resume it by.
type Update struct {
	Status  string
	Session string
}

// Launch is everything a runtime is started with.
type Launch struct {
	Executable string
	// Clone is the task's working copy, its absolute path with symlinks resolved.
	Clone  string
	Prompt string
	Hosts  []string
	// Resume continues an earlier session or thread instead of starting one.
	Resume string
	// TaskDir holds this task's runtime settings, outside the clone.
	TaskDir string
	// CodexHome is the connector's own Codex home; MemberCodexHome holds the
	// member's sign-in it links to.
	CodexHome, MemberCodexHome string
	// Deny are folders the runtime must never read, such as sabha's own config.
	Deny    []string
	Home    string
	TempDir string
	GOOS    string
	Env     []string
}

// Session is a runtime working on a task.
type Session interface {
	// Steer sends the owner's follow-up into the running turn.
	Steer(text string) error
	// Interrupt stops the turn, keeping what changed so far.
	Interrupt() error
	// Kill ends the runtime and everything it started at once.
	Kill()
	// Wait returns how the run ended.
	Wait() Result
}

// Start runs the named runtime on l, reporting updates as they come.
func Start(ctx context.Context, name string, l Launch, update func(Update)) (Session, error) {
	switch name {
	case "claude":
		return startClaude(ctx, l, update)
	case "codex":
		return startCodex(ctx, l, update)
	}
	return nil, fmt.Errorf("no runtime named %q", name)
}

// passedEnv is all of the connector's environment a runtime sees: enough to
// find its tools, its sign-in and the network, and never sabha's own settings
// or another service's keys.
var passedEnv = []string{
	"PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "TZ",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS", "CLAUDE_CONFIG_DIR", "XDG_RUNTIME_DIR",
}

// AllowedEnv is the environment a runtime is started with, read through getenv.
func AllowedEnv(getenv func(string) string) []string {
	env := []string{}
	for _, name := range passedEnv {
		if value := getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// process is a runtime's OS process, in its own group so stopping it stops
// whatever it started too.
type process struct {
	cmd    *exec.Cmd
	stderr *tail
}

func newProcess(l Launch, args ...string) *process {
	cmd := exec.Command(l.Executable, args...) //nolint:gosec,noctx // the runtime found on PATH, run with an argument list; its lifetime is managed through the process group
	cmd.Dir = l.Clone
	cmd.Env = l.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr := &tail{}
	cmd.Stderr = stderr
	return &process{cmd: cmd, stderr: stderr}
}

func (p *process) signal(signal syscall.Signal, group bool) error {
	if p.cmd.Process == nil {
		return errors.New("not started")
	}
	pid := p.cmd.Process.Pid
	if group {
		pid = -pid
	}
	return syscall.Kill(pid, signal)
}

// kill ends the process group; one already gone is fine.
func (p *process) kill() { _ = p.signal(syscall.SIGKILL, true) }

// tail keeps the last few kilobytes written to it, to explain a failed run.
type tail struct {
	mu   sync.Mutex
	text []byte
}

const tailSize = 4 << 10

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.text = append(t.text, p...)
	if len(t.text) > tailSize {
		t.text = t.text[len(t.text)-tailSize:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.text))
}

// sandboxFailure reads a runtime's error output for a sandbox that wouldn't start.
func sandboxFailure(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "sandbox") && (strings.Contains(text, "unavailable") || strings.Contains(text, "not available") ||
		strings.Contains(text, "failed to start") || strings.Contains(text, "bubblewrap") || strings.Contains(text, "bwrap"))
}

// firstLine is the first non-blank line of text, cut to n characters.
func firstLine(text string, n int) string {
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			if runes := []rune(line); len(runes) > n {
				return string(runes[:n-1]) + "…"
			}
			return line
		}
	}
	return ""
}

// relative names path inside clone the way the thread shows it.
func relative(clone, path string) string {
	if rest, ok := strings.CutPrefix(path, clone+"/"); ok {
		return rest
	}
	return path
}
