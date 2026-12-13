# Release builds and installers

Date: 2026-11-27. Status: draft for approval.

## Why

Adding DuckDB grew the loghorn binary from 26 MB to 99 MB. 23 MB of that is
debug information that `-trimpath -ldflags="-s -w"` removes, giving 76 MB
(measured on darwin-arm64 at `7d7a06b`). Today the only install path is
`go install`, and a Go module cannot set linker flags for its users, so
every install gets the 99 MB debug build and needs Go plus a C/C++
toolchain. People expect a Go CLI to be one download away on macOS and
Linux.

The prod build must be the stripped one. A local `go build` stays the
full-size debug build.

## Goals

- Tagged releases (`vX.Y.Z`) publish stripped binaries for darwin-arm64,
  darwin-amd64, linux-amd64 and linux-arm64.
- Install channels, all serving those builds or the same flags:
  - GitHub Release archives with a checksums file.
  - A Homebrew tap formula with bottles, for macOS and Linux.
  - `.deb` and `.rpm` packages attached to the release.
  - An `install.sh` for `curl … | sh`.
- `loghorn version` prints the release version in every channel.
- CI proves each artifact runs on the oldest platform we claim to support.

## Non-goals

- Windows was a non-goal until `run` worked there. It does now (issue #19);
  see Windows below.
- Alpine/musl. DuckDB's prebuilt libraries are glibc-only.
- Apple signing and notarization. The formula and `install.sh` don't
  trigger Gatekeeper (see below), so the $99/yr account can wait.
- A hosted apt/yum repository. `.deb`/`.rpm` files on the release are
  enough until people ask for `apt upgrade`.
- A Homebrew cask, Docker image, AUR, Nix or Snap.
- Custom DuckDB builds that drop unused extensions (TPC-H, TPC-DS, httplib,
  autocomplete). They'd save an estimated 3–6 MB for an ongoing upkeep cost.
- Running `serve` as a system service from the packages.

## Anti-goals

- A release binary that fails on a supported distro with
  `GLIBC_x.yz not found`.
- A release binary built without `-s -w`.
- Any install path that asks the user to bypass Gatekeeper (`xattr -d`,
  right-click → Open).
- Packages that run `serve` as root or install a system-wide unit. serve
  is per user, and it refuses to start under an AI agent.

## Constraints

- **cgo.** `github.com/duckdb/duckdb-go/v2` links a prebuilt C++ static
  library (`go.duckdb.org/libduckdb/<os>-<arch>`), so binaries can't be
  cross-compiled from one host without a C++ cross toolchain. Each target
  builds on a native runner.
- **glibc floor.** The Linux link uses `-lstdc++ -lm -ldl` dynamically, so
  a binary needs the glibc and libstdc++ of its build host or newer. Build
  Linux on `ubuntu-22.04` (glibc 2.35). Ubuntu 22.04+, Debian 12+,
  Fedora 36+ and RHEL/Rocky/Alma 10 are supported. RHEL/Rocky/Alma 9
  (glibc 2.34), Debian 11 and older are not; the user decided this on
  2026-11-27. Users on those systems can use Homebrew on Linux, which
  builds from source.
- **Runners.** Free GitHub-hosted runners for public repos: `macos-latest`
  (arm64), an Intel macOS image (`macos-15-intel` at the time of writing;
  the builder confirms which Intel image is current), `ubuntu-22.04`,
  `ubuntu-22.04-arm`.
- **Go version.** `go.mod` says `go 1.26.1`; workflows use
  `go-version-file: go.mod`, as `test.yml` does.
- **Size flags.** Every release build uses
  `-trimpath -ldflags="-s -w -X main.buildVersion=<version>"`. On Linux the
  link passes `-rdynamic`, so the dynamic symbol table survives `-s`. That
  is expected and not a failure.

## Approaches

1. **GoReleaser OSS on one host, cross-compiling** (goreleaser-cross or
   zig cc). One config file and the standard way to do Go releases, but
   cross-compiling DuckDB's C++ for darwin needs osxcross and the macOS SDK,
   and it breaks with each new DuckDB release.
2. **GoReleaser Pro split/merge.** Native runners build their own targets,
   then one job merges the results and publishes. It's the clean GoReleaser
   answer to cgo, but it needs a paid license.
3. **A plain workflow with nfpm** (chosen). A matrix of native runners runs
   `go build` and packs a tarball. Linux jobs also run the `nfpm` CLI for
   `.deb`/`.rpm`. A final job writes `checksums.txt`, creates the GitHub
   Release with `gh release create`, and opens the tap PR. No license, no
   cross toolchain, and about 150 lines of YAML and shell that can be read
   top to bottom. The cost is hand-written steps that GoReleaser would
   template for us.

I recommended GoReleaser before the cgo constraint was worked through. Free
GoReleaser can't merge per-runner builds, so the plain workflow is my call.
Homebrew chose formula plus bottles, and only macOS and Linux ship; both
were decided by the user.

## Design

### Version stamping

- Add `var buildVersion string` in package `main`. `version()` in
  `cmd_serve.go` returns it when it's set, and otherwise falls back to
  `debug.ReadBuildInfo` as today. That fallback still covers `go install
  …@vX.Y.Z`. The release workflow and the formula both set it with
  `-X main.buildVersion=vX.Y.Z`. A formula build from a source tarball has
  no `.git`, so build info alone would report `devel`.
- Add a `loghorn version` command that prints `loghorn vX.Y.Z` plus the Go
  version and `GOOS/GOARCH`. Every smoke test and the formula's `test do`
  block call it. It needs a line in `topHelp` and the README help block,
  which `TestReadmeUsageMatchesHelp` keeps in sync. (My call: a command
  fits the existing `cmdX` shape better than a `-version` flag.)

### Release workflow (`.github/workflows/release.yml`)

Trigger: a pushed tag matching `v*.*.*`. Permissions: `contents: write`,
plus `id-token: write` and `attestations: write` for provenance.

**Job `build`**, a matrix of four:

| target | runner |
|---|---|
| darwin-arm64 | `macos-latest` |
| darwin-amd64 | the current Intel macOS image |
| linux-amd64 | `ubuntu-22.04` |
| linux-arm64 | `ubuntu-22.04-arm` |

Steps:
1. Check out, set up Go, run `go test ./...` (a release from a red tree
   is not allowed).
2. `CGO_ENABLED=1 go build -trimpath -ldflags="-s -w -X main.buildVersion=$TAG" -o loghorn .`
3. Checks on the binary:
   - `./loghorn version` prints `$TAG`.
   - Size guard: fail if the binary is over 90 MB. That catches a lost
     `-s -w` (99 MB) while leaving room for DuckDB growth. The builder
     adjusts the limit if a target measures differently.
   - macOS: record the binary's minimum macOS version (`otool -l`,
     `LC_BUILD_VERSION` `minos`) in the job summary. The README states it.
   - The glibc floor isn't checked here: a binary built on 22.04 always
     passes an objdump check. The proof is `package-test`, which runs the
     binary on the oldest supported distros.
4. Pack `loghorn_${VERSION}_${os}_${arch}.tar.gz` holding `loghorn`,
   `LICENSE` and `README.md`. `VERSION` is the tag without its `v`.
5. Linux only: `nfpm pkg` for `deb` and `rpm` from a committed
   `packaging/nfpm.yaml`:
   - Installs `/usr/bin/loghorn` and `/usr/share/doc/loghorn/LICENSE`.
   - Depends on `libc6 (>= 2.35)` and `libstdc++6` for deb, and on
     `glibc >= 2.35` and `libstdc++` for rpm.
   - No scripts, units or config files.
6. Upload the files as workflow artifacts and generate a build-provenance
   attestation (`actions/attest-build-provenance`).

**Job `package-test`** (needs `build`, Linux only): install each package
in a clean container and run `loghorn version`:
- `.deb` in `ubuntu:22.04` and `debian:12`
- `.rpm` in Rocky Linux 10 and `fedora:latest`
- the tarball in `ubuntu:22.04`

amd64 runs on `ubuntu-22.04` and arm64 on `ubuntu-22.04-arm`. Run
`version` only, never `serve`, because a container shell isn't a dev
machine.

**Job `release`** (needs both):
1. Download the artifacts and write `checksums.txt` (`sha256sum`).
2. `gh release create $TAG --generate-notes` with the tarballs, packages,
   checksums and `install.sh`.
3. Bump the tap formula (below).

A tag containing `-` (for example `v0.2.0-rc1`) makes a prerelease and
skips the tap bump.

### Homebrew tap

- Public repo `jimbeveridge/homebrew-tap`, shared with worktree-ports
  (its spec: `~/code/worktree-ports/docs/superpowers/specs/2026-11-27-homebrew-distribution-design.md`).
  Whichever project gets there first creates it with
  `brew tap-new jimbeveridge/homebrew-tap`. That template includes the
  `brew test-bot` workflow that builds bottles on PRs and the `pr-pull`
  workflow that publishes them. Users install with
  `brew install jimbeveridge/tap/loghorn`. Both tools use the same tap
  conventions: `Formula/<name>.rb`, a release job that opens a bump PR with
  the secret `HOMEBREW_TAP_TOKEN`, and a `pr-pull` label as the one manual
  step.
- Installing both together is a single line:
  `brew install jimbeveridge/tap/loghorn jimbeveridge/tap/worktree-ports`.
  loghorn's README and the tap's README show it; worktree-ports' own docs
  don't name loghorn, by that repo's rule. The formulae don't depend on each
  other, because the tools are complementary and neither needs the other.
- `Formula/loghorn.rb`:
  - `url` points at the GitHub source tarball for the tag, with its
    `sha256`.
  - `depends_on "go" => :build`.
  - The build is
    `system "go", "build", *std_go_args(ldflags: "-s -w -X main.buildVersion=v#{version}")`.
    `std_go_args` adds `-trimpath`.
  - `test do` asserts `loghorn version` contains `version`.
  - `license "Apache-2.0"`, to match `LICENSE`. nfpm's `license` field
    uses the same value.
- Bottles: the tap's test-bot matrix has four runners: macOS arm64,
  macOS Intel, Linux x86_64 (`ubuntu-22.04`) and Linux arm64
  (`ubuntu-22.04-arm`). The tap's `brew tap-new` template starts with
  fewer, so whichever project creates the tap sets the matrix to these four
  from the start. Every tap PR, worktree-ports bumps included, runs on all
  four. That's cheap, and it gives one workflow for every formula in the
  tap (my call).
  - A bottle installs only on the macOS version it was built on or newer.
    The macOS runners use the oldest macOS image GitHub still offers for
    each architecture, which widens the range the bottles cover.
  - On an older macOS, brew builds from source by itself. That needs Go
    (`depends_on "go" => :build`) and the Command Line Tools, which brew
    needs anyway. The build links DuckDB's prebuilt library; it doesn't
    compile DuckDB.
  - Bottles are built with the formula's own flags, so they're stripped
    too.
  - Bottles and formula builds are not quarantined, so there's no
    Gatekeeper prompt. This is why we can skip notarization.
- The first `Formula/loghorn.rb` is written by hand in the tap for
  `v0.1.0` and merged through test-bot and `pr-pull`, so the first bottles
  exist. The release job only bumps it after that.
- Release bump: the `release` job uses a fine-grained PAT, stored as the
  secret `HOMEBREW_TAP_TOKEN` and scoped to the tap repo's contents and
  pull requests, to open a PR on the tap that changes `url` and `sha256`.
  test-bot builds bottles on that PR; adding the `pr-pull` label publishes
  them and merges. (My call: keep that label as the one manual step, so a
  broken bottle never ships silently. Automating it can come later.)

### `install.sh` (repo root)

- POSIX `sh`, `set -eu`. Detects `uname -s`/`uname -m` and maps
  `x86_64`/`amd64` to `amd64` and `aarch64`/`arm64` to `arm64`. On any other
  OS or architecture it exits with a message pointing to the README.
- Version: `LOGHORN_VERSION` if set, otherwise the latest release. It reads
  the redirect of `https://github.com/jimbeveridge/loghorn/releases/latest`,
  which avoids the GitHub API and its rate limits.
- Downloads the tarball and `checksums.txt` to a `mktemp -d` directory and
  checks the sha256 (`sha256sum`, or `shasum -a 256` on macOS). On a
  mismatch it stops before installing anything.
- Installs to `LOGHORN_INSTALL_DIR`, defaulting to `~/.local/bin`, without
  sudo. It warns if that directory isn't on `PATH`.
- Linux: before installing, it compares `ldd --version` with 2.35. If glibc
  is older (or musl), it stops with a clear message instead of leaving a
  binary that fails at run time.
- macOS: `curl` doesn't set the quarantine attribute, so Gatekeeper doesn't
  block the installed binary. The script must not call `xattr`. If a
  Gatekeeper report shows up anyway, the answer is notarization, not a
  workaround.
- Served from `https://raw.githubusercontent.com/jimbeveridge/loghorn/main/install.sh`
  and also attached to each release.
- Tested in CI (a job in `test.yml` that also runs on PRs that touch it):
  `shellcheck`, plus a run against the latest published release on
  ubuntu-22.04 and macos-latest, guarded so it skips until the first
  release exists.

### Windows (added 2026-12-13, issue #19)

- **Two files.** DuckDB's static libraries don't link with MSYS2's gcc, so
  Windows links `duckdb.dll` (from DuckDB's release, checksum pinned in
  `.github/actions/duckdb-windows`, which `test.yml` uses too) and ships it
  next to `loghorn.exe`. Neither needs the Visual C++ runtime: `loghorn.exe`
  imports Windows, the UCRT (in Windows 10 and later) and `duckdb.dll`, and
  `duckdb.dll` only Windows. The release job fails if either imports more.
- **Release job** (`windows` in `release.yml`, on `windows-2025`): `go test`,
  `-trimpath -ldflags="-s -w"`, a 32 MB size guard (unstripped is about
  43 MB), the version check from `go version -m`, and a smoke test that
  starts serve from `dist\`, runs `status` and a query, and stops it with
  `service stop`, as the installer does. It publishes
  `loghorn_X.Y.Z_windows_amd64.zip` (`loghorn.exe`, `duckdb.dll`, `LICENSE`,
  `README.md`) and `loghorn-setup-X.Y.Z.exe`. A `publish` job writes
  `checksums.txt` over every platform's files and creates the release.
- **Installer** (`packaging/windows/loghorn.iss`, Inno Setup 6.5+: the
  runner's, else a pinned one from Chocolatey): per user, no admin rights,
  into `%LOCALAPPDATA%\Programs\loghorn`, added to the user's PATH. A
  "Start loghorn at login" box runs `loghorn service install`. An upgrade
  stops serve with the installed `loghorn service stop` before replacing
  files (and stops if that fails), then starts it again if the service is
  installed. Uninstall runs `service uninstall` (or `service stop`), takes
  the folder off PATH, and deletes `%LOCALAPPDATA%\loghorn` only if the user
  answers yes. Install and uninstall aren't tested in CI (the user's call:
  they are a registry value and a PATH entry);
  `TestServeStopRequestExitsCleanly` covers the stop they rely on.
- **Not signed** (issue #20): a downloaded setup.exe gets SmartScreen's
  "More info → Run anyway". Scoop downloads carry no mark of the web, so
  Scoop is the first channel the README gives, then winget, then setup.exe.

### README

The Quick start lists, in this order:
- `brew install jimbeveridge/tap/loghorn` (macOS and Linux)
- the `curl -fsSL …/install.sh | sh` line
- `.deb`/`.rpm` from the Releases page
- `go install -trimpath -ldflags="-s -w" …@latest` for Go users

A short "Works well with worktree-ports" note gives the combined brew line,
with one sentence on why the two fit together: per-worktree ports and
paths, and one store for every checkout's logs. The builder writes that
sentence from both READMEs.

It also states the supported platforms:
- macOS on arm64/amd64. The minimum version is the one the build job
  records.
- Linux with glibc 2.35+ on amd64/arm64, with the distro list from
  Constraints.

The darwin tarballs are for `install.sh` and scripts. A tarball downloaded
in a browser is quarantined, and Gatekeeper blocks the unsigned binary, so
the README sends Mac users to brew or `install.sh` and never suggests
downloading a darwin archive by hand (my call; notarization stays a
non-goal). "From a checkout" keeps the
debug/prod note added on 2026-11-27.

### First release

Tag `v0.1.0` from `main` after the workflow lands. Test it first with a
prerelease tag (`v0.1.0-rc1`), which runs every job except the tap bump.
Delete that prerelease once `v0.1.0` is out.

## Left to the builder

- The exact Intel macOS runner label and the macOS deployment target. The
  Go default is fine; state the result in the README.
- The nfpm version and how it's installed (the official binary release,
  pinned).
- Whether `checksums.txt` also gets signed (cosign keyless). Attestations
  already cover provenance, so it's optional.
- Fine-tuning the 90 MB size guard per target.
- The release notes format beyond `--generate-notes`.

## Open with the user

None. Homebrew (formula plus bottles) and the glibc 2.35
floor (no EL9) were decided on 2026-11-27.
