#!/bin/bash
# Prints the environment that builds loghorn without DuckDB's TPC extensions.
#
#   scripts/duckdb-without-tpc.sh OUTDIR >> "$GITHUB_ENV"
#
# docs/RELEASING.md shows how to build with it in a checkout.
#
# The Go bindings link DuckDB's tpch and tpcds extensions, whose code comes
# from the TPC under terms of its own, not DuckDB's MIT license (D-071). This
# links the same prebuilt archives without those two: nothing of DuckDB is
# compiled except its short loader, which names the extensions to register.
# OUTDIR (kept until the build is done) gets that loader. For Linux and macOS;
# Windows links duckdb.dll.
#
# The archives and flags come from the module that go.mod pins, so a DuckDB
# upgrade needs no change here unless it changes how the module links.

set -euo pipefail

if [ $# -ne 1 ]; then
	echo "usage: $0 OUTDIR" >&2
	exit 2
fi
mkdir -p "$1"
out=$(cd "$1" && pwd)
cd "$(dirname "${BASH_SOURCE[0]}")/.."

module=go.duckdb.org/libduckdb/$(go env GOOS)-$(go env GOARCH)
go mod download "$module"
dir=$(go list -m -f '{{.Dir}}' "$module")

# Go splits CGO_LDFLAGS at spaces.
case "$out$dir" in
*[[:space:]]*)
	echo "$0: a folder's name has a space: $out, $dir" >&2
	exit 1
	;;
esac

flags=$(sed -n 's/^#cgo LDFLAGS: //p' "$dir/prebuilt.go")
flags=${flags//'${SRCDIR}'/$dir}
kept=
for flag in $flags; do
	case $flag in
	-ltpch_extension | -ltpcds_extension) ;;
	*) kept="$kept $flag" ;;
	esac
done
grep -vE '_extension_(tpch|tpcds)_' "$dir/static_extension_loader.c" > "$out/loader.c"
if [[ $kept != *" -lduckdb_static "* ]] || grep -qi tpc "$out/loader.c" || [[ $kept == *-ltpc* ]]; then
	echo "$0: $module links DuckDB in a way this script doesn't know:$kept" >&2
	exit 1
fi

"${CC:-cc}" -O2 -I"$dir" -c "$out/loader.c" -o "$out/loader.o"
rm -f "$out/libloghorn_duckdb_loader.a"
ar rcs "$out/libloghorn_duckdb_loader.a" "$out/loader.o"

echo "GOFLAGS=-tags=duckdb_use_static_lib"
echo "CGO_LDFLAGS=-L$out -lloghorn_duckdb_loader$kept"
