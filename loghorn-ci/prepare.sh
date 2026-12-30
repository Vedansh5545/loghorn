#!/bin/bash
# Checks the inputs and settles where the files go and what the artifact is
# called, for action.yml. It must run under macOS's bash 3.2.
#
#   LOGHORN_ACTION_OUTPUT_DIR     empty for a new folder under RUNNER_TEMP;
#                                 a relative one is in the workspace
#   LOGHORN_ACTION_ARTIFACT_NAME  empty for loghorn-<job>-<8 hex>, or
#                                 loghorn-<job>-<label>-<8 hex> in a matrix job
#   LOGHORN_ACTION_MATRIX_VALUES  a matrix job's values, joined with "-"
#   LOGHORN_ACTION_GRPC, LOGHORN_ACTION_UPLOAD  true or false
#   LOGHORN_ACTION_HTTP_PORT, LOGHORN_ACTION_GRPC_PORT  0 to 65535, or empty
#
# Outputs: output-dir (absolute, and made), artifact-name and label (the matrix
# values as they go in names; empty without a matrix).

set -euo pipefail

fail() {
	echo "::error::$1"
	exit 1
}

dir=${LOGHORN_ACTION_OUTPUT_DIR:-}
name=${LOGHORN_ACTION_ARTIFACT_NAME:-}

# A second line would be read as another output.
case $dir$name in
*$'\n'* | *$'\r'*) fail "The action's output-dir and artifact-name must each be one line." ;;
esac
case $LOGHORN_ACTION_GRPC in
true | false) ;;
*) fail "The action's grpc must be true or false." ;;
esac
case $LOGHORN_ACTION_UPLOAD in
true | false) ;;
*) fail "The action's upload must be true or false." ;;
esac
port() {
	if [ -n "$2" ] && ! { [[ $2 =~ ^(0|[1-9][0-9]{0,4})$ ]] && [ "$2" -le 65535 ]; }; then
		fail "The action's $1 must be 0 to 65535."
	fi
}
port otlp-http-port "${LOGHORN_ACTION_HTTP_PORT:-}"
port otlp-grpc-port "${LOGHORN_ACTION_GRPC_PORT:-}"

# GitHub refuses these in an artifact's name, and would only say so after the
# command had run.
case $name in
*'"'* | *:* | *'<'* | *'>'* | *'|'* | *'*'* | *'?'* | *\\* | */*)
	fail "The action's artifact-name can't hold any of \" : < > | * ? \\ /, which GitHub refuses: $name"
	;;
esac

temp=$RUNNER_TEMP
workspace=$GITHUB_WORKSPACE
if [ "$RUNNER_OS" = Windows ]; then
	temp=$(cygpath -u "$temp")
	workspace=$(cygpath -u "$workspace")
	if [ -n "$dir" ]; then dir=$(cygpath -u "$dir"); fi
fi

if [ -z "$dir" ]; then
	dir=$(mktemp -d "$temp/loghorn-otel.XXXXXX")
else
	case $dir in
	/*) ;;
	*) dir=$workspace/$dir ;;
	esac
	# upload-artifact reads its path as a pattern, and would upload nothing.
	case $dir in
	*'['* | *']'* | *'*'* | *'?'*) fail "The action's output-dir can't hold any of [ ] * ?, which the upload reads as a pattern: $dir" ;;
	esac
	# Made here, so it is there for the command even without loghorn-ci.
	mkdir -p "$dir" || fail "The action's output-dir can't be made: $dir"
	# The whole folder is uploaded. The workspace and RUNNER_TEMP can hold the
	# job's token, so neither may be in it.
	real=$(cd "$dir" && pwd -P)
	for keep in "$workspace" "$temp"; do
		case $(cd "$keep" && pwd -P)/ in
		"${real%/}"/*) fail "The action's output-dir must be a folder of its own, as all of it is uploaded: $dir holds $keep" ;;
		esac
	done
	# Git's own files can hold the job's token too, and hidden files are
	# uploaded.
	case $real/ in
	*/.git/*) fail "The action's output-dir can't be in a .git folder, as all of it is uploaded: $dir" ;;
	esac
	if [ -n "$(find "$real" -name .git 2>/dev/null)" ]; then
		fail "The action's output-dir can't hold a git checkout, as all of it is uploaded, .git included: $dir"
	fi
fi

# safe TEXT prints TEXT with every character that isn't safe in a name made "-".
safe() {
	printf %s "$1" | LC_ALL=C tr -c 'A-Za-z0-9_-' '-'
}

# Cut, as a matrix can have many values and a file's name is limited.
label=$(safe "${LOGHORN_ACTION_MATRIX_VALUES:-}")
label=${label:0:60}

if [ -z "$name" ]; then
	name=loghorn-$(safe "${GITHUB_JOB:-job}")${label:+-$label}-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
fi

if [ "$RUNNER_OS" = Windows ]; then dir=$(cygpath -w "$dir"); fi
{
	echo "output-dir=$dir"
	echo "artifact-name=$name"
	echo "label=$label"
} >> "$GITHUB_OUTPUT"
