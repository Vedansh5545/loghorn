# Releasing loghorn

loghorn needs cgo (DuckDB), so every target is built and tested on its own GitHub
runner; nothing cross-compiles. `.github/workflows/test.yml` does that on every push
and pull request for the five targets DuckDB ships prebuilt libraries for:

| Target | Runner |
|---|---|
| darwin/arm64 | `macos-latest` |
| darwin/amd64 | `macos-26-intel` |
| linux/amd64 | `ubuntu-latest` (also gofmt and `-race`) |
| linux/arm64 | `ubuntu-24.04-arm` |
| windows/amd64 | `windows-latest`, with MSYS2's UCRT64 gcc |

The release and nightly workflows call `test.yml` with `package: true`, so what they
publish is exactly what was just built and tested. Each archive is
`loghorn_<version>_<os>_<arch>.tar.gz` (`.zip` on Windows) holding the binary,
`LICENSE` and `README.md`; `checksums.txt` has their SHA-256.

## Channels

- **Stable**: a tag `vX.Y.Z`, cut by hand about once a week. It becomes GitHub's
  "latest" release, which the README's download link and the Homebrew tap follow.
  Until the first stable tag, that link has nothing to show.
- **Nightly**: `nightly.yml` publishes `main` as the `nightly` prerelease every day
  that `main` moved (or on demand from the Actions tab). The release and its tag are
  replaced each time and never marked latest.

Upgrades can't be undone: a new `serve` may upgrade the data folder, and an older one
then refuses to start on it. The release notes (`.github/release-notes.md`) and the
nightly's notes say so.

## Cutting a stable release

1. Check that `main` is green on all five targets.
2. Tag and push:

   ```sh
   git tag v0.3.0
   git push origin v0.3.0
   ```

3. `release.yml` builds, tests and publishes the release with notes listing the
   commits since the previous stable tag, then updates the Homebrew tap in a job of
   its own. A failed run can be re-run: an existing release gets its files
   replaced, and a tap that already has the formula is left alone.

The binary's version comes from the tag: `go build` stamps it into the build info
(`version()` in `cmd_serve.go`; `go version -m loghorn` shows it), so there are no
`-ldflags -X` flags. It stamps the tag only when the checkout has no untracked
files, which is why `test.yml` builds before the tests run and outside the checkout.

A tag with a suffix (`v0.3.0-rc.1`) publishes a prerelease and leaves the tap alone.

## Homebrew tap

`release.yml` writes `Formula/loghorn.rb` (from `scripts/homebrew-formula.sh`) to the
`homebrew-loghorn` repository of the same owner, when the `HOMEBREW_TAP_TOKEN`
secret is set; without it the step is skipped with a notice. To set it up:

1. Create the public repository `homebrew-loghorn`.
2. Create a fine-grained token with Contents read and write on that repository only.
3. Add it to this repository as the Actions secret `HOMEBREW_TAP_TOKEN`.

Users then install with `brew install jimbeveridge/loghorn/loghorn`. Once the
first release has reached the tap, add that line to the README's Quick start and to
`.github/release-notes.md`; until then they don't mention Homebrew.
