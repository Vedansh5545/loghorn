#!/bin/bash
# Checks that a release has every file, adds install.sh and checksums.txt.
#
#   scripts/release-checksums.sh DIR VERSION
#
# DIR holds what build.yml uploaded; VERSION is the tag, or nightly. The
# installers, the package managers' manifests and the action find files by
# these names, so a missing or an unknown one stops the release.

set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
version=${2#v}
cd "$1"
cp "$root/install.sh" .

{
	echo install.sh
	for target in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64; do
		echo "loghorn_$target.tar.gz"
		echo "loghorn-ci_$target.tar.gz"
	done
	echo loghorn-ci_windows_amd64.tar.gz
	echo "loghorn_${version}_windows_amd64.zip"
	if [ "$version" != nightly ]; then echo "loghorn-setup-$version.exe"; fi
} | LC_ALL=C sort > ../expected.txt
ls | LC_ALL=C sort | diff ../expected.txt - >&2 || {
	echo "The release's files are not the expected ones (< missing, > unknown)." >&2
	exit 1
}
rm ../expected.txt

if command -v sha256sum > /dev/null; then sha256sum -- *; else shasum -a 256 -- *; fi > ../checksums.txt
mv ../checksums.txt .
cat checksums.txt
