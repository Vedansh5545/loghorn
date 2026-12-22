#!/bin/bash
# Checks the version Go stamped into a binary, for the release workflows.
#
#   scripts/check-version.sh BINARY VERSION
#
# VERSION is the release's tag, which the binary must carry (its version
# command and serve report it), or nightly, which has no version of its own.
# Either way the tree it was built from must have been clean.

set -euo pipefail

got=$(go version -m "$1" | tr -d '\r' | awk '$1 == "mod" { print $3 }')
echo "$1: $got"
case $got in
"" | "(devel)" | *+dirty)
	echo "$1 has the version '$got': build it from a clean checkout with its tags" >&2
	exit 1
	;;
esac
if [ "$2" != nightly ] && [ "$got" != "$2" ]; then
	echo "$1 has the version $got, not $2" >&2
	exit 1
fi
