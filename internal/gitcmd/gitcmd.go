// Package gitcmd runs git the one way the connector does: an argument list,
// with everything a repository could use to run a command of its choosing off.
package gitcmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// settings turn off everything a repository could use to run a command of its
// choosing while the connector works in it.
var settings = []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "protocol.ext.allow=never"}

// redirects are variables that would point git at another repository.
var redirects = []string{"GIT_DIR=", "GIT_WORK_TREE=", "GIT_INDEX_FILE=", "GIT_OBJECT_DIRECTORY=", "GIT_ALTERNATE_OBJECT_DIRECTORIES=",
	"GIT_NAMESPACE=", "GIT_COMMON_DIR=", "GIT_PREFIX=", "GIT_CONFIG_PARAMETERS=", "GIT_CONFIG_COUNT="}

// Run runs git in dir with hooks, fsmonitor and the ext transport off, and
// returns its output trimmed. The member's own git config still applies: it
// names them as author and holds their credential helper, and no task can
// write it.
func Run(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append(append([]string{}, settings...), args...)...) //nolint:gosec // git with an argument list
	cmd.Dir = dir
	cmd.Env = env()
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := cmd.Run()
	text := strings.TrimSpace(output.String())
	if err != nil {
		return text, fmt.Errorf("git %s: %w: %s", args[0], err, firstLine(text))
	}
	return text, nil
}

func env() []string {
	env := []string{"GIT_TERMINAL_PROMPT=0"}
	for _, variable := range os.Environ() {
		redirect := false
		for _, prefix := range redirects {
			if strings.HasPrefix(variable, prefix) || strings.HasPrefix(variable, "GIT_CONFIG_KEY_") || strings.HasPrefix(variable, "GIT_CONFIG_VALUE_") {
				redirect = true
				break
			}
		}
		if !redirect {
			env = append(env, variable)
		}
	}
	return env
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}
