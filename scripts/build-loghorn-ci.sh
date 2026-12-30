#!/bin/bash
# Builds loghorn-ci for every platform the action supports.
#
#   scripts/build-loghorn-ci.sh OUTDIR
#
# OUTDIR gets loghorn-ci_<os>_<arch>.tar.gz, each holding loghorn-ci
# (loghorn-ci.exe), LICENSE and THIRD_PARTY_NOTICES, and their checksums.txt.
# loghorn-ci/install.sh reads these names.

set -euo pipefail

if [ $# -ne 1 ]; then
	echo "usage: $0 OUTDIR" >&2
	exit 2
fi
mkdir -p "$1"
out=$(cd "$1" && pwd)
cd "$(dirname "${BASH_SOURCE[0]}")/.."

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp LICENSE THIRD_PARTY_NOTICES "$work/"

# Keeps macOS's tar from adding its own files to the archives.
export COPYFILE_DISABLE=1

archives=()
for target in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64 windows_amd64; do
	binary=loghorn-ci
	if [ "$target" = windows_amd64 ]; then binary=loghorn-ci.exe; fi
	CGO_ENABLED=0 GOOS=${target%_*} GOARCH=${target#*_} \
		go build -trimpath -ldflags="-s -w" -o "$work/$binary" ./cmd/loghorn-ci
	archive=loghorn-ci_$target.tar.gz
	tar --no-xattrs -czf "$work/$archive" -C "$work" "$binary" LICENSE THIRD_PARTY_NOTICES
	mv "$work/$archive" "$out/"
	archives+=("$archive")
done

cd "$out"
if command -v sha256sum > /dev/null; then
	sha256sum "${archives[@]}"
else
	shasum -a 256 "${archives[@]}"
fi > checksums.txt
cat checksums.txt
