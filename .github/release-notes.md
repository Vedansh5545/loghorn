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

A new version may store records in a new format, and loghorn doesn't convert old ones:
`serve` then refuses to start on the data folder, leaves it as it is, and says to delete
it and import your logs again. An older version refuses a newer one's folder too. To
keep the old records for the version that wrote them, stop `serve` and move the data
folder aside.
