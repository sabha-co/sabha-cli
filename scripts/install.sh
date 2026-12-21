#!/bin/sh
# Installs sabha for the person running it, no sudo: downloads the release built
# for this computer, checks it against the release's checksums (and their
# Sigstore signature, when cosign is installed) and puts sabha in ~/.local/bin.
#
#   curl -fsSL https://raw.githubusercontent.com/sabha-co/sabha-cli/main/scripts/install.sh | sh
#
# SABHA_VERSION picks a release; SABHA_INSTALL_DIR another folder.
set -eu

repo="sabha-co/sabha-cli"
install_dir="${SABHA_INSTALL_DIR:-$HOME/.local/bin}"
version="${SABHA_VERSION:-}"
downloads="${SABHA_DOWNLOAD_URL:-https://github.com/$repo/releases/download}"

say() { printf '%s\n' "$*" >&2; }
fail() {
	say "Error: $*"
	exit 1
}
need() { command -v "$1" >/dev/null 2>&1 || fail "the installer needs $1."; }

need curl
need tar
need awk

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$os" in
darwin | linux) ;;
*) fail "sabha runs on macOS and Linux, not $os." ;;
esac
arch=$(uname -m)
case "$arch" in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) fail "there's no sabha build for $arch." ;;
esac

if [ -z "$version" ]; then
	version=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" |
		sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)
	[ -n "$version" ] || fail "couldn't find sabha's latest release."
fi
version=${version#v}

archive="sabha_${version}_${os}_${arch}.tar.gz"
base="$downloads/v$version"
tmp=$(mktemp -d)
cleanup() {
	status=$?
	rm -rf "$tmp"
	exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

say "Downloading sabha ${version} for ${os}/${arch}…"
curl -fsSL -o "$tmp/$archive" "$base/$archive" || fail "couldn't download $archive."
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt" || fail "couldn't download the release's checksums."

if command -v cosign >/dev/null 2>&1; then
	curl -fsSL -o "$tmp/checksums.txt.sigstore.json" "$base/checksums.txt.sigstore.json" ||
		fail "couldn't download the checksums' signature."
	cosign verify-blob --bundle "$tmp/checksums.txt.sigstore.json" \
		--certificate-identity "https://github.com/$repo/.github/workflows/release.yml@refs/tags/v$version" \
		--certificate-oidc-issuer https://token.actions.githubusercontent.com \
		"$tmp/checksums.txt" >/dev/null 2>&1 ||
		fail "the checksums aren't signed by sabha's release workflow; nothing was installed."
	say "Checked the release's signature."
fi

expected=$(awk -v name="$archive" '$2 == name || $2 == "*" name { print $1 }' "$tmp/checksums.txt")
[ -n "$expected" ] || fail "the release lists no checksum for $archive."
if command -v sha256sum >/dev/null 2>&1; then
	actual=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
elif command -v shasum >/dev/null 2>&1; then
	actual=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
else
	fail "the installer needs sha256sum or shasum to check the download."
fi
[ "$expected" = "$actual" ] || fail "the download didn't match its checksum; nothing was installed."

tar -xzf "$tmp/$archive" -C "$tmp" sabha || fail "the release archive has no sabha in it."
mkdir -p "$install_dir"
cp "$tmp/sabha" "$install_dir/.sabha.new"
chmod 0755 "$install_dir/.sabha.new"
mv -f "$install_dir/.sabha.new" "$install_dir/sabha"

say "Installed sabha $version in $install_dir."
case ":$PATH:" in
*":$install_dir:"*) ;;
*) say "Add $install_dir to your PATH to run it as sabha." ;;
esac
say "Next, inside the repository tasks should work on: sabha up <your-workspace-url>"
