package runtimes

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// claudeSession drives claude -p over stream-json: the prompt and each
// follow-up go in as user messages, and the run's end is its result message,
// since an interrupted run still exits 0.
type claudeSession struct {
	process *process
	clone   string
	update  func(Update)

	mu          sync.Mutex
	stdin       io.WriteCloser
	interrupted bool
	result      *Result
	done        chan struct{}
}

func startClaude(_ context.Context, l Launch, update func(Update)) (Session, error) {
	settings, err := json.MarshalIndent(ClaudeSettings(l), "", "  ")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(l.TaskDir, "claude-settings.json")
	if err := os.WriteFile(path, settings, 0o600); err != nil {
		return nil, err
	}

	p := newProcess(l, ClaudeArgs(l, path)...)
	stdin, err := p.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := p.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}

	s := &claudeSession{process: p, clone: l.Clone, update: update, stdin: stdin, done: make(chan struct{})}
	if err := s.send(l.Prompt); err != nil {
		p.kill()
	}
	go s.read(stdout)
	return s, nil
}

func (s *claudeSession) send(text string) error {
	line, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stdin == nil {
		return errors.New("the run has ended")
	}
	_, err = s.stdin.Write(append(line, '\n'))
	return err
}

func (s *claudeSession) Steer(text string) error { return s.send(text) }

func (s *claudeSession) Interrupt() error {
	s.mu.Lock()
	s.interrupted = true
	s.mu.Unlock()
	return s.process.signal(syscall.SIGINT, false)
}

func (s *claudeSession) Kill() { s.process.kill() }

func (s *claudeSession) Wait() Result {
	<-s.done
	return *s.result
}

// claudeMessage is the part of a stream-json message the connector reads.
type claudeMessage struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
	IsError   bool   `json:"is_error"`
	Result    string `json:"result"`
	Message   struct {
		Content []struct {
			Type  string `json:"type"`
			Text  string `json:"text"`
			Name  string `json:"name"`
			Input struct {
				FilePath string `json:"file_path"`
				Command  string `json:"command"`
			} `json:"input"`
		} `json:"content"`
	} `json:"message"`
}

func (s *claudeSession) read(stdout io.Reader) {
	lines := bufio.NewScanner(stdout)
	lines.Buffer(make([]byte, 64<<10), 64<<20)
	for lines.Scan() {
		var message claudeMessage
		if json.Unmarshal(lines.Bytes(), &message) != nil {
			continue
		}
		switch message.Type {
		case "system":
			if message.Subtype == "init" && message.SessionID != "" {
				s.update(Update{Session: message.SessionID})
			}
		case "assistant":
			for _, part := range message.Message.Content {
				if status := s.status(part.Type, part.Text, part.Name, part.Input.FilePath, part.Input.Command); status != "" {
					s.update(Update{Status: status})
				}
			}
		case "result":
			s.finish(s.resultOf(message))
			s.closeInput()
		}
		// Other messages (user echoes, rate limits, stream events) say nothing
		// the thread needs, and new kinds arrive with Claude Code's releases.
	}
	go s.wait()
}

func (s *claudeSession) status(kind, text, tool, path, command string) string {
	switch {
	case kind == "text":
		return firstLine(text, 200)
	case kind != "tool_use":
		return ""
	case tool == "Read":
		return "Reading " + relative(s.clone, path)
	case tool == "Edit" || tool == "Write" || tool == "MultiEdit" || tool == "NotebookEdit":
		return "Editing " + relative(s.clone, path)
	case tool == "Bash":
		return "Running " + firstLine(command, 160)
	case tool == "Glob" || tool == "Grep":
		return "Searching the code"
	}
	return ""
}

func (s *claudeSession) resultOf(message claudeMessage) Result {
	s.mu.Lock()
	interrupted := s.interrupted
	s.mu.Unlock()

	switch {
	case message.Subtype == "success" && !message.IsError:
		return Result{Outcome: Completed, Summary: strings.TrimSpace(message.Result)}
	case message.Subtype == "error_during_execution" && interrupted:
		return Result{Outcome: Interrupted}
	case signedOut(message.Result):
		return Result{Outcome: Failed, Reason: ReasonSignedOut}
	}
	return Result{Outcome: Failed, Reason: ReasonFailed, Detail: firstLine(message.Subtype+": "+message.Result, 200)}
}

// wait reaps the process once its output ends. One that ends without a result
// failed to start or crashed; its error output says which.
func (s *claudeSession) wait() {
	exited := make(chan struct{})
	go func() { s.process.cmd.Wait(); close(exited) }() //nolint:errcheck // the result message, not the exit code, says how it went
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		s.process.kill()
		<-exited
	}

	stderr := s.process.stderr.String()
	switch {
	case sandboxFailure(stderr):
		s.finish(Result{Outcome: Failed, Reason: ReasonSandbox, Detail: firstLine(stderr, 200)})
	case signedOut(stderr):
		s.finish(Result{Outcome: Failed, Reason: ReasonSignedOut})
	default:
		s.finish(Result{Outcome: Failed, Reason: ReasonFailed, Detail: firstLine(stderr, 200)})
	}
	s.closeInput()
	close(s.done)
}

// finish keeps the first result: the run's own, ahead of an exit without one.
func (s *claudeSession) finish(result Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.result == nil {
		s.result = &result
	}
}

// closeInput ends the session: in stream-json mode claude waits for more
// messages until its input closes.
func (s *claudeSession) closeInput() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stdin != nil {
		s.stdin.Close() //nolint:errcheck,gosec // the process may be gone already
		s.stdin = nil
	}
}

func signedOut(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "not logged in") || strings.Contains(text, "please run /login") ||
		strings.Contains(text, "invalid api key") || strings.Contains(text, "oauth token has expired")
}
