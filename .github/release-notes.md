## Install

On Linux and macOS:

```sh
curl -fsSL https://github.com/jimbeveridge/loghorn/releases/latest/download/install.sh | sh
```

Or with Homebrew:

```sh
brew install jimbeveridge/tap/loghorn
```

On Windows, run `loghorn-setup-*.exe` below. The
[README](https://github.com/jimbeveridge/loghorn#quick-start) has the other ways.
`checksums.txt` has each file's SHA-256. The `loghorn-ci_*` archives are what the
[GitHub action](https://github.com/jimbeveridge/loghorn/blob/main/docs/guide/ci.md)
installs.

## Upgrading

The first `serve` of a new version may upgrade the data folder in place (its progress
is on `serve`'s log). **There is no going back:** an older loghorn refuses to start on
an upgraded data folder. To return to an older version, stop `serve` and move the data
folder aside; the records in it can't be read by the older version.
