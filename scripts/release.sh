#!/bin/sh
# Cuts a sabha release: sets the version in the source, commits, tags v<version>
# and pushes, which starts the release workflow. --dry-run checks everything and
# changes nothing.
#
#   scripts/release.sh 0.2.0 [--dry-run]
set -eu

say() { printf '%s\n' "$*" >&2; }
fail() {
	say "Error: $*"
	exit 1
}

version="${1:-}"
dry_run=false
[ "${2:-}" = "--dry-run" ] && dry_run=true

printf '%s' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$' ||
	fail "usage: scripts/release.sh <x.y.z> [--dry-run]"

cd "$(dirname "$0")/.."

[ "$(git rev-parse --abbrev-ref HEAD)" = "main" ] || fail "release from main."
[ -z "$(git status --porcelain)" ] || fail "the working tree has uncommitted changes."
git fetch --quiet origin main --tags
[ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] || fail "main isn't level with origin/main."
if git rev-parse -q --verify "refs/tags/v$version" >/dev/null; then
	fail "v$version is already tagged."
fi

current=$(sed -n 's/^var Version = "\(.*\)"$/\1/p' internal/version/version.go)
[ -n "$current" ] || fail "couldn't read the version in internal/version/version.go."

make check

if $dry_run; then
	if [ "$current" = "$version" ]; then
		say "Would release sabha $version, the version the source already names: tag v$version, push main and the tag."
	else
		say "Would release sabha $version (now $current): commit \"Release $version\", tag v$version, push main and the tag."
	fi
	exit 0
fi

# The source may already name this version, as it does before the first release.
if [ "$current" != "$version" ]; then
	sed -i.bak "s/^var Version = \".*\"$/var Version = \"$version\"/" internal/version/version.go
	rm internal/version/version.go.bak
	git add internal/version/version.go
	git commit --quiet -m "Release $version"
fi
git tag -a "v$version" -m "sabha $version"
git push --quiet origin main "v$version"

say "Tagged v$version. The release workflow builds, signs and publishes it:"
say "  https://github.com/sabha-co/sabha-cli/actions/workflows/release.yml"
