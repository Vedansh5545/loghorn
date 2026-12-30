<img src="images/logo.svg" alt="Loghorn" width="300">

[![test](https://github.com/jimbeveridge/loghorn/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/jimbeveridge/loghorn/actions/workflows/test.yml)
[![release](https://img.shields.io/github/v/release/jimbeveridge/loghorn?sort=semver)](https://github.com/jimbeveridge/loghorn/releases/latest)
[![Go version](https://img.shields.io/github/go-mod/go-version/jimbeveridge/loghorn)](go.mod)
[![license](https://img.shields.io/github/license/jimbeveridge/loghorn)](LICENSE)

# loghorn

**Production-grade observability for your local dev loop.**

Loghorn works with the logs you already write, from plain text to structured JSON, and
grows with you into traces, latency heatmaps and request-level analysis. It runs
entirely on your machine: no account, no API keys, no cloud bill, and your logs never
leave localhost.

<!-- TODO screenshots: one per rung, same app, same failing request.
| Plain logs | Structured logs | Traces |
|---|---|---|
| ![](images/readme-plain.png) | ![](images/readme-structured.png) | ![](images/readme-traces.png) |
-->

## Start with the logs you have

You don't have to change your app to get value from Loghorn, and every step up pays
off on its own.

| Your app writes | Loghorn gives you |
|---|---|
| **Plain text** — whatever your server prints today | Every line kept per run and searchable after the terminal scrolls away; glog/klog, logfmt (Go `slog`) and Java (Spring Boot, Logback, Log4j 2) lines get their time, severity and other fields; errors, panics and 5xx responses surfaced; `-filter` to see only failures |
| **Structured logs** — JSON such as GCP `LogEntry`, or OpenTelemetry logs | Filter and group by any field, count and percentiles per group, charts over time, saved queries |
| **Traces** — OpenTelemetry spans | A waterfall of every request showing where the time went, latency heatmaps where slow outliers stand out, per-operation breakdowns, and each log line attached to the request that wrote it |

## Quick start

Install loghorn for your platform, then [start it](#start-it).

### Linux and macOS

On Linux with glibc 2.39 or newer (Ubuntu 24.04, Debian 13, Fedora 40 and later) or
macOS 13 or newer, x86_64 or ARM64, install the latest release into `~/.local/bin`:

```sh
curl -fsSL https://github.com/jimbeveridge/loghorn/releases/latest/download/install.sh | sh
```

The script checks the download against the release's `checksums.txt`. Set
`LOGHORN_INSTALL_DIR` to install elsewhere, or `LOGHORN_VERSION=v0.1.0` for a particular
release. Run it again to upgrade, then run `loghorn service install` again (or restart
`serve`) so serve runs the new binary. You can also download your platform's
`loghorn_<os>_<arch>.tar.gz` (`darwin` is macOS) from the
[releases page](https://github.com/jimbeveridge/loghorn/releases) and put `loghorn`
on your `PATH` yourself. The macOS build isn't notarized, so macOS blocks one that a
browser downloaded; the script's download isn't affected.

Or install it with [Homebrew](https://brew.sh), on the same systems:

```sh
brew install jimbeveridge/tap/loghorn
```

`brew upgrade loghorn` upgrades it; then, too, run `loghorn service install` again (or
restart `serve`).

On older systems, [build from source](#build-from-source).

### Windows

On Windows 10 or 11 (x64), install with [Scoop](https://scoop.sh):

```powershell
scoop bucket add loghorn https://github.com/jimbeveridge/scoop-loghorn
scoop install loghorn
```

Scoop won't update loghorn while serve runs: `loghorn service stop`, then
`scoop update loghorn`, which starts serve again if the service is installed.

Or with winget, which runs the installer below silently:

```powershell
winget install JimBeveridge.loghorn
```

Or download `loghorn-setup-X.Y.Z.exe` from the
[releases page](https://github.com/jimbeveridge/loghorn/releases). It installs for you
alone, with no administrator rights, into `%LOCALAPPDATA%\Programs\loghorn`, adds that
to your `PATH`, and can start serve at every login (`loghorn service install`). Running
a newer one upgrades in place. The installer isn't signed yet, so Windows SmartScreen
says "Windows protected your PC": choose **More info**, then **Run anyway**.
`loghorn_X.Y.Z_windows_amd64.zip` holds the same two files, `loghorn.exe` and
`duckdb.dll`, to keep together on your `PATH`.

### Start it

```sh
loghorn serve                 # once, in its own terminal: the local store
loghorn run -- npm run dev    # your dev server, output unchanged, everything recorded
loghorn ui                    # open the explorer in your browser
```

Your command's output reaches the terminal exactly as before: colours, prompts and
`Ctrl-C` all behave normally. If your app already sends OpenTelemetry, `run` points it
at Loghorn automatically. To keep serve running without a terminal, and start it at
every login, use `loghorn service install` (see [Running loghorn](docs/guide/running.md)).

### Build from source

On any other platform, or to get the latest code, build it with Go 1.26.1 or newer and
a C toolchain (loghorn uses cgo for DuckDB; on macOS, `xcode-select --install`):

```sh
go install -trimpath -ldflags="-s -w" github.com/jimbeveridge/loghorn@latest
```

This puts `loghorn` in `$(go env GOPATH)/bin` (`~/go/bin` by default); add that to your
`PATH` if it isn't there.

From a checkout, and for the `air` loop that rebuilds `serve` as you edit, see
[Working on loghorn](docs/guide/development.md).

## Add traces to your app in under an hour

Traces answer the question logs can't: *where did the time go?* If you've heard that
OpenTelemetry, the open standard for traces, is expensive or a chore to maintain, that
reputation comes from somewhere else:

- **The cost was the vendor, not the standard.** OpenTelemetry is free and open
  source. Hosted tools bill by the gigabyte; Loghorn runs on your machine and bills
  nothing.
- **You don't hand-write spans anymore.** Standard libraries trace your HTTP handlers,
  outgoing requests and database queries automatically. Add your own span only where
  you want more detail.
- **No collector, no agent, no account.** A few lines of setup point your app at
  Loghorn on localhost, and a Claude skill writes them for you.
  <!-- TODO: skill name, where to get it, supported languages. -->
- **Nothing locks you in.** It's a vendor-neutral standard. Keep it dev-only, or send
  the same data to any production backend later.

## What you can see

- **Samples** — the records themselves, with typed filters, a time range and text
  search. Logs read downward like a text file and open at the newest line; spans are
  newest first.
- **Live** — new records as they arrive, with pause and a search as you type.
- **Table** and **Graph** — group by any fields; count, sum, average and p50/p95/p99
  per group, as a table or as lines over time.
- **Heatmap** — span durations over time, so a slow minority stands out from the
  usual; click a cell to list its spans.
- **Trace waterfall** — one request as a tree of timed bars, with its log lines, the
  critical path and self time.
- **Aggregate operation view** — every trace of one endpoint merged into a single
  tree, with p50/p95 and error counts per step.
- **SQL** — your own read-only query, its rows as a table and a line, bar or timeline chart, for
  what filters can't express.
- **[`loghorn query`](docs/guide/query.md)** — any view's data from the command line as TSV, CSV, Markdown,
  JSON or YAML, or the DuckDB SQL that reproduces it. `-sql` runs your own read-only
  SQL against the stored records.

## Works with your AI coding agent

Claude Code, Codex and other terminal agents already run shell commands, so they
can use loghorn the same way you do. Reading records needs no plugin or MCP server. You and the
agent see the same records: what you spot in the browser, the agent can query, and the
other way round.

- **Hand it a page.** Copy the URL of any view you're looking at into the chat (it
  reads like `http://127.0.0.1:4380/app/shop/checkout.submit?from=1h`), and
  the agent runs `loghorn query '<url>'` to read the same rows as TSV, Markdown, JSON
  or [TOON](https://github.com/toon-format/toon), a compact format for model context.
  `-to-sql` shows it the SQL behind the view, as a starting point for its own query.
- **Let it ask its own questions.** `loghorn query -sql` runs read-only DuckDB SQL over
  every stored log and span. By default it returns at most 1,000 rows, cuts each value
  to 500 bytes and stops after 10 s, so one query can't flood the agent's context or
  tie up serve. The CLI teaches itself: `loghorn help query sql` describes the tables,
  `loghorn help query incident` is a method for finding why something broke, and
  `loghorn query -sql 'SELECT * FROM loghorn.tables'` lists what there is to read.
- **Hand it whole traces.** `loghorn query -view trace -trace <id>` prints a trace as a
  tree, with each span's self time, wait and critical path; `-view aggregate` merges up
  to 1,000 traces, named by ID or picked by `-sql`, into one breakdown of where the time
  goes. A Trace or Aggregate page URL works as it is (`loghorn help query views`).
- **Let it drive the page.** Ask in plain words ("show me the failed checkouts of the last
  hour") and the open web page shows them, with filters you can edit; Back returns to the
  view before. A question no filter can express is shown as the result of a SQL query, as a table or a chart. Add loghorn's MCP server once: `claude mcp add --scope user loghorn -- loghorn mcp`, or
  `codex mcp add loghorn -- loghorn mcp`. The agent gets the number of matches, not the
  records ([details](docs/guide/web-view.md#views-from-an-ai-client)).
- **Ask why.** "Why did checkout fail around 3pm?" sends an agent with a shell through
  a comparison with a healthy period, a hypothesis and a test of it, to a report in plain text.
  For this it reads records, which go to its provider, and the report can quote them
  ([details](docs/guide/web-view.md#finding-why-something-broke)).
- **It sees its own branch.** Inside a git checkout, `loghorn query` on a URL with no
  `env` or `branch` reads only that worktree's records in its environment, so an agent working on
  `fix-checkout` isn't misled by what `main` logged an hour ago. `loghorn here` shows that focus, and
  `-sql` queries narrow to it with a filter on `env_key` and `"vcs.ref.head.name"`
  (`loghorn help focus`).
- **Short output when it runs things.** `loghorn run -filter -- go test ./...` records
  everything but prints only the failures, with each stack trace whole. The agent reads
  a dozen lines instead of thousands and can query the rest. Test runs land in
  [test data](docs/guide/focus.md), where `loghorn query -tests` and `loghorn.test_cases`
  show which cases failed, and `loghorn.flaky_tests` which ones come and go.
- **Safe to leave in its hands.** `query`, `ui`, `here`, `status` and `run` work in an
  agent's shell. `query` never starts a command or records anything. `serve` refuses
  to start there (loghorn sees `CLAUDECODE`, `AI_AGENT` or `CODEX_SANDBOX`), because
  an agent's shell would leave it holding the data folder and ports after the session
  ends. Run `serve` yourself, or `loghorn service install` once, and every agent
  session finds it.

To tell your agent about loghorn, add a few lines to your project's `CLAUDE.md` or
`AGENTS.md`:

```markdown
## Logs and traces

This app's logs and traces are recorded by loghorn (`loghorn serve` is already
running; never start it). To investigate a bug or a slow request:

- Run the dev server or tests as `loghorn run -- <cmd>`; add `-filter` to print only failures.
- `loghorn help query sql` describes the tables; `loghorn help query incident` finds why something broke, step by step.
- Query with `loghorn query -sql '...'` (tables `logs`, `spans`; `-tests` for test runs),
  or run `loghorn query '<url>'` on a page URL I paste.
- `loghorn here` shows this checkout's environment and branch; filter `-sql` on them.
- Read a trace with `loghorn query -view trace -trace <id>`, and where many requests spend
  their time with `loghorn query -view aggregate -sql 'SELECT trace_id FROM spans WHERE …'`
  (`loghorn help query views`). Don't rebuild trace trees in SQL.
```


## Reference

loghorn reads GCP `LogEntry` JSON, gcloud's YAML and JSON output, OpenTelemetry
logs and traces, and plain text, deciding per stream which it is. A text line
in a common format (glog/klog, logfmt, Java's console defaults) is read into
fields, whatever the lines around it are.

Some of these formats leave out the year, the date or the time zone. A line's
time is then read in your local zone, as the latest one that fits before the
line arrived or, for an imported file, before the file was last modified.
That can be wrong:

- In a file that covers several days with only a time of day on each line, every
  line lands within a day of the file's modification time.
- A line printed in another zone, as containers often do in UTC, is off by the
  difference: hours, or a day when it has no date.
- glog lines have no year. When a file's modification time doesn't fit its `Log
  file created at:` line, as after an edit, import dates its lines within a year
  of that line instead; in a file written to for over a year, the later years'
  lines are then dated too early. Otherwise, a line within 14 hours of a full year old is
  dated this year, and one whose clock is over 14 hours ahead of yours is dated
  a year early.

A format that prints the date and zone, as Spring Boot 3 and Go's `slog` do, has
none of these problems.


<!-- loghorn help -->
```
loghorn — capture, store and query the logs and traces of local apps

Usage: loghorn <command> [flags] [args]

Store
  serve            run the store: receive OTLP, serve the web explorer
  service install  run serve in the background from login; uninstall removes it

Capture
  run -- <cmd>     run a command, passing its output through, and record it
  collect -- <cmd> run a command and save its OpenTelemetry data to files, for CI
  import <log>     store a finished log: a file, or GitHub Actions runs or jobs

Read
  ui               open the web explorer in your browser
  mcp              let an AI client (Claude Code, Codex) show views in it
  here             show the focus ui and query use in this directory
  query <url>      print a web view's data as TSV, CSV, Markdown, JSON, ...
  status           show serve's state, its data folder and the OTEL env
  config           show the config file in effect
  docs             print all of the help as Markdown

Report
  bug              open a GitHub issue with your version and serve's last crash

Shortcuts: 'loghorn -- <cmd>' is 'loghorn run'; 'loghorn <url>' is 'loghorn query'.
Run 'loghorn help <command>' for its flags. query's help also lists its
topics (sql, views, favorites, incident: 'loghorn help query sql'). Topics several
commands share: 'loghorn help focus', 'loghorn help tests'. 'loghorn help all'
prints everything; 'loghorn help <command> all', one command and its topics.
```
<!-- /loghorn help -->

`loghorn help <command>` lists a command's flags, and `loghorn help <topic>` covers a
topic. The details are in `docs/`:

| Doc | What it covers |
|---|---|
| [Running loghorn](docs/guide/running.md) | `serve` and `service install`, wrapping a command, recording a pipe, `-filter`, apps that send OpenTelemetry themselves, what `run` does when serve is down, one-shot `run -serve`, `import` for finished logs and GitHub Actions jobs |
| [Configuration](docs/guide/configuration.md) | `config.toml` keys, which file wins, gcloud's JSON and YAML output |
| [loghorn-ci](https://github.com/jimbeveridge/loghorn/blob/main/loghorn-ci/README.md) | the small stand-alone program, and GitHub action, that saves a test run's OpenTelemetry logs, spans and metrics as standard files; it works without loghorn |
| [Capture telemetry in CI](docs/guide/ci.md) | the `loghorn-ci` action's inputs, tagging records, matrix jobs, your own files in the artifact, limits |
| [Where data lives](docs/guide/data.md) | the data folder, the Parquet archive, `keep-days` and `archive-cap`, a second instance |
| [Environments and branches](docs/guide/focus.md) | the focus (app › environment, and the Branch row), app data versus test data |
| [The web view](docs/guide/web-view.md) | Samples, Table and Graph, the Live view, favorites and field settings, the trace waterfall, the aggregate operation view |
| [Query from the command line](docs/guide/query.md) | `loghorn query` on a page URL, `-to-sql`, `-sql` and its limits |
| [Commands and flags](docs/guide/commands.md) | every command's flags, and where the old top-level flags went |
| [Working on loghorn](docs/guide/development.md) | building from a checkout, the `air` rebuild loop |

`docs/ROADMAP.md` tracks what is built and what is planned. Design documents for each
feature live in `docs/superpowers/specs/`.

## License

Apache 2.0 — see [LICENSE](LICENSE). The licenses of the software it contains are in
[THIRD_PARTY_NOTICES](THIRD_PARTY_NOTICES).
