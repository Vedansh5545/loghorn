# Releasing loghorn

`.github/workflows/build.yml` tests a commit on every platform below and builds its
files there, since loghorn needs cgo (DuckDB) and nothing cross-compiles. The release
and nightly workflows call it, so what they publish is what was just tested. On the Intel
Mac, which is slow, it runs only the root package's tests, which include those of the
real binary.

| Files | Runner |
|---|---|
| `loghorn_linux_amd64.tar.gz` | `ubuntu-24.04`: needs glibc 2.39 or newer |
| `loghorn_linux_arm64.tar.gz` | `ubuntu-24.04-arm`: the same |
| `loghorn_darwin_arm64.tar.gz` | `macos-latest`, built for macOS 13 or newer |
| `loghorn_darwin_amd64.tar.gz` | `macos-26-intel`, the same |
| `loghorn_X.Y.Z_windows_amd64.zip`, `loghorn-setup-X.Y.Z.exe` | `windows-2025` |
| `loghorn-ci_<os>_<arch>.tar.gz`, the same five platforms | `ubuntu-latest`: no cgo, so it cross-compiles |

`install.sh` and `checksums.txt` complete a release. `scripts/release-checksums.sh`
stops one with a missing or unknown file.

`loghorn-ci` is the small build that the GitHub action (`loghorn-ci/action.yml`)
installs. `jimbeveridge/loghorn/loghorn-ci@vX.Y.Z` installs that release's `loghorn-ci`,
`@latest` the newest stable release's and `@nightly` the nightly's, so a release is also a
version of the action.

## Channels

- **Stable**: a tag `vX.Y.Z`, cut by hand. It becomes GitHub's "latest" release, which
  `install.sh` and the Homebrew tap follow. `release.yml` also moves the git tag `latest`
  to it, since `uses: …@latest` needs a tag, and then tries the action at `@latest`.
- **Prerelease**: a tag with a suffix (`v0.1.0-rc.1`). It is never "latest" and leaves
  the tap alone.
- **Nightly**: `nightly.yml` publishes `main` as the `nightly` prerelease every day
  that `main` moved, or on demand from the Actions tab. The release and its tag are
  replaced each time, and then `nightly.yml` tries the action at `@nightly`. It has no
  Windows installer, whose version must be a number.

A data folder is read only by versions with its schema: `serve` refuses to start on an
older or a newer one, and converts nothing. The release notes
(`.github/release-notes.md`) and the nightly's notes say so.

## Cutting a stable release

1. Check that `main` is green, and that the last nightly was built: it runs the same
   `build.yml`.
2. For the first release, and after a change to the workflows, `install.sh` or
   `packaging/`, tag `v0.1.0-rc.1` first and try what it publishes. A nightly doesn't
   build the Windows installer, check the version against a tag, or run `release.yml`;
   a prerelease does all but move `latest` and update the tap.
3. Tag what is on GitHub, and push the tag. After a prerelease, wait for its run to
   finish and tag the same commit (`git tag v0.1.0 v0.1.0-rc.1`). Push no change to
   `.github/workflows/` from the first of these tags until the release's run ends:
   GitHub doesn't let a workflow tag a commit whose workflow files differ from `main`'s,
   so `latest` wouldn't move.

   ```sh
   git fetch
   git tag v0.1.0 origin/main
   git push origin v0.1.0
   ```

4. `release.yml` tests, builds and publishes the release, with notes that list the
   commits since the previous stable tag, then moves `latest` and updates the Homebrew
   tap, each in a job of its own. Re-run the failed jobs of a failed run. A published
   release is never replaced: tag a new version.

   If the `latest` job failed because GitHub refused the tag, the old `latest` stays.
   Move it with your own git login, then re-run the failed jobs, which try the action:

   ```sh
   git push -f origin 'v0.2.0^{commit}:refs/tags/latest'
   ```

   Not for v0.1.0: its run has an older job, which would delete `latest`.

5. Update the Scoop and winget manifests (`packaging/`).

The repository's rules don't let a `v*` tag be moved or deleted, so a tag that failed for
a reason in the code is used up: fix it and tag the next version.

The binary's version comes from the tag: `go build` stamps it into the build info
(`go version -m loghorn` shows it), so there are no `-ldflags -X` flags.
`scripts/check-version.sh` checks it. Go stamps a commit's highest tag, so a prerelease
and then the stable release can share a commit, but not the other way round: a
prerelease's builds fail once the stable tag is there.

## The Linux runners

A Linux binary needs the glibc of the image it was built on, or newer. Moving `build.yml`
to a newer Ubuntu therefore drops systems: raise `min_glibc` in `install.sh` and the
README's requirement with it.

## Third-party notices

Every package holds `THIRD_PARTY_NOTICES`, the licenses of the software in it. After a
change of dependencies (a Dependabot pull request too), run
`scripts/third-party-notices.sh` and commit the result: `notices.yml` fails until the
file matches. `licenses/README.md` says what is kept by hand.

## DuckDB without the TPC extensions

The Linux and macOS builds leave out DuckDB's `tpch` and `tpcds` extensions (D-071).
`scripts/duckdb-without-tpc.sh` prints the build's environment, from the archives and flags
of the module that `go.mod` pins. To build the same way in a checkout (bash or zsh):

```bash
scripts/duckdb-without-tpc.sh /tmp/loghorn-duckdb > /tmp/loghorn-duckdb.env &&
while read -r v; do export "$v"; done < /tmp/loghorn-duckdb.env &&
go build -trimpath -ldflags="-s -w" -o loghorn .
```

If a DuckDB upgrade makes the script stop, compare the module's `prebuilt.go` and
`static_extension_loader.c` with what it expects.

## Homebrew tap

`release.yml` writes `Formula/loghorn.rb` (from `scripts/homebrew-formula.sh`) to the
`homebrew-tap` repository of the same owner, when the `HOMEBREW_TAP_TOKEN`
secret is set; without it the step is skipped with a notice. To set it up:

1. Create the public repository `homebrew-tap`.
2. Create a fine-grained token with Contents read and write on that repository only.
3. Add it to this repository as the Actions secret `HOMEBREW_TAP_TOKEN`.

Users then install with `brew install jimbeveridge/tap/loghorn`. When the token
expires, the release's `homebrew` job fails: replace the secret and re-run that job.

`homebrew.yml` installs the latest release from a formula that the script writes, on Linux
when the script changes, and on both Macs too for a pull request or when it is run from
the Actions tab.
