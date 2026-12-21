package runtimes

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func launch(t *testing.T) Launch {
	t.Helper()
	return Launch{Clone: t.TempDir(), Hosts: []string{"registry.npmjs.org", "api.example.com"}, Home: "/Users/ada",
		TempDir: "/var/folders/xy/T", GOOS: "darwin", Deny: []string{"/Users/ada/.config/sabha", "/Users/ada/.local/share/sabha/codex"}}
}

func TestClaudeSettingsConfineTheTaskToItsCloneAndTheAllowedHosts(t *testing.T) {
	l := launch(t)
	settings, _ := json.Marshal(ClaudeSettings(l))
	var read struct {
		Permissions struct {
			Allow             []string
			Deny              []string
			BlockReadsOutside bool `json:"blockReadsOutsideWorkingDirectories"`
			DefaultMode       string
		}
		Sandbox struct {
			Enabled                  bool
			FailIfUnavailable        bool
			AutoAllowBashIfSandboxed bool
			AllowUnsandboxedCommands bool
			Network                  struct {
				AllowedDomains  []string
				StrictAllowlist bool
			}
			Filesystem struct {
				DenyWrite []string
				DenyRead  []string
			}
		}
	}
	json.Unmarshal(settings, &read) //nolint:errcheck,gosec // checked field by field

	sandbox := read.Sandbox
	if !sandbox.Enabled || !sandbox.FailIfUnavailable || !sandbox.AutoAllowBashIfSandboxed || sandbox.AllowUnsandboxedCommands {
		t.Errorf("sandbox = %+v", sandbox)
	}
	if !slices.Equal(sandbox.Network.AllowedDomains, l.Hosts) || !sandbox.Network.StrictAllowlist {
		t.Errorf("network = %+v", sandbox.Network)
	}
	if !slices.Equal(sandbox.Filesystem.DenyWrite, []string{"/" + l.Clone + "/.git"}) {
		t.Errorf("denyWrite = %v", sandbox.Filesystem.DenyWrite)
	}
	if !slices.Contains(sandbox.Filesystem.DenyRead, "//Users/ada/.config/sabha") {
		t.Errorf("denyRead = %v", sandbox.Filesystem.DenyRead)
	}
	if !slices.Contains(read.Permissions.Allow, "Edit(/"+l.Clone+"/**)") || slices.ContainsFunc(read.Permissions.Allow, func(rule string) bool { return rule == "Edit" || rule == "Write" || rule == "Bash" }) {
		t.Errorf("allow = %v", read.Permissions.Allow)
	}
	for _, want := range []string{"Edit(/" + l.Clone + "/.git/**)", "Read(//Users/ada/.config/sabha/**)", "Read(~/.ssh/**)"} {
		if !slices.Contains(read.Permissions.Deny, want) {
			t.Errorf("deny lacks %s: %v", want, read.Permissions.Deny)
		}
	}
	if !read.Permissions.BlockReadsOutside || read.Permissions.DefaultMode != "dontAsk" {
		t.Errorf("permissions = %+v", read.Permissions)
	}
}

func TestTheRepositorysInstructionsReachEachRuntimeOnlyAsAPlainFile(t *testing.T) {
	l := launch(t)
	if args := strings.Join(ClaudeArgs(l, "/settings.json"), " "); strings.Contains(args, "--append-system-prompt-file") || !strings.Contains(args, "--restricted") {
		t.Errorf("without CLAUDE.md: %s", args)
	}
	if _, ok := CodexThread(l)["developerInstructions"]; ok {
		t.Error("without AGENTS.md codex got developer instructions")
	}

	os.WriteFile(filepath.Join(l.Clone, "CLAUDE.md"), []byte("Use tabs."), 0o644)   //nolint:errcheck,gosec // checked below
	os.WriteFile(filepath.Join(l.Clone, "AGENTS.md"), []byte("Use spaces."), 0o644) //nolint:errcheck,gosec // checked below
	if args := ClaudeArgs(l, "/settings.json"); !slices.Contains(args, filepath.Join(l.Clone, "CLAUDE.md")) {
		t.Errorf("with CLAUDE.md: %v", args)
	}
	if CodexThread(l)["developerInstructions"] != "Use spaces." {
		t.Errorf("codex thread = %v", CodexThread(l))
	}

	os.Remove(filepath.Join(l.Clone, "AGENTS.md"))                 //nolint:errcheck,gosec // replaced by a link
	os.Symlink("/etc/passwd", filepath.Join(l.Clone, "AGENTS.md")) //nolint:errcheck,gosec // checked below
	if _, ok := CodexThread(l)["developerInstructions"]; ok {
		t.Error("a linked AGENTS.md was read")
	}
}

func TestTheCodexProfileWritesOnlyTheCloneAndMarksItUntrusted(t *testing.T) {
	l := launch(t)
	config := CodexConfig(l)
	profile := config["permissions"].(map[string]any)["sabha"].(map[string]any)
	filesystem := profile["filesystem"].(map[string]any)

	if filesystem[":minimal"] != "read" {
		t.Errorf(":minimal = %v", filesystem[":minimal"])
	}
	roots := filesystem[":workspace_roots"].(map[string]any)
	for path, want := range map[string]string{".": "write", ".git": "read", ".codex": "read", ".agents": "read"} {
		if roots[path] != want {
			t.Errorf("workspace %s = %v, want %s", path, roots[path], want)
		}
	}
	for path, want := range map[string]string{"/Library/Developer/CommandLineTools": "read", "/Users/ada/.gitconfig": "read", "/var/folders/xy/T": "write"} {
		if filesystem[path] != want {
			t.Errorf("%s = %v, want %s", path, filesystem[path], want)
		}
	}
	network := profile["network"].(map[string]any)
	if network["enabled"] != true || len(network["domains"].(map[string]any)) != 2 || config["features"].(map[string]any)["network_proxy"] != true {
		t.Errorf("network = %v", network)
	}
	if config["projects"].(map[string]any)[l.Clone].(map[string]any)["trust_level"] != "untrusted" || config["default_permissions"] != "sabha" {
		t.Errorf("config = %v", config)
	}

	l.GOOS = "linux"
	if _, ok := CodexConfig(l)["permissions"].(map[string]any)["sabha"].(map[string]any)["filesystem"].(map[string]any)["/Library/Developer/CommandLineTools"]; ok {
		t.Error("Linux got macOS's paths")
	}
}
