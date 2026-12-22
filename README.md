# sabha

`sabha` connects your computer to your Sabha workspace, so that when you mention Claude Code or Codex in a channel, the task runs here with your own Claude Code or Codex. Each task runs in its own copy of the repository, inside a sandbox that reaches only the sites you allow. It pushes the thread's `sabha/<id>` branch, never your main one.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/sabha-co/sabha-cli/main/scripts/install.sh | sh
```

The script installs `sabha` in `~/.local/bin` without sudo, after checking the download against the release's checksums. When `cosign` is installed it also checks the checksums' Sigstore signature. You can also install it with Homebrew (`brew install --cask sabha-co/tap/sabha`) or with the `.deb` and `.rpm` packages on the releases page.

You need Claude Code or Codex installed and signed in. On Linux tasks also need `bubblewrap` and `socat` for the sandbox.

## Connect a computer

Inside a repository you want tasks to work on, or a folder of them:

```sh
sabha up https://your-workspace.example.com
```

It offers the repository it runs in, or each repository directly inside the folder. It prints a code and a link. Open the link while you're signed in to Sabha, check that the code matches, pick the folders tasks may use and the coding apps that may use this computer, and approve. `sabha up` then stays online until you stop it.

- `--folder <path>` offers another repository; repeat it for each one. After pairing, `sabha up --folder …` changes what the computer offers. Sabha still waits for you to tick a new folder on the computer's page.
- If a teammate's task pushed to the thread's branch while yours ran, yours goes to `sabha/<id>-<task id>` beside it instead, and the next task in the thread starts from the thread's branch.
- `--name` sets the name Sabha shows, instead of the computer's own.

To keep it running in the background, and after a restart:

```sh
sabha up --install-service   # a launchd agent on macOS, a systemd user unit on Linux
sabha service status
sabha service remove
```

The service logs to `~/.local/share/sabha/sabha.log`. On Linux, run `loginctl enable-linger $USER` so it keeps running while you're logged out.

## Other commands

| Command | Does |
|---|---|
| `sabha status` | Shows the paired workspace, the runtimes found and the service. It prints JSON when piped or with `--json`. |
| `sabha doctor` | Checks the runtimes, the sandbox, the workspace and the credential, and says how to fix anything that fails. |
| `sabha upgrade` | Updates to the latest release in place and restarts the service. `--check` only says whether one is out. |
| `sabha disconnect` | Forgets the workspace on this computer and removes its service. Disconnect it in Sabha too, from the link it prints. |

Exit codes follow basecamp/cli's convention: 0 OK, 1 usage, 2 not found, 3 auth, 4 forbidden, 5 rate limit, 6 network, 7 API.

## What it keeps

- **The credential** for each workspace, in the system keyring. Where there's no keyring, it goes in `~/.config/sabha/credentials.json`, readable only by you. Set `SABHA_NO_KEYRING=1` to use the file anyway.
- **`~/.config/sabha/config.json`**: the paired workspaces and the folders each one serves.
- **`~/.local/share/sabha/`**: the service's log, and for each workspace the clones tasks work in and a record of each task, so a task paused by a restart can carry on. Codex's own settings for tasks live in `codex/` there, holding only a link to your Codex sign-in.

Disconnecting the computer in Sabha stops `sabha up` at once, cancels its tasks without pushing them, and makes it forget the credential.

## Develop

```sh
make            # make check: format, vet, tidy, tests
make build      # ./bin/sabha
make hooks      # run make check before each commit
```

`AGENTS.md` holds the repository's rules. `RELEASING.md` covers releases.

## License

MIT. See `LICENSE`.
