#!/bin/sh
# Install loghorn from its GitHub releases.
#
#   curl -fsSL https://github.com/jimbeveridge/loghorn/releases/latest/download/install.sh | sh
#
# Settings, from the environment:
#   LOGHORN_VERSION      a release tag such as v0.1.0 (default: the latest)
#   LOGHORN_INSTALL_DIR  where the binary goes (default: ~/.local/bin)
#
# It needs no root unless LOGHORN_INSTALL_DIR does. Run it again to upgrade.

set -eu

repo=jimbeveridge/loghorn
dir=${LOGHORN_INSTALL_DIR:-$HOME/.local/bin}
min_glibc=2.39
min_macos=13

say() { printf '%s\n' "$@"; }
fail() { printf 'install.sh: %s\n' "$*" >&2; exit 1; }

os=$(uname -s)
arch=$(uname -m)
# A shell under Rosetta says x86_64 on an Apple silicon Mac.
if [ "$os" = Darwin ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null)" = 1 ]; then
	arch=arm64
fi
case "$os/$arch" in
Linux/x86_64 | Linux/amd64) asset=loghorn_linux_amd64.tar.gz ;;
Linux/aarch64 | Linux/arm64) asset=loghorn_linux_arm64.tar.gz ;;
Darwin/arm64) asset=loghorn_darwin_arm64.tar.gz ;;
Darwin/x86_64) asset=loghorn_darwin_amd64.tar.gz ;;
Linux/*) fail "releases are built for x86_64 and ARM64 only, not $arch; build from source with 'go install' (see the README)" ;;
*) fail "this script installs the Linux and macOS builds, not one for $os (see the README)" ;;
esac

if [ "$os" = Linux ]; then
	# The binary is built against glibc; musl systems (Alpine) can't run it.
	glibc=$(getconf GNU_LIBC_VERSION 2>/dev/null | awk '{print $2}') || true
	if [ -z "$glibc" ]; then
		fail "loghorn needs glibc $min_glibc or newer, and this system has none (musl?)"
	fi
	if [ "$(printf '%s\n%s\n' "$min_glibc" "$glibc" | sort -V | head -n1)" != "$min_glibc" ]; then
		fail "loghorn needs glibc $min_glibc or newer; this system has $glibc; build from source instead (see the README)"
	fi
else
	macos=$(sw_vers -productVersion)
	if [ "${macos%%.*}" -lt "$min_macos" ]; then
		fail "loghorn needs macOS $min_macos or newer; this system has $macos"
	fi
fi

if command -v curl >/dev/null 2>&1; then
	fetch() { curl -fsSL -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
	fetch() { wget -q -O "$2" "$1"; }
else
	fail "needs curl or wget"
fi
# macOS has shasum in place of sha256sum.
if command -v sha256sum >/dev/null 2>&1; then
	sha256() { sha256sum "$1"; }
elif command -v shasum >/dev/null 2>&1; then
	sha256() { shasum -a 256 "$1"; }
else
	fail "needs sha256sum or shasum"
fi

if [ -n "${LOGHORN_VERSION:-}" ]; then
	base=https://github.com/$repo/releases/download/$LOGHORN_VERSION
else
	base=https://github.com/$repo/releases/latest/download
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

say "Downloading $base/$asset"
fetch "$base/$asset" "$tmp/$asset" || fail "download failed: $base/$asset"
fetch "$base/checksums.txt" "$tmp/checksums.txt" || fail "download failed: $base/checksums.txt"
want=$(awk -v name="$asset" '$2 == name || $2 == "*" name { print $1; exit }' "$tmp/checksums.txt")
got=$(sha256 "$tmp/$asset" | awk '{ print $1 }')
if [ -z "$want" ] || [ "$got" != "$want" ]; then
	fail "checksum mismatch for $asset"
fi

tar -xzf "$tmp/$asset" -C "$tmp" loghorn
mkdir -p "$dir"
# Copy then rename, so a running loghorn keeps its binary and the swap is atomic.
cp "$tmp/loghorn" "$dir/.loghorn.new"
chmod 755 "$dir/.loghorn.new"
mv -f "$dir/.loghorn.new" "$dir/loghorn"

say "Installed $dir/loghorn"

case ":$PATH:" in
*":$dir:"*) ;;
*) say "" "$dir is not on your PATH. Add it, for example in your shell's startup file (~/.profile, ~/.zprofile):" \
	"  export PATH=\"$dir:\$PATH\"" ;;
esac

say "" "Next:" \
	"  loghorn service install   # run serve in the background from every login" \
	"  loghorn run -- <your dev server command>" \
	"  loghorn ui" \
	"" "Upgrading? Run 'loghorn service install' again (or restart serve) to use the new version."
