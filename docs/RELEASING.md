# Releasing loghorn

`.github/workflows/build.yml` tests a commit on every platform below and builds its
files there, since loghorn needs cgo (DuckDB) and nothing cross-compiles. The release
and nightly workflows call it, so what they publish is what was just tested.

| Files | Runner |
|---|---|
| `loghorn_linux_amd64.tar.gz` | `ubuntu-22.04`: needs glibc 2.35 or newer |
| `loghorn_linux_arm64.tar.gz` | `ubuntu-22.04-arm`: the same |
| `loghorn_darwin_arm64.tar.gz` | `macos-latest`, built for macOS 13 or newer |
| `loghorn_darwin_amd64.tar.gz` | `macos-26-intel`, the same |
| `loghorn_X.Y.Z_windows_amd64.zip`, `loghorn-setup-X.Y.Z.exe` | `windows-2025` |
| `loghorn-ci_<os>_<arch>.tar.gz`, the same five platforms | `ubuntu-latest`: no cgo, so it cross-compiles |

`install.sh` and `checksums.txt` complete a release. `scripts/release-checksums.sh`
stops one with a missing or unknown file.

`loghorn-ci` is the small build that the GitHub action (`action.yml`) installs. The
action at tag `vX.Y.Z` installs that release's `loghorn-ci`, so a release is also a
version of the action.

## Channels

- **Stable**: a tag `vX.Y.Z`, cut by hand. It becomes GitHub's "latest" release, which
  `install.sh` and the Homebrew tap follow.
- **Prerelease**: a tag with a suffix (`v0.3.0-rc.1`). It is never "latest" and leaves
  the tap alone.
- **Nightly**: `nightly.yml` publishes `main` as the `nightly` prerelease every day
  that `main` moved, or on demand from the Actions tab. The release and its tag are
  replaced each time. It has no Windows installer, whose version must be a number.

Upgrades can't be undone: a new `serve` may upgrade the data folder, and an older one
then refuses to start on it. The release notes (`.github/release-notes.md`) and the
nightly's notes say so.

## Cutting a stable release

1. Check that `main` is green, and that the last nightly was built: it runs the same
   `build.yml`.
2. For the first release, and after a change to the workflows, `install.sh` or
   `packaging/`, tag `v0.3.0-rc.1` first and try what it publishes. A nightly doesn't
   build the Windows installer, check the version against a tag, or run `release.yml`;
   a prerelease does all but update the tap.
3. Tag what is on GitHub, and push the tag:

   ```sh
   git fetch
   git tag v0.3.0 origin/main
   git push origin v0.3.0
   ```

4. `release.yml` tests, builds and publishes the release, with notes that list the
   commits since the previous stable tag, then updates the Homebrew tap in a job of its
   own. Re-run the failed jobs of a failed run. A published release is never replaced:
   tag a new version.
5. Update the Scoop and winget manifests (`packaging/`).

The repository's rules don't let a `v*` tag be moved or deleted, so a tag that failed for
a reason in the code is used up: fix it and tag the next version.

The binary's version comes from the tag: `go build` stamps it into the build info
(`go version -m loghorn` shows it), so there are no `-ldflags -X` flags.
`scripts/check-version.sh` checks it. Go stamps a commit's highest tag, so a prerelease
and then the stable release can share a commit, but not the other way round.

## Before April 2027: the Linux runners

GitHub removes `ubuntu-22.04` and `ubuntu-22.04-arm` on 2027-04-17, and fails jobs on
them on 2027-03-23, 03-30, 04-06 and 04-13
([announcement](https://github.com/actions/runner-images/issues/14254)). On a newer
runner the Linux binary would need a newer glibc than the 2.35 that the README and
`install.sh` promise. Either build it in an `ubuntu:22.04` container on a newer runner,
or raise the promise.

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
