# Where data lives

[← README](../../README.md) · the data folder, the archive and its limits, and running a second instance.

`serve` keeps everything in a per-user data folder, whatever directory it starts in:
`~/Library/Application Support/loghorn` on macOS, `$XDG_STATE_HOME/loghorn` (default
`~/.local/state/loghorn`) on Linux, `%LOCALAPPDATA%\loghorn` on Windows. `serve -data`
or `$LOGHORN_DATA_DIR` moves it. The folder is owner-only, because a dev server's
logs can carry tokens and auth headers, and a lock in it keeps a second `serve` out.

Inside it, `loghorn.duckdb` holds every record, logs and spans, in one `records`
table, and is the only copy: `serve` writes no text logs. Each finished day moves to
Parquet files in `duckdb-archive/`, one for app data and one for test data
(`records-<day>.app.g<n>.parquet`, `….test.…`); days older than `keep-days` (60) are
deleted. Small days merge into weekly files, app with app and test with test. When the
archive grows past `archive-cap` (10 GiB), `serve` deletes whole files until it fits:
test files first, oldest first, never the newest; then app files the same way. Each
deletion is logged, and `loghorn status` shows the archive's size, with each kind's
bytes, its oldest day and whether the cap cut it short (`GET /api/storage` on the socket
has the same as JSON). Text logs an older `serve` left in the folder (`loghorn.log`,
`loghorn.traces.jsonl` and their dated copies) are imported if the database lacks them,
then deleted, at the first start.

Runs spooled while `serve` was down (`run -spool`) wait in `incoming/<run id>/` until `serve`
adopts them.

## The format of the records

A new version may store records in a new format, and loghorn doesn't convert old ones:
`serve` then refuses to start on the data folder, leaves it as it is, and says to delete
it and import your logs again. An older version refuses a newer one's folder in the same
way. To keep the records for the version that wrote them, stop `serve` and move the data
folder aside instead. The
[nightly](https://github.com/jimbeveridge/loghorn/releases/tag/nightly) build may have a
newer format than the latest stable release.

## A second instance

A second instance needs its own socket, data folder and ports, and its clients
need `$LOGHORN_SOCKET`:

```sh
loghorn serve -socket /tmp/loghorn-b.sock -data ~/lh-b -web-port 4390 -otlp-http-port 4328 -otlp-grpc-port 4327
LOGHORN_SOCKET=/tmp/loghorn-b.sock loghorn run -- make test
```

Earlier versions wrote `.loghorn/` in each project; those files are left where they
are, and `loghorn import` reads them.
