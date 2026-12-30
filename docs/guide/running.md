# Running loghorn

[← README](../../README.md) · the store, wrapping commands, pipes, failures only, OpenTelemetry apps, and finished logs.

## Start the store

Start the store once, in a terminal (it stays in the foreground) or as a login
service:

```sh
loghorn serve             # in the foreground, until Ctrl-C
loghorn service install   # or in the background, from every login
```

`service install` runs `serve` as you, from every login, with no administrator rights:

| | macOS | Linux | Windows |
|---|---|---|---|
| Installs | a launchd agent in `~/Library/LaunchAgents` | a systemd user unit in `~/.config/systemd/user` | a value under `HKCU\…\CurrentVersion\Run` |
| serve's log | `~/Library/Logs/loghorn/serve.log` | `journalctl --user -u loghorn` | `%LOCALAPPDATA%\loghorn\logs\serve.log` |
| After a crash | restarted after 10 s | restarted after 5 s | not restarted |

- `loghorn service install` installs the service and starts serve now. It records this
  binary's path and, when set, `LOGHORN_DATA_DIR`, `LOGHORN_SOCKET`, `XDG_CONFIG_HOME`
  and `XDG_STATE_HOME`, since a service doesn't start from your shell. Run it again
  after moving or upgrading loghorn, or changing those; it replaces the earlier install.
  Like `serve`, it refuses to run from an AI coding agent's shell.
- `loghorn service start` starts the installed service now (after a crash on Windows,
  or a manual stop). On Windows it is also what login runs.
- `loghorn service stop` stops serve now and keeps the service: your next login or
  `service start` runs it again. On Windows it asks the serve on the service's socket
  to stop (or the default socket's, with no service installed) and waits for it to exit.
- `loghorn service uninstall` stops serve and removes the service.

While a `serve` you started by hand holds the data folder, the service's serve retries
(every 10 s on macOS, 5 s on Linux, logging each failed try) and takes over when yours
stops; uninstall the service while you run `serve` by hand for long. On Linux a user
service stops at logout unless `loginctl enable-linger` is set. On Windows, a console
window may flash at login.

`serve` receives OTLP/HTTP on `127.0.0.1:4318` and OTLP/gRPC on `127.0.0.1:4317`
(and on `[::1]` at the same ports when IPv6 loopback is available, so an SDK that
resolves `localhost` to `::1` first still connects; if `[::1]` can't be opened, serve
says so on its log and runs on IPv4 alone),
serves the web explorer on `127.0.0.1:4380`, and listens on the unix socket
`/tmp/loghorn.sock` (`%LOCALAPPDATA%\loghorn\loghorn.sock` on Windows), where every other command finds it. It keeps its data in a
per-user folder (see [Where data lives](data.md)), not in the current directory, and stops
cleanly on `SIGTERM` or `Ctrl-C`. It fails at once, with a message naming the
setting to change, when a port is taken, another `serve` holds the data folder, or
another answers on the socket.

`serve` refuses to start from an AI coding agent's shell (it sees `CLAUDECODE`,
`AI_AGENT` or `CODEX_SANDBOX` set): an agent would leave it holding the data folder
and ports. Start it yourself, or set `LOGHORN_ALLOW_AGENT=1`. An agent's `run` still
records to a running `serve`, or with `-spool` to the data folder.

## Wrap your command

```sh
loghorn run -- npm run dev
loghorn -- npm run dev          # the same
```

`run` is a transparent wrapper. The command's stdout and stderr reach the terminal
unchanged — through a pty when stdout is a terminal, so colours, progress bars and
prompts work as they do without loghorn — and the keyboard stays the command's.
`Ctrl-C` goes straight to the command; `SIGTERM` and `SIGHUP` sent to loghorn are
forwarded to it. A command still running `-shutdown-grace` (5s) after a `Ctrl-C` or
`SIGTERM` is killed; from half a second on, a terminal shows a countdown
(`waiting for npm to exit; killing it in 3s`), and a second `Ctrl-C` kills it at
once. (An interactive command that uses `Ctrl-C` itself, such as a database shell,
is killed this way too.) loghorn exits with the command's status (127 when it can't be found). Flags go
before the command; everything from the command on is the command's.

Meanwhile every record, with escape sequences removed, goes to `serve`, under a
service name: `-service NAME`, else the command's `OTEL_SERVICE_NAME`, else the
repository's directory name and the command (`shop-npm`). `run` also points the
command's OpenTelemetry SDK at `serve` (`OTEL_EXPORTER_OTLP_*`, `OTEL_LOGS_EXPORTER`,
`OTEL_TRACES_EXPORTER`, and the run id in `OTEL_RESOURCE_ATTRIBUTES`), so its own
OTLP logs and spans arrive too. Once the command's OTLP logs arrive, its stdout lines
that are JSON objects are no longer stored, since they are most likely the same events
logged twice. If `serve` stops answering mid-run, the output keeps flowing and loghorn
says how many lines were not recorded.

Apps whose code builds a gRPC exporter (so the SDK's protocol setting doesn't switch it to
HTTP) need `-grpc`: it points the command at `serve`'s OTLP/gRPC port instead. It sets the
logs and traces endpoints to `http://127.0.0.1:<grpc port>` with no path, their protocols to
`grpc` and `OTEL_EXPORTER_OTLP_LOGS_INSECURE` / `OTEL_EXPORTER_OTLP_TRACES_INSECURE` to `true`;
`OTEL_EXPORTER_OTLP_ENDPOINT` and `OTEL_EXPORTER_OTLP_INSECURE` are set only when you haven't
set your own generic endpoint. Without `-grpc`, a command that sends gRPC to the HTTP port
gets a hint (in `serve`'s log, or on stderr when `serve` isn't running). A `serve` older than
OTLP/gRPC support is warned about, and the command still runs.

## Record a pipe

The input is copied to stdout and recorded the same way:

```sh
kubectl logs -f pod | loghorn run
gcloud beta logging tail --json | loghorn run
```

With `serve` down, `run` reads none of the input and exits 1, unless it spools
(see [When serve isn't running](#when-serve-isnt-running)).

A bare `loghorn` with piped input prints the help and records nothing.

## Show only the failures

`-filter` prints just the failing records to stdout,
one per line, instead of everything; everything is still recorded. With a command the
exit status is still the command's:

```sh
loghorn run -filter -- go test ./...
```

A line is a **failure** if any of these holds:

- its level is an error's: `severity_number` 17 (`ERROR`) or above
- its HTTP status is 500 or above
- its message matches `panic`, `fatal`, `exception` or `traceback`, case-insensitively

A Java, Node, Python or Go stack trace (a panic, a `Traceback`, an exception with its
`at` frames), or a C++ one that glog prints, is kept as one record with the log line
just before it, live and when a stored log is read back, so `-filter` prints it whole
rather than as dozens of lines. The trace is stored in `exception.stacktrace`, with
`exception.type` and `exception.message` where it names them, and `message` is the log
line; without one, it is the trace's line that says what happened.

## Apps that send OpenTelemetry themselves

Point them at `serve` with the
environment `loghorn status` prints:

```sh
eval "$(loghorn status -env)"
```

That sets `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf`,
`OTEL_LOGS_EXPORTER=otlp`, `OTEL_TRACES_EXPORTER=otlp` and `OTEL_METRICS_EXPORTER=none`
(serve discards metrics). Set `OTEL_SERVICE_NAME` per app. Each OTLP log record is
stored as a log record: the body, attributes, `event.name`, `otel.scope.name`, `service.name`, `trace_id`,
`span_id` and the run id are stored as fields, and `loghorn.source` is `otlp`. (The web
view names a log's span ID field `spanId`. In SQL, `trace_id` and `span_id` are on both
tables, whichever keys a log gives them with, such as `trace` and `spanId`; an ID that
isn't a string is NULL there.) Spans
are stored one JSON object per line (`trace_id`, `span_id`, `parent_span_id`, `name`,
`kind`, `start`, `end`, `duration_ms`, `status`, `status_message`, `attributes`,
`events`, `links`, `service.name`, the run id, `otel.resource` and the
instrumentation scope) and appear in the web view's Spans mode.

## When serve isn't running

`run` fails: it exits 1 without running the command, and says how to spool instead.
A run that should go ahead anyway opts in with `-spool`, or with `[run] spool = true`
([configuration](configuration.md)) for every run; `-spool=false` turns it off for one.

With `-spool`, `run` warns on stderr that it is spooling, writes the run to the data
folder's `incoming/<run id>/`, including the command's own OTLP, and `serve` adopts
it when it next starts. Apps sending OTLP on their own are not recorded until `serve`
is back. `loghorn status` reports the runs waiting in `incoming/`. With `serve`
running, `-spool` does nothing.

## Crashes

While `serve` runs, the Go runtime also writes any crash (an unrecovered
panic or a fatal error) to `crash/` in the data folder. The next start keeps it as
`crash-<time>-<pid>.txt` (the newest five are kept) and says so on its log, and
`loghorn status` mentions a crash from the past week. `loghorn bug` opens a new
GitHub issue in your browser, filled in with loghorn's version, your OS and the
newest crash's stack. Nothing is sent until you submit it, and the stack carries only
function names and `file:line`: a panic's own message, argument values and folder
names, any of which can hold your data, are left out. The full output stays in
`crash/` on your machine. `loghorn bug -print` shows the issue's text and URL instead. It reads
the running serve's data folder (or `-data`). A fatal error (a deadlock, concurrent map
writes) writes its message only to serve's log, so the stack is all `crash/` keeps of it.

## One shot, without a standing serve

`run -serve` starts a `serve` inside `run`
for that run when none is running (same data folder, socket and ports), records into
it directly, and serves the web view while the command runs. One `Ctrl-C` stops the
command and `serve` together; a command that exits on its own leaves the web view up
for browsing until `Ctrl-C`:

```sh
loghorn run -serve -- npm test
```

While it runs, apps sending OTLP to it are recorded too. The exit status is still the
command's. It waits for `Ctrl-C` only when stdin is a terminal; from a script or CI it
stops with the run (the run stays stored for a later `serve`). An AI agent's `run`
ignores `-serve`, as `serve` itself does. With a `serve` already running, `-serve` does nothing extra; if one can't
start (a port in use, say), `run` says why and fails, or spools with `-spool`. While the one-shot
`serve` holds the data folder, a `serve` started by a login service waits its turn.

## Import a finished log

`import` stores a file, a folder of telemetry, stdin or GitHub Actions jobs in `serve`, as
one app's records (`-app`; the default is the file's or folder's base name, `default` for
stdin, the repository's name for GitHub; telemetry that names its own app keeps it).
Nothing is shown; look at it with `loghorn ui` or `loghorn query`. GitHub records are test
data (`loghorn query -tests`), as are a file's with `-tests`, and a GitHub job already
stored is skipped, so importing the same run twice stores nothing new:

```sh
loghorn import capture.json
loghorn import telemetry/
loghorn import -gh-run 43954926722
kubectl logs pod | loghorn import -app pod -
loghorn import https://github.com/owner/repo/actions/runs/43954926722/job/133607019104
loghorn import https://github.com/owner/repo/actions/runs/43954926722
loghorn import -gh-job 133607019104
loghorn import -gh-all-jobs https://github.com/owner/repo/actions/runs/43954926722
loghorn import -gh-since 3d
```

`-replace` imports GitHub jobs that are already stored again, for example after a
loghorn update that reads more from a run. The new copy is stored first and the earlier
one deleted after it, so nothing is lost if the import stops in between. It does the same
for the run's artifacts. A job log or artifact that GitHub no longer has keeps its stored
copy. It skips nothing, so an import that `-gh-max-mb` or GitHub's rate limit stopped
starts over the next time:

```sh
loghorn import -replace -gh-all-jobs https://github.com/owner/repo/actions/runs/43954926722
```

To look at a log without storing it, add `-temp`: the records go to a temporary store
with its own socket, and nothing is kept. `-- <command>` runs the command with
`LOGHORN_SOCKET` set to that socket, so `loghorn query`, `ui`, `here` and `status`
inside it read the import, and `import` exits with the command's status. `-serve`
instead prints the socket path on stdout (the web URL goes to stderr) and keeps the
store up until `Ctrl-C`:

```sh
loghorn import -temp capture.json -- loghorn query -sql 'select count(*) from logs'
loghorn import -temp -serve capture.json
loghorn import -temp -gh-trace https://github.com/owner/repo/actions/runs/43954926722 -- loghorn ui
```

To print a log's failures as it is recorded, pipe it through `loghorn run -filter`
(see above): `run -filter < file` also records the file, which `import` has no `-filter`
for.

A run URL or `-gh-run` imports the run's first failed job (its first job when none
failed), listing every job on stderr so you can name another with `-gh-job`. All of
this goes through the GitHub CLI, so `gh` must be installed and logged in; a bare ID
uses the repository of the current directory.

With a run, `-gh-all-jobs` reads every job's log, one at a time, and tags each record
with `gh.job` and `gh.job_id`. It prints each job's log size as it goes.
`-gh-since TIME` (`3d`, `12h` or an RFC 3339 time) imports every job of every
completed run since then, in the current repository or the one a repository URL names;
`-gh-workflow` and `-gh-branch` narrow it. Stored in serve, it downloads the newest
runs first and stores nothing until downloading ends, then stores the oldest run
first, so the newest run is the latest one stored; with `-temp`, each run is loaded
as it is downloaded, newest first. A stored `-gh-run` import also downloads every
job's log before it stores any. The downloaded logs wait in a temporary folder,
which is removed when the import ends, on Ctrl-C or SIGTERM too. A stored GitHub job
comes with its trace: a span per job and step, with the error and warning lines of its
log as events on the step they came from. With `-temp`, `-gh-trace` shows a single run as
a trace instead: only failed jobs' logs are downloaded, and the trace keeps only their
error and warning lines.

A `-gh-run` or `-gh-since` import stops downloading once it has 1 GB of job logs and
artifacts together, with a warning that says what was left out; `-gh-max-mb N` changes
the limit (0 removes it). One limit covers the whole import, but for the one job log that
`-gh-run` reads without `-gh-all-jobs`, which is neither limited nor counted. A run's
job logs come first, then its artifacts, smallest first. The limit is checked before each
job log, so the last one can take it past. An artifact costs the larger of its download
and its telemetry unzipped, plus what was read to look into it (below), and is read whole
or not at all; one larger than the whole limit is left out every time until you raise the
limit.

A GitHub log's lines are records of the `github-actions` stream: GitHub's
`##[error]`, `##[warning]`, `##[notice]` and `##[debug]` markers become the line's level,
`gh.group` names the step's `##[group]`, and in a failed job Go's own failure lines
(`--- FAIL:`, `FAIL<tab>package`, a bare `FAIL`, `panic:`, `fatal error:`) are errors.
Other lines have no level. Escape sequences, control characters and bidi marks the
workflow printed are removed before anything is stored or shown. An old per-project day
from earlier versions (`.loghorn/loghorn-2026-11-20.log`) imports the same way.

### Telemetry in artifacts and folders

A `-gh-run` or `-gh-since` import also stores the logs and spans in each run's artifacts,
as test data: what the [`loghorn-ci` action](ci.md) uploads, or any other artifact holding
files of OTLP/JSON, one export request per line. Artifacts are chosen by what the files
hold, not by their names, and belong to the run, not to one job. `-gh-no-artifacts` leaves
them out, and `-gh-job` never reads them. An artifact over 1 MB is looked into before it
is downloaded, so a build's large artifacts without telemetry are normally not fetched.
An expired artifact can't be imported; a copy already stored stays. Each record from an
artifact carries `gh.artifact_id` and `gh.artifact_name` on its resource.

`loghorn import DIR` searches a folder, subfolders included, for the same files: those
`loghorn collect` wrote on another machine, in a container or under another CI system. A
single such file is read the same way. `-tests` makes them test data. Without it, serve
still stores the records of a process that marks a test itself (a `test.*` attribute, say;
see `loghorn help tests`) as test data, and the rest as app data. The message says where
they went. `-replace` refuses a folder or file.

Telemetry from an artifact, folder or file is cleaned before it is stored: in every attribute
name and text value, escape sequences, control characters and bidi marks are removed, and
a tab becomes a space. Line breaks stay.

Metrics are counted and skipped. A line that can't be read is skipped and counted, and a
last line with no newline, cut off by a kill, is ignored.

Around each artifact, folder or file, `import` writes two log records of scope
`loghorn.import`: `loghorn.import.started` first and `loghorn.import.finished` last. The
second says what was stored and what was skipped, and is a warning when the capture's
summary says it isn't whole. They are how a later import knows what is stored, and they
expire with the data. `-temp` writes none, nor does a folder or file with nothing new in
it.

- An artifact with a finish record is not downloaded again, except with `-replace`.
- An artifact with only a start record was cut off: it is stored again, and then the
  partial copy is deleted.
- In a folder or file, a capture (a `loghorn.run.id`) already stored is skipped, whether it
  came from a folder or from an artifact. In an artifact, a capture is skipped only when a
  folder or file import stored it, and never with `-replace`.
- With `-tests`, a capture is skipped when test data holds any of it: one stored as app
  data alone is stored again, as test data, and one that is part app, part test data stays
  as it is. An artifact skips only a capture that test data holds all of. So import a folder with
  `-tests` if you will also import the run it came from.
- Without `-tests`, a capture that either mode holds is skipped. A process with test
  records is a test process, so a second copy would be test data too.

A record that an app both printed to the job log and exported is stored once, from the
artifact. The job-log line is dropped only when it is a JSON object with a time of its
own, a message and a span ID that match an artifact record, one line for one record.

What can still be stored twice:

- Plain text lines, and lines without a span ID, beside their artifact copy.
- A job log stored before its run's artifacts, or by a later command than theirs (`-gh-run`,
  then `-gh-all-jobs`), keeps its duplicate lines. `-replace` stores both again.
- A folder or file cut off partway leaves its partial copy, and importing it again stores
  it again. So do files with no run ID, each time they are imported, and captures past the
  first 1,000 of one import.
- An artifact cut off after its new copy was stored, but before the old partial copy was
  deleted, keeps both until `-replace`.
- The test part of a folder's capture that is part app, part test data, when the run's
  artifact with that capture is imported after it.
- A capture held by two artifacts is stored once for each.
- The JSON lines of a job log whose artifact records were skipped because a folder import
  stored them.

Records that are alike within one capture are all kept: an app that logs in a loop sends
real events.

## Look at it

```sh
loghorn ui                  # open the web explorer in your browser
loghorn ui -print           # just print its URL
loghorn status              # is serve running, where, and what apps need
```
