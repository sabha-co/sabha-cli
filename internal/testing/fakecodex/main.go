// Command fakecodex stands in for codex app-server for the task tests: it
// answers the JSON-RPC the connector sends and runs the fakeruntime script in
// each turn, reporting like Codex.
package main

import (
	"bufio"
	"encoding/json"
	"os"
	"sync"

	"github.com/sabha-co/sabha-cli/internal/testing/fakeruntime"
)

type message struct {
	ID     *int            `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func main() {
	var mu sync.Mutex
	out := json.NewEncoder(os.Stdout)
	emit := func(value map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		out.Encode(value) //nolint:errcheck,gosec // a test fake
	}
	reply := func(id *int, result any) { emit(map[string]any{"id": *id, "result": result}) }
	notify := func(method string, params any) { emit(map[string]any{"method": method, "params": params}) }

	dir, _ := os.Getwd()
	steers := make(chan string, 8)
	interrupted := make(chan struct{})
	var once sync.Once
	thread := "fake-thread-1"
	var params map[string]any

	input := bufio.NewScanner(os.Stdin)
	input.Buffer(make([]byte, 64<<10), 16<<20)
	for input.Scan() {
		var request message
		if json.Unmarshal(input.Bytes(), &request) != nil || request.ID == nil {
			continue
		}
		json.Unmarshal(request.Params, &params) //nolint:errcheck,gosec // a test fake
		switch request.Method {
		case "initialize":
			reply(request.ID, map[string]any{})
		case "thread/start", "thread/resume":
			if id, ok := params["threadId"].(string); ok {
				thread = id
			}
			fakeruntime.Record("codex", map[string]any{"method": request.Method, "params": params})
			reply(request.ID, map[string]any{"thread": map[string]any{"id": thread}})
		case "turn/start":
			reply(request.ID, map[string]any{"turn": map[string]any{"id": "turn-1"}})
			text := params["input"].([]any)[0].(map[string]any)["text"].(string)
			go func() {
				script := fakeruntime.Script{
					Dir: dir, Steers: steers, Interrupted: interrupted,
					Status: func(text string) {
						notify("item/completed", map[string]any{"item": map[string]any{"type": "agentMessage", "text": text}})
					},
					Edited: func(path string) {
						notify("item/started", map[string]any{"item": map[string]any{"type": "fileChange", "changes": []any{map[string]any{"path": path}}}})
					},
				}
				outcome := script.Run(text)
				turn := map[string]any{"id": "turn-1", "status": "completed"}
				switch {
				case outcome.SignedOut:
					turn["status"], turn["error"] = "failed", map[string]any{"message": "unauthorized", "codexErrorInfo": "unauthorized"}
				case outcome.Interrupted:
					turn["status"] = "interrupted"
				default:
					notify("item/completed", map[string]any{"item": map[string]any{"type": "agentMessage", "text": outcome.Summary}})
				}
				notify("turn/completed", map[string]any{"threadId": thread, "turn": turn})
			}()
		case "turn/steer":
			steers <- params["input"].([]any)[0].(map[string]any)["text"].(string)
			reply(request.ID, map[string]any{})
		case "turn/interrupt":
			once.Do(func() { close(interrupted) })
			reply(request.ID, map[string]any{})
		default:
			emit(map[string]any{"id": *request.ID, "error": map[string]any{"code": -32601, "message": "unknown method"}})
		}
	}
}
