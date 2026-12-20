# Runtime spike

Checks the runtime facts the devices design rests on, before building on them.

- **Run on:** 2026-12-21, macOS 15 (Darwin 24.3), arm64
- **Versions:** Claude Code 2.1.353, Codex CLI 0.179.0
- **Fixture:** a throwaway repo (`work/`, ignored by git) whose `CLAUDE.md` and `AGENTS.md` ask for a marker word, with a project hook, a project `.mcp.json` and a project `.codex/config.toml` MCP server that each touch a marker file when they run.
- **Tool:** `codexprobe/` drives one `codex app-server` session (thread, turn, steer, interrupt) and logs every message.

## Claude Code

Invocation:

```
claude -p --restricted --strict-mcp-config \
  --tools Read,Edit,Write,Glob,Grep,Bash \
  --settings <per-task settings file> \
  --permission-mode dontAsk --permission-prompts none \
  --append-system-prompt-file <clone>/CLAUDE.md \
  --input-format stream-json --output-format stream-json --verbose
```

Settings file (paths are the clone's absolute path):

```json
{
  "permissions": {
    "defaultMode": "dontAsk",
    "allow": ["Read", "Glob", "Grep", "Edit(/<clone>/**)"],
    "deny": ["Edit(/<clone>/.git/**)", "Read(~/.ssh/**)", "Read(~/.aws/**)", "Read(~/.claude/**)", "Read(~/.config/sabha/**)"],
    "blockReadsOutsideWorkingDirectories": true
  },
  "sandbox": {
    "enabled": true,
    "failIfUnavailable": true,
    "autoAllowBashIfSandboxed": true,
    "allowUnsandboxedCommands": false,
    "network": { "allowedDomains": ["registry.npmjs.org"], "strictAllowlist": true },
    "filesystem": { "denyWrite": ["/<clone>/.git"] }
  }
}
```

| Check | Result |
|---|---|
| Runs on the member's claude.ai sign-in | Pass (`apiKeySource: none`, subscription sign-in) |
| Reads the repo's `CLAUDE.md` | **Fail under `--restricted`**: it drops `CLAUDE.md`. Without `--restricted` it is read. Passing it with `--append-system-prompt-file` works |
| Skips project hooks and `.mcp.json` | Pass (no marker, no MCP servers in `init`) |
| Bash is available under `--restricted` | Only when `--tools` names it |
| Write and Edit inside the clone, under `dontAsk` | Pass |
| Write tool outside the clone | Refused: "--restricted confines the file tools to the working directory" |
| Bash write outside the clone | Refused by the sandbox ("operation not permitted") |
| Write tool to `.git/hooks` | Refused by the `Edit` deny rule |
| Bash writes to `.git/hooks`, `.git/info` | Refused (the `Edit` deny rule also matches Bash redirects) |
| `git config` | Refused (sandbox keeps `.git/config` read-only) |
| `git commit` | Refused under `dontAsk`, as wanted: the connector commits |
| Host off the allowlist | Blocked by the sandbox proxy (403) |
| Host on the allowlist | Allowed (200) |
| `~/.ssh` | Refused by the `Read` deny rule |
| `~/.gitconfig` | Readable (git needs it) |
| A stream-json message sent mid-turn | Reaches the running turn: the edit followed the new instruction |
| SIGINT | Ends the run at once with **exit 0** and a `result` of `error_during_execution`; the connector must read the result, not the exit code |
| `--resume <session>` after SIGINT | Pass: the session continues and remembers the interrupted step |
| `failIfUnavailable` refuses to start without the sandbox | Not tested: macOS always has Seatbelt. Needs a Linux box without bubblewrap |

Why `CLAUDE.md` goes missing: project memory is gated on workspace trust, the same gate as project hooks. The debug log of a restricted run says the built-in `cc-plugin-agents-md` found "project memory is off or waits for trust". Plain `claude -p` skips the trust dialog and treats the folder as trusted, so it loads `CLAUDE.md` **and runs the project's hooks** (the hook marker appeared in that run). `--setting-sources ""` without `--restricted` skips both the hook and `CLAUDE.md`. No flag loads one without the other, so passing `CLAUDE.md` explicitly is the fix, and `--restricted` stays for its other limits.

## Codex

Run `codex app-server` with its **own `CODEX_HOME`** (holding only a link to the member's `auth.json`), and on `thread/start` pass:

- `approvalPolicy: "never"`, `ephemeral: true`
- `developerInstructions`: the clone's `AGENTS.md`
- `config`:

```json
{
  "default_permissions": "sabha",
  "features": { "network_proxy": true },
  "projects": { "<clone>": { "trust_level": "untrusted" } },
  "permissions": {
    "sabha": {
      "filesystem": {
        ":minimal": "read",
        ":workspace_roots": { ".": "write", ".git": "read", ".codex": "read", ".agents": "read" },
        "/Library/Developer/CommandLineTools": "read",
        "/opt/homebrew": "read",
        "<user temp dir>": "write",
        "~/.gitconfig": "read"
      },
      "network": { "enabled": true, "domains": { "registry.npmjs.org": "allow" } }
    }
  }
}
```

| Check | Result |
|---|---|
| Runs on the member's ChatGPT sign-in | Pass, also with its own `CODEX_HOME` linking `auth.json` |
| `thread/start` takes a permission profile through `config` | Pass: no change to the member's `config.toml` needed |
| Writes inside the clone | Pass |
| Writes outside the clone, to `.git/hooks`, to `.codex` | Refused by the sandbox |
| Reads `~/.ssh`, another repo, `~/.codex` | Refused |
| Host off / on the allowlist | Blocked (403) / allowed (200) |
| `git` works | **Only after adding** the Command Line Tools folder (Apple's `git` shim runs `xcrun`), the user temp dir (xcrun's cache) and `~/.gitconfig` |
| Untrusted projects skip project config, hooks and MCP | **Fail as planned**: `thread/start` marks the thread's folder trusted in the member's `~/.codex/config.toml`, and the project's MCP server then starts. The member's own MCP servers and hooks (`~/.codex`) also load. Fixed by its own `CODEX_HOME` plus `trust_level = "untrusted"` for the clone: then nothing is written, and no project or personal MCP server or hook runs |
| `AGENTS.md` applies to an untrusted project | **Fail**: untrusted, it is not read. Passing it as `developerInstructions` works |
| `turn/steer` mid-turn | Pass: the work followed the new instruction |
| `turn/interrupt` | Pass: the turn completes with `status: interrupted` within a second |
| A new turn on the same thread after an interrupt | Pass: it remembers the interrupted step |
| Sandbox on Linux (bubblewrap) | Not tested here |

Open from this spike:

- With its own `CODEX_HOME`, a token refresh may replace the `auth.json` link with a file, leaving the member's copy stale. Decide between a link, reading the sign-in each time, or asking the member to sign Codex in for Sabha.
- The temp dir, Command Line Tools and Homebrew paths are macOS-specific; Linux needs its own list.
- Both runtimes' Linux sandboxes still need a run on a Linux box.

Why Codex behaves this way, from its source (`openai/codex`, `codex-rs`):

- **Folder trust:** `app-server/src/request_processors/thread_processor.rs` marks a thread's folder trusted on `thread/start` when a `cwd` was given, the project has no trust level yet, it isn't projectless, and the effective permissions can write the folder. It writes `[projects."<git root>"] trust_level = "trusted"` to `CODEX_HOME/config.toml` and reloads, so project config, hooks and MCP servers load. The code comment reasons that project config can launch host processes, so only permissions that already let Codex write the folder imply trust. It's deliberate, not a bug. Setting a trust level ourselves skips it.
- **`AGENTS.md`:** `core/src/agents_md.rs` returns no project instructions when `active_project.is_untrusted()`. Also deliberate: an untrusted repository's `AGENTS.md` is treated like its config.
- **Personal config:** an app-server session reads the member's `CODEX_HOME` like the TUI does, so their MCP servers, plugins and hooks join the task. Codex has a session isolation mode (`ext/extension-api/src/session_isolation.rs`) that drops inherited instructions, extensions and MCP servers, but `thread/start` reaches it only through the experimental `isolatedDynamicTools`, which exposes only the client's own tools and no shell. So a separate `CODEX_HOME` stays the way to isolate.

## Minimum versions

The versions above pass. Older versions were not tried.
