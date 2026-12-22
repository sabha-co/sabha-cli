// Package tasks runs the coding tasks Sabha sends to this computer: each in
// its thread's own clone, under its runtime's strict sandbox, then committed
// and pushed by the connector, never by the runtime.
package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sabha-co/sabha-cli/internal/cable"
	"github.com/sabha-co/sabha-cli/internal/folders"
	"github.com/sabha-co/sabha-cli/internal/runtimes"
)

// Options is what a Runner reaches outside itself.
type Options struct {
	// Dir is this workspace's data folder; clones and task records live in it.
	Dir string
	// Folders are the repositories this computer serves, as the config names
	// them; a task for any other is refused.
	Folders []string
	// ConfigDir holds sabha's credential; CodexHome is the connector's own
	// Codex home. No runtime may read either.
	ConfigDir, CodexHome string
	Home                 string
	GOOS                 string
	Detector             runtimes.Detector
	Getenv               func(string) string
	// Sandbox names what the runtimes' sandbox is missing here, "" when ready.
	Sandbox func() string
	// Report sends an action to Sabha over the socket.
	Report func(ctx context.Context, action string, data map[string]any) error
	Logger *slog.Logger
	// ProgressEvery is the most often a task's status line is sent.
	ProgressEvery time.Duration
}

// Runner runs a workspace's tasks.
type Runner struct {
	options Options
	store   Store

	mu      sync.Mutex
	active  map[int64]*job
	clones  map[string]*sync.Mutex
	pending []report
	closed  bool
	work    sync.WaitGroup
}

// job is a task this run of the connector holds.
type job struct {
	mu        sync.Mutex
	record    Record
	session   runtimes.Session
	steers    []string
	stopping  bool
	cancelled bool
	closing   bool
	status    string
}

type report struct {
	action string
	data   map[string]any
}

// New returns a Runner for options.
func New(options Options) *Runner {
	if options.ProgressEvery == 0 {
		options.ProgressEvery = time.Second
	}
	if options.Logger == nil {
		options.Logger = slog.New(slog.DiscardHandler)
	}
	return &Runner{options: options, store: Store{Dir: filepath.Join(options.Dir, "tasks")},
		active: map[int64]*job{}, clones: map[string]*sync.Mutex{}}
}

// The frames Sabha sends about a task.
type taskFrame struct {
	TaskID       int64    `json:"task_id"`
	Folder       string   `json:"folder"`
	Runtime      string   `json:"runtime"`
	Instructions string   `json:"instructions"`
	Hosts        []string `json:"hosts"`
	BaseBranch   string   `json:"base_branch"`
	Branch       string   `json:"branch"`
	Text         string   `json:"text"`
}

// Handle acts on one frame from Sabha. Long work runs on its own, so the
// socket keeps reading.
func (r *Runner) Handle(ctx context.Context, frame cable.Frame) {
	var task taskFrame
	if json.Unmarshal(frame.Raw, &task) != nil || task.TaskID <= 0 {
		return
	}

	switch frame.Type {
	case "task":
		r.spawn(func() { r.start(ctx, task) })
	case "follow_up":
		r.followUp(task.TaskID, task.Text)
	case "stop":
		r.stop(ctx, task.TaskID)
	case "resume":
		r.resume(ctx, task.TaskID)
	case "push":
		r.spawn(func() { r.pushHeld(ctx, task.TaskID) })
	case "cancel":
		r.cancel(task.TaskID)
	}
	// Frames of other types are from a newer Sabha; there's nothing to do.
}

// Running names the tasks this run of the connector is working on.
func (r *Runner) Running() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]int64, 0, len(r.active))
	for id := range r.active {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Online sends the reports Sabha missed while the socket was down.
func (r *Runner) Online(ctx context.Context) {
	r.mu.Lock()
	pending := r.pending
	r.pending = nil
	r.mu.Unlock()
	for _, waiting := range pending {
		r.send(ctx, waiting.action, waiting.data, true)
	}
}

// Close ends every running runtime without pushing, keeping the tasks so a
// later run can carry them on.
func (r *Runner) Close() { r.end(false) }

// Abandon ends every running runtime without pushing, for good: Sabha refused
// this computer, so none of its tasks will be carried on.
func (r *Runner) Abandon() { r.end(true) }

func (r *Runner) end(cancel bool) {
	r.mu.Lock()
	r.closed = true
	jobs := make([]*job, 0, len(r.active))
	for _, held := range r.active {
		jobs = append(jobs, held)
	}
	r.mu.Unlock()

	for _, held := range jobs {
		held.mu.Lock()
		held.closing = true
		held.cancelled = held.cancelled || cancel
		session := held.session
		held.mu.Unlock()
		if session != nil {
			session.Kill()
		}
	}
	r.work.Wait()
}

func (r *Runner) spawn(work func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.work.Add(1)
	go func() {
		defer r.work.Done()
		work()
	}()
}

// hold claims a task for this run, and false if it's already held.
func (r *Runner) hold(id int64) (*job, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.active[id] != nil {
		return nil, false
	}
	held := &job{}
	r.active[id] = held
	return held, true
}

func (r *Runner) release(id int64) {
	r.mu.Lock()
	delete(r.active, id)
	r.mu.Unlock()
}

func (r *Runner) held(id int64) *job {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active[id]
}

// cloneLock serializes the tasks of one thread, which share a clone.
func (r *Runner) cloneLock(branch string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.clones[branch] == nil {
		r.clones[branch] = &sync.Mutex{}
	}
	return r.clones[branch]
}

// start runs a new task, or carries on one this computer already holds.
func (r *Runner) start(ctx context.Context, task taskFrame) {
	held, ok := r.hold(task.TaskID)
	if !ok {
		return
	}
	defer r.release(task.TaskID)

	if record, ok := r.store.Load(task.TaskID); ok {
		if record.finished() {
			r.reportEnd(ctx, record)
			return
		}
		held.record = record
		r.run(ctx, held, carryOn, false)
		return
	}

	record, reason, detail := r.accept(ctx, task)
	held.record = record
	r.send(ctx, "started", map[string]any{"task_id": record.ID, "branch": record.Branch, "base_branch": record.Base,
		"origin_url": folders.WithoutSignIn(record.Origin)}, true)
	if reason != "" {
		r.fail(ctx, held, reason, detail)
		return
	}
	r.save(held.record)
	r.run(ctx, held, prompt(task.Instructions), true)
}

// accept checks a task before it runs: a runtime and folder this computer
// offers, a branch of Sabha's own, and a runtime ready to run sandboxed.
func (r *Runner) accept(ctx context.Context, task taskFrame) (Record, string, string) {
	record := Record{ID: task.TaskID, Runtime: task.Runtime, Branch: task.Branch, Base: task.BaseBranch, Hosts: validHosts(task.Hosts), State: stateRunning}

	if !slices.Contains(runtimes.Names, task.Runtime) || !BranchFormat.MatchString(task.Branch) ||
		(task.BaseBranch != "" && !validBranchName(ctx, task.BaseBranch)) {
		return record, runtimes.ReasonFailed, ""
	}
	folder, ok := r.served(task.Folder)
	if !ok {
		return record, runtimes.ReasonFolder, ""
	}
	if _, err := os.Stat(filepath.Join(folder, ".git")); err != nil {
		return record, runtimes.ReasonFolder, ""
	}
	record.Folder = folder

	runtime := r.runtime(ctx, task.Runtime)
	switch {
	case !runtime.Installed:
		return record, runtimes.ReasonFailed, ""
	case runtimes.Outdated(runtime):
		return record, runtimes.ReasonOutdated, runtimes.Minimum[runtime.Name]
	case !runtime.SignedIn:
		return record, runtimes.ReasonSignedOut, ""
	}
	if missing := r.options.Sandbox(); missing != "" {
		return record, runtimes.ReasonSandbox, missing
	}

	record.Origin = originOf(ctx, folder)
	if record.Origin == "" {
		return record, runtimes.ReasonFailed, "the folder has no origin to push to"
	}
	if record.Base == "" {
		record.Base = defaultBranch(ctx, folder)
	}
	return record, "", ""
}

// served resolves a frame's folder to one this computer offers.
func (r *Runner) served(folder string) (string, bool) {
	want := r.absolute(folder)
	for _, offered := range r.options.Folders {
		if path := r.absolute(offered); path == want {
			return path, true
		}
	}
	return "", false
}

func (r *Runner) absolute(folder string) string {
	if folder == "~" {
		folder = r.options.Home
	} else if rest, ok := strings.CutPrefix(folder, "~/"); ok {
		folder = filepath.Join(r.options.Home, rest)
	}
	if !filepath.IsAbs(folder) {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(folder); err == nil {
		return resolved
	}
	return filepath.Clean(folder)
}

func (r *Runner) runtime(ctx context.Context, name string) runtimes.Runtime {
	for _, found := range r.options.Detector.Detect(ctx) {
		if found.Name == name {
			return found
		}
	}
	return runtimes.Runtime{Name: name}
}

// hostFormat is a host name, or a wildcard over its subdomains.
var hostFormat = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

func validHosts(hosts []string) []string {
	valid := []string{}
	for _, host := range hosts {
		if host = strings.ToLower(strings.TrimSpace(host)); hostFormat.MatchString(host) && !slices.Contains(valid, host) {
			valid = append(valid, host)
		}
	}
	return valid
}

// What a runtime is told: the task, and that the connector commits for it.
func prompt(instructions string) string {
	return instructions + "\n\nWork only in this repository. Don't commit or push: your changes are committed and pushed for you when you finish. End with a short summary of what you changed."
}

const carryOn = "Carry on with the task from where you stopped, then end with a short summary of what you changed."

// run works the task through its runtime, then commits and pushes, or holds
// the push, or reports why it failed. A fresh task starts its clone over from
// the thread's branch; one carried on keeps what it had done.
func (r *Runner) run(ctx context.Context, held *job, text string, fresh bool) {
	lock := r.cloneLock(held.record.Branch)
	lock.Lock()
	defer lock.Unlock()

	dir := filepath.Join(r.options.Dir, "clones", strings.ReplaceAll(held.record.Branch, "/", "-"))
	start, err := prepareClone(ctx, dir, held.record, fresh)
	if err != nil {
		r.options.Logger.Warn("preparing the task's clone", "task", held.record.ID, "error", err)
		r.fail(ctx, held, runtimes.ReasonFailed, "")
		return
	}
	clone, err := filepath.EvalSymlinks(dir)
	if err != nil {
		r.fail(ctx, held, runtimes.ReasonFailed, "")
		return
	}
	held.record.Clone, held.record.Start = clone, start
	r.save(held.record)

	result, ok := r.runRuntime(ctx, held, text)
	if !ok {
		return
	}

	held.mu.Lock()
	stopping, cancelled, closing := held.stopping, held.cancelled, held.closing
	held.mu.Unlock()
	switch {
	case cancelled:
		held.record.State = stateCancelled
		r.save(held.record)
	case closing:
		// The connector is shutting down: the task stays running here, and
		// Sabha pauses it until it's resumed or stopped.
	case result.Outcome == runtimes.Completed || result.Outcome == runtimes.Interrupted && stopping:
		r.deliver(ctx, held, result.Summary)
	case result.Outcome == runtimes.Interrupted:
		r.fail(ctx, held, runtimes.ReasonFailed, "")
	default:
		r.fail(ctx, held, result.Reason, result.Detail)
	}
}

// runRuntime runs the runtime on the clone until it ends, reporting its status
// lines at most once each ProgressEvery and steering in follow-ups.
func (r *Runner) runRuntime(ctx context.Context, held *job, text string) (runtimes.Result, bool) {
	taskDir, err := r.store.TaskDir(held.record.ID)
	if err != nil {
		r.fail(ctx, held, runtimes.ReasonFailed, "")
		return runtimes.Result{}, false
	}
	launch := runtimes.Launch{
		Clone: held.record.Clone, Prompt: text, Hosts: held.record.Hosts, Resume: held.record.Session, TaskDir: taskDir,
		CodexHome: r.options.CodexHome, MemberCodexHome: r.memberCodexHome(),
		Deny: []string{r.options.ConfigDir, r.options.CodexHome}, Home: r.options.Home,
		TempDir: os.TempDir(), GOOS: r.options.GOOS, Env: runtimes.AllowedEnv(r.options.Getenv),
	}
	launch.Executable = r.runtime(ctx, held.record.Runtime).Path

	statuses := make(chan string, 1)
	update := func(u runtimes.Update) {
		if u.Session != "" {
			held.mu.Lock()
			held.record.Session = u.Session
			record := held.record
			held.mu.Unlock()
			r.save(record)
		}
		if u.Status != "" {
			select {
			case <-statuses:
			default:
			}
			statuses <- u.Status
		}
	}

	session, err := runtimes.Start(ctx, held.record.Runtime, launch, update)
	if err != nil {
		r.options.Logger.Warn("starting the runtime", "task", held.record.ID, "error", err)
		r.fail(ctx, held, runtimes.ReasonFailed, "")
		return runtimes.Result{}, false
	}

	held.mu.Lock()
	held.session = session
	steers, stopping, closing := held.steers, held.stopping, held.closing
	held.steers = nil
	held.mu.Unlock()
	for _, steer := range steers {
		session.Steer(steer) //nolint:errcheck,gosec // a run that has ended has nothing left to steer
	}
	switch {
	case closing:
		session.Kill()
	case stopping:
		session.Interrupt() //nolint:errcheck,gosec // a run that has ended has nothing left to interrupt
	}

	ended := make(chan runtimes.Result, 1)
	go func() { ended <- session.Wait() }()
	ticker := time.NewTicker(r.options.ProgressEvery)
	defer ticker.Stop()
	latest := ""
	for {
		select {
		case result := <-ended:
			held.mu.Lock()
			held.session = nil
			held.mu.Unlock()
			return result, true
		case line := <-statuses:
			latest = line
		case <-ticker.C:
			held.mu.Lock()
			sent := held.status
			if latest != "" && latest != sent {
				held.status = latest
			}
			held.mu.Unlock()
			if latest != "" && latest != sent {
				r.send(ctx, "progress", map[string]any{"task_id": held.record.ID, "status_line": latest}, false)
			}
		}
	}
}

func (r *Runner) memberCodexHome() string {
	if home := r.options.Getenv("CODEX_HOME"); home != "" {
		return home
	}
	return filepath.Join(r.options.Home, ".codex")
}

// deliver commits what the task changed, then pushes it, or holds the push
// when it touches CI files, and reports the result.
func (r *Runner) deliver(ctx context.Context, held *job, summary string) {
	record := held.record
	if summary != "" {
		record.Summary = summary
	}
	dir := record.Clone

	if err := commit(ctx, dir, record, record.Summary); err != nil {
		r.refuse(ctx, held, err)
		return
	}
	changed, err := unpushed(ctx, dir, record)
	if err != nil {
		r.refuse(ctx, held, err)
		return
	}
	if files := heldFiles(changed); len(files) > 0 {
		record.State, record.HeldFiles = stateHeld, files
		held.record = record
		r.save(record)
		r.reportEnd(ctx, record)
		return
	}
	pushed, err := push(ctx, dir, record)
	if err != nil {
		r.refuse(ctx, held, err)
		return
	}
	record.State, record.HeldFiles, record.Pushed = stateDone, nil, pushed
	held.record = record
	r.save(record)
	r.reportEnd(ctx, record)
}

// pushHeld pushes a branch held for CI files, now its owner said to.
func (r *Runner) pushHeld(ctx context.Context, id int64) {
	held, ok := r.hold(id)
	if !ok {
		return
	}
	defer r.release(id)
	record, ok := r.store.Load(id)
	if !ok || record.State != stateHeld {
		if ok && record.finished() {
			r.reportEnd(ctx, record)
		}
		return
	}
	held.record = record

	lock := r.cloneLock(record.Branch)
	lock.Lock()
	defer lock.Unlock()
	pushed, err := push(ctx, record.Clone, record)
	if err != nil {
		r.refuse(ctx, held, err)
		return
	}
	record.State, record.HeldFiles, record.Pushed = stateDone, nil, pushed
	held.record = record
	r.save(record)
	r.reportEnd(ctx, record)
}

// refuse ends a task whose result the connector won't push.
func (r *Runner) refuse(ctx context.Context, held *job, err error) {
	r.options.Logger.Warn("not pushing the task's branch", "task", held.record.ID, "error", err)
	r.fail(ctx, held, runtimes.ReasonFailed, "")
}

func (r *Runner) fail(ctx context.Context, held *job, reason, detail string) {
	held.record.State, held.record.Reason, held.record.Detail = stateFailed, reason, detail
	if held.record.Branch != "" && BranchFormat.MatchString(held.record.Branch) {
		r.save(held.record)
	}
	r.reportEnd(ctx, held.record)
}

// reportEnd tells Sabha how a task ended, again if it asks after a restart.
func (r *Runner) reportEnd(ctx context.Context, record Record) {
	switch record.State {
	case stateFailed:
		r.send(ctx, "failed", map[string]any{"task_id": record.ID, "reason": record.Reason, "detail": record.Detail}, true)
	case stateHeld, stateDone:
		held := record.HeldFiles
		if held == nil {
			held = []string{}
		}
		branch := record.Branch
		if record.Pushed != "" {
			branch = record.Pushed
		}
		r.send(ctx, "finished", map[string]any{"task_id": record.ID, "summary": record.Summary, "branch": branch, "held_files": held}, true)
	}
}

func (r *Runner) followUp(id int64, text string) {
	held := r.held(id)
	if held == nil || strings.TrimSpace(text) == "" {
		return
	}
	held.mu.Lock()
	session := held.session
	if session == nil {
		held.steers = append(held.steers, text)
	}
	held.mu.Unlock()
	if session != nil {
		if err := session.Steer(text); err != nil {
			r.options.Logger.Warn("steering the task", "task", id, "error", err)
		}
	}
}

// stop interrupts a running task, which then pushes what changed so far. A
// task held from an earlier run, paused in Sabha, pushes what its clone has.
func (r *Runner) stop(ctx context.Context, id int64) {
	if held := r.held(id); held != nil {
		held.mu.Lock()
		held.stopping = true
		session := held.session
		held.mu.Unlock()
		if session != nil {
			session.Interrupt() //nolint:errcheck,gosec // a run that has ended has nothing left to interrupt
		}
		return
	}
	r.spawn(func() {
		held, ok := r.hold(id)
		if !ok {
			return
		}
		defer r.release(id)
		record, ok := r.store.Load(id)
		switch {
		case !ok:
			return
		case record.finished():
			r.reportEnd(ctx, record)
			return
		}
		held.record = record
		lock := r.cloneLock(record.Branch)
		lock.Lock()
		defer lock.Unlock()
		r.deliver(ctx, held, "")
	})
}

// resume carries on a task paused in Sabha: one still running here only needs
// Sabha to hear from it; one from an earlier run continues its session.
func (r *Runner) resume(ctx context.Context, id int64) {
	if held := r.held(id); held != nil {
		held.mu.Lock()
		status := held.status
		held.mu.Unlock()
		if status == "" {
			status = "Working"
		}
		r.send(ctx, "progress", map[string]any{"task_id": id, "status_line": status}, false)
		return
	}
	r.spawn(func() {
		held, ok := r.hold(id)
		if !ok {
			return
		}
		defer r.release(id)
		record, ok := r.store.Load(id)
		switch {
		case !ok:
			return
		case record.finished():
			r.reportEnd(ctx, record)
			return
		}
		held.record = record
		r.send(ctx, "progress", map[string]any{"task_id": id, "status_line": "Carrying on"}, false)
		r.run(ctx, held, carryOn, false)
	})
}

// cancel kills a task without pushing anything.
func (r *Runner) cancel(id int64) {
	held := r.held(id)
	if held == nil {
		return
	}
	held.mu.Lock()
	held.cancelled = true
	session := held.session
	held.mu.Unlock()
	if session != nil {
		session.Kill()
	}
}

func (r *Runner) save(record Record) {
	if err := r.store.Save(record); err != nil {
		r.options.Logger.Warn("saving the task", "task", record.ID, "error", err)
	}
}

// send reports to Sabha. A final report that can't go now waits for the next
// connection; a progress line is just dropped.
func (r *Runner) send(ctx context.Context, action string, data map[string]any, final bool) {
	if ctx.Err() != nil {
		return
	}
	err := r.options.Report(ctx, action, data)
	if err == nil {
		return
	}
	r.options.Logger.Debug("reporting to Sabha", "action", action, "error", err)
	if final && !errors.Is(err, context.Canceled) {
		r.mu.Lock()
		r.pending = append(r.pending, report{action: action, data: data})
		r.mu.Unlock()
	}
}
