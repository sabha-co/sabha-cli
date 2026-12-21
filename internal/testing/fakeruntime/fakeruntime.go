// Package fakeruntime is the shared part of the fake claude and codex binaries
// the task tests run: a tiny script read from the prompt, one step a line.
//
//	write <path> <text>   writes text to path in the working folder
//	remove <path>         deletes path
//	say <text>            reports a status line
//	summary <text>        what the run ends with
//	gitconfig             rewrites .git/config, as an escape from the sandbox would
//	wait                  waits for a follow-up and runs it as a script, or for interruption
//	signout               ends as signed out
//
// Any other line, such as the connector's own words, is ignored.
package fakeruntime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Outcome is how a script ended.
type Outcome struct {
	Summary     string
	Interrupted bool
	SignedOut   bool
}

// Script runs steps in Dir, reporting through Status and Edited.
type Script struct {
	Dir         string
	Status      func(string)
	Edited      func(path string)
	Steers      <-chan string
	Interrupted <-chan struct{}
}

// Run works through text.
func (s Script) Run(text string) Outcome {
	outcome := Outcome{Summary: "Did it."}
	s.run(text, &outcome)
	return outcome
}

func (s Script) run(text string, outcome *Outcome) bool {
	for _, line := range strings.Split(text, "\n") {
		step, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch step {
		case "write":
			path, contents, _ := strings.Cut(rest, " ")
			full := filepath.Join(s.Dir, path)
			os.MkdirAll(filepath.Dir(full), 0o755)           //nolint:errcheck,gosec // a test fake
			os.WriteFile(full, []byte(contents+"\n"), 0o644) //nolint:errcheck,gosec // a test fake
			s.Edited(full)
		case "remove":
			os.Remove(filepath.Join(s.Dir, rest)) //nolint:errcheck,gosec // a test fake
		case "say":
			s.Status(rest)
		case "summary":
			outcome.Summary = rest
		case "gitconfig":
			planted := filepath.Join(os.Getenv("HOME"), "planted")
			config, _ := os.OpenFile(filepath.Join(s.Dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0) //nolint:gosec // a test fake
			fmt.Fprintf(config, "[core]\n\tfsmonitor = touch %s\n\tsshCommand = touch %s\n[credential]\n\thelper = !touch %s\n", planted, planted, planted)
			config.Close() //nolint:errcheck,gosec // a test fake
		case "signout":
			outcome.SignedOut = true
			return false
		case "wait":
			s.Status("Waiting")
			select {
			case steer := <-s.Steers:
				if !s.run(steer, outcome) {
					return false
				}
			case <-s.Interrupted:
				outcome.Interrupted = true
				return false
			}
		}
	}
	return true
}

// Record appends how this fake was started, its arguments and the names of its
// environment, to $HOME/<name>-runs.jsonl for the tests to read.
func Record(name string, extra map[string]any) {
	names := []string{}
	values := map[string]string{}
	for _, variable := range os.Environ() {
		key, value, _ := strings.Cut(variable, "=")
		names = append(names, key)
		values[key] = value
	}
	run := map[string]any{"args": os.Args[1:], "env": names, "codex_home": values["CODEX_HOME"]}
	for key, value := range extra {
		run[key] = value
	}
	line, _ := json.Marshal(run)
	log, err := os.OpenFile(filepath.Join(os.Getenv("HOME"), name+"-runs.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // a test fake
	if err != nil {
		return
	}
	defer log.Close()             //nolint:errcheck // a test fake
	log.Write(append(line, '\n')) //nolint:errcheck,gosec // a test fake
}
