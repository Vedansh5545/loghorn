# Hand-kept license texts

`scripts/third-party-notices.sh` writes `THIRD_PARTY_NOTICES`, which every release
package holds. It finds the licenses of Go modules and of DuckDB's bundled code by
itself. The texts here are for what it can't find:

| File | For | From |
|---|---|---|
| `go.txt` | Go's standard library and runtime | `LICENSE` and `PATENTS` of the Go distribution |
| `duckdb-source-headers.txt` | code and data in DuckDB with no license file of their own | copyright comments in DuckDB's `src/`, `extension/` and `third_party/` (a folder's `LICENSE` may not cover every file in it), and unicode.org's license; search them again on a DuckDB upgrade |
| `gcc-runtime-exception.txt` | libstdc++ and libgcc, linked into the Linux and Windows builds | GCC's `COPYING.RUNTIME` |
| `mingw-w64-runtime.txt` | the MinGW-w64 runtime, linked into the Windows builds | mingw-w64's `COPYING.MinGW-w64-runtime.txt` |
| `winpthreads.txt` | winpthreads, linked into the Windows builds | mingw-w64's `mingw-w64-libraries/winpthreads/COPYING` |
| `lnav.txt` | lnav's `glog_log.json` and `java_log.json`, followed by `internal/textformat` | `LICENSE` of github.com/tstack/lnav |

When you copy or adapt code, patterns or sample data from another project, add its
license here and a `section` line for it in the script, and name the project in a
comment where its material is used.

## What a release really holds

What the TPC audit of DuckDB 2.0.1 taught us (D-071). This is how we read the terms,
not legal advice.

- **A Go module's `LICENSE` doesn't cover the C++ it links.** `go-licenses` sees one MIT
  license for each `go.duckdb.org/libduckdb/*` module. The archives in it also hold
  everything DuckDB bundles: its source has 29 license files in all.
- **Read the link flags, not a description of them.** The module's `prebuilt.go` names the
  archives it links, and `static_extension_loader.c` the extensions it registers. We were
  told that the bindings link only four extensions; they also link `tpch` and `tpcds`.
- **DuckDB's settings don't matter here.** `autoload_known_extensions = false` stops a
  download. An extension that is linked in is in the file we distribute, used or not.
- **No license file doesn't mean no terms.** `extension/tpcds` has none, and the comments
  in its sources reserve all rights to the TPC. `extension/tpch` has the TPC's own
  agreement, which asks for more than a notice. Search the source comments too, and leave
  code out when nothing in it lets us distribute it.
- **Each platform links something else.** Linux and macOS link the static archives,
  Windows ships DuckDB's `duckdb.dll`. Check each one.

### On a DuckDB upgrade

1. Compare the archives in `prebuilt.go` with the version before. For a new one, read its
   license and its source comments before a release holds it.
2. Run `scripts/duckdb-without-tpc.sh`. It stops when the module links in a way it doesn't
   know. `build.yml` then checks that the Linux and macOS binaries hold no TPC code.
3. Check `duckdb.dll` by hand, since no workflow does. Both of these should print nothing:

   ```bash
   LC_ALL=C grep -a -o -m1 furiously duckdb.dll        # text that tpch generates
   LC_ALL=C grep -a -o -m1 ss_sold_date_sk duckdb.dll  # a tpcds column
   ```

   Look for the data, not for class names or `dbgen`: the DLL has no class names even for
   the extensions it does hold, and every DuckDB lists the names of functions that an
   extension could add.
4. Search DuckDB's source comments for `duckdb-source-headers.txt` again, and run
   `scripts/third-party-notices.sh`.
