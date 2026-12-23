package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	actioncable "github.com/basecamp/actioncable-client/go/v2"

	"github.com/sabha-co/sabha-cli/internal/cable"
	"github.com/sabha-co/sabha-cli/internal/config"
	"github.com/sabha-co/sabha-cli/internal/credential"
	"github.com/sabha-co/sabha-cli/internal/runtimes"
	"github.com/sabha-co/sabha-cli/internal/service"
	"github.com/sabha-co/sabha-cli/internal/testing/fakerelease"
	"github.com/sabha-co/sabha-cli/internal/testing/fakesabha"
)

type buffer struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}
func (b *buffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.text.String() }

type fakeTasks struct {
	mu        sync.Mutex
	running   []int64
	abandoned bool
}

func (f *fakeTasks) Handle(context.Context, cable.Frame) {}
func (f *fakeTasks) Running() []int64                    { f.mu.Lock(); defer f.mu.Unlock(); return f.running }
func (f *fakeTasks) Online(context.Context)              {}
func (f *fakeTasks) Close()                              {}
func (f *fakeTasks) Abandon()                            { f.mu.Lock(); defer f.mu.Unlock(); f.abandoned, f.running = true, nil }
func (f *fakeTasks) wasAbandoned() bool                  { f.mu.Lock(); defer f.mu.Unlock(); return f.abandoned }

type harness struct {
	env    *Env
	sabha  *fakesabha.Sabha
	tasks  *fakeTasks
	stdout *buffer
	stderr *buffer
	repo   string
	ran    *[]string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	t.Setenv(credential.NoKeyringEnv, "1")

	repo := t.TempDir()
	if output, err := exec.CommandContext(t.Context(), "git", "init", "-q", repo).CombinedOutput(); err != nil { //nolint:gosec // the test's own temp folder
		t.Fatalf("git init: %s", output)
	}
	repo, _ = filepath.EvalSymlinks(repo)

	home := t.TempDir()
	sabha := fakesabha.New(t)
	tasks := &fakeTasks{running: []int64{41}}
	ran := &[]string{}
	var ranMu sync.Mutex

	env := &Env{
		Stdout: &buffer{}, Stderr: &buffer{},
		ConfigDir: filepath.Join(home, ".config", "sabha"), DataDir: filepath.Join(home, ".local", "share", "sabha"),
		Detector: runtimes.Detector{
			LookPath: func(name string) (string, error) {
				if name == "claude" {
					return "/usr/local/bin/claude", nil
				}
				return "", exec.ErrNotFound
			},
			Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
				if args[0] == "--version" {
					return []byte("2.1.353 (Claude Code)"), nil
				}
				return []byte(`{"loggedIn": true}`), nil
			},
		},
		Service: service.Manager{GOOS: "linux", Home: home, ConfigHome: filepath.Join(home, ".config"), User: "ada",
			Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
				ranMu.Lock()
				*ran = append(*ran, name+" "+strings.Join(args, " "))
				ranMu.Unlock()
				if slices.Contains(args, "is-active") {
					return []byte("active\n"), nil
				}
				return []byte("Linger=yes"), nil
			}},
		HTTP:         sabha.Server.Client(),
		Getwd:        func() (string, error) { return repo, nil },
		ComputerName: func() string { return "Ada's MacBook" },
		Executable:   func() (string, error) { return "/usr/local/bin/sabha", nil },
		Getenv:       func(name string) string { return map[string]string{"PATH": "/usr/local/bin:/usr/bin"}[name] },
		SSHHosts: func(_ context.Context, alias string) string {
			if alias == "github-work" {
				return "github.com"
			}
			return alias
		},
		NewTasks:     func(TaskSetup) Tasks { return tasks },
		CableOptions: []actioncable.Option{actioncable.WithTransport(sabha.Transport()), actioncable.WithBackoff(5*time.Millisecond, 20*time.Millisecond)},
		PollInterval: 10 * time.Millisecond,
		Heartbeat:    time.Hour,
	}

	return &harness{env: env, sabha: sabha, tasks: tasks, stdout: env.Stdout.(*buffer), stderr: env.Stderr.(*buffer), repo: repo, ran: ran}
}

// start runs sabha in the background and returns its exit code's channel.
func (h *harness) start(t *testing.T, args ...string) (context.CancelFunc, chan int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan int, 1)
	go func() { done <- Execute(ctx, h.env, args) }()
	return cancel, done
}

func (h *harness) run(t *testing.T, args ...string) int {
	t.Helper()
	_, done := h.start(t, args...)
	return exited(t, done)
}

func (h *harness) pairDirectly(t *testing.T) config.Workspace {
	t.Helper()
	workspace := config.Workspace{URL: h.sabha.URL(), DeviceID: 7, DeviceName: "Ada's MacBook", CableURL: "ws" + strings.TrimPrefix(h.sabha.URL(), "http") + "/cable", Folders: []string{h.repo}}
	settings, _ := config.Load(h.env.ConfigDir)
	settings.Put(workspace)
	if err := settings.Save(); err != nil {
		t.Fatal(err)
	}
	if err := credential.Open(h.env.ConfigDir).Save(workspace.URL, fakesabha.Credential); err != nil {
		t.Fatal(err)
	}
	return workspace
}

func exited(t *testing.T, done chan int) int {
	t.Helper()
	select {
	case code := <-done:
		return code
	case <-time.After(10 * time.Second):
		t.Fatal("sabha didn't exit")
		return -1
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func envelope(t *testing.T, text string) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("not a JSON envelope: %q", text)
	}
	return decoded
}

func TestUpPairsWithTheLinkSavesTheCredentialAndGoesOnline(t *testing.T) {
	h := newHarness(t)
	cancel, done := h.start(t, "up", h.sabha.URL(), "--join", " "+fakesabha.Join+" ")

	waitFor(t, "the pairing request", func() bool { return len(h.sabha.Requests()) == 1 })
	request := h.sabha.Requests()[0]
	if folder := request["folders"].([]any)[0].(map[string]any); request["name"] != "Ada's MacBook" || request["join"] != fakesabha.Join || folder["path"] != h.repo || folder["origin"] != "" {
		t.Errorf("Sabha read %v", request)
	}
	waitFor(t, "the waiting line", func() bool {
		return strings.Contains(h.stderr.String(), "Ada's MacBook is waiting on your Computers page in Sabha:\n\n  "+h.sabha.URL()+"/users/me/computers")
	})

	h.sabha.Approve()
	if params := h.sabha.Subscribed(t); params["folders"].([]any)[0].(map[string]any)["path"] != h.repo {
		t.Errorf("subscribed with folders %v", params["folders"])
	}
	h.sabha.Next(t, "running_tasks")
	waitFor(t, "the online line", func() bool {
		return strings.Contains(h.stderr.String(), "Online: Sabha can hand tasks to Ada's MacBook")
	})

	info, err := os.Stat(filepath.Join(h.env.ConfigDir, "credentials.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials.json = %v, %v; want it saved owner-only", info, err)
	}
	settings, _ := config.Load(h.env.ConfigDir)
	if workspace, ok := settings.Find(h.sabha.URL()); !ok || workspace.DeviceID != 7 || workspace.Folders[0] != h.repo {
		t.Errorf("saved workspace = %+v", workspace)
	}

	cancel()
	if code := exited(t, done); code != 0 {
		t.Errorf("exit = %d after Ctrl-C, want 0", code)
	}
}

func TestUpWithoutALinkSaysWhereToGetOne(t *testing.T) {
	h := newHarness(t)

	if code := h.run(t, "up", h.sabha.URL()); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(h.stdout.String(), h.sabha.URL()+"/users/me/computers") {
		t.Errorf("stdout = %s", h.stdout)
	}
	if len(h.sabha.Requests()) != 0 {
		t.Error("it asked Sabha to pair anyway")
	}
}

func TestUpSaysSoWhenThePairingExpires(t *testing.T) {
	h := newHarness(t)
	_, done := h.start(t, "up", h.sabha.URL(), "--join", fakesabha.Join)
	waitFor(t, "the pairing request", func() bool { return len(h.sabha.Requests()) == 1 })
	h.sabha.Expire()

	if code := exited(t, done); code != 3 {
		t.Errorf("exit = %d, want 3", code)
	}
	if failure := envelope(t, h.stdout.String()); failure["error"] != "This pairing ended before it was approved." {
		t.Errorf("envelope = %v", failure)
	}
	if _, err := credential.Open(h.env.ConfigDir).Load(h.sabha.URL()); !errors.Is(err, credential.ErrNotFound) {
		t.Error("a credential was saved for an expired pairing")
	}
}

func TestUpOutsideARepositoryAsksForOne(t *testing.T) {
	h := newHarness(t)
	h.env.Getwd = func() (string, error) { return t.TempDir(), nil }

	if code := h.run(t, "up", h.sabha.URL(), "--join", fakesabha.Join); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if !strings.Contains(h.stdout.String(), "isn't inside a git repository") {
		t.Errorf("stdout = %s", h.stdout)
	}
	if len(h.sabha.Requests()) != 0 {
		t.Error("it asked Sabha to pair anyway")
	}
}

func TestARefusedCredentialStopsTheConnectorAbandonsItsTasksAndForgetsTheWorkspace(t *testing.T) {
	h := newHarness(t)
	workspace := h.pairDirectly(t)
	_, done := h.start(t, "up")

	h.sabha.Subscribed(t)
	if ids := h.sabha.Next(t, "running_tasks")["task_ids"].([]any); len(ids) != 1 {
		t.Errorf("reported %v", ids)
	}
	h.sabha.Revoke()

	if code := exited(t, done); code != 3 {
		t.Errorf("exit = %d, want 3", code)
	}
	if !h.tasks.wasAbandoned() {
		t.Error("the running task wasn't abandoned")
	}
	if failure := envelope(t, h.stdout.String()); !strings.Contains(failure["error"].(string), "no longer accepts this computer") {
		t.Errorf("envelope = %v", failure)
	}
	if _, err := credential.Open(h.env.ConfigDir).Load(workspace.URL); !errors.Is(err, credential.ErrNotFound) {
		t.Error("the refused credential was kept")
	}
	if settings, _ := config.Load(h.env.ConfigDir); len(settings.Workspaces) != 0 {
		t.Error("the refused workspace was kept")
	}
}

func TestUnderTheServiceARefusedCredentialExitsCleanlySoItIsNotRestarted(t *testing.T) {
	h := newHarness(t)
	h.pairDirectly(t)
	_, done := h.start(t, "up", "--service")

	h.sabha.Subscribed(t)
	h.sabha.Revoke()

	if code := exited(t, done); code != 0 {
		t.Errorf("exit = %d, want 0", code)
	}
	if !strings.Contains(h.stderr.String(), "no longer accepts this computer") {
		t.Errorf("the refusal wasn't logged:\n%s", h.stderr)
	}
}

func TestInstallServiceWaitsForAPairingThenWritesTheUnit(t *testing.T) {
	h := newHarness(t)
	if code := h.run(t, "up", "--install-service"); code != 3 {
		t.Errorf("exit before pairing = %d, want 3", code)
	}
	if !strings.Contains(h.stdout.String(), "isn't paired with a workspace yet") {
		t.Errorf("stdout = %s", h.stdout)
	}

	workspace := h.pairDirectly(t)
	h.stdout.text.Reset()
	if code := h.run(t, "up", "--install-service"); code != 0 {
		t.Fatalf("exit = %d: %s", code, h.stdout)
	}
	path, _ := h.env.Service.Path()
	unit, err := os.ReadFile(path) //nolint:gosec // the test's own temp folder
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), `ExecStart="/usr/local/bin/sabha" up --service "`+workspace.URL+`"`) {
		t.Errorf("unit = %s", unit)
	}
	if !strings.Contains(strings.Join(*h.ran, "\n"), "systemctl --user enable --now sabha.service") {
		t.Errorf("ran %v", *h.ran)
	}
}

func TestUpWithAnotherFolderOffersItBesideTheOneItRunsIn(t *testing.T) {
	h := newHarness(t)
	workspace := h.pairDirectly(t)
	workspace.Folders = []string{"/somewhere/else"}
	settings, _ := config.Load(h.env.ConfigDir)
	settings.Put(workspace)
	_ = settings.Save() // the assertions below catch a failed save
	other := t.TempDir()
	_ = exec.CommandContext(t.Context(), "git", "init", "-q", other).Run() //nolint:gosec // the assertions below catch a failed init
	other, _ = filepath.EvalSymlinks(other)

	cancel, done := h.start(t, "up", "--folder", other)
	params := h.sabha.Subscribed(t)
	if offered := params["folders"].([]any); len(offered) != 2 || offered[0].(map[string]any)["path"] != h.repo || offered[1].(map[string]any)["path"] != other {
		t.Errorf("subscribed with folders %v, want %s and %s", offered, h.repo, other)
	}
	cancel()
	exited(t, done)

	settings, _ = config.Load(h.env.ConfigDir)
	if workspace, _ := settings.Find(h.sabha.URL()); !slices.Equal(workspace.Folders, []string{h.repo, other}) {
		t.Errorf("saved folders = %v", workspace.Folders)
	}
}

func TestUpInAFolderOfRepositoriesOffersEachWithItsOrigin(t *testing.T) {
	h := newHarness(t)
	code, _ := filepath.EvalSymlinks(t.TempDir())
	origins := map[string]string{"billing": "https://ada:ghp_token@github.com/acme/billing.git", "web": "git@github-work:acme/web.git", "notes": "", ".dotfiles": ""} //nolint:gosec // a made-up sign-in, to see it dropped
	for name, origin := range origins {
		repo := filepath.Join(code, name)
		if output, err := exec.CommandContext(t.Context(), "git", "init", "-q", repo).CombinedOutput(); err != nil { //nolint:gosec // the test's own temp folder
			t.Fatalf("git init: %s", output)
		}
		if origin != "" {
			_ = exec.CommandContext(t.Context(), "git", "-C", repo, "remote", "add", "origin", origin).Run() //nolint:gosec // the assertions below catch a failed add
		}
	}
	os.MkdirAll(filepath.Join(code, "drafts"), 0o755) //nolint:errcheck,gosec // a folder that isn't a repository
	h.env.Getwd = func() (string, error) { return code, nil }

	cancel, done := h.start(t, "up", h.sabha.URL(), "--join", fakesabha.Join)
	waitFor(t, "the pairing request", func() bool { return len(h.sabha.Requests()) == 1 })
	got, _ := json.Marshal(h.sabha.Requests()[0]["folders"])
	want, _ := json.Marshal([]map[string]string{
		{"origin": "https://github.com/acme/billing.git", "path": filepath.Join(code, "billing")},
		{"origin": "", "path": filepath.Join(code, "notes")},
		{"origin": "git@github.com:acme/web.git", "path": filepath.Join(code, "web")},
	})
	if string(got) != string(want) {
		t.Errorf("Sabha read folders %s, want %s", got, want)
	}
	cancel()
	exited(t, done)
}

func TestStatusPrintsTheEnvelopeWhenPiped(t *testing.T) {
	h := newHarness(t)
	h.pairDirectly(t)

	if code := h.run(t, "status"); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	result := envelope(t, h.stdout.String())
	data := result["data"].(map[string]any)
	if result["ok"] != true || len(data["workspaces"].([]any)) != 1 || data["workspaces"].([]any)[0].(map[string]any)["credential_saved"] != true {
		t.Errorf("status = %v", result)
	}
	if runtime := data["runtimes"].([]any)[1].(map[string]any); runtime["name"] != "codex" || runtime["installed"] != false {
		t.Errorf("runtimes = %v", data["runtimes"])
	}
}

func TestDisconnectForgetsTheWorkspaceAndItsService(t *testing.T) {
	h := newHarness(t)
	workspace := h.pairDirectly(t)
	h.run(t, "up", "--install-service")
	h.stdout.text.Reset()

	if code := h.run(t, "disconnect"); code != 0 {
		t.Fatalf("exit = %d: %s", code, h.stdout)
	}
	if page := envelope(t, h.stdout.String())["data"].(map[string]any)["device_page"]; page != workspace.URL+"/users/me/computers/7" {
		t.Errorf("device page = %v", page)
	}
	if _, err := credential.Open(h.env.ConfigDir).Load(workspace.URL); !errors.Is(err, credential.ErrNotFound) {
		t.Error("the credential was kept")
	}
	if status, _ := h.env.Service.Status(context.Background()); status.Installed {
		t.Error("the service serving the workspace was kept")
	}
	if code := h.run(t, "disconnect"); code != 2 {
		t.Errorf("disconnecting again = %d, want 2", code)
	}
}

func TestDoctorConnectsOnceReportingWhatARealConnectionWould(t *testing.T) {
	h := newHarness(t)
	h.pairDirectly(t)

	if code := h.run(t, "doctor"); code != 0 {
		t.Fatalf("exit = %d", code)
	}
	params := h.sabha.Subscribed(t)
	if params["folders"].([]any)[0].(map[string]any)["path"] != h.repo || params["runtimes"].([]any)[0].(map[string]any)["name"] != "claude" {
		t.Errorf("doctor subscribed with %v; Sabha would record it", params)
	}
	checks := envelope(t, h.stdout.String())["data"].(map[string]any)["checks"].([]any)
	accepted := false
	for _, check := range checks {
		check := check.(map[string]any)
		if strings.HasPrefix(check["name"].(string), "Credential for") {
			accepted = check["status"] == "pass"
		}
	}
	if !accepted {
		t.Errorf("checks = %v", checks)
	}
}

func TestUpgradeReplacesSabhaOnlyWithAVerifiedReleaseAndRestartsTheService(t *testing.T) {
	h := newHarness(t)
	h.pairDirectly(t)
	if code := h.run(t, "up", "--install-service"); code != 0 {
		t.Fatalf("install-service exit = %d", code)
	}
	installed := filepath.Join(t.TempDir(), "sabha")
	os.WriteFile(installed, []byte("old sabha"), 0o755) //nolint:errcheck,gosec // checked by the reads below
	h.env.Executable = func() (string, error) { return installed, nil }

	h.env.Upgrade = fakerelease.Serve(t, fakerelease.Release{Version: "9.0.0", GOOS: "linux", GOARCH: "amd64", Binary: []byte("new sabha"), Tampered: true})
	if code := h.run(t, "upgrade"); code != 7 {
		t.Errorf("a tampered download: exit = %d, want 7", code)
	}
	if contents, _ := os.ReadFile(installed); string(contents) != "old sabha" { //nolint:gosec // the test's own temp folder
		t.Errorf("a tampered download changed sabha to %q", contents)
	}

	h.env.Upgrade = fakerelease.Serve(t, fakerelease.Release{Version: "9.0.0", GOOS: "linux", GOARCH: "amd64", Binary: []byte("new sabha")})
	if code := h.run(t, "upgrade"); code != 0 {
		t.Fatalf("exit = %d: %s", code, h.stdout)
	}
	if contents, _ := os.ReadFile(installed); string(contents) != "new sabha" { //nolint:gosec // the test's own temp folder
		t.Errorf("sabha is %q after the upgrade", contents)
	}
	if !slices.Contains(*h.ran, "systemctl --user restart sabha.service") {
		t.Errorf("ran %v; the service should restart onto the new sabha", *h.ran)
	}
}

func TestUpgradeLeavesAHomebrewSabhaToHomebrew(t *testing.T) {
	h := newHarness(t)
	h.env.Executable = func() (string, error) { return "/opt/homebrew/Caskroom/sabha/0.1.0/sabha", nil }
	h.env.Upgrade = fakerelease.Serve(t, fakerelease.Release{Version: "9.0.0", GOOS: "darwin", GOARCH: "arm64", Binary: []byte("new sabha")})

	if code := h.run(t, "upgrade"); code != 1 {
		t.Fatalf("exit = %d", code)
	}
	if hint := envelope(t, h.stdout.String())["hint"]; hint != "Run brew upgrade --cask sabha." {
		t.Errorf("hint = %v", hint)
	}
}

func TestAnUnknownFlagIsAUsageError(t *testing.T) {
	h := newHarness(t)
	if code := h.run(t, "up", "--nope"); code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if failure := envelope(t, h.stdout.String()); failure["code"] != "usage" {
		t.Errorf("envelope = %v", failure)
	}
}
