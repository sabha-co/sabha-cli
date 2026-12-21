// Command fakeclaude stands in for claude -p in stream-json mode for the task
// tests: it runs the fakeruntime script it's sent and reports like Claude Code.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/sabha-co/sabha-cli/internal/testing/fakeruntime"
)

func main() {
	fakeruntime.Record("claude", nil)
	session := fmt.Sprintf("fake-session-%d", os.Getpid())
	for i, arg := range os.Args {
		if arg == "--resume" && i+1 < len(os.Args) {
			session = os.Args[i+1]
		}
	}

	var mu sync.Mutex
	out := json.NewEncoder(os.Stdout)
	emit := func(message map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		out.Encode(message) //nolint:errcheck,gosec // a test fake
	}
	dir, _ := os.Getwd()
	emit(map[string]any{"type": "system", "subtype": "init", "session_id": session})

	steers := make(chan string, 8)
	interrupted := make(chan struct{})
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT)
	go func() { <-signals; close(interrupted) }()

	script := fakeruntime.Script{
		Dir: dir, Steers: steers, Interrupted: interrupted,
		Status: func(text string) {
			emit(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}})
		},
		Edited: func(path string) {
			emit(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "tool_use", "name": "Write", "input": map[string]any{"file_path": path}}}}})
		},
	}

	input := bufio.NewScanner(os.Stdin)
	input.Buffer(make([]byte, 64<<10), 16<<20)
	started := false
	for input.Scan() {
		var message struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(input.Bytes(), &message) != nil {
			continue
		}
		if started {
			steers <- message.Message.Content
			continue
		}
		started = true
		go func(text string) {
			outcome := script.Run(text)
			switch {
			case outcome.SignedOut:
				emit(map[string]any{"type": "result", "subtype": "success", "is_error": true, "result": "Not logged in · Please run /login", "session_id": session})
			case outcome.Interrupted:
				emit(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "session_id": session})
			default:
				emit(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": outcome.Summary, "session_id": session})
			}
		}(message.Message.Content)
	}
}
