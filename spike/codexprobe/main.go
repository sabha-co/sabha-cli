// Command codexprobe drives one Codex app-server session for the runtime spike:
// start a thread with a given config, run a turn, optionally steer or interrupt
// it, and log every message to a JSONL file.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type msg struct {
	ID     *json.RawMessage `json:"id,omitempty"`
	Method string           `json:"method,omitempty"`
	Params json.RawMessage  `json:"params,omitempty"`
	Result json.RawMessage  `json:"result,omitempty"`
	Error  json.RawMessage  `json:"error,omitempty"`
}

type probe struct {
	stdin   io.Writer
	log     *os.File
	mu      sync.Mutex
	nextID  int
	waiting map[string]chan msg
	turns   chan msg
	items   []string
	start   time.Time
}

func (p *probe) write(v any) {
	b, _ := json.Marshal(v)
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Fprintf(p.log, "{\"t\":%.1f,\"dir\":\"out\",\"msg\":%s}\n", time.Since(p.start).Seconds(), b)
	p.stdin.Write(append(b, '\n'))
}

func (p *probe) call(method string, params any, timeout time.Duration) (msg, error) {
	p.mu.Lock()
	id := p.nextID
	p.nextID++
	ch := make(chan msg, 1)
	p.waiting[fmt.Sprint(id)] = ch
	p.mu.Unlock()
	p.write(map[string]any{"id": id, "method": method, "params": params})
	select {
	case m := <-ch:
		if len(m.Error) > 0 {
			return m, fmt.Errorf("%s: %s", method, m.Error)
		}
		return m, nil
	case <-time.After(timeout):
		return msg{}, fmt.Errorf("%s: timed out", method)
	}
}

func (p *probe) read(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		p.mu.Lock()
		fmt.Fprintf(p.log, "{\"t\":%.1f,\"dir\":\"in\",\"msg\":%s}\n", time.Since(p.start).Seconds(), line)
		p.mu.Unlock()
		var m msg
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		switch {
		case m.ID != nil && m.Method == "":
			p.mu.Lock()
			ch := p.waiting[strings.Trim(string(*m.ID), "\"")]
			p.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		case m.ID != nil && m.Method != "":
			fmt.Printf("SERVER REQUEST %s %s\n", m.Method, trim(string(m.Params), 300))
			p.write(map[string]any{"id": m.ID, "error": map[string]any{"code": -32000, "message": "declined by spike"}})
		case m.Method == "item/completed":
			p.items = append(p.items, summarize(m.Params))
		case m.Method == "turn/completed":
			p.turns <- m
		case m.Method == "error":
			fmt.Printf("ERROR NOTIFICATION %s\n", trim(string(m.Params), 500))
		}
	}
}

func summarize(raw json.RawMessage) string {
	var v struct {
		Item map[string]any `json:"item"`
	}
	json.Unmarshal(raw, &v)
	t, _ := v.Item["type"].(string)
	switch t {
	case "agentMessage":
		return "AGENT: " + trim(fmt.Sprint(v.Item["text"]), 400)
	case "commandExecution":
		return fmt.Sprintf("CMD: %v -> exit=%v status=%v out=%s", v.Item["command"], v.Item["exitCode"], v.Item["status"], trim(fmt.Sprint(v.Item["aggregatedOutput"]), 300))
	case "fileChange":
		b, _ := json.Marshal(v.Item["changes"])
		return fmt.Sprintf("FILECHANGE status=%v %s", v.Item["status"], trim(string(b), 300))
	case "userMessage", "reasoning":
		return ""
	default:
		b, _ := json.Marshal(v.Item)
		return t + ": " + trim(string(b), 300)
	}
}

func trim(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", "⏎")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func main() {
	cwd := flag.String("cwd", ".", "working directory")
	prompt := flag.String("prompt", "", "first turn")
	cfg := flag.String("config", "{}", "thread config overrides, JSON")
	steerAfter := flag.Int("steer-after", 0, "seconds before steering")
	steerText := flag.String("steer", "", "steer text")
	interruptAfter := flag.Int("interrupt-after", 0, "seconds before interrupting")
	followup := flag.String("followup", "", "second turn on the same thread")
	devFile := flag.String("developer-instructions-file", "", "file passed as developerInstructions")
	out := flag.String("out", "codexprobe.jsonl", "log file")
	timeout := flag.Int("timeout", 180, "seconds per turn")
	flag.Parse()

	logf, err := os.Create(*out)
	if err != nil {
		panic(err)
	}
	cmd := exec.Command("codex", "app-server")
	cmd.Dir = *cwd
	cmd.Stderr = logf
	in, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		panic(err)
	}
	p := &probe{stdin: in, log: logf, waiting: map[string]chan msg{}, turns: make(chan msg, 4), start: time.Now()}
	go p.read(stdout)

	must := func(m msg, err error) msg {
		if err != nil {
			fmt.Println("FAIL", err)
			cmd.Process.Kill()
			os.Exit(1)
		}
		return m
	}
	must(p.call("initialize", map[string]any{"clientInfo": map[string]any{"name": "sabha_spike", "version": "0.0.0"}}, 30*time.Second))
	p.write(map[string]any{"method": "initialized"})
	acct, _ := p.call("account/read", map[string]any{}, 30*time.Second)
	fmt.Println("ACCOUNT", trim(string(acct.Result), 300))

	var config map[string]any
	json.Unmarshal([]byte(*cfg), &config)
	start := map[string]any{"cwd": *cwd, "approvalPolicy": "never", "config": config, "ephemeral": true}
	if *devFile != "" {
		b, err := os.ReadFile(*devFile)
		if err != nil {
			panic(err)
		}
		start["developerInstructions"] = string(b)
	}
	ts := must(p.call("thread/start", start, 60*time.Second))
	fmt.Println("THREAD", trim(string(ts.Result), 900))
	var tr struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	json.Unmarshal(ts.Result, &tr)

	runTurn := func(text string, steerAt, interruptAt int) {
		t := must(p.call("turn/start", map[string]any{"threadId": tr.Thread.ID, "input": []any{map[string]any{"type": "text", "text": text}}}, 60*time.Second))
		var tt struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		json.Unmarshal(t.Result, &tt)
		began := time.Now()
		if steerAt > 0 {
			time.Sleep(time.Duration(steerAt) * time.Second)
			r, err := p.call("turn/steer", map[string]any{"threadId": tr.Thread.ID, "expectedTurnId": tt.Turn.ID, "input": []any{map[string]any{"type": "text", "text": *steerText}}}, 30*time.Second)
			fmt.Println("STEER", err, trim(string(r.Result), 200))
		}
		if interruptAt > 0 {
			time.Sleep(time.Duration(interruptAt) * time.Second)
			r, err := p.call("turn/interrupt", map[string]any{"threadId": tr.Thread.ID, "turnId": tt.Turn.ID}, 30*time.Second)
			fmt.Println("INTERRUPT", err, trim(string(r.Result), 200), "at", time.Since(began).Round(time.Second))
		}
		select {
		case m := <-p.turns:
			fmt.Println("TURN COMPLETED after", time.Since(began).Round(time.Second), trim(string(m.Params), 400))
		case <-time.After(time.Duration(*timeout) * time.Second):
			fmt.Println("TURN TIMED OUT")
		}
	}
	runTurn(*prompt, *steerAfter, *interruptAfter)
	if *followup != "" {
		runTurn(*followup, 0, 0)
	}
	for _, it := range p.items {
		if it != "" {
			fmt.Println(it)
		}
	}
	in.Close()
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		cmd.Process.Kill()
	}
}
