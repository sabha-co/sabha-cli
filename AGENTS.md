# sabha-cli

`sabha` is the connector that runs a member's coding tasks on their own computer: when they mention Claude Code or Codex in a Sabha channel, the task runs with their own Claude Code or Codex. `sabha up` pairs a machine with a Sabha workspace, holds one outbound WebSocket to it, and runs each task in the thread's clone, under the runtime's sandbox, then pushes the thread's `sabha/<id>` branch.

The rules below are the standard for this repository. They are not suggestions: a change that breaks one is wrong even if it works, and `make check` must pass before anything is committed.

- No plan markers (unit, phase or decision ids) in code, tests, comments or commit messages.
- No AI attribution in commits (no `Co-Authored-By` lines).
- Commit only when asked. Stage named paths, never `git commit -a` or `git add .`.

## The gate

`make check` is the gate, and the pre-commit hook in `.githooks/` runs it (`make hooks` turns the hook on for a fresh clone). It runs `fmt-check`, `vet`, `tidy-check` and `test`. Never commit with `--no-verify`, and never weaken a check, skip a test or loosen `.golangci.yml` to get a change through: fix the change.

```bash
make            # same as make check
make check-all  # check + lint + race tests; run before calling a change done
make build      # ./bin/sabha
make lint       # golangci-lint run (install: brew install golangci-lint)
```

## Security rules

The connector runs other people's instructions on a member's own machine. These rules are why it can be trusted to; each one has a test, and a change that needs one bent goes back to the design first.

1. **One secret, kept close.** The connector holds only its device credential (`sabha_device_…`). It lives in the system keyring, or in `credentials.json` at mode 0600 in the connector's config folder where there is no keyring. It travels only as an `Authorization: Bearer` header to the workspace it was paired with: never in a URL, a log line, an error message, a process argument or a child's environment.
2. **The runtime never sees it.** Claude Code and Codex run with an environment built from an allowlist, in a fresh clone, with the connector's config folder denied to them. Nothing the connector holds is reachable from inside a task.
3. **Sandboxed or not at all.** A runtime starts only under its sandbox, with the settings the spike proved (`spike/README.md`): `failIfUnavailable`, the network allowlist from the task frame, `.git` read-only. If the sandbox can't start, the task fails with `sandbox_unavailable`. There is no flag, environment variable or fallback that runs a task unsandboxed.
4. **Nothing from Sabha or the runtime reaches a shell.** Every process starts through `exec.Command` with an argument list, never `sh -c`. Instructions, follow-ups and folder names go over stdin or into files, never into argv where they could be read as flags.
5. **The connector commits and pushes, nothing else.** It pushes only the thread's `sabha/<id>` branch, or `sabha/<id>-<task id>` beside it when the thread's branch moved on the origin while the task ran, never `--force` and never another ref, after checking the clone's `.git/config` still names the origin it cloned. A change touching CI files (`.github/workflows`, `.gitlab-ci.yml` and the like) is held for the owner's Push.
6. **Frames are data.** A task frame is checked before it is acted on: its folder must be one the member serves, its runtime one that's installed, its hosts valid host names. An unknown frame type is ignored. Text the connector reports back is capped before it is sent.
7. **Plain transport only for development.** Credentials go over `wss://`/`https://`, except to loopback hosts for a dev Sabha.
8. **A refused credential stops everything.** When Sabha refuses the credential the connector kills its running tasks without pushing, forgets the workspace, prints why, and exits with code 3. Under `--service` it exits 0 instead, since launchd and systemd restart only a failed exit. Sabha hangs up on a computer disconnected there without saying why, so a remote hang-up dials once more to hear the refusal; never treat it as a network blip to retry forever.

## The other side

The server is `sabha-co/sabha-ai`, which stays private until it merges into the public `sabha-co/sabha`. Read it rather than guess:

| What | Where in sabha-ai |
|---|---|
| Pairing endpoints (`POST`/`GET /devices/pairing`) | `app/controllers/devices/pairings_controller.rb` |
| The socket and every frame it takes | `app/channels/device_channel.rb` |
| Frames Sabha sends (`task`, `stop`, `resume`, `follow_up`, `push`, `refused`) | `app/models/device/task.rb`, `app/models/device.rb` |
| How a folder's origin is matched to a channel's repository | `app/models/channel/repository.rb` |
| End reasons, length caps, host format | constants in those two models |
| The design | `docs/plans/2026-12-22-070-feat-coding-apps-on-computers-plan.md` |

A frame is a contract between two repositories. Changing its name or shape means changing both sides and both sides' tests together; never add a field here that Sabha doesn't read, or rely on one it doesn't send.

## Layout

```
cmd/sabha/           main: builds the root command and exits with the error's code
internal/commands/   one file per command (up, status, doctor, service, upgrade, disconnect)
internal/config/     the config file: paired workspaces and the folders each serves
internal/pairing/    the pairing request and poll
internal/folders/    the repositories a computer offers, and each one's origin
internal/gitcmd/     running git with hooks, fsmonitor and the ext transport off
internal/credential/ keyring with file fallback, install id
internal/cable/      the Action Cable connection to the workspace
internal/runtimes/   finding claude and codex; running one sandboxed (its settings, stream-json or app-server)
internal/tasks/      a task's life: its clone, the runtime run, commit, the CI hold and push; records survive restarts
internal/service/    launchd and systemd units
internal/upgrade/    self-update for script installs
internal/testing/fakesabha/    an httptest fake of the pairing endpoints and the cable
internal/testing/fakerelease/  a GitHub release, for upgrade and install.sh
internal/testing/fakeclaude/, fakecodex/  stand-ins for the runtimes, scripted by the task's instructions (fakeruntime)
scripts/             install.sh (no sudo, checksum-verified) and release.sh; RELEASING.md says how to cut a release
spike/               the runtime checks the design rests on; not shipped
docs/basecamp-cli/   basecamp/cli's rubric and conventions, unchanged
```

## Building on basecamp/cli

This CLI follows the 37signals CLI rubric (`docs/basecamp-cli/RUBRIC.md`) under its TUI-tool profile, plus structured output and exit codes, and the Makefile convention (`docs/basecamp-cli/MAKEFILE-CONVENTION.md`). The `rubric-audit` skill scores it; run it after adding or changing a command.

- **Output** goes through `github.com/basecamp/cli/output`: the JSON envelope when stdout isn't a terminal or `--json` is given, styled lines on a terminal. No command prints to stdout by any other path. Logs and progress go to stderr.
- **Errors** are `*output.Error` with a code, a message a member can act on, and a hint naming the command to run. Exit codes are the rubric's eight (0 OK, 1 usage, 2 not found, 3 auth, 4 forbidden, 5 rate limit, 6 network, 7 API, 8 ambiguous); don't invent others.
- **Credentials** use `github.com/basecamp/cli/credstore` with `SABHA_NO_KEYRING` to force the file.
- **The socket** uses `github.com/basecamp/actioncable-client/go/v2`: `WithHeaderFunc` for the bearer, `WithStopOnError` for a refused credential. Don't hand-roll WebSocket code. Test it against `internal/testing/fakesabha`, which must keep behaving as `DeviceChannel` and AnyCable do; when a live run against Sabha disagrees with the fake, fix the fake first.
- **Text input** follows `docs/basecamp-cli/INPUT-CONVENTIONS.md` if a command ever takes any.
- **Config** lives under `$XDG_CONFIG_HOME/sabha` (`~/.config/sabha`); logs and clones under the connector's data folder. Never write into the member's repository except the clone a task runs in.

Dependencies: the standard library first, then the four above and `spf13/cobra`. Ask before adding any other module, and say why the standard library won't do.

## Code style

- `gofmt`, `go vet` and `golangci-lint` clean. Wrap errors with `%w` and check them with `errors.Is`/`errors.As`.
- A command is a struct holding its `*cobra.Command` and flag fields, built by `newXyzCommand()`, with a `run` method that returns an error. Parent commands only group.
- Order functions by how they're called: the exported entry point first, the helpers it calls below it in call order.
- Every goroutine has an owner that stops it: pass a `context.Context`, and don't start one you can't cancel. No package-level mutable state outside `cmd/sabha`.
- Comments say why, where the code can't: a rule from Sabha, a runtime quirk the spike found, a security reason. No comments that repeat the code.
- Names and messages use the product's words: a *computer* to members (Sabha's UI says Computers), a *device* in code and frames, a *task*, a *runtime* (Claude Code or Codex). Messages to the member are short and say what to do next.

## Tests

- Tests sit beside the code (`*_test.go`, same package) and run with no network, no real keyring (`SABHA_NO_KEYRING=1`, a temp config folder) and no real `claude` or `codex`: runtimes are faked with a test binary, Sabha with `fakesabha`.
- Every change in behaviour comes with a test that fails without it. Extend an existing test before adding a new one; don't add tests that pass whether or not the change is there.
- Each security rule above keeps a test that would fail if the rule broke. A change that deletes one of those tests replaces it in the same commit.
- `go test -race` stays clean (`make check-all`).

## Before you say it's done

1. `make check-all` passes (install `golangci-lint` if it's missing; don't skip it).
2. A command you added or changed was run from `./bin/sabha`: against `fakesabha` in a test, and against a dev Sabha (`bin/dev` in sabha-ai, `sabha up http://localhost:3000`) when it touches pairing or the socket.
3. If a frame changed, the sabha-ai side changed with it and its tests pass.
