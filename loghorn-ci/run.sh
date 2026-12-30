#!/bin/bash
# Runs the command under loghorn-ci collect, for action.yml, and exits as the
# command does. It must run under macOS's bash 3.2.
#
#   LOGHORN_ACTION_RUN                the command, one or more lines
#   LOGHORN_ACTION_WORKING_DIRECTORY  where it runs; empty for the workspace
#   LOGHORN_ACTION_INSTALLED          false to run it without loghorn-ci
#   LOGHORN_ACTION_OUTPUT_DIR         absolute
#   LOGHORN_ACTION_GRPC               true or false
#   LOGHORN_ACTION_HTTP_PORT, LOGHORN_ACTION_GRPC_PORT  empty for the default
#   LOGHORN_ACTION_MATRIX             the job's matrix as JSON, or null
#   LOGHORN_ACTION_LABEL              its values as they go in file names

set -euo pipefail

temp=$RUNNER_TEMP
if [ "$RUNNER_OS" = Windows ]; then temp=$(cygpath -u "$temp"); fi

# In a file, the command runs as written, with nothing to quote.
file=$(mktemp "$temp/loghorn-run.XXXXXX")
printf '%s\n' "$LOGHORN_ACTION_RUN" > "$file"

set -- bash -eo pipefail "$file"
if [ "$LOGHORN_ACTION_INSTALLED" = true ]; then
	set -- -output-dir "$LOGHORN_ACTION_OUTPUT_DIR" -- "$@"
	if [ "$LOGHORN_ACTION_GRPC" = true ]; then set -- -grpc "$@"; fi
	if [ -n "${LOGHORN_ACTION_GRPC_PORT:-}" ]; then set -- -otlp-grpc-port "$LOGHORN_ACTION_GRPC_PORT" "$@"; fi
	if [ -n "${LOGHORN_ACTION_HTTP_PORT:-}" ]; then set -- -otlp-http-port "$LOGHORN_ACTION_HTTP_PORT" "$@"; fi
	set -- loghorn-ci collect "$@"
	# Not flags, which an older loghorn-ci (the action's version) would refuse.
	# collect keeps them from the command.
	export LOGHORN_CI_MATRIX="${LOGHORN_ACTION_MATRIX:-}" LOGHORN_CI_LABEL="${LOGHORN_ACTION_LABEL:-}"
fi

cd "$GITHUB_WORKSPACE"
if [ -n "${LOGHORN_ACTION_WORKING_DIRECTORY:-}" ]; then
	# Without CDPATH, which would look for a relative folder elsewhere first.
	CDPATH='' cd -- "$LOGHORN_ACTION_WORKING_DIRECTORY" || {
		echo "::error::The action's working-directory can't be entered: $LOGHORN_ACTION_WORKING_DIRECTORY"
		exit 1
	}
fi

unset LOGHORN_ACTION_RUN LOGHORN_ACTION_WORKING_DIRECTORY LOGHORN_ACTION_INSTALLED \
	LOGHORN_ACTION_OUTPUT_DIR LOGHORN_ACTION_GRPC \
	LOGHORN_ACTION_HTTP_PORT LOGHORN_ACTION_GRPC_PORT \
	LOGHORN_ACTION_MATRIX LOGHORN_ACTION_LABEL
exec "$@"
