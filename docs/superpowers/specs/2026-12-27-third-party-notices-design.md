# Third-party notices in every release

## Why

loghorn's releases contain other people's code: Go modules, Go's own library,
DuckDB and what DuckDB bundles, and C and C++ runtimes. Their licenses ask for
their notices to go with a binary. Until now the packages held only loghorn's own
`LICENSE`. The planned text-format parsers will also adapt material from lnav
(BSD-2-Clause), which needs the same.

## Design

- One committed file, `THIRD_PARTY_NOTICES`, covers both programs on every
  platform: each component with its version and full license text.
- `scripts/third-party-notices.sh` writes it, from three sources:
  - `go-licenses` (pinned), run for every release target, with a list of allowed
    licenses. Any other license, or none, stops the script. `NOTICE` and `PATENTS`
    files next to a license are included.
  - The license files in DuckDB's source, at the version `go.mod` links.
  - `licenses/`, kept by hand, for what the first two can't find
    (`licenses/README.md`).
- `notices.yml` runs the script with `-check` and fails when the file is out of
  date. A dependency update therefore needs the script run again.
- The file is in the Linux and macOS archives, the Windows zip and installer, and
  every `loghorn-ci` archive. Packaging fails if it is missing. The Homebrew
  formula installs it when the archive has it (0.2.0's doesn't).
- `install.sh` still installs only the program; the archive it downloads holds the
  notices.

## Approaches

- **A committed file, checked in CI** (chosen). A license change shows in review,
  and a release doesn't depend on a download.
- **Generated in the release build.** Never out of date, but nobody sees a change,
  and a failed download stops a release.
- **`go-licenses` alone.** It sees one MIT license for DuckDB and none of the code
  inside it, and it skips Go's own library.

## Not in this change

- The TPC-H and TPC-DS code in DuckDB's static libraries, which the macOS and Linux
  builds link. TPC's own agreement covers it. The file holds the agreement, since it
  is one of DuckDB's license files, but nothing more is done here about its terms
  (such as the legend it asks for, or TPC-DS's notice). Leaving that code out of the
  builds is the likely answer, as a change of its own.
- lnav's license: it is added with the first material taken from it.
- A command that prints the notices.
