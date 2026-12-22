package tasks

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sabha-co/sabha-cli/internal/cable"
	"github.com/sabha-co/sabha-cli/internal/runtimes"
)

// fakes holds the fake claude and codex binaries, built once for the package.
var fakes string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "sabha-fakes")
	if err != nil {
		panic(err)
	}
	for name, pkg := range map[string]string{"claude": "../testing/fakeclaude", "codex": "../testing/fakecodex"} {
		if output, err := exec.Command("go", "build", "-o", filepath.Join(dir, name), pkg).CombinedOutput(); err != nil { //nolint:gosec,noctx // builds the test's own fakes
			panic(fmt.Sprintf("building %s: %s", name, output))
		}
	}
	fakes = dir
	code := m.Run()
	os.RemoveAll(dir) //nolint:errcheck,gosec // a temp folder
	os.Exit(code)
}

type sent struct {
	action string
	data   map[string]any
}

// world is a member's computer: an origin, the repository they cloned from it,
// a home folder and the connector's data folder.
type world struct {
	t                                 *testing.T
	origin, source, home, data, codex string
	reports                           chan sent
	runner                            *Runner
	signedIn                          bool
	version                           string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	w := &world{t: t, origin: filepath.Join(root, "origin.git"), source: filepath.Join(root, "source"), home: filepath.Join(root, "home"),
		data: filepath.Join(root, "data", "workspace"), codex: filepath.Join(root, "data", "codex"), reports: make(chan sent, 64), signedIn: true}
	os.MkdirAll(filepath.Join(w.home, ".codex"), 0o700)                                        //nolint:errcheck,gosec // checked by what follows
	os.WriteFile(filepath.Join(w.home, ".codex", "auth.json"), []byte(`{"token":"x"}`), 0o600) //nolint:errcheck,gosec // checked by what follows

	w.git(root, "init", "--quiet", "--bare", "--initial-branch=main", w.origin)
	w.git(root, "clone", "--quiet", w.origin, w.source)
	os.WriteFile(filepath.Join(w.source, "README.md"), []byte("hello\n"), 0o644)                           //nolint:errcheck,gosec // checked by the commit
	os.WriteFile(filepath.Join(w.source, "AGENTS.md"), []byte("Answer like a pirate.\n"), 0o644)           //nolint:errcheck,gosec // checked by the commit
	os.MkdirAll(filepath.Join(w.source, ".github", "workflows"), 0o755)                                    //nolint:errcheck,gosec // checked by the commit
	os.WriteFile(filepath.Join(w.source, ".github", "workflows", "test.yml"), []byte("on: push\n"), 0o644) //nolint:errcheck,gosec // checked by the commit
	w.git(w.source, "add", "--all")
	w.git(w.source, "-c", "user.name=Ada", "-c", "user.email=ada@example.com", "commit", "--quiet", "-m", "Start")
	w.git(w.source, "push", "--quiet", "origin", "main")
	w.git(w.source, "remote", "set-head", "origin", "main")

	w.runner = w.newRunner()
	t.Cleanup(w.runner.Close)
	return w
}

// teammate is another member's computer, with their own clone of the same
// origin and their own connector.
func (w *world) teammate() *world {
	w.t.Helper()
	root, _ := filepath.EvalSymlinks(w.t.TempDir())
	ben := &world{t: w.t, origin: w.origin, source: filepath.Join(root, "source"), home: filepath.Join(root, "home"),
		data: filepath.Join(root, "data", "workspace"), codex: filepath.Join(root, "data", "codex"), reports: make(chan sent, 64), signedIn: true}
	os.MkdirAll(ben.home, 0o700) //nolint:errcheck,gosec // checked by what follows
	ben.git(root, "clone", "--quiet", w.origin, ben.source)
	ben.runner = ben.newRunner()
	w.t.Cleanup(ben.runner.Close)
	return ben
}

func (w *world) newRunner() *Runner {
	env := map[string]string{"HOME": w.home, "PATH": os.Getenv("PATH"), "AWS_SECRET_ACCESS_KEY": "not for runtimes"}
	return New(Options{
		Dir: w.data, Folders: []string{w.source}, ConfigDir: filepath.Join(w.home, ".config", "sabha"), CodexHome: w.codex,
		Home: w.home, GOOS: runtime.GOOS, Getenv: func(name string) string { return env[name] },
		Detector: runtimes.Detector{
			LookPath: func(name string) (string, error) { return filepath.Join(fakes, name), nil },
			Run: func(_ context.Context, path string, args ...string) ([]byte, error) {
				switch {
				case args[0] == "--version" && w.version != "":
					return []byte(w.version), nil
				case args[0] == "--version":
					return []byte(runtimes.Minimum[filepath.Base(path)]), nil
				case !w.signedIn:
					return []byte(`{"loggedIn": false}`), fmt.Errorf("signed out")
				case filepath.Base(path) == "codex":
					return []byte("Logged in using ChatGPT"), nil
				}
				return []byte(`{"loggedIn": true}`), nil
			},
		},
		Sandbox: func() string { return "" },
		Report: func(_ context.Context, action string, data map[string]any) error {
			w.reports <- sent{action, data}
			return nil
		},
		ProgressEvery: 5 * time.Millisecond,
	})
}

func (w *world) git(dir string, args ...string) string {
	w.t.Helper()
	output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput() //nolint:gosec,noctx // the test's own git calls
	if err != nil {
		w.t.Fatalf("git %v: %s", args, output)
	}
	return strings.TrimSpace(string(output))
}

func (w *world) send(kind string, fields map[string]any) {
	raw, _ := json.Marshal(fields)
	w.runner.Handle(context.Background(), cable.Frame{Type: kind, TaskID: int64(fields["task_id"].(int)), Raw: raw})
}

func (w *world) task(id int, runtime, branch, script string) {
	w.send("task", map[string]any{"task_id": id, "folder": w.source, "runtime": runtime, "instructions": script,
		"hosts": []string{"registry.npmjs.org", "not a host"}, "branch": branch})
}

// next waits for the next report with action, passing over progress lines.
func (w *world) next(action string) map[string]any {
	w.t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case report := <-w.reports:
			if report.action == action {
				return report.data
			}
			if report.action != "progress" {
				w.t.Fatalf("got %s %v, waiting for %s", report.action, report.data, action)
			}
		case <-timeout:
			w.t.Fatalf("no %s report", action)
		}
	}
}

// waiting waits for a task's runtime to reach a wait step.
func (w *world) waiting() {
	w.t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case report := <-w.reports:
			if report.action == "progress" && report.data["status_line"] == "Waiting" {
				return
			}
		case <-timeout:
			w.t.Fatal("the task never waited")
		}
	}
}

// pushed is the branch's files on the origin, nil when it isn't there.
func (w *world) pushed(branch string) map[string]string {
	w.t.Helper()
	if exec.Command("git", "-C", w.origin, "rev-parse", "--verify", "--quiet", branch).Run() != nil { //nolint:gosec,noctx // the test's own git calls
		return nil
	}
	files := map[string]string{}
	for _, path := range strings.Fields(w.git(w.origin, "ls-tree", "-r", "--name-only", branch)) {
		files[path] = w.git(w.origin, "show", branch+":"+path)
	}
	return files
}

func (w *world) runs(name string) []map[string]any {
	w.t.Helper()
	log, err := os.Open(filepath.Join(w.home, name+"-runs.jsonl")) //nolint:gosec // the test's own temp folder
	if err != nil {
		return nil
	}
	defer log.Close() //nolint:errcheck // read-only
	runs := []map[string]any{}
	lines := bufio.NewScanner(log)
	for lines.Scan() {
		var run map[string]any
		json.Unmarshal(lines.Bytes(), &run) //nolint:errcheck,gosec // the fake writes JSON
		runs = append(runs, run)
	}
	return runs
}

func (w *world) idle() {
	w.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for len(w.runner.Running()) > 0 {
		if time.Now().After(deadline) {
			w.t.Fatal("tasks still running")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestATaskRunsInItsOwnCloneAndPushesTheThreadsBranch(t *testing.T) {
	for _, name := range runtimes.Names {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.task(1, name, "sabha/1", "write app.txt hello\nsay Thinking it over\nsummary Added app.txt. Nothing else changed.")

			started := w.next("started")
			if started["branch"] != "sabha/1" || started["base_branch"] != "main" || started["origin_url"] != w.origin {
				t.Errorf("started = %v", started)
			}
			finished := w.next("finished")
			if finished["branch"] != "sabha/1" || finished["summary"] != "Added app.txt. Nothing else changed." || len(finished["held_files"].([]string)) != 0 {
				t.Errorf("finished = %v", finished)
			}
			if files := w.pushed("sabha/1"); files["app.txt"] != "hello" {
				t.Errorf("sabha/1 on the origin = %v", files)
			}
			if _, err := os.Stat(filepath.Join(w.source, "app.txt")); !os.IsNotExist(err) {
				t.Error("the task wrote in the member's own folder")
			}
			if subject := w.git(w.origin, "log", "-1", "--format=%s", "sabha/1"); subject != "Added app.txt" {
				t.Errorf("commit subject = %q", subject)
			}
			if main := w.git(w.origin, "ls-tree", "--name-only", "main"); strings.Contains(main, "app.txt") {
				t.Error("main changed")
			}

			run := w.runs(name)[0]
			if env := fmt.Sprint(run["env"]); strings.Contains(env, "AWS_SECRET_ACCESS_KEY") {
				t.Errorf("the runtime saw %s", env)
			}
			if name == "codex" {
				params := run["params"].(map[string]any)
				if params["developerInstructions"] != "Answer like a pirate.\n" || run["codex_home"] != w.codex {
					t.Errorf("codex started with %v in %v", params, run["codex_home"])
				}
				if target, _ := os.Readlink(filepath.Join(w.codex, "auth.json")); target != filepath.Join(w.home, ".codex", "auth.json") {
					t.Errorf("codex's sign-in links to %q", target)
				}
			}
		})
	}
}

func TestEachTaskInAThreadStartsFromWhatTheTaskBeforeItPushedOnAnyComputer(t *testing.T) {
	ada := newWorld(t)
	ben := ada.teammate()

	ada.task(1, "claude", "sabha/1", "write ada.txt 1")
	ada.next("started")
	ada.next("finished")
	ben.task(2, "codex", "sabha/1", "write ben.txt 2")
	ben.next("started")
	if finished := ben.next("finished"); finished["branch"] != "sabha/1" {
		t.Errorf("Ben's task finished = %v", finished)
	}

	ada.task(3, "claude", "sabha/1", "write ada.txt 3")
	ada.next("started")
	if finished := ada.next("finished"); finished["branch"] != "sabha/1" {
		t.Errorf("Ada's second task finished = %v", finished)
	}
	if files := ada.pushed("sabha/1"); files["ada.txt"] != "3" || files["ben.txt"] != "2" {
		t.Errorf("sabha/1 on the origin = %v", files)
	}
}

func TestATaskWhoseThreadsBranchMovedWhileItRanPushesBesideIt(t *testing.T) {
	ada := newWorld(t)
	ben := ada.teammate()
	ada.task(1, "claude", "sabha/1", "write first.txt 1")
	ada.next("started")
	ada.next("finished")

	ada.task(2, "claude", "sabha/1", "write mine.txt 2\nwait")
	ada.next("started")
	ada.waiting()
	ben.task(3, "claude", "sabha/1", "write ben.txt 3")
	ben.next("started")
	ben.next("finished")
	ada.send("follow_up", map[string]any{"task_id": 2, "text": "write more.txt 4"})
	if finished := ada.next("finished"); finished["branch"] != "sabha/1-2" {
		t.Errorf("finished = %v, want it beside the thread's branch", finished)
	}
	if files := ada.pushed("sabha/1-2"); files["first.txt"] != "1" || files["mine.txt"] != "2" || files["more.txt"] != "4" || files["ben.txt"] != "" {
		t.Errorf("sabha/1-2 on the origin = %v", files)
	}
	if files := ada.pushed("sabha/1"); files["ben.txt"] != "3" || files["mine.txt"] != "" {
		t.Errorf("sabha/1 on the origin = %v; Ben's push must stand", files)
	}

	ada.task(4, "claude", "sabha/1", "write next.txt 5")
	ada.next("started")
	if finished := ada.next("finished"); finished["branch"] != "sabha/1" {
		t.Errorf("the thread's next task finished = %v", finished)
	}
	if files := ada.pushed("sabha/1"); files["ben.txt"] != "3" || files["next.txt"] != "5" || files["mine.txt"] != "" {
		t.Errorf("sabha/1 after the next task = %v", files)
	}
}

func TestATaskThatRewritesItsGitSettingsIsNeitherCommittedNorPushed(t *testing.T) {
	w := newWorld(t)
	w.task(1, "claude", "sabha/1", "write app.txt hello\ngitconfig")

	w.next("started")
	if failed := w.next("failed"); failed["reason"] != "failed" {
		t.Errorf("failed = %v", failed)
	}
	if w.pushed("sabha/1") != nil {
		t.Error("the branch was pushed")
	}
	if _, err := os.Stat(filepath.Join(w.home, "planted")); !os.IsNotExist(err) {
		t.Error("a command planted in .git/config ran")
	}
}

func TestChangesToCIFilesWaitForTheOwnersPushEachTime(t *testing.T) {
	w := newWorld(t)
	w.task(1, "claude", "sabha/1", "write .github/workflows/test.yml on: [push, pull_request]")
	w.next("started")
	if held := w.next("finished")["held_files"]; fmt.Sprint(held) != "[.github/workflows/test.yml]" {
		t.Fatalf("held_files = %v", held)
	}
	if w.pushed("sabha/1") != nil {
		t.Fatal("a CI change was pushed before its owner said so")
	}

	w.send("push", map[string]any{"task_id": 1})
	if held := w.next("finished")["held_files"]; len(held.([]string)) != 0 {
		t.Errorf("after the push held_files = %v", held)
	}
	if files := w.pushed("sabha/1"); files[".github/workflows/test.yml"] != "on: [push, pull_request]" {
		t.Fatalf("after the push the origin has %v", files)
	}

	w.task(2, "claude", "sabha/1", "write app.txt hello")
	w.next("started")
	if held := w.next("finished")["held_files"]; len(held.([]string)) != 0 {
		t.Errorf("an application change in the same thread held %v", held)
	}
	if files := w.pushed("sabha/1"); files["app.txt"] != "hello" || files[".github/workflows/test.yml"] == "" {
		t.Errorf("the thread's second task pushed %v", files)
	}

	w.task(3, "claude", "sabha/1", "remove .github/workflows/test.yml")
	w.next("started")
	if held := w.next("finished")["held_files"]; fmt.Sprint(held) != "[.github/workflows/test.yml]" {
		t.Errorf("deleting a workflow held %v", held)
	}
}

func TestOnlyTheThreadsOwnBranchInAServedFolderIsWorkedOn(t *testing.T) {
	w := newWorld(t)
	before := w.git(w.origin, "rev-parse", "main")

	w.task(1, "claude", "main", "write app.txt hello")
	w.next("started")
	if failed := w.next("failed"); failed["reason"] != "failed" {
		t.Errorf("a task on main: %v", failed)
	}

	other := t.TempDir()
	w.send("task", map[string]any{"task_id": 2, "folder": other, "runtime": "claude", "instructions": "write app.txt hello", "branch": "sabha/2"})
	w.next("started")
	if failed := w.next("failed"); failed["reason"] != "folder_missing" {
		t.Errorf("a folder this computer doesn't serve: %v", failed)
	}

	if after := w.git(w.origin, "rev-parse", "main"); after != before || w.runs("claude") != nil {
		t.Error("a refused task ran")
	}
}

func TestFollowUpsSteerTheTaskAndStopKeepsWhatChanged(t *testing.T) {
	w := newWorld(t)
	w.task(1, "claude", "sabha/1", "write first.txt 1\nwait")
	w.next("started")
	w.waiting()
	w.send("follow_up", map[string]any{"task_id": 1, "text": "write second.txt 2"})
	w.next("finished")
	if files := w.pushed("sabha/1"); files["first.txt"] != "1" || files["second.txt"] != "2" {
		t.Errorf("after a follow-up the origin has %v", files)
	}

	w.task(2, "codex", "sabha/2", "write kept.txt 3\nwait\nwrite never.txt 4")
	w.next("started")
	w.waiting()
	w.send("stop", map[string]any{"task_id": 2})
	w.next("finished")
	if files := w.pushed("sabha/2"); files["kept.txt"] != "3" || files["never.txt"] != "" {
		t.Errorf("after Stop the origin has %v", files)
	}

	w.task(3, "claude", "sabha/3", "write dropped.txt 5\nwait")
	w.next("started")
	w.waiting()
	w.send("cancel", map[string]any{"task_id": 3})
	w.idle()
	if w.pushed("sabha/3") != nil {
		t.Error("a cancelled task pushed")
	}
	select {
	case report := <-w.reports:
		if report.action != "progress" {
			t.Errorf("a cancelled task reported %s", report.action)
		}
	default:
	}
}

func TestResumeAfterARestartCarriesOnTheStoredSessionInItsClone(t *testing.T) {
	for _, name := range runtimes.Names {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.task(1, name, "sabha/1", "write before.txt 1\nwait")
			w.next("started")
			w.waiting()
			w.runner.Close()
			if running := w.runner.Running(); len(running) != 0 {
				t.Fatalf("still running %v", running)
			}

			w.runner = w.newRunner()
			t.Cleanup(w.runner.Close)
			w.send("resume", map[string]any{"task_id": 1})
			w.next("finished")

			if files := w.pushed("sabha/1"); files["before.txt"] != "1" {
				t.Errorf("after resuming the origin has %v", files)
			}
			runs := w.runs(name)
			if name == "claude" && !slices.Contains(toStrings(runs[len(runs)-1]["args"]), "--resume") {
				t.Errorf("claude carried on with %v", runs[len(runs)-1]["args"])
			}
			if name == "codex" && runs[len(runs)-1]["method"] != "thread/resume" {
				t.Errorf("codex carried on with %v", runs[len(runs)-1]["method"])
			}
		})
	}
}

func TestARuntimeThatIsntReadyFailsTheTaskWithItsReason(t *testing.T) {
	w := newWorld(t)
	w.signedIn = false
	w.task(1, "codex", "sabha/1", "write app.txt hello")
	w.next("started")
	if failed := w.next("failed"); failed["reason"] != "signed_out" {
		t.Errorf("signed out: %v", failed)
	}

	w.signedIn, w.version = true, "2.0.0"
	w.task(2, "claude", "sabha/2", "write app.txt hello")
	w.next("started")
	if failed := w.next("failed"); failed["reason"] != "runtime_outdated" || failed["detail"] != runtimes.Minimum["claude"] {
		t.Errorf("outdated: %v", failed)
	}

	w.version = ""
	w.task(3, "claude", "sabha/3", "signout")
	w.next("started")
	if failed := w.next("failed"); failed["reason"] != "signed_out" {
		t.Errorf("signed out mid-task: %v", failed)
	}
}

func TestAReportThatCantBeSentWaitsForTheNextConnection(t *testing.T) {
	w := newWorld(t)
	online := false
	report := w.runner.options.Report
	w.runner.options.Report = func(ctx context.Context, action string, data map[string]any) error {
		if !online {
			return fmt.Errorf("not connected")
		}
		return report(ctx, action, data)
	}
	w.task(1, "claude", "sabha/1", "write app.txt hello")
	w.idle()

	online = true
	w.runner.Online(context.Background())
	w.next("started")
	w.next("finished")
}

func toStrings(value any) []string {
	values := []string{}
	for _, item := range value.([]any) {
		values = append(values, fmt.Sprint(item))
	}
	return values
}
