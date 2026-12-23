#!/bin/bash
# Installs loghorn-ci on the job's PATH, for action.yml. It must run under
# macOS's bash 3.2.
#
#   LOGHORN_ACTION_VERSION  the release asked for; empty for the action's own
#   LOGHORN_ACTION_REF      the ref the action is used at
#   LOGHORN_ACTION_HAS_RUN  true when a command follows
#   LOGHORN_CI_BASE_URL     for tests: the address that holds the archives and
#                           checksums.txt, in place of the release's
#
# Outputs: installed (true or false) and version. What the workflow's author
# can fix fails the step. An outage fails it only when no command follows:
# otherwise the command runs without capture.

set -euo pipefail

repo=https://github.com/jimbeveridge/loghorn

fail() {
	echo "::error::$1"
	exit 1
}

outage() {
	if [ "$LOGHORN_ACTION_HAS_RUN" != true ]; then
		fail "loghorn-ci could not be downloaded from $1. Run the job again later."
	fi
	echo "::warning::loghorn-ci could not be downloaded from $1. The command runs, but its telemetry is not captured."
	echo installed=false >> "$GITHUB_OUTPUT"
	exit 0
}

# get URL FILE downloads URL, with 3 retries, and sets final to the address
# that redirects led to.
get() {
	local wait out
	echo "Downloading $1"
	for wait in 1 2 4 ''; do
		if out=$(curl -sSL --connect-timeout 10 --max-time 60 -o "$2" -w '%{http_code} %{url_effective}' "$1"); then
			final=${out#* }
			case ${out%% *} in
			200) return ;;
			404) fail "$1 doesn't exist. Set the action's version to a release that has loghorn-ci: $repo/releases" ;;
			esac
			echo "HTTP status ${out%% *}"
		fi
		if [ -n "$wait" ]; then sleep "$wait"; fi
	done
	outage "$1"
}

sha256() {
	if command -v sha256sum > /dev/null; then
		sha256sum < "$1"
	else
		shasum -a 256 < "$1"
	fi | cut -d ' ' -f 1
}

binary=loghorn-ci
case $RUNNER_OS/$RUNNER_ARCH in
Linux/X64) target=linux_amd64 ;;
Linux/ARM64) target=linux_arm64 ;;
macOS/X64) target=darwin_amd64 ;;
macOS/ARM64) target=darwin_arm64 ;;
Windows/X64)
	target=windows_amd64
	binary=loghorn-ci.exe
	;;
*) fail "loghorn-ci has no build for $RUNNER_OS $RUNNER_ARCH. Use a Linux or macOS runner (X64 or ARM64) or a Windows X64 one." ;;
esac

for tool in curl tar; do
	command -v "$tool" > /dev/null || fail "Installing loghorn-ci needs $tool, which this runner doesn't have."
done

# tar takes D:\ for a host name, so Windows needs the /d/ form.
temp=$RUNNER_TEMP
if [ "$RUNNER_OS" = Windows ]; then temp=$(cygpath -u "$temp"); fi
download=$(mktemp -d "$temp/loghorn-download.XXXXXX")

version=${LOGHORN_ACTION_VERSION:-}
ref=${LOGHORN_ACTION_REF:-}
# The tag of a release names the loghorn-ci built with this action.
if [ -z "$version" ] && [[ $ref =~ ^v[0-9]+\.[0-9]+\.[0-9]+ || $ref == nightly ]]; then
	version=$ref
fi
if [ -n "${LOGHORN_CI_BASE_URL:-}" ]; then
	version=${version:-latest}
elif [ -z "$version" ] && [[ $ref =~ ^([0-9a-fA-F]{40}|[0-9a-fA-F]{64})$ ]]; then
	# Installing the latest release would change what a pinned job runs.
	fail "The action is pinned to a commit, which doesn't say which loghorn-ci to install. Also set its version to a release's tag, such as v1.2.3: $repo/releases"
elif [ -z "$version" ]; then
	# The latest release's page redirects to its tag's.
	get "$repo/releases/latest" "$download/latest"
	case $final in
	*/releases/tag/*) version=${final##*/releases/tag/} ;;
	*) fail "loghorn has no stable release yet. Set the action's version to one of $repo/releases" ;;
	esac
	if [ "$ref" != latest ]; then
		echo "The action is used at '$ref', not at a release's tag, so this installs the latest release, $version."
	fi
fi
if ! [[ $version =~ ^[A-Za-z0-9._+-]+$ ]]; then
	fail "The action's version must be a release's tag, such as v1.2.3."
fi

base=${LOGHORN_CI_BASE_URL:-$repo/releases/download/$version}
archive=loghorn-ci_$target.tar.gz
get "$base/checksums.txt" "$download/checksums.txt"
get "$base/$archive" "$download/$archive"

want=$(awk -v name="$archive" '$2 == name || $2 == "*" name { print $1; exit }' "$download/checksums.txt")
got=$(sha256 "$download/$archive")
if [ -z "$want" ] || [ "$got" != "$want" ]; then
	fail "$base/$archive has the wrong checksum: $got, where checksums.txt has '$want'. It is not installed. Run the job again; if it still fails, report it at $repo/issues"
fi

bin=$(mktemp -d "$temp/loghorn-ci.XXXXXX")
tar -xzf "$download/$archive" -C "$bin" "$binary"
rm -rf "$download"

if [ "$RUNNER_OS" = Windows ]; then bin=$(cygpath -w "$bin"); fi
echo "$bin" >> "$GITHUB_PATH"
{
	echo installed=true
	echo "version=$version"
} >> "$GITHUB_OUTPUT"
echo "Installed loghorn-ci ($version) in $bin"
