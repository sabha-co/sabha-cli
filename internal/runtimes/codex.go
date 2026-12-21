package runtimes

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sabha-co/sabha-cli/internal/version"
)

// codexSession drives one Codex thread through codex app-server's JSON-RPC
// over stdio, in the connector's own Codex home, so the member's MCP servers,
// hooks and plugins never join a task.
type codexSession struct {
	process *process
	update  func(Update)
	clone   string

	mu       sync.Mutex
	stdin    io.WriteCloser
	nextID   int
	waiting  map[int]chan codexMessage
	thread   string
	turn     string
	last     string
	result   *Result
	finished chan struct{}
	done     chan struct{}
}

type codexMessage struct {
	ID     *int            `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

const codexCallTimeout = time.Minute

func startCodex(ctx context.Context, l Launch, update func(Update)) (Session, error) {
	if err := prepareCodexHome(l.CodexHome, l.MemberCodexHome); err != nil {
		return nil, fmt.Errorf("preparing Codex's home: %w", err)
	}
	l.Env = append(append([]string{}, l.Env...), "CODEX_HOME="+l.CodexHome)

	p := newProcess(l, "app-server")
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

	s := &codexSession{process: p, update: update, clone: l.Clone, stdin: stdin, waiting: map[int]chan codexMessage{},
		finished: make(chan struct{}), done: make(chan struct{})}
	go s.read(stdout)
	go s.wait()

	if err := s.begin(ctx, l); err != nil {
		s.Kill()
		<-s.done
		return nil, err
	}
	return s, nil
}

func (s *codexSession) begin(ctx context.Context, l Launch) error {
	if _, err := s.call(ctx, "initialize", map[string]any{"clientInfo": map[string]any{"name": "sabha", "version": version.Version}}); err != nil {
		return err
	}
	if err := s.notify("initialized"); err != nil {
		return err
	}

	method := "thread/start"
	if l.Resume != "" {
		method = "thread/resume"
	}
	started, err := s.call(ctx, method, CodexThread(l))
	if err != nil {
		return err
	}
	var thread struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if json.Unmarshal(started, &thread) != nil || thread.Thread.ID == "" {
		return errors.New("codex started no thread")
	}
	s.mu.Lock()
	s.thread = thread.Thread.ID
	s.mu.Unlock()
	s.update(Update{Session: thread.Thread.ID})

	turn, err := s.call(ctx, "turn/start", map[string]any{"threadId": thread.Thread.ID, "input": textInput(l.Prompt)})
	if err != nil {
		return err
	}
	var begun struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	json.Unmarshal(turn, &begun) //nolint:errcheck,gosec // an id missing here comes with turn/started
	s.setTurn(begun.Turn.ID)
	return nil
}

func (s *codexSession) Steer(text string) error {
	s.mu.Lock()
	thread, turn := s.thread, s.turn
	s.mu.Unlock()
	_, err := s.call(context.Background(), "turn/steer", map[string]any{"threadId": thread, "expectedTurnId": turn, "input": textInput(text)})
	return err
}

func (s *codexSession) Interrupt() error {
	s.mu.Lock()
	thread, turn := s.thread, s.turn
	s.mu.Unlock()
	_, err := s.call(context.Background(), "turn/interrupt", map[string]any{"threadId": thread, "turnId": turn})
	return err
}

func (s *codexSession) Kill() { s.process.kill() }

func (s *codexSession) Wait() Result {
	<-s.done
	return *s.result
}

func (s *codexSession) setTurn(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	s.turn = id
	s.mu.Unlock()
}

func (s *codexSession) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	s.mu.Lock()
	id := s.nextID
	s.nextID++
	reply := make(chan codexMessage, 1)
	s.waiting[id] = reply
	s.mu.Unlock()

	if err := s.write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case message := <-reply:
		if len(message.Error) > 0 {
			return nil, fmt.Errorf("%s: %s", method, message.Error)
		}
		return message.Result, nil
	case <-s.done:
		return nil, fmt.Errorf("%s: codex exited", method)
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(codexCallTimeout):
		return nil, fmt.Errorf("%s: no answer from codex", method)
	}
}

func (s *codexSession) notify(method string) error {
	return s.write(map[string]any{"method": method})
}

func (s *codexSession) write(message any) error {
	line, err := json.Marshal(message)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stdin == nil {
		return errors.New("codex has ended")
	}
	_, err = s.stdin.Write(append(line, '\n'))
	return err
}

func (s *codexSession) read(stdout io.Reader) {
	lines := bufio.NewScanner(stdout)
	lines.Buffer(make([]byte, 64<<10), 64<<20)
	for lines.Scan() {
		var message codexMessage
		if json.Unmarshal(lines.Bytes(), &message) != nil {
			continue
		}
		switch {
		case message.ID != nil && message.Method == "":
			s.mu.Lock()
			reply := s.waiting[*message.ID]
			delete(s.waiting, *message.ID)
			s.mu.Unlock()
			if reply != nil {
				reply <- message
			}
		case message.ID != nil:
			// A request for approval: with approvalPolicy never none should come,
			// and anything that does is declined.
			s.write(map[string]any{"id": *message.ID, "error": map[string]any{"code": -32000, "message": "declined by sabha"}}) //nolint:errcheck,gosec // codex may be gone
		default:
			s.notification(message.Method, message.Params)
		}
	}
}

type codexItem struct {
	Type           string `json:"type"`
	Text           string `json:"text"`
	Command        string `json:"command"`
	CommandActions []struct {
		Command string `json:"command"`
	} `json:"commandActions"`
	Changes []struct {
		Path string `json:"path"`
	} `json:"changes"`
}

func (s *codexSession) notification(method string, params json.RawMessage) {
	switch method {
	case "turn/started":
		var started struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(params, &started) == nil {
			s.setTurn(started.Turn.ID)
		}
	case "item/started", "item/completed":
		var event struct {
			Item codexItem `json:"item"`
		}
		if json.Unmarshal(params, &event) != nil {
			return
		}
		if status := s.status(method, event.Item); status != "" {
			s.update(Update{Status: status})
		}
	case "turn/completed":
		var completed struct {
			Turn struct {
				Status string `json:"status"`
				Error  *struct {
					Message string          `json:"message"`
					Info    json.RawMessage `json:"codexErrorInfo"`
				} `json:"error"`
			} `json:"turn"`
		}
		json.Unmarshal(params, &completed) //nolint:errcheck,gosec // an unreadable completion is a failure below
		s.finish(s.resultOf(completed.Turn.Status, completed.Turn.Error))
		s.closeInput()
	}
	// Other notifications (MCP status, token counts, reasoning) say nothing
	// the thread needs, and new kinds arrive with Codex's releases.
}

func (s *codexSession) status(method string, item codexItem) string {
	switch {
	case method == "item/started" && item.Type == "commandExecution":
		command := item.Command
		if len(item.CommandActions) > 0 && item.CommandActions[0].Command != "" {
			command = item.CommandActions[0].Command
		}
		return "Running " + firstLine(command, 160)
	case method == "item/started" && item.Type == "fileChange" && len(item.Changes) > 0:
		return "Editing " + relative(s.clone, item.Changes[0].Path)
	case method == "item/completed" && item.Type == "agentMessage":
		s.mu.Lock()
		s.last = strings.TrimSpace(item.Text)
		s.mu.Unlock()
		return firstLine(item.Text, 200)
	}
	return ""
}

func (s *codexSession) resultOf(status string, failure *struct {
	Message string          `json:"message"`
	Info    json.RawMessage `json:"codexErrorInfo"`
}) Result {
	s.mu.Lock()
	summary := s.last
	s.mu.Unlock()

	switch status {
	case "completed":
		return Result{Outcome: Completed, Summary: summary}
	case "interrupted":
		return Result{Outcome: Interrupted, Summary: summary}
	}
	if failure != nil {
		info := strings.Trim(string(failure.Info), `"`)
		switch info {
		case "unauthorized":
			return Result{Outcome: Failed, Reason: ReasonSignedOut}
		case "sandboxError":
			return Result{Outcome: Failed, Reason: ReasonSandbox, Detail: firstLine(failure.Message, 200)}
		}
		return Result{Outcome: Failed, Reason: ReasonFailed, Detail: firstLine(failure.Message, 200)}
	}
	return Result{Outcome: Failed, Reason: ReasonFailed, Detail: "codex ended its turn as " + firstLine(status, 40)}
}

// wait reaps codex. Its turn's completion is the result; exiting without one
// is a failure its error output explains.
func (s *codexSession) wait() {
	exited := make(chan struct{})
	// The turn's status, not the exit code, says how it went.
	go func() { _ = s.process.cmd.Wait(); close(exited) }()

	select {
	case <-exited:
	case <-s.finished:
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			s.process.kill()
			<-exited
		}
	}

	stderr := s.process.stderr.String()
	switch {
	case sandboxFailure(stderr):
		s.finish(Result{Outcome: Failed, Reason: ReasonSandbox, Detail: firstLine(stderr, 200)})
	default:
		s.finish(Result{Outcome: Failed, Reason: ReasonFailed, Detail: firstLine(stderr, 200)})
	}
	s.closeInput()
	close(s.done)
}

func (s *codexSession) finish(result Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.result == nil {
		s.result = &result
		close(s.finished)
	}
}

func (s *codexSession) closeInput() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stdin != nil {
		s.stdin.Close() //nolint:errcheck,gosec // codex may be gone already
		s.stdin = nil
	}
}

func textInput(text string) []any {
	return []any{map[string]any{"type": "text", "text": text}}
}

// prepareCodexHome gives Codex a home of its own holding only a link to the
// member's sign-in. If Codex refreshed the sign-in and replaced the link with
// a file, that newer sign-in goes back to the member's home first.
func prepareCodexHome(home, member string) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	link := filepath.Join(home, "auth.json")
	target := filepath.Join(member, "auth.json")

	if info, err := os.Lstat(link); err == nil && info.Mode().IsRegular() {
		if theirs, err := os.Stat(target); err != nil || info.ModTime().After(theirs.ModTime()) {
			refreshed, err := os.ReadFile(link) //nolint:gosec // the connector's own Codex home
			if err != nil {
				return err
			}
			if err := os.WriteFile(target, refreshed, 0o600); err != nil { //nolint:gosec // the member's own Codex sign-in, put back where Codex keeps it
				return err
			}
		}
	}
	if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Symlink(target, link)
}
