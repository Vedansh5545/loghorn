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

When you copy or adapt code, patterns or sample data from another project, add its
license here and a `section` line for it in the script, and name the project in a
comment where its material is used.
