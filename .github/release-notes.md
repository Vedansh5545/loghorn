## Install

Download the archive for your platform below and put `loghorn` (`loghorn.exe` on
Windows) on your `PATH`; `checksums.txt` has each archive's SHA-256. On macOS, with
Homebrew: `brew install jimbeveridge/loghorn/loghorn`.

## Upgrading

The first `serve` of a new version may upgrade the data folder in place (its progress
is on `serve`'s log). **There is no going back:** an older loghorn refuses to start on
an upgraded data folder. To return to an older version, stop `serve` and move the data
folder aside; the records in it can't be read by the older version.
