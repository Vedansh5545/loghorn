#!/bin/bash
# Checks the folder a 'loghorn-ci collect' wrote, for the action's workflow.
#
#   check.sh DIR SIGNAL...
#
# DIR must hold, for each SIGNAL (logs, traces, metrics), a non-empty file of
# whole JSON lines, and a .collect.json with "ended". Exits 1, saying what is
# missing, when it doesn't.

set -euo pipefail

if [ $# -lt 2 ]; then
	echo "usage: $0 DIR SIGNAL..." >&2
	exit 2
fi
dir=$1
shift
status=0

missing() {
	echo "$dir: $1" >&2
	status=1
}

# whole FILE succeeds when FILE is lines of JSON objects, the last one ended.
whole() {
	node -e '
		const text = require("fs").readFileSync(process.argv[1], "utf8");
		if (!text.endsWith("\n")) process.exit(1);
		for (const line of text.slice(0, -1).split("\n")) {
			const v = JSON.parse(line);
			if (v === null || typeof v !== "object") process.exit(1);
		}
	' "$1" 2> /dev/null
}

ended() {
	node -e '
		const s = JSON.parse(require("fs").readFileSync(process.argv[1], "utf8"));
		if (!s.ended) process.exit(1);
	' "$1" 2> /dev/null
}

for signal in "$@"; do
	found=
	for file in "$dir"/*."$signal".jsonl; do
		[ -f "$file" ] || continue
		found=yes
		whole "$file" || missing "$(basename "$file") is not whole JSON lines"
	done
	[ -n "$found" ] || missing "no $signal file"
done

found=
for file in "$dir"/*.collect.json; do
	[ -f "$file" ] || continue
	found=yes
	ended "$file" || missing "$(basename "$file") has no \"ended\""
done
[ -n "$found" ] || missing "no .collect.json file"

exit $status
