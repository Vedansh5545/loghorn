# Commands and flags

[← README](../../README.md) · every command's flags, and where the old top-level flags went.

`loghorn help <command>` lists a command's flags. `query`'s topics are under it:
`loghorn help query sql` (also `favorites`, `incident`). `loghorn help focus` and `loghorn help tests`
cover what several commands share. `loghorn help all` prints every command's help
and every topic, and `loghorn docs` prints the same as Markdown, a heading per page. Help prints on stdout. Flags take one dash or two.

| Command | Flags |
|---|---|
| `serve` | `-data`, `-socket`, `-web-port`, `-otlp-http-port`, `-otlp-grpc-port`, `-log FILE` |
| `run` | `-filter`, `-serve`, `-service`, `-spool`, `-grpc`, `-notify`, `-notify-max-age`, `-notify-reset`, `-notify-sound`, `-shutdown-grace` |
| `collect` | `-output-dir DIR` (required), `-grpc`, `-otlp-http-port`, `-otlp-grpc-port` |
| `import` | `-app`, `-tests`, `-replace`, `-temp`, `-serve`, `-web-port`, `-gh-job`, `-gh-run`, `-gh-all-jobs`, `-gh-since`, `-gh-workflow`, `-gh-branch`, `-gh-max-mb`, `-gh-no-artifacts`, `-gh-trace` |
| `query` | `-tests`, `-o`, `-format`, `-limit`, `-to-sql`, `-sql` (at most 100,000 rows), `-max-cell`, `-max-bytes`, `-timeout` (10 s, at most 60 s) |
| `ui` | `-tests`, `-print` |
| `mcp` | none: an AI client starts it ([Views from an AI client](web-view.md#views-from-an-ai-client)) |
| `here` | `-tests`, `-json` |
| `status` | `-env` |
| `bug` | `-print`, `-data` |

## loghorn collect

`loghorn collect -output-dir DIR [flags] [--] <command> [args...]` runs a command,
receives the OpenTelemetry logs, spans and metrics it exports, and writes them to files
in `DIR` as OTLP/JSON Lines, with a `.collect.json` summary. It needs no `serve` and
records nothing in loghorn. It exits with the command's status (127 when there is no such
command, 2 for a missing `-output-dir` or command or a bad flag, 1 when the folder or port can't be set
up). On GitHub Actions the file names hold the job's ID after the run ID. It is made for
CI: see [Capture telemetry in CI](ci.md) for the action, the files and the limits.

## Old top-level flags

Earlier versions took everything as top-level flags. Each now names its new home when
used:

| Before | Now |
|---|---|
| `loghorn -- cmd` | `loghorn run -- cmd` (or still `loghorn -- cmd`) |
| `cmd \| loghorn` | `cmd \| loghorn run` |
| `loghorn -web` | `loghorn serve`, then `loghorn ui` |
| `-web` with a command | `run` always sends to `serve` |
| `-otel` | `run` always points the command at `serve` |
| `loghorn -filter < file` | `loghorn run -filter < file` (which also records the file) |
| `-historical` | `serve` keeps the stored days; `loghorn import` stores one file |
| `-gh-job`, `-gh-run` | `loghorn import -gh-job …`, `-gh-run …`, or the URL |
| `-config` | `loghorn config` |
| `-url`, `-o`, `-format`, `-limit`, `-to-sql` | `loghorn query …` |
| `-instances` | `loghorn status` |
| `-exclusive` | gone: `run` no longer writes a log file per directory |
