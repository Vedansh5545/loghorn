# Working on loghorn

[← README](../../README.md) · building from a checkout and the `air` rebuild loop.

From a checkout, build with `go build -trimpath -ldflags="-s -w" -o loghorn .`. The flags drop debug information and cut the binary from about 99 MB to 76 MB on macOS; leave them off for a debug build.

Working on loghorn itself, run [air](https://github.com/air-verse/air) from the checkout
(`go install github.com/air-verse/air@latest`, then `air`): `.air.toml` rebuilds and
restarts `serve` whenever a Go file or the web page changes. A relink takes about two
seconds.

air suits `serve`, which can restart without its clients noticing much, but probably not
the other commands. air starts its command in the loghorn checkout, so `loghorn run`
would run your app there, and every rebuild interrupts the whole process group, which
would restart your dev server along with loghorn. Keep `serve` under air and start
`loghorn run` from your app's directory as usual: it finds the restarted serve through
the socket. A run started while serve restarts fails, unless it spools (`-spool`, or
`[run] spool = true`): then it records to the data folder for serve to pick up.

`docs/ROADMAP.md` tracks what is built and what is planned. Design documents for each feature live in `docs/superpowers/specs/`.
