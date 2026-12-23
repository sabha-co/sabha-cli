# Releasing sabha

A release is a `v<version>` tag on main. Pushing one runs `.github/workflows/release.yml`, which checks the source with `make check` and runs GoReleaser (`.goreleaser.yaml`) to publish:

- `sabha_<version>_<os>_<arch>.tar.gz` for macOS and Linux, amd64 and arm64. `install.sh` and `sabha upgrade` read these names.
- `checksums.txt`, signed keylessly with Sigstore into `checksums.txt.sigstore.json`. The signature's certificate names this repository's release workflow and the tag.
- `.deb` and `.rpm` packages that install to `/usr/bin/sabha`.
- A Homebrew cask in `sabha-co/homebrew-tap`.
- macOS binaries signed with the Developer ID certificate and notarized.

## Cut one

```sh
scripts/release.sh 0.2.0 --dry-run   # checks, changes nothing
scripts/release.sh 0.2.0             # sets internal/version, commits, tags v0.2.0, pushes
```

The script refuses to run off main, with uncommitted changes, behind `origin/main`, or for a version that's already tagged. A version like `0.2.0-rc.1` publishes as a prerelease, which `sabha upgrade` and `install.sh` skip because GitHub's "latest" never points at a prerelease.

Sabha refuses a connector older than its `Device::MINIMUM_CONNECTOR_VERSION`. When a Sabha change needs a newer connector, release the connector first and raise the minimum after.

0.2.0 is the exception: it speaks to `DeviceChannel`, pairs at `/devices/pairing` only with the one-time link from the member's Computers page, and reports each folder with its origin, so it works only with a Sabha that has coding apps, whose minimum is 0.2.0. Its notes:

- Tasks come from Claude Code or Codex mentioned in a channel, rather than from Sabha's agent.
- `sabha up` pairs only with `--join`, in the command your Computers page in Sabha shows; there's no code to type.
- A running task takes no follow-ups and isn't resumed: Stop is the only way to change it once started.
- `sabha up` in a folder of repositories offers each one directly inside it; `--folder` adds others.
- Each folder is reported with its origin, without any sign-in, and with an SSH host alias replaced by the host it names.
- A task in a thread whose branch a teammate's task moved meanwhile pushes to `sabha/<id>-<task id>` instead; each task starts from the thread's branch as the origin has it.

## Secrets the workflow needs

| Secret | For |
|---|---|
| `HOMEBREW_TAP_TOKEN` | Pushing the cask to `sabha-co/homebrew-tap`. Without it the cask isn't published. |
| `MACOS_SIGN_P12`, `MACOS_SIGN_PASSWORD` | The Developer ID Application certificate, base64-encoded .p12, and its password. Without them macOS binaries aren't signed or notarized. |
| `MACOS_NOTARY_ISSUER_ID`, `MACOS_NOTARY_KEY_ID`, `MACOS_NOTARY_KEY` | An App Store Connect API key for notarization; the key is the base64-encoded .p8. |

Sigstore signing needs no secret: it uses the workflow's `id-token: write` permission.

## Check a release by hand

```sh
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity https://github.com/sabha-co/sabha-cli/.github/workflows/release.yml@refs/tags/v0.2.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt
shasum -a 256 -c checksums.txt --ignore-missing
```
