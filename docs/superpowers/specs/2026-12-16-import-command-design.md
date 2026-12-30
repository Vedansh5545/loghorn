# `import`: store finished logs and GitHub runs in serve

Status: design, 2026-12-16. Decisions marked **User** were made by the user;
those marked **Proposed** are the author's calls and may be changed.

## Why

`loghorn open` loads a file, stdin, or a GitHub Actions job or run into an
in-memory store (`store.NewWithInput`, `startView` in `helpers.go`) behind a
temporary web server with no socket. Nothing is stored, so:

1. `query -sql` can't reach the data (issue #26): it finds serve only through
   the socket, and `/api/sql` answers only on a socket (`sql.go`,
   `onUnixSocket`). `ui`, `here` and `status` can't find the view either.
   The page-URL form of `query` works, but neither help says so.
2. A GitHub import is gone when the view closes. Comparing today's CI failure
   with last week's means opening each run again.
3. A time-window import ("every run of the last 3 days") can't live in
   memory, and it is the useful unit for questions about flaky tests.

## Decisions

- **User:** `loghorn import` replaces `loghorn open`. It takes open's sources
  and GitHub flags and by default **stores** the records in the running
  serve's store.
- **User:** `-temp` (named `-preview` in an earlier draft) is today's `open`
  with a socket: the records go to an in-memory store (`startView`,
  `store.NewWithInput`), nothing is stored and no serve is needed, and the
  store also listens on a private unix socket that serves the same handler
  serve's socket does. Every client (`query`, `query -sql`, `ui`, `here`,
  `status`) then works against it when `LOGHORN_SOCKET` points there. This
  supersedes issue #26's fix of printing how to query the view's URL.
- **User:** `import -temp <src> -- <cmd> [args]` loads, runs `<cmd>` with
  `LOGHORN_SOCKET` set to the temporary socket (the same `--` shape as
  `run`), exits with the command's status, and discards the store and the
  socket.
- **User:** `import -temp -serve <src>` loads, prints the web URL and the
  socket path with a ready-to-paste `LOGHORN_SOCKET=… loghorn query …` line,
  and serves until Ctrl-C. `-serve` means what it means for `run`: keep a
  server up.
- **User:** `import -temp -serve` prints the socket path, alone, as the one
  line on stdout: it is the command's result, so a script or an agent that
  starts it reads the first line of stdout. Everything else it prints (the
  load line, the web URL, the paste-ready line, "serving until Ctrl-C") goes
  to stderr. Under `-- <cmd>` all of `import`'s own messages go to stderr,
  because the command's stdout passes straight through:
  `import -temp f -- loghorn query -sql … > out.tsv` holds only the query's
  rows. A stored import prints its summary on stderr and nothing on stdout.
  There is no `-socket PATH` flag.
- **User:** `import -temp -serve` is allowed under an AI agent, unlike
  `run -serve`. The agent rule (`agent.go`) exists because serve holds the
  data folder, the default socket and ports 4380/4318/4317 for as long as it
  runs, so a serve left behind by an agent's shell blocks the user's own. A
  temporary store holds none of them: no data folder, a socket in its own
  new directory, and a web port the system picks.
- **User:** `-temp` with neither `-- <cmd>` nor `-serve` is a usage error:
  nothing would read the store.
- **User:** `-filter` and `-view` are removed from `import`. It never prints
  "important" records, so `open -filter`'s fixed `engine.IsImportant` rule
  is not carried over (it stays for `run -filter`). Issue #25 (`open -filter`
  misses GitHub errors) is superseded.
- **User:** `-gh-since <time>` imports every run in a window, optionally
  narrowed by `-gh-workflow W` and `-gh-branch B`. `-temp -gh-since` is
  allowed, bounded by `-gh-max-mb` (default 1024).
- **User:** GitHub jobs are deduplicated by job ID: re-importing a run or a
  window skips jobs already stored. Files are stored again on every import.
- **User:** Anything from GitHub is always test mode (`_test` true). The
  mark is narrowed to loghorn's own GitHub keys (`gh.job_id`), not
  `cicd.pipeline.run.id`, so other CI telemetry stays app data.
  Structured records keep the app they name. Unstructured lines take `-app`,
  which defaults to the repository's name for GitHub (`loghorn` for
  `jimbeveridge/loghorn`), the file's base name for a file, and `default` for
  stdin.
- **User:** a file or stdin import takes `-tests`, which stores its records
  as test data (stored or `-temp`), for a captured test log. A GitHub import
  is test data anyway, so `-tests` is implied there and accepted without
  effect.
- **User:** `import` fails with a clear message when serve isn't running,
  except with `-temp`. There is no spool fallback.
- **User:** `run` keeps recording piped input, and its help mentions
  `import`. `open` is removed outright: there are no users, so it gets no
  migration message and becomes an unknown command. The flag messages in
  `dispatch.go`'s `migrations` that name `open` now name `import`.
- **User:** JSON output for commands is out of scope (issue #31).
- **User:** `import` is allowed to be run by AI agents.

## Non-goals

- Deduplicating files. A file imported twice is stored twice.
- Earlier attempts of a re-run run. As today (`ghjob.Jobs`), only a run's
  latest attempt is read. Its job list holds the jobs that ran again, with
  new job IDs, and the jobs carried over from the earlier attempt, with
  their old IDs. Importing after a re-run adds only the jobs that ran again
  and the new attempt's root, once job span IDs no longer depend on the
  attempt (see Dedup); carried-over jobs already stored are skipped and stay
  in the earlier attempt's trace.
- Deleting an import. Records leave through expiry and the cap, as always.
- A spool for `import` when serve is down. The input is a file or GitHub, so
  it can simply be imported again later.
- Recording into a temporary store. It takes no OTLP and no `run`; it holds
  only what `import -temp` loaded (see Rejected alternatives).

## Constraints (from CLAUDE.md and the code)

- Input that must not be lost goes through `Store.AddWait`
  (`recorder.Options.Wait`). `Store.Add` skips records past the writer's queue
  bound, and serve's OTLP path uses `Add` (`router.otlpLog`, `addSpan`).
  `shipper.Shipper.Line` never blocks and drops lines when its queue is full.
  That is right for `run`, where the command's output must keep flowing. It
  is wrong for a bulk import, which would lose records without saying so.
  (A temporary store is not live: its mode is historical or a GitHub mode,
  and `Store.Add` already waits for room in any mode but `ModeLive`, so a
  large `-temp` load loses nothing.)
- A memory-fallback serve adopts nothing (`adopt.go`, `s.memory`). It must
  not accept an import either.
- Full scans over `attributes` are expensive and must walk bounded `_id`
  ranges. A dedup check must read columns, bounded by time.
- `ghjob` and `ghtrace` non-test code uses only the standard library. Text
  from workflows is cleaned (`CleanText`, `CleanLog`). Logs are read with
  `EachLine`, and one job's log is held at a time (`ghLog.take`).
- Tests never reach a real serve or the real data folder
  (`LOGHORN_SOCKET`, `LOGHORN_DATA_DIR`, socket paths under
  `os.MkdirTemp("/tmp", …)`). The gh CLI is stubbed (`withStubGH` in
  `gh_test.go`).
- A field the recorder adds to a *plain-text* record lives only in
  `attributes`, and `Rebuild` must carry it (`record.RunIDField`). A field
  added *into a JSON record's text* (`tagRecord`) is in `_raw` and survives.
  The recorder adds `Options.Attrs` to plain-text records only
  (`recorder.store`, `e.JSON == nil`), and `tagRecord` returns a line that
  doesn't start with `{` unchanged. A JSON line behind GitHub's timestamp
  prefix is therefore missed by both: the adapter still parses it as JSON
  (`adapter.ParseLine`, `StripActionsPrefix`), so it gets no attrs at all.
- Unix socket paths must fit `sock.MaxPath` (103 bytes, macOS's
  `sun_path`); `sock.Listen` refuses a longer one.
- `os.Exit` skips deferred cleanup (CLAUDE.md, startup ordering). `open`'s
  GitHub fetch exits on failure (`fetchGHLog`, `pickRunJob`), so anything
  that must be removed on exit, the temporary socket above all, may exist
  only after the last such exit.

## CLI

```
Usage: loghorn import [flags] <file | - | GitHub Actions URL>
       loghorn import [flags] -gh-job ID
       loghorn import [flags] -gh-run ID [-gh-all-jobs]
       loghorn import [flags] -gh-since TIME [-gh-workflow W] [-gh-branch B] [repo URL]
       loghorn import -temp [flags] <source> -- <command> [args]
       loghorn import -temp -serve [flags] <source>

Store a finished log in loghorn serve: a file, stdin (-), or GitHub Actions
jobs fetched with the gh CLI. Lines that name no app take -app (default: the
file's base name, 'default' for stdin, the repository's name for GitHub).
GitHub records are test data ('loghorn query -tests'), as are a file's with
-tests, and a GitHub job already stored is skipped. A run imports its first
failed job (or its first job), -gh-all-jobs every job, and -gh-since every
job of every completed run since TIME (3d, 12h, or RFC 3339) in the current
repository or the one the URL names. A stored GitHub job comes with its
trace: a span per job and step, with its error and warning lines as events.

With -temp nothing is stored and no serve is needed: the records go to a
temporary store with its own socket. '-- <command>' runs the command with
LOGHORN_SOCKET set to that socket, so 'loghorn query', 'ui', 'here' and
'status' inside it read the import, then exits with the command's status;
import's own messages go to stderr. -serve instead prints the socket path on
stdout (the web URL and the rest on stderr) and serves until Ctrl-C.
-gh-trace (a run's trace, only failed jobs' logs) is a -temp flag.
```

Flags (open's, less `-filter` and `-view`, plus the new ones):

| Flag | Meaning |
|---|---|
| `-temp` | **new**: today's `open` plus a private socket; no serve, nothing stored; needs `-- <command>` or `-serve` |
| `-serve` | **new**, with `-temp`: keep the temporary store up until Ctrl-C; the socket path is the one line on stdout |
| `-app NAME` | **new**: app of records that name none |
| `-tests` | **new**: store a file's or stdin's records as test data; implied (and accepted) for GitHub |
| `-web-port` | as in `open`; needs `-temp` |
| `-gh-job`, `-gh-run`, `-gh-all-jobs` | as in `open` |
| `-gh-trace` | as in `open`; needs `-temp` (see below) |
| `-gh-max-mb N` | as in `open` (with `-gh-all-jobs` or `-gh-trace`); now also with `-gh-since` (default 1024, 0 no limit) |
| `-gh-since TIME` | **new**: every completed run created at or after TIME |
| `-gh-workflow W` | **new**, with `-gh-since`: a workflow's name, file (`ci.yml`) or ID |
| `-gh-branch B` | **new**, with `-gh-since`: runs whose head branch is B |

**Parsing `--`.** `import` takes flags anywhere (`parseCmd(fs, args, true)`),
and `parseInterspersed` (`dispatch.go`) returns the arguments before and
after a `--` as one list, so it can't tell the source from the command.
`cmdImport` therefore splits `args` at the first literal `--` itself, parses
the part before it with `parseCmd`, and keeps the part after it, unparsed,
as the command. Flags after `--` belong to the command, as in `run`.

Usage errors (exit 2), worded like `cmdOpen`'s:

- `-temp needs a reader: '-- <command>' to run one against it, or -serve to keep it up until Ctrl-C`.
- `-temp takes -serve or '-- <command>', not both`.
- `-serve needs -temp: a stored import goes to the running serve`.
- `a command after -- needs -temp: a stored import is read through serve`.
- `-- needs a command`.
- `-gh-workflow needs -gh-since` (same for `-gh-branch`).
- `-gh-since reads a repository's runs; give no file, -gh-job or -gh-run`.
  The only positional it takes is a repository URL
  (`https://github.com/owner/name`).
- `-gh-max-mb needs -gh-all-jobs, -gh-trace or -gh-since`.
- `-gh-max-mb wants 0 (no limit) to %d; got %d`, past `maxGHMaxMB` (as `open` since #30).
- `-gh-trace needs -temp: a stored import always stores the trace`
  (a stored cheap form was rejected; see Rejected alternatives).
- `-web-port needs -temp`.
- `-gh-since %q: want a relative time such as 3d or 12h, or RFC 3339`.
- `-gh-since` with `-gh-all-jobs` is accepted and changes nothing, because a
  window reads every job anyway. Likewise `-tests` with a GitHub source:
  its records are test data already.

`TIME` is read with `query.ParseAgo` (`3d`, `1d12h`, `24m`; ms to w). A
value that isn't relative is read with query's absolute form (`parseTime` in
`internal/query/query.go`, exported as `query.ParseTime` for this). The
window is `[now - ago, now)` or `[t, now)`.

## Data flow

`cmdImport` (new `cmd_import.go`, replacing `cmd_open.go`) parses the flags,
then decides the target **before** reading anything. This follows the
startup-order rule for `run`: anything that can fail with `os.Exit` comes
first.

```
             ┌─ -temp ─► startView (store + web port) ─► load (wrap.Pipe / Store.Add) ─► temp socket ─┬─ -- cmd ─► child, LOGHORN_SOCKET set ─► its status
cmdImport ───┤                                                                                         └─ -serve ─► serve until Ctrl-C / SIGTERM / stop
             └─ default ─► sock.Probe ─► dedup (/api/sql) ─► POST /api/import per job or file ─► serve: recorder{Wait} ─► Store.AddWait
```

### Temporary store (`-temp`)

**Loading.** `openLog` and `openGHRun` move over and become `tempLog` and
`tempGHRun`, with `-gh-since` added: its runs are read one after another
into the same store, every job's log (as `-gh-all-jobs`), bounded by
`-gh-max-mb` across the whole window. The store's mode is `store.ModeGHRun`,
as today. Their `-filter` paths go: `ghLogData` loses its `filter` and
`view` parameters and its `important` result (it always rewrites for the
store), and `openGHRun`'s printing of failed jobs and steps for `-filter`
is deleted. So is what only `-filter` used for GitHub logs (#30, for #25):
`ghjob.Marks` and `FailureLines` (`internal/ghjob/marks.go` and
`marks_test.go`) and `wrap.Options.Important` with its check in
`output.emit`. The stored and `-temp` paths need none of it: `LogEntries`
already gives `##[error]` lines, and Go's failure lines in a failed job,
severity ERROR (D-040), so the built-in `log_errors` favorite shows them. `-temp` never
reads `LOGHORN_SOCKET` and never probes serve: it neither needs nor touches
one.

**Test mode.** The test-mark rule (see App and mode) lives in duckstore
(`isTestMark`, called from `appendTo` in `writer.go`), so it also marks the
records of a temporary in-memory store; `store.ModeGHRun` is not consulted.
A GitHub `-temp` import's records are therefore test data, as stored ones
are. Every client must then ask for test mode, or it finds nothing: `query
-tests`, `query -sql -tests`, `ui -tests`, `here -tests`. A file or stdin
import stays in app mode unless `-tests` is given or its own records mark a
test. With `-tests`, `tempLog` marks the records as a stored import does
(`loghorn.test`, see App and mode): it frames the input through a Sink-only
recorder, as the stored client does, and hands each line to the store's
recorder after `ingest.TagRecord`, so a JSON record carries the key in its
own text; the store's recorder gives it to plain lines through
`Options.Attrs`. A user learns which mode it is from the line `import`
prints on stderr once the load ends, before the command starts or the
server is announced (**Proposed** wording):

```
loghorn: loaded 220,117 records and 61 spans from run 43954926722, as test data (add -tests to query them)
loghorn: loaded 18,204 records from capture.json, as app capture
loghorn: loaded 18,204 records from capture.json, as test data in app capture (add -tests to query them)
```

The test-data note is printed when the source is GitHub (every record then
carries `gh.job_id` or `gh.run_attempt`) or `-tests` was given, so it needs
no query. The page URL and the paste-ready line under `-serve` carry the
mode too (`?mode=tests`, `-tests`); see `-serve` below.

**Order.** The web port is bound before loading (`startView` exits on a
taken `-web-port`, as today), so a bad port fails before the work is done.
The socket is created only **after** the load: the GitHub fetch still exits
through `os.Exit` on a failure (`fetchGHLog`, `pickRunJob`), which would skip
the socket's removal. With the socket made last, a failed load leaves
nothing behind, and a Ctrl-C during the load (default signal action, as in
`open`) has nothing to remove either.

**Socket.** **User:** the socket is a flat `/tmp/loghorn-<random>.sock`, the
same shape as serve's own `/tmp/loghorn.sock`, listened on with `sock.Listen`
(mode 0600). `<random>` is 10 decimal digits from `math/rand/v2`; if the bind
fails because the path exists (a live temp store, or one a SIGKILL left),
`import` draws a new name and tries again, up to 10 times. No private
directory: `os.MkdirTemp`'s 0700 directory guards against other users on a
shared machine, and loghorn targets single-user dev machines. A path such as
`/tmp/loghorn-3816620417.sock` is about 30 bytes, well inside `sock.MaxPath`.
`/tmp` rather than `os.TempDir()`: macOS's `$TMPDIR` (`/var/folders/…/T/`) is
about 50 bytes before the name, and `/tmp` is what the tests already use. On
Windows (no `/tmp`) the socket goes in `os.TempDir()`.

**Handler.** The socket serves what serve's socket serves: the web handler
`startView` already builds (`web.New`), behind a mux with
`POST sock.StopPath`, as `socketHandler` in `internal/serve/serve.go` builds
it. The web handler's guard already skips the Host and Origin checks on a
unix socket (`onUnixSocket`), and `/api/sql` already answers only there, so
`query -sql` works with no change to `internal/web`. Its `http.Server` is
stopped with `Close` (the page holds `/api/events` open).

**`/api/session`.** `startView` passes `web.Options` as today, plus
`Socket` (the temporary path), `Version` (`version()`) and a new
`Temp: true`. **Proposed:** `sessionJSON` and `sock.Session` gain
a `Temp bool` field, JSON `temp` (omitempty). `DataDir` stays empty and `OTLPPort`
and `OTLPGRPCPort` stay 0: a temporary store has no data folder and takes no
OTLP. `Host` stays empty (see `/api/focus/locate` below). `Source` (the
file's name, `stdin`, the GitHub job) is reported as today.

**`/api/stop`.** **Proposed:** under `-serve` a stop request is honoured as
Ctrl-C is (202, then the same cleanup), so whatever started it can end it
over its socket. Under `-- <cmd>` it answers `409` with "this store belongs
to 'loghorn import -temp -- <cmd>' and ends with that command", as a
one-shot serve answers for `run -serve`.

**Cleanup.** On every way out after the socket exists (the command exits,
Ctrl-C, SIGTERM or SIGHUP, a stop request), `import` closes the socket's and
the web port's servers, closes the store, and removes the socket (closing the listener unlinks
it; an `os.Remove` after it covers a listener that did not). This is
one function, called from the signal path and the normal path, never
deferred past an `os.Exit`. A SIGKILL leaves the socket file; the next
import that draws its name finds no listener behind it, and `/tmp` is
cleaned by the system.

### What clients see

Every client finds serve only through `sock.DefaultPath()`
(`$LOGHORN_SOCKET`), so pointing that at the temporary socket is enough:

- `query -sql`: reads the store as it reads serve's (`logs`, `spans`,
  `loghorn.instances`, the favorites' views); `-tests` for GitHub data. No
  focus is involved.
- `query <URL>`: a host-less URL goes over the socket. With `"app":"*"` it
  skips the focus lookup (`runQuery` calls `repoFocus` only for a query
  that names no app or one app); otherwise see `/api/focus/locate`.
- `ui`, `here`: open or print `sess.WebURL()` plus the located focus.
  Under `-- <cmd>` the page dies with the store when the command ends, so
  `ui` is useful only with `-serve`.
- `status`: **Proposed:** a session with `Temp` prints
  `serve: a temporary store of 'loghorn import -temp' (pid N, since T); nothing is stored`,
  then `source:`, `socket:` and `web:`, and leaves out the data folder,
  the storage lines, the incoming summary and the OpenTelemetry exports (its
  OTLP port is 0). Exit 0.
- `run`: **Proposed:** a session with `Temp` is not a serve to record into
  (`connectServe` would ship to port 0). `run` stops before launching
  anything: "the socket <path> is a temporary 'loghorn import -temp' store,
  which takes no records; unset LOGHORN_SOCKET to record to serve".

**`/api/focus/locate`.** `ui`, `here` and `query <URL>` call `repoFocus`
(`workspace.go`) in a git checkout: it sends the checkout's repo (origin as
`record.RepoURL` gives it), branch, app (the directory's name) and
`tests`, and the host only when the session names one. The temporary
store's `Store.Locate` reads its own `_instances` (the per-day group rows
the indexer writes for records with no instance, pid or launch), where GitHub records carry
`vcs.repository.url.full` (`https://github.com/o/r`) and
`vcs.ref.head.name` from the header's attrs (see Identity). What that gives
a client in a checkout of the same repository, in test mode:

- On the run's head branch, with an `https://` origin: step `repo+branch`,
  focused on the import's app and that branch. The records show.
- On another branch, or with an scp-style origin (`git@github.com:o/r.git`,
  which `record.RepoURL` returns unchanged, so it never equals the stored
  `https://` URL): no step matches. The NULL-branch step needs a host, and
  the session has none (GitHub records carry no `host.name`, so serve's
  host would match nothing). Step `none` then picks the app that sent the
  repository (`noneApp`), and today focuses it on the **checkout's** repo
  and branch, which the temporary store never holds: an empty page.

**Proposed:** in a temporary store (`web.Options.Temp`), step `none` drops
the worktree: `focusLocate` answers `query.WorktreeFocus(app, env, nil,
nil)`, the app and its environment only. Serve keeps today's answer, which
anticipates the checkout's own records arriving later; a temporary store
gets no more records, so that focus can only be empty. `ui`'s "nothing
from this checkout yet" note becomes, for a `Temp` session, "this checkout
isn't in the import; opening <app>". In app mode a GitHub import has no
rows at all, so every step falls through to `none` on an app with no rows:
the empty page is right there, and the load's "add -tests" line says why.

### `-- <command>`

After the socket is up, `import` prints the load line on stderr and starts
the command with `LOGHORN_SOCKET=<temp socket>` replacing any value in its
environment. `import` writes nothing to stdout in this form, before, during
or after the command, so the command's stdout is the whole of it
(`import -temp f -- loghorn query -sql … > out.tsv` holds only the rows). **Proposed:** it does not reuse `runChild`: `wrap.Run`
requires a recorder and copies the command's output into it, and that
output (a `loghorn query` result, say) must not become records. The command
gets `import`'s stdin, stdout and stderr directly (`exec.Cmd`; with a `-`
source, stdin has already been read to its end). Like `runner.StartChild`,
it stays in `import`'s process group, so the terminal delivers Ctrl-C to it
directly. `import` takes SIGINT and SIGQUIT through `signal.Notify`
(`wrap.NotifySignals` does the same, so the command still gets their
default action), forwards SIGTERM and SIGHUP to the command, and waits for
it. Then it cleans up and exits with the command's status: 128+N when a
signal killed it, 127 when it can't be found (as `run`), 1 when it can't be
started.

### `-serve`

After the socket is up, `import` prints the socket path, and nothing else,
as one line on stdout (**User**), then flushes it:

```
/tmp/loghorn-3816620417.sock
```

A script or an agent that starts `import -temp -serve` in the background
reads the first line of its stdout and has the socket; nothing more is
ever written there. The rest goes to stderr (**Proposed** wording; for a
file without `-tests` the `-tests` and `?mode=tests` are left out):

```
loghorn: loaded 220,117 records and 61 spans from run 43954926722, as test data (add -tests to query them)
loghorn: web view at http://127.0.0.1:53211/?mode=tests
loghorn: query it with
  LOGHORN_SOCKET=/tmp/loghorn-3816620417.sock loghorn query -sql -tests 'SELECT count(*) FROM logs'
loghorn: serving until Ctrl-C (pid 4242); nothing is stored
```

The path is printed as it is: the name is digits only, with no
characters a shell would split or expand. It then serves until SIGINT, SIGTERM, SIGHUP
or a stop request, cleans up, and exits 0. Unlike `run -serve`
(`serveUntilStopped`), it serves even when stdin is no terminal: being
kept up by a script or an agent is what `-serve` is for here, and nothing
of the user's is held meanwhile.

### Stored: transport

**Proposed:** a new socket-only endpoint `POST /api/import` on serve
(`socketHandler` in `internal/serve/serve.go`, beside `sock.StopPath`). The
client streams the body. Serve records each line through a `recorder.New`
with `Wait: true`, so a full writer queue makes serve stop reading. HTTP
flow control then makes the client wait. Nothing is skipped. A temporary
store's socket has no such endpoint: it holds only what it loaded.

Alternatives rejected:

| Transport | Why not |
|---|---|
| OTLP/HTTP through `shipper` (what `run` uses) | `Shipper.Line` drops lines when its queue is full, and serve stores OTLP with `Store.Add`, which skips records past the queue bound. A bulk import would lose records without saying so. Also, GitHub's spans are already span lines, not OTLP. |
| Write `incoming/` and let serve adopt it (`AddWait` already) | Adoption is periodic and runs out of band, so `import` can't report what was stored, and a dedup check right after would miss it. It also writes every byte twice, and the spool exists for serve being down. |
| `/api/sql` `INSERT` | `/api/sql` is read-only by design. |

The endpoint is socket-only because only the user's own processes may write
to the store. This is the same reason `/api/sql` and `/api/stop` are
socket-only, and the page never sends to it. A memory-fallback serve answers
`503` with "serve's store is in memory only (<why>); not importing, as the
records would be lost when it stops". The client prints that and exits 1.

**Body** (`Content-Type: application/x-ndjson`): the first line is a header,
and each line after it is one framed record or one span.

```json
{"app":"loghorn","run_id":"<otlp.NewRunID>","input":{…config.Input…},
 "attrs":{"cicd.pipeline.run.id":"123","gh.job_id":"456","gh.job":"test (1)",
          "vcs.repository.url.full":"https://github.com/o/r","vcs.ref.head.name":"main",
          "vcs.ref.head.revision":"<head_sha>"}}
{"line":"<one framed record, as wrap.Pipe hands it to a recorder Sink>"}
{"span":{…one ghtrace span line…}}
```

Serve's handler:

- Decodes `input` over serve's own settings, as `router.recorderFor` does.
- Builds a recorder with `Store: s.st, Input, Live: true, App: app, RunID:
  run_id, Attrs: attrs, Wait: true`.
- Passes each `line` to `rec.Line(tagRecord(line, "", run_id, attrs))`. That
  is the same tagging a run's lines get. `tagRecord` (with `serviceKeys`
  and `field`, `internal/serve/tag.go`) moves to `internal/ingest` as
  `TagRecord`, beside `CompactRecord`, which it already uses, so `-temp
  -tests` can tag a file's lines too; `router.go` and `adopt.go` call it
  there. With `-tests` the header's attrs hold `"loghorn.test":"true"`
  (see App and mode). A JSON record gains the attrs it
  lacks inside its own text, so they are in `_raw` and survive `Rebuild`. A
  plain-text line gets them from `Options.Attrs`. GitHub's lines arrive
  already tagged (see GitHub log lines below), so for them this adds only
  the run id.
- `tagRecord` learns GitHub's timestamp prefix: when
  `adapter.StripActionsPrefix` finds one and the rest is a JSON object, it
  tags the rest and puts the prefix back in front. A saved job log imported
  as a file then gets its run id on its JSON lines too. (Today such a line
  is returned unchanged, and the recorder skips `Options.Attrs` for it.)
- Passes each `span` through `record.NormalizeSpan` and `s.st.AddWait`.
- At the end of the body, calls `s.st.Flush()` (the engine's `Sync`, the
  same wait as the store's `waitFor`) and only then answers `200` with
  `{"records":n,"spans":m,"skipped":k}`, where `k` counts lines that were
  neither a JSON record nor a span. `AddWait` returns once a record is
  queued, not committed; the `Flush` makes "answered" mean committed, so a
  dedup check right after (the next run of a window, or an import run
  again at once) sees the job span. A `Store.SQL` read waits only
  `readWait` (250 ms) for the writer (`catchUp`), which a large job can
  outlast.

Each request is one file, stdin, or one GitHub job, so a job's records and
its dedup marker (below) arrive together. The client (new
`internal/shipper/importer.go`, `shipper.Import(sockPath, header) *Stream`
with `Line([]byte) error`, `Span([]byte) error` and `Close() (Result,
error)`) writes through an `io.Pipe` into a request on `sock.ClientWait`
with no response timeout. Unlike `Shipper`, `Line` blocks. For a file the
client runs `wrap.Pipe(data, wrap.Options{Recorder: recorder.New({Sink:
stream.Line, Input}), Frame, JoinQuiet: -1})`. The framing and the joining
of multi-line traces stay on the client, as they are for `run`.

A stored import prints its summary on stderr, as `-temp` prints its load
line, and writes nothing to stdout (**User**: stdout carries only a
command's result, and a stored import's result is in serve):

```
loghorn: stored 18,204 records from capture.json as app capture (import 20261216-…); web view at http://127.0.0.1:4380/
loghorn: stored 18,204 records from capture.json as test data in app capture (import 20261216-…); query them with 'loghorn query -tests'; web view at http://127.0.0.1:4380/?mode=tests
loghorn: run 43954926722: stored 3 jobs (41.2 MB, 220,117 records, 61 spans); 2 already stored; 1 still running, not imported
loghorn: stored 14 jobs of 9 runs since 2026-12-13T10:00:00Z (412 MB); 31 already stored
```

A connection that breaks mid-job is an error for that job: exit 1 after
"loghorn: serve stopped answering while storing job N (<err>); what it
stored of that job is kept, and importing again stores the whole job again".

### Serve down

`import` without `-temp` probes the socket first (`sock.Probe`) and stops
before fetching or reading anything. The wording matches `serveDown` in
`cmd_run.go` without the spool tail:

```
loghorn: <downMessage(path)>.
Not importing. Start serve, or rerun with -temp for a temporary store that stores nothing.
```

`downMessage` already says "upgrading stored records (2 of 4)" while a
migration runs. A socket that answers with an error is reported as
`serve on <path>: <err>`, as `serveDown` does. A socket whose session is
`Temp` (`LOGHORN_SOCKET` left pointing at a temporary store) is refused the
same way: "<path> is a temporary 'loghorn import -temp' store; not
importing into it". The exit status is 1.

## App and mode

How records get their app and mode today:

- **App:** `record.AppKey(fields)` picks the namespace, then `service.name`,
  then GCP `service_name`. A record naming none takes the recorder's
  `Options.App` (`recorder.go`, `rc.AppKey == ""`), and otherwise the store's
  fallback (`Store.SetFallbackApp`, default `record.DefaultApp`). `open`
  sets the fallback to the full `owner/name` (`cmd_open.go`,
  `cmd_open_gh.go`). `ghtrace` sets the spans' `service.name` to the
  repository it reads from the jobs' URLs (`j.Repo()`), and only when no
  job names one does it fall back to `Options.Repo` (`Spans`, `ghtrace.go`).
- **Mode:** the writer sets `_test` from `isTestMark` (a `test.*` key, or
  `deployment.environment.name = test`; `markSQL` is the SQL form), widened
  by the process rule in `indexer` (`instances.go`). GitHub records carry no
  test key and no pid or launch, so today they would land in app mode.

What `import` does:

- **App** is the header's `app`, which becomes `recorder.Options.App`, so
  only records that name none take it:
  - `-app` when given.
  - Otherwise, for GitHub, the repository's name: the part after `/` in
    `repoOf(run, jobs)`. `jimbeveridge/loghorn` becomes `loghorn`.
  - For a file, `filepath.Base` without its last extension: `capture.json`
    becomes `capture`, and `loghorn-2026-11-20.log` becomes
    `loghorn-2026-11-20`.
  - For stdin, `default`.
  
  `ghtrace.Options` gains `Service`. When set, it is the spans'
  `service.name` and replaces the repository there, whether that came from
  the jobs' URLs or from `Options.Repo`. Import sets it to the same app, so
  a run's logs and trace sit in one app. The repository (URL first, then
  `Options.Repo`) keeps its role in the trace and span IDs. `-temp` uses the
  same app (`SetFallbackApp(app)` and `Service`), so the two modes name
  things alike.
- **Mode (User: records carrying `gh.job_id`; the root's
  `gh.run_attempt` is Proposed):** a record carrying `gh.job_id`
  (record or resource attribute) marks a test. `isTestRecord` and
  `testKeysSQL` gain that key beside the `test.` prefix. The key is
  loghorn's own, written only by `ghjob` and `ghtrace`, so other CI
  telemetry (an OTel CI exporter's spans with `cicd.pipeline.run.id`, say)
  stays app data. The root span belongs to no job, so it is marked by
  `gh.run_attempt`, which only `ghtrace` writes (root and job spans); the
  rule's keys are `gh.job_id` and `gh.run_attempt`. Every GitHub record then
  carries one:
  - Job spans already have both.
  - The root span already has `gh.run_attempt`.
  - `ghtrace` adds `gh.job_id` to step spans (they have `gh.job` only).
  - Log records get `gh.job_id` from `ghjob.LogEntries` (below).
  
  Files and stdin get no such attribute, so they keep the usual rule: app
  mode unless their own records mark a test, or `-tests` is given
  (**User**). `-tests` adds `"loghorn.test":"true"` to the header's attrs,
  a loghorn key like `loghorn.run.id`, and the rule's keys gain it: a record
  or resource `loghorn.test` marks a test, whatever its value. `tagRecord`
  writes it into a JSON record's text, and the recorder's `Options.Attrs`
  gives it to a plain line (`recorder.store`, `e.JSON == nil`), so every
  record of the file carries it, in serve or in `-temp` (see Temporary
  store). A key the record already has keeps its value, as for any attr;
  for `loghorn.test` that changes nothing, since presence marks. The
  process rule then widens it as usual. `deployment.environment.name =
  test` was not used: it is also the record's `_env` (`envOf`), so it would
  move the import's records to another environment, and a record naming
  its own environment would keep it and stay app data. A GitHub import
  with `-tests` adds no key: `gh.job_id` and `gh.run_attempt` already mark
  every record. The `tests` help topic's "What makes a test" paragraph
  (`help_topics.go`) names the new keys (`gh.job_id`, `gh.run_attempt`,
  `loghorn.test`) and `import -tests`. This was preferred over forcing
  `_test` through the recorder because the mark lives in the record's own
  text. A record exported and imported again, or rebuilt by a migration,
  stays test. The rule is in duckstore, so it applies to the temporary
  in-memory store as well (see Temporary store).

  `markSQL` is built from `testKeysSQL`, and the v5 migration uses it
  (`addTestRows`, `addTestSet` in `migrate_v5.go`), so a version 4 file
  migrated after this change is marked by the new rule. No step re-marks
  rows already at version 5: `_test` is set once, when a row is written or
  migrated. Nothing needs re-marking: `open` stored nothing, `run` writes
  no `gh.` keys, and the `cicd.pipeline.run.id` rule of this spec's first
  draft was never built, so no stored row was marked by it.
- **GitHub log lines:** `ghjob.EntryOptions` gains `Attrs map[string]string`,
  the header's attrs (`cicd.pipeline.run.id`, `gh.job`, `gh.job_id`,
  `vcs.*`). `LogEntries` writes them into every line it emits, as
  `tagRecord` does (a key the line already has, top-level, as
  `otel.resource.<k>` or under `otel.resource`, keeps its value):
  - A plain line it rewrites as a LogEntry carries them as fields.
  - A JSON line from the log is kept today with GitHub's timestamp prefix in
    front, and `tagRecord` and the recorder both skip it (see Constraints).
    `LogEntries` now removes the prefix, adds the attrs to the JSON (after
    `cleanJSON`), and puts the prefix back, so the adapter still takes the
    prefix's time for a record with none.
  
  This is client-side and stdlib-only, so `-temp` gets the same tagging:
  `tempGHRun` passes the same attrs instead of the recorder's
  `Options.Attrs`, which reach only plain lines. That also fixes today's
  `open -gh-all-jobs`, whose JSON lines lack `gh.job` and `gh.job_id`.
- **Identity:** the header's attrs also carry `vcs.repository.url.full`
  (`https://github.com/<owner>/<name>`), `vcs.ref.head.name` (the run's head
  branch) and `vcs.ref.head.revision` (head SHA). The focus columns are then
  filled for CI records as they are for `run`'s, in serve and in a
  temporary store (see `/api/focus/locate`).
- **Single job:** `-gh-job` and a job URL now pass `Job`, `JobID` and
  `Attrs` to `ghjob.LogEntries`. Today `openLog`'s `ghLog` has neither, so
  its lines have no `gh.job_id`, and would not be marked test.

## GitHub

### What a stored GitHub import stores

For each job it imports, `import` stores the job's whole log as
`ghjob.LogEntries` records, then the job's spans: step spans, then the job
span. The spans come from the jobs API data already listed. The job's
error and warning lines become events through `ghtrace.ReadLog` on the log
being read, so no extra request or held log is needed. The run's root span
is stored once, after the run's jobs, and only when every job of the run has
completed, so its end and conclusion are final.

`ghtrace` gains a per-job entry point, so spans can be sent job by job with
one log held at a time:

```go
// JobSpans is the spans of one job (steps first, the job span last) under
// the run's root, with log's notes as events.
func JobSpans(jobs []ghjob.Job, j ghjob.Job, log *Log, o Options) [][]byte
// RootSpan is the run's root span; ok is false while a job is unfinished.
func RootSpan(jobs []ghjob.Job, o Options) (line []byte, ok bool)
```

`Spans` stays for `-temp`, built from these two. Span IDs stay
deterministic, which the dedup check relies on, but the job's changes:

- Today every ID hangs off `runKey`
  (`github-actions/<repo>/run/<id>/attempt/<n>`), where `n` is the highest
  `run_attempt` among the listed jobs, not the job's own (`Spans`,
  `ghtrace.go`). After a re-run, the jobs carried over from attempt 1 are
  listed again with their old job IDs but now get attempt 2's span IDs, so
  dedup would miss them and store them twice.
- **Proposed:** a job span's ID is `hexID("github-actions/<repo>/job/<job
  id>", 8)`, from the repository and the job ID only. GitHub gives each
  attempt's jobs their own IDs, so this is unique, and the same job gets
  the same ID whichever attempt's listing it comes from. Its step spans'
  IDs follow from the same key (`…/job/<id>/step/<n>`).
- The trace ID and the root's ID stay per attempt (`hexID(runKey, 16)`,
  `hexID(runKey+"/root", 8)`), so a re-run's new jobs form a new trace under
  a new root. With `-temp`, as today, every listed job sits under the listed
  attempt's root. In a stored import a carried-over job that is already
  stored is skipped, so it stays in the earlier attempt's trace; the new
  attempt's trace holds its root and the jobs that ran again.

Which jobs are imported:

- A job (`-gh-job`, job URL): that job.
- A run with no flag: its first failed job, or its first job, as today
  (`pickRunJob`).
- A run with `-gh-all-jobs`, and every run of `-gh-since`: all jobs.

In every case, jobs that were `skipped`, jobs that completed without ever
starting (no `started_at`: cancelled while queued, say), and jobs not yet
`completed` are left out. `ghtrace` gives a job with no `started_at` no
span (`Spans` skips it), so it would have no dedup marker and be fetched
again by every import; it has no log either, so leaving it out loses
nothing but a failed log request. It still counts in the root's
conclusion, as today. A job still running is named on stderr so the user
knows to import again later.

### `-gh-since` listing

`ghjob` gains (stdlib and gh only, like `Jobs`):

```go
type RunFilter struct {
    Repo, Host string    // "" = gh's current repository
    Since      time.Time
    Workflow   string    // name, file or ID; "" = all
    Branch     string
}
type Run struct { ID int64; Name, HeadBranch, HeadSHA, Status, Conclusion, CreatedAt string; Attempt int64 }
func Runs(f RunFilter) ([]Run, error) // newest first; ErrRunListCut past the API's cap
```

- Endpoint: `repos/<repo>/actions/runs`, or
  `repos/<repo>/actions/workflows/<W>/runs` when `W` is an ID or a file name
  (`*.yml`, `*.yaml`). A workflow given by name is first resolved through
  `repos/<repo>/actions/workflows` (one page of 100, case-insensitive match
  on `name`). No match is an error that lists the names.
- Query: `?created=>=<Since RFC 3339 UTC>&status=completed&per_page=100&page=N`,
  plus `&branch=B`. `status=completed` leaves runs in progress for a later
  import.
- Pagination: pages are read until `total_count` runs are in, keeping a run
  once by ID, as `Jobs` does. GitHub returns at most 1,000 runs for a query
  that uses `created`, `branch` or `status`. Past that, `Runs` returns what
  it has with `ErrRunListCut`, and import warns: "the window holds more
  than 1000 runs; importing the newest 1000 (narrow it with a later
  -gh-since, -gh-workflow or -gh-branch)".
- Runs are read newest first. With a `-gh-max-mb` stop, the newest runs are
  in, and a stored import repeated later continues with older runs, because
  dedup skips what is in.

Requests and rate limits: a window costs one or more requests per runs page,
one jobs request per run per 100 jobs, and one log request per job not
already stored. Dedup runs before any log request, so importing a window
again costs only the listing. gh's REST budget is 5,000 requests an hour.
On a rate-limit failure (gh's error carries `HTTP 403` or `HTTP 429` with
"rate limit"), `ghjob` returns `ErrRateLimited`. Import stops rather than
skipping job after job: "GitHub's API rate limit is used up; stored N jobs,
M left. Import again after it resets (gh api rate_limit shows when); jobs
already stored are skipped." Exit 1. Other per-job log failures stay
warnings and skips, as in `fetchJobLog`. With `-temp` a rate-limit stop
keeps what was loaded and goes on to the command or `-serve`, saying so
(nothing is stored, so there is no "import again to continue").

### `-gh-max-mb`

`-gh-max-mb` bounds the bytes of job logs one import downloads, as `open`
does since #30. It applies to `-gh-all-jobs` and `-gh-since`, stored or
`-temp`, and to `-gh-trace` (a `-temp` flag), and is still 1024 by default (0 means no limit). For
`-temp` it is also the memory bound: the whole window sits in the in-memory
store.

**One budget per import.** Every job-log download of a run read with
`-gh-all-jobs`, `-gh-trace` or `-gh-since` goes through `fetchJobLog` with a `ghBudget`, a log fetched again past `maxHeldLogBytes`
and the trace's included. Today `openGHRun` makes the budget, so it counts
one run. `cmdImport` makes it instead, once, and passes it to each run it
reads, so a `-gh-since` window shares one limit. The budget is checked
before each download, since a log's size isn't known in advance, so the
last log can take the total past the limit. A log the trace already holds
costs no download and is still read past it.

**At the limit.** No more logs are downloaded. A run of the window not yet
reached is not read at all, so its jobs list is not fetched either (it would cost requests
for nothing). The import finishes the job it is on and keeps what it
loaded. The warning is today's, with what was left out:
"N job logs not read: X MB of job logs were downloaded, the -gh-max-mb
limit (raise it, or 0 for no limit)", with ", and R runs" after "N job logs"
when a window has runs left. A stored import adds "; import again to continue", because
dedup skips what is in. `-temp` goes on with what it loaded. The trace's
own warning ("the trace has no error lines for N failed jobs: …") stays.

### `-gh-trace`

With `-temp`, `-gh-trace` keeps today's meaning: spans for every job, and
only the failed jobs' logs, read for their error lines. With `-gh-since` it
does this for each run. A stored import always stores the trace of the jobs
it imports, together with their whole logs, so stored `-gh-trace` is
refused (**User**). Allowing it would store jobs without their logs, and
dedup by job ID would then never add those logs (see Rejected
alternatives).

## Dedup

**Marker:** the job span. It is the last thing stored for a job, and its
`span_id` is fixed by repository and job ID alone (see What a stored GitHub
import stores), so a job keeps it across re-runs. If it is stored, the job's
logs and step spans were queued before it, and serve's writer commits its
queue in order. Serve answers a job's request only after `Store.Flush`, so
the marker is committed, and visible to the next check, before import moves
on.

**Check:** before fetching any log of a run, import computes the job spans'
IDs (and the root's) and asks serve through the existing socket-only
`POST /api/sql`, with `tests: true`, `max_bytes: 0` and `limit: 100000`:

```sql
SELECT span_id FROM spans
WHERE span_id IN ('…', …)
  AND time >= TIMESTAMPTZ '<earliest job started_at − 1h>'
  AND time <  TIMESTAMPTZ '<latest job completed_at + 1h>'
```

This reads the `span_id` and `_ts` columns only, never `attributes`. The
time bound prunes archives (`_ts` pushdown) and the IDs narrow the rest, so
the cost is a column scan of the test spans in that window. A run is one
query. A window of many runs is one query per chunk of up to 500 IDs, bound
by the chunk's earliest and latest times. A job whose span ID comes back is
skipped, and the run's root is stored only if its ID didn't come back.

`/api/sql` needs no new endpoint and already runs in a mode's tables. The
query goes through `Store.SQL`'s timeout like any other. If it fails
(timeout, an older serve), import stops with exit 1 before fetching logs:
"can't check which jobs are stored (<err>); not importing, so as not to
store them twice". **Proposed:** there is no fallback that skips the check.

A job with no marker of its own never reaches the check: jobs that never
started have no job span, and are left out (see Which jobs are imported).

Accepted gap: a job cut off mid-stream (serve stopped, Ctrl-C) has some
records but no marker. The next import stores that job again, whole, so its
partial records are duplicated. This is rare, and preferred over making
every import transactional.

`-temp` does no dedup: its store starts empty and is filled once.

## Removing `open`

- `dispatch.go`:
  - `commands()` drops `open` and adds `import`. `loghorn open …` then gets
    the unknown-command error, and `loghorn help open` the unknown-name
    one, like any other word; no map or message is added for it.
  - The flag messages in `migrations` that name `open` now name `import`:
    `web` ("'loghorn import -temp -serve <log>' shows a finished log
    without storing it"), `web-port` ("a flag of 'loghorn serve' and
    'loghorn import -temp'"), `historical` ("'loghorn import <file>'
    stores one"), `gh-job` and `gh-run` ("a flag of 'loghorn import'").
    `filter` names `run` only: "-filter is now a flag of 'loghorn run'".
    `TestMigrationMessages` in `dispatch_test.go` holds a copy of each
    message's wording and changes with them.
- `pipeHint`: "to record piped input use 'loghorn run'; to store a file use
  'loghorn import'". `TestNoArgsPrintsHelpExit2` in `dispatch_test.go` has
  the same text.
- `topHelp`, Capture section:
  `import <log>     store a finished log: a file, or GitHub Actions runs or jobs`.
  The same line goes in `README.md` between the `<!-- loghorn help -->`
  markers (`TestReadmeUsageMatchesHelp`).
- `runUsage` (`cmd_run.go`) gains one sentence: "To store a finished log or
  file instead, use 'loghorn import'."
- `help_topics.go`: in `helpOrder`, `open` becomes `import`.
- Files: `cmd_open.go` becomes `cmd_import.go`, `cmd_open_gh.go` becomes
  `cmd_import_gh.go`, and `cmd_open_test.go` becomes `cmd_import_test.go`.
  `webServer` and `startView` in `helpers.go` stay; their comments (the
  `webServer` doc, "open's temporary view", and `startView`'s "for open to
  fill", "It has no socket" and "open launches nothing") describe
  `import -temp`'s store, its socket made after the load, and its command.
- `main.go`'s package comment lists the commands; its `loghorn open <log>`
  line becomes `loghorn import <log>    store a finished log (a file, stdin,
  GitHub Actions)`.
- `CLAUDE.md`: the "GitHub imports" heading names `cmd_open_gh.go`; it
  becomes `cmd_import_gh.go`. Its notes on `-gh-all-jobs` and logs held
  stay true. The `ghBudget` note says "the import's `ghBudget`" for "the run's
  `ghBudget`" (a single job's log, `fetchGHLog`, is outside it, as `-gh-max-mb`
  is refused there). The
  note that `-filter` sees a GitHub log after `CleanLog`
  (`ghjob.FailureLines`, `wrap.Options.Important`) is deleted with them. The agent paragraph ("Only `serve`, `run -serve` and `service
  install` check for an AI agent") gains that `import -temp -serve` does
  not, and why.
- Docs that mention `open`, to update:
  - `docs/guide/running.md` ("Open a finished log" becomes "Import a
    finished log", examples included, with `-temp -- <cmd>` and
    `-temp -serve`).
  - `docs/guide/commands.md` (flag table and migration table; the
    `loghorn -filter < file` row, whose replacement is
    `open -filter`, names `loghorn run -filter < file`, which also records
    the file: `import` has no `-filter`).
  - `docs/guide/data.md:40`, `docs/guide/configuration.md:47,78`,
    `docs/guide/query.md:20`, `docs/guide/web-view.md:6`.
  - `README.md:230` and its guide table row for running.md.
  - `docs/guide/focus.md` uses "open" only as a verb; no change.
- Kept as history, not updated: `docs/DECISIONS.md` (decisions as made at
  the time), `docs/PROJECT_STATUS.md` (a dated status of the DuckDB work),
  `docs/reviews/` and earlier specs and plans under `docs/superpowers/`.
  They describe `open` as it was then.

## Test plan

Every test sets `LOGHORN_SOCKET` (under `os.MkdirTemp("/tmp", …)`) and
`LOGHORN_DATA_DIR`, and points `HOME` at a temp dir. gh is `withStubGH`,
extended with `runs*.json` and `workflows.json` cases and a rate-limit
answer. Binary tests that start serve append `noAgent` (`loghornCmd`,
`newServeEnv`). One test runs a stored `import` with `CLAUDECODE=1` set and
asserts it is not refused.

Flag and source parsing (`cmd_import_test.go`, from `cmd_open_test.go`):
- `importSource` covers every combination: `-gh-since` with a repository URL,
  with a file (refused), with `-gh-run` (refused).
- Each usage error above gives its message and exit 2: `-temp` alone,
  `-temp -serve … -- cmd`, `-serve` without `-temp`, `file -- cmd` without
  `-temp`, a bare trailing `--`, `-web-port` and `-gh-trace` without
  `-temp`.
- The `--` split: `import -temp f -- loghorn query -tests x` gives source
  `f` and the command `loghorn query -tests x` (its `-tests` is not
  import's flag); flags before the source still parse.
- `-filter` and `-view` are unknown flags.
- `-gh-max-mb` is allowed with `-gh-since`, `-gh-all-jobs` and `-gh-trace`,
  and refused without them and past `maxGHMaxMB` (`TestGHMaxMBUsage`,
  reworded).
- One budget spans a window: with `-gh-since` over two stubbed runs and a
  `-gh-max-mb` below the first run's logs, the second run's jobs list and
  logs are never fetched, and the warning counts the run left.
- Deleted with `-filter`, from #30: `TestFailureLines`,
  `TestMarksHasJoinedRecord`, `TestPipeFilterImportantOption`,
  `TestGHJobFilterPrintsFailureLines`, `TestGHAllJobsFilterPassingJob`.
  `TestGHMaxMB`, `TestGHTraceMaxMB` and `TestGHTraceAllJobsShareTheLimit` move
  over without `-filter`, checking stderr and the stub's calls only;
  `TestGHTraceRefetchesPastTheHeldLimit` (no `-filter`; it checks
  `budget.used`) moves as it is. The tests that `LogEntries` gives
  `##[error]` and Go's failure lines ERROR (`TestLogEntries`,
  `TestLogEntriesGoFailures`) stay, as what #25 now
  rests on.
- `-gh-since` reads `3d`, `1d12h`, RFC 3339, and rejects `soon`.
- Default app: `capture.json` gives `capture`, stdin gives `default`,
  `o/loghorn` gives `loghorn`, and `-app` wins over each.
- `-tests` is accepted with a file, stdin and every GitHub source; with a
  file it puts `loghorn.test` in the header's attrs, with a GitHub source it
  adds nothing.

Temporary store (binary tests through `loghornCmd`; they start no serve,
and `LOGHORN_SOCKET` in the test's environment names a path where nothing
listens, so a client that reached it instead of the temporary socket
fails):
- `import -temp capture.json -- loghorn query -sql 'SELECT count(*) AS n FROM logs'`
  prints the file's count, exit 0. Every current `open` test of a file or
  stdin, less the `-filter` and `-view` ones, passes this way, its checks moved from the view's HTTP answers to
  the command's output.
- Under `-- <cmd>` stdout is only the command's: `import -temp capture.json
  -- loghorn query -sql 'SELECT count(*) AS n FROM logs'` writes exactly
  the query's output to stdout, and the load line to stderr.
- `import -temp -tests capture.json -- loghorn query -sql -tests …` counts
  every record, plain and JSON lines alike; the same without `-tests` on
  the query finds none. The load line says "as test data".
- `import -temp -gh-run 900 -gh-all-jobs -- loghorn query -sql -tests …`
  finds the records and spans; the same without `-tests` finds none. The
  load line says "as test data (add -tests …)".
- The command sees the temporary socket and it is gone after:
  `-- sh -c 'echo "$LOGHORN_SOCKET"; loghorn status'` prints a path under
  `/tmp/loghorn-`, and the status line for a temporary store; after exit,
  the socket file does not exist.
- The command's status is import's: `-- sh -c 'exit 3'` exits 3; a missing
  command exits 127; and a command killed by SIGTERM gives 143. A SIGTERM
  sent to `import` while the command runs reaches the command, and the
  socket's directory is removed.
- A failed load (a stub gh that fails the job request) exits 1 with no
  `/tmp/loghorn-*` directory left (compare the directories before and
  after).
- `-temp -- loghorn run -- true` is refused by `run` (a `Temp` session)
  before it launches `true`.
- `-temp -serve`'s stdout is exactly one line, the socket path and a
  newline, read while it serves and again after it exits; the web URL, the
  load line and the paste-ready line are on stderr.
- `-temp -serve` with `CLAUDECODE=1` (and without `noAgent`) is not refused:
  the test reads the socket from stdout's first line, runs the printed
  `LOGHORN_SOCKET=… loghorn query -sql …` command against it, checks
  `/api/session` reports `temp: true`, `dataDir` empty and `otlpPort` 0,
  then sends SIGTERM and checks exit 0 and the socket removed. A second
  case ends it with `POST /api/stop` on the socket (202); under `-- cmd`
  the same request answers 409.
- `-temp -serve` with stdin not a terminal keeps serving (the test's stdin
  is a pipe).
- `-temp -gh-all-jobs` over a stub log with a prefixed JSON line
  (`2026-11-17T17:00:30Z {"msg":…}`) loads it with `gh.job`, `gh.job_id`
  and `cicd.pipeline.run.id`, and with the prefix's time.
- `-temp -gh-since` reads two stub runs into one store, and stops at a
  tiny `-gh-max-mb`, then still runs the command.
- The web URL printed by a GitHub `-temp -serve`, and by a file's with
  `-tests`, carries `mode=tests`.
- `/api/focus/locate` on a `Temp` handler (`internal/web` handler test):
  step `none` answers the app and environment without repo or branch; a
  non-`Temp` handler keeps the checkout's worktree. With a matching
  `https://` repo and branch, step `repo+branch` as on serve.

Serve endpoint (`internal/serve/serve_test.go`):
- `POST /api/import` on the socket stores the lines with the header's app,
  run id and attrs. A JSON line keeps its own `service.name`. A plain line
  takes `app`.
- On the web port the endpoint is not found or is forbidden.
- With a tiny writer queue, every line is stored. The queue bound is
  `duckstore.Engine.SetMaxQueue`, which `internal/serve` can't reach
  through `*store.Store` (its engine is unexported). `store.Store` gains
  `SetMaxQueue(n int)`, passing to the engine ("for tests and tuning", as
  the engine's says); the test sets it to 1 with `failWrites` off, showing
  `AddWait` and not `Add`.
- The `200` comes after the records are committed: the handler test
  checks it right after the response with a second store test hook,
  `Synced() bool` (the engine's `Sync(0)`: nothing added is left
  uncommitted). The end-to-end re-import below checks it from outside.
- `tagRecord` (now `ingest.TagRecord`) tags a prefixed JSON line behind its
  prefix and keeps the prefix.
- A header with `"loghorn.test":"true"` stores a JSON line and a plain line
  both with `_test` true; the JSON line has the key in `_raw`.
- A memory-fallback serve answers 503.
- Span lines are stored as spans.

Mode (`internal/duckstore`):
- `isTestMark` is true for a record or resource `gh.job_id` or
  `gh.run_attempt` or `loghorn.test`, and false for `cicd.pipeline.run.id`
  alone.
- `testKeysSQL` agrees with it (extend the existing Go/SQL parity test).

`ghtrace` and `ghjob`:
- A job's span ID is the same in a run's attempt-1 and attempt-2 listings;
  the trace and root IDs differ. Step spans carry `gh.job_id`.
- A completed job with no `started_at` is left out of the import and its
  log is not requested.
- `LogEntries` with `Attrs` tags plain and prefixed-JSON lines, leaving a
  key the line already has.

End to end, against a scratch serve:
- `import file` twice stores the records twice, in app mode, and writes
  nothing to stdout (the summary is on stderr).
- `import -tests file` stores them in test mode (`query -sql -tests`) and
  none in app mode.
- `import -gh-run 900 -gh-all-jobs` stores every job's records and spans in
  test mode (`query -sql -tests`), under app `r` for repository `o/r`.
- The same command again, run at once after the first exits, stores
  nothing new: the stub's `calls` file shows no log request and records "2
  already stored". (The first import's last job was answered only after
  `Flush`, so its marker is committed.)
- Re-run: the stub's run 900 is listed again at attempt 2 with one job
  re-run (a new ID) and the others carried over. Import fetches only the
  new job's log and stores the attempt-2 root.
- Dedup with one job removed: only that job's log is fetched.
- `-gh-since 3d -gh-workflow ci.yml -gh-branch main` sends the expected
  `runs` request (from `calls`) and imports both stub runs. A runs page
  with `total_count` over 1000 warns.
- Rate limit: the stub answers `HTTP 403 … rate limit` on the second log.
  Import exits 1, the first job is stored, and a rerun after the stub is
  fixed stores only the rest.
- An unfinished job is left out and named, and the root is not stored until
  the stub's run completes.
- Serve down: `import file` exits 1 with the message, and nothing reads the
  file (stdin left unread). `import -temp file -- true` works.
- `loghorn open x` is an unknown command (exit 2). `pipeHint`, `topHelp`
  and `README.md` match (`TestReadmeUsageMatchesHelp`).

Dedup query cost: one `duckstoretest` case checks that the dedup SQL over a
two-archive fixture reads only the archive whose time range overlaps (the
`plantest.TimeFilters` pattern from `pushdown_test.go`).

## Rejected alternatives

The CLI decisions above were argued out on 2026-12-16. This section keeps
the reasons, so a later change to the commands starts from them. Each entry:
what was considered, why it lost, and what would reopen it. The lasting
principles are in the `cli-design` skill (`.claude/skills/cli-design/`);
the decisions are D-043 to D-048 in `docs/DECISIONS.md`.

- **Keep the name `open`.** A command's verb has to name the whole
  operation, so a person or an LLM can predict what happens to the data
  before running it. `open` says nothing about that: it gives no mental
  model of whether the log is kept, where it goes, or what can read it
  afterwards. `import` says the data goes into the store. *Reopen:* never
  for a storing command.
- **`preview` or `view` as the command, with storing elsewhere.** Both
  name a temporary look honestly, but each splits one operation (bring a
  finished log in) across two verbs that take the same sources and the
  same `-gh-*` flags. One verb with a flag for the temporary form keeps
  the flags in one place. *Reopen:* if the temporary form grows flags the
  stored one can't take.
- **`-preview` as the flag.** A preview is a lesser look before the real
  thing. The temporary store is meant to be worked with (queried, opened
  in `ui`), so `-temp` names what differs: its lifetime.
- **`-gh-since` in an in-memory view.** Hundreds of runs mean gigabytes
  held in RAM, a large share of GitHub's 5,000 requests an hour, and the
  same cost again on every look, because nothing is kept. A time window is
  a repeated question; it belongs in the store, with dedup making the
  repeat cheap. (`-temp -gh-since` stays possible, bounded by
  `-gh-max-mb`.)
- **Keep `-filter` (and `-view`, which only existed to undo it).**
  Dropped for three reasons: its criterion is ambiguous (a fixed regex
  plus severity and HTTP status, `engine.IsImportant`, whose meaning also
  changed under `-gh-trace`); emitting records to stdout is unexpected
  from a command that loads data; and loghorn is no longer a TUI command,
  so a terminal filter has no place. Finding failures is a query over the
  loaded data, with a criterion the user writes. Issue #25 is superseded.
  *Reopen:* never as a mode of `import`; a named, user-defined failure
  query belongs to `query` (favorites).
- **A URL-only temporary view (today's `open`).** Only `query <url>`
  could reach it; `query -sql`, `ui`, `here` and `status` find serve only
  through its socket (issue #26). Giving the temporary store a socket
  makes every client work against it with no change to any client.
- **An interactive temporary store that keeps running by default.** A
  command that loads data and then stays up is surprising; loghorn already
  has the flag that means "keep a server up until Ctrl-C", `-serve` (as on
  `run`). Without `-serve` or a command after `--`, nothing would read the
  store, so `import -temp` alone is refused.
- **Refuse `-temp -serve` under an AI agent, as `run -serve` is.** The
  agent rule protects the user's serve and data folder. A temporary store
  has neither, so refusing it would protect nothing.
- **A private 0700 directory for the temporary socket.** It guards
  against other users on a shared machine; loghorn targets single-user dev
  machines, and serve's own socket is a flat `/tmp/loghorn.sock`. A flat
  `/tmp/loghorn-<random>.sock` is one file to clean up.
- **A message for the removed `open` (a `removedCommands` map).** loghorn
  has no users, so no one runs the old name. `open` becomes an unknown
  command. *Reopen:* once loghorn has users.
- **JSON output by default when an AI agent runs loghorn.** The same
  command would print differently for the user and the agent, the tests
  run under an agent, and agent detection exists to protect serve, not to
  pick a format. Machine-readable output is an opt-in `-json` (issue #31).
- **A stored cheap `-gh-trace` (spans for every job, logs only for failed
  jobs), for wide windows.** Per-job dedup would need two states, "trace
  only" and "trace and log", so a later full import adds only the missing
  logs: the fiddliest part of the design, for a saving `-gh-max-mb` already
  partly gives. And the saving is small: a stored import reads each job's
  log once ever, since dedup skips the job afterwards, so only the first
  import of a wide window is expensive. *Reopen:* if the first import of a
  realistic window regularly hits the 1024 MB budget.
- **A temporary store that takes new records (OTLP and `run`)**, e.g.
  `import -temp f -- loghorn run -- make test` to put a new run beside an
  old log. That case is covered by a stored import of the old log plus a
  normal `run` beside it in serve. Taking records would need OTLP ports
  (port allocation, and a store no longer read-only) and would reopen the
  agent question, since an agent could then start something that receives
  data. The temporary store stays a read-only look at a finished log,
  which is what makes it safe for agents; `run` keeps refusing a `Temp`
  session.
- **A `-socket PATH` flag for `-temp -serve`, or the socket only on
  stderr.** Printing everything on stderr was meant to keep stdout for
  `-filter`'s records; with `-filter` gone, stdout is free for the
  command's result, the socket path, which a script reads as the first
  line. A flag naming the path would be a second way to the same thing.
  Under `-- <cmd>` stdout stays the command's alone.

## Open questions

None.
