package runtimes

import (
	"os"
	"path/filepath"
)

// claudeTools are the tools a Claude Code task has. --restricted drops Bash
// unless it is named here.
const claudeTools = "Read,Edit,Write,Glob,Grep,Bash"

// ClaudeArgs is how Claude Code is started for l with its settings file. Its
// project memory loads only for a trusted folder, which would also run the
// project's hooks, so the clone's CLAUDE.md is passed in instead.
func ClaudeArgs(l Launch, settings string) []string {
	args := []string{"-p", "--restricted", "--strict-mcp-config", "--tools", claudeTools, "--settings", settings,
		"--permission-mode", "dontAsk", "--permission-prompts", "none",
		"--input-format", "stream-json", "--output-format", "stream-json", "--verbose"}
	if memory := filepath.Join(l.Clone, "CLAUDE.md"); regular(memory) {
		args = append(args, "--append-system-prompt-file", memory)
	}
	if l.Resume != "" {
		args = append(args, "--resume", l.Resume)
	}
	return args
}

// ClaudeSettings confines a Claude Code task to its clone: the sandbox on and
// required, nothing run outside it, edits only in the clone and never in its
// .git, sabha's settings and common credentials unreadable, and the network
// limited to the hosts allowed.
func ClaudeSettings(l Launch) map[string]any {
	clone := "/" + l.Clone
	deny := []string{"Edit(" + clone + "/.git/**)"}
	for _, path := range credentialPaths {
		deny = append(deny, "Read("+path+")")
	}
	unreadable := []string{}
	for _, path := range l.Deny {
		deny = append(deny, "Read(/"+path+"/**)")
		unreadable = append(unreadable, "/"+path)
	}

	return map[string]any{
		"permissions": map[string]any{
			"defaultMode":                         "dontAsk",
			"allow":                               []string{"Read", "Glob", "Grep", "Edit(" + clone + "/**)"},
			"deny":                                deny,
			"blockReadsOutsideWorkingDirectories": true,
		},
		"sandbox": map[string]any{
			"enabled":                  true,
			"failIfUnavailable":        true,
			"autoAllowBashIfSandboxed": true,
			"allowUnsandboxedCommands": false,
			"network":                  map[string]any{"allowedDomains": hostsOrNone(l.Hosts), "strictAllowlist": true},
			"filesystem":               map[string]any{"denyWrite": []string{clone + "/.git"}, "denyRead": unreadable},
		},
	}
}

// credentialPaths are where other tools keep sign-ins a task has no use for.
var credentialPaths = []string{"~/.ssh/**", "~/.aws/**", "~/.gnupg/**", "~/.config/gcloud/**", "~/.kube/**", "~/.docker/**", "~/.netrc", "~/.claude/**", "~/.codex/**"}

// CodexConfig is the config a Codex task's thread starts with: the clone
// untrusted, so its project config, hooks and MCP servers stay off, and a
// permission profile that writes only the clone, never its .git, .codex or
// .agents, and reaches only the hosts allowed.
func CodexConfig(l Launch) map[string]any {
	filesystem := map[string]any{
		":minimal":         "read",
		":workspace_roots": map[string]any{".": "write", ".git": "read", ".codex": "read", ".agents": "read"},
	}
	for path, access := range gitPaths(l) {
		filesystem[path] = access
	}
	domains := map[string]any{}
	for _, host := range l.Hosts {
		domains[host] = "allow"
	}

	return map[string]any{
		"default_permissions": "sabha",
		"features":            map[string]any{"network_proxy": true},
		"projects":            map[string]any{l.Clone: map[string]any{"trust_level": "untrusted"}},
		"permissions": map[string]any{
			"sabha": map[string]any{
				"filesystem": filesystem,
				"network":    map[string]any{"enabled": true, "domains": domains},
			},
		},
	}
}

// gitPaths are what git needs beyond :minimal. Apple's git is a shim that runs
// xcrun, which reads the Command Line Tools and caches in the temp folder.
func gitPaths(l Launch) map[string]string {
	paths := map[string]string{filepath.Join(l.Home, ".gitconfig"): "read"}
	if l.GOOS == "darwin" {
		paths["/Library/Developer/CommandLineTools"] = "read"
		paths["/opt/homebrew"] = "read"
		if l.TempDir != "" {
			paths[l.TempDir] = "write"
		}
	}
	return paths
}

// CodexThread is how a Codex task's thread starts or resumes. An untrusted
// clone's AGENTS.md isn't read, so it goes in as developer instructions.
func CodexThread(l Launch) map[string]any {
	params := map[string]any{"cwd": l.Clone, "approvalPolicy": "never", "config": CodexConfig(l)}
	if instructions, err := os.ReadFile(filepath.Join(l.Clone, "AGENTS.md")); err == nil && regular(filepath.Join(l.Clone, "AGENTS.md")) {
		params["developerInstructions"] = string(instructions)
	}
	if l.Resume != "" {
		params["threadId"] = l.Resume
	} else {
		// Kept, in the connector's own Codex home, so Resume works after a restart.
		params["ephemeral"] = false
	}
	return params
}

func hostsOrNone(hosts []string) []string {
	if hosts == nil {
		return []string{}
	}
	return hosts
}

// regular reports whether path is a plain file, not a link the repository
// could point somewhere else.
func regular(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}
