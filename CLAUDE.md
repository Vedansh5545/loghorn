# loghorn — notes for agents

## Startup ordering

- `run` (`cmd_run.go`): validate or bind anything that can fail with
  `os.Exit` (flags, config, the serve probe, the incoming folder and its
  receiver) **before** launching the child command. `os.Exit` skips deferred
  cleanup, and the child runs in its own process group, so an exit after
  launch leaves it running.
- `serve` (`internal/serve`): take the data folder's lock
  (`logfile.LockDir`; serve writes no text logs), then open the store, then
  bind the socket and both ports, and only then serve. Consequence: serve
  is unreachable while the store opens (indexing the runs again can take a
  while), so clients see no socket until it ends.
- `store.Open` (`openWriter`): `duckstore.CheckVersions` (reads every stored
  file's schema version and changes nothing) → `upgradeText` (one-time:
  deletes text logs an earlier serve left, importing them first when the
  store isn't marked imported) → `OpenFiles` → `Archive` →
  `ensureInstances` → `ready`. There is no migration: a file of a newer or an
  older schema (`store.SchemaFailure`) fails serve's start with every file
  unchanged, so nothing that writes may run before the check. Any other store
  failure keeps the memory fallback (an empty store, for that session only).
  In `run -serve` this all happens in `startOneShot`, before the child.
- A failure in `serve` undoes what came before it, so a supervisor can
  restart serve cleanly. serve never forks.

## Commands and serve

- The user's `serve` runs under air (`.air.toml`), which rebuilds and
  restarts it when the code on main changes. After landing a change, don't
  ask the user to rebuild or restart `serve`; at most, an open page needs
  its RELOAD link (bright red in the header when serve has restarted).
- Designing a command, flag, help text or command output: use the
  `cli-design` skill (`.claude/skills/cli-design/`). The rules below are the
  code's mechanics; the skill holds the design rules and their reasons.
- Each command is a `cmdX(args, cliEnv) int` in `cmd_x.go` with its own
  `flag.FlagSet` (`newFlagSet`, `parseCmd` in `dispatch.go`). `run` parses
  flags only before the command; the others accept them anywhere. A removed
  top-level flag gets a message from `migrations` in `dispatch.go`.
- `topHelp` in `dispatch.go` is copied into README.md between the
  `<!-- loghorn help -->` markers; `TestReadmeUsageMatchesHelp` keeps them
  equal, so edit both.
- `query`'s help stays short (a test caps it at 30 lines); detail goes in
  a topic (`helpTopics` in `help_topics.go`): a query topic is
  `loghorn help query <topic>`; only a concept several commands use
  (focus, tests) is a top-level `loghorn help <topic>`.
  `TestQueryUsageExamplesRun` runs every `loghorn query -sql` example in
  both. `help query incident` is also run, query by query, over apps whose
  cause is known (`incident_help_test.go` finds each by a column name): a
  changed query must still rank the cause first and show no change for the
  healthy decoys. Help that was asked for prints on stdout; a bad flag prints the
  flag package's error and a one-line pointer on stderr (`newFlagSet`).
  `queryUsage` is at that cap. A new help topic also changes `topHelp`,
  README.md and `dispatch_test.go`: the no-such-topic message lists every
  topic.
- `loghorn docs` renders every help text as Markdown (`helpMarkdown` in
  `help_markdown.go`), so write help in its shape: indent what is typed
  or printed (commands, SQL, tables), quote a command in prose
  (`'loghorn help focus'`), give a flag-table line two spaces after
  the flag (`-tests  test data`), and wrap a `- ` bullet with two
  spaces (it holds text only, no code block). `loghorn docs` shows the result.
- `Store.SQL` takes the favorites (`/api/sql` reads `Book.List("*", mode)`,
  the mode's favorites); favorite views are applied after the model's core
  DDL, one by one, so a bad one is skipped; `where_sql` and the views are
  compiled against the model's own schema (`WithFixed`, every app).
- `Store.SQL` runs `SELECT … FROM logs|spans … ORDER BY … [LIMIT n]` in two
  statements (`duckstore.FindTopN`: pick the `seq`s, then read the caller's
  columns of those rows), because a top-N over the records views sorts `raw`
  and `attributes` along and runs out of memory. Whatever it splits must
  depend on each row alone: a subquery, evaluated in both steps, broke ties
  differently and lost rows. Any other shape, or a step
  that fails, runs as written. That fallback is silent, so a test of a new
  shape must also check `topNFailed` was not called.
- Clients find serve only through its socket (`sock.DefaultPath()`:
  `$LOGHORN_SOCKET`, else `/tmp/loghorn.sock`) and ask `/api/session` for its
  ports. Never assume 4380/4318 in a client.
- `query -view` (the Trace and Aggregate exports) goes through `POST /api/view`.
  A trace-ID entry is resolved only by `trace.ParsePrefixes`,
  `Store.MatchTracePrefixes` and `trace.Resolve` (the page too, through
  `/api/traces/resolve`); never match one another way.
- `ui`, `query` and `here` share `repoFocus` (`workspace.go`): git in cwd, serve's host
  from `/api/session`, the match from `/api/focus/locate`. Never compute a focus
  another way in a client.
- Tests must never reach a real serve or the real data folder: set
  `LOGHORN_SOCKET` and `LOGHORN_DATA_DIR` (the e2e helpers `loghornCmd` and
  `newServeEnv` do), and make socket paths under `os.MkdirTemp("/tmp", …)`:
  macOS `t.TempDir()` paths overflow sun_path (103 bytes). A test that also
  runs on Windows must pass `""` there instead: it has no `/tmp`.
- A page query that selects records by time must add a case to
  `TestPageQueriesPushTimeDown` (`internal/store/pushdown_test.go`).
  Plan tests use `plantest.TimeFilters` over `duckstoretest.OpenPushdown`;
  their bounds must fall inside every part's time range, or DuckDB's
  statistics drop the filter (always true) or the scan (always false).
  Likewise a pushdown check of `trace_id IN (…)` must use IDs the fixture
  stores: an ID outside a file's min/max skips the scan (`EMPTY_RESULT`).
- Only `serve`, `run -serve` and `service install` check for an AI agent
  (`CLAUDECODE`, `AI_AGENT`, `CODEX_SANDBOX` set; see `agent.go`): `serve`
  and `service install` refuse and `run -serve` is ignored. `service
  start`, `stop` and `uninstall` run: the service manager owns the serve
  they start (on Windows `start` spawns it without the agent variables,
  `withoutAgentVars`). `import -temp -serve` does not check: it has no data
  folder, makes its own socket and takes a system-picked port, so it
  cannot collide with the user's serve. On Windows `stop` and `uninstall` stop serve through
  its socket (`POST /api/stop`, taken on the socket only). Tests of `service` replace `serviceHost`
  with a fake (see `fakeService`): never let one reach launchctl,
  systemctl or the registry. Every client (`query`, `query -sql`,
  `ui`, `here`, `status`, plain `run`) works under an agent as it is, so
  never set `LOGHORN_ALLOW_AGENT` for one: it is only for starting a
  scratch `serve` by hand. The tests run under an agent, so binary tests
  that start serve must append `noAgent` to the command's environment, as
  `loghornCmd` and `serveEnv.environ` do.
- The page holds `/api/events` (an SSE stream) open while visible (the last
  used tab while hidden too: `tabuse.js`), so stop a
  web `http.Server` with `Close`: `Shutdown` would wait for the streams.
- `loghorn mcp` (`cmd_mcp.go`) prints only the protocol on stdout, and its
  tools never return record contents (D-080): counts, names and the URL only.
  An error a SQL view returns to it goes through `store.SafeSQLError`, since
  DuckDB quotes values in some messages.
  A key added to the page's `q` that a model should set needs an argument in
  `showViewArgs`. `/api/show` (`internal/web/show.go`) is answered on the
  socket only; the page takes an offered view with `POST /api/show/{id}`.
- gRPC exporters retry `Unavailable` for about a minute. An e2e test child
  that may hit the wrong port (or a closed one) needs a bounded context, or
  the test waits out the retries.
- The web handler maps an empty query app to `default`, so the page sends
  `askedApp(state.app)` (`columns.js`: `*` while no app is chosen), never
  `state.app` as it is. Records from
  `run` carry the run's app, so a hand-written page URL or request that
  should see them names the app (`/app/<app>`, or `/app/*`; `"app":"*"` in
  `/api/*`). The old `"service"` key and `?service=` are still read on
  `/api/*` for one release.
- The page's default mode is Spans: a page URL is Spans unless its path ends
  `/logs` (with no app in the path, `q` holds `"source":"log"`), so a
  hand-written log URL needs one of them.
- A request's focus is `Focus.Bound` (records: `_env`,
  `"vcs.repository.url.full"`, `"vcs.ref.head.name"`, values bound) /
  `Focus.ModelCond` (generated SQL, literals over the model views). It
  reaches SQL only inside the record query's innermost `WHERE`: a new record
  query puts `q.Focus.Bound()` in its relation's cond (`Relation` places
  it), or the focus doesn't narrow it. No focus condition reads
  `attributes`, `_raw` or `all_instances`.
- Every record request, facet list and app list carries the mode (app or
  test data): the page sends `focusJSON()` (`"tests":true`) or `tests=1`,
  and `Focus.Bound`/`ModelCond` always end with `_test`. Only a trace and
  `/api/context` (a log's neighbours) show both modes (an aggregate is an
  ordinary record request: its filters select spans in the focus's mode
  and app, and their traces are read from that mode), and `Store.Schema`
  (the field picker, like `loghorn.fields`) covers both: change none of
  them alone.
- Input that is deleted once recorded (the incoming spool) must go through
  `Store.AddWait` (`recorder.Options.Wait`), never `Store.Add`: `Add` skips
  records past the queue bound, and with no text logs a skipped record is
  lost. `AddWait` waits for its queue slot (`Engine.Reserve`, up to half the
  queue) before it takes `s.mu`, so it never holds up a live `Add`; never
  wait for engine room under `s.mu` (D-058). A memory-fallback serve adopts
  nothing. serve's `/import` is not such input: it goes through
  `store.ImportRequest` (`recorder.Options.Import`) to the engine's import
  sink, numbering from `Store.TakeIDs` blocks with its own time state; never
  route an import through `AddWait` or `Store.Add`.
- `internal/collect` stays free of DuckDB, `wrap` and `recorder`
  (`cmd/loghorn-ci` builds without cgo). A failed write answers a status SDKs
  don't retry (500, `Internal`). `ServeBoth` never `GracefulStop`s its gRPC
  server (it panics on `ServeHTTP` connections). `CollectEnv` differs from
  `ChildEnv` on purpose: it overrides the user's OTLP endpoint and protocol.
  It listens on 4318 and 4317 when they are free, so a test that runs the
  program passes `-otlp-http-port 0 -otlp-grpc-port 0`.
- A plain-text line in a known format (`internal/textformat`: glog, logfmt, Java)
  may print a time with no year, date or zone, so a new caller that parses
  lines uses `Parser.ParseLineAt` with a reference (arrival, or the file's
  modification time), not `ParseLine`. A rebuild passes the stored `_time` as
  an exact one. What the parser learns must come from the line and that time
  alone, or the rebuilt record differs from the stored one.
- A plain-text stack trace is recognised twice: `ingest.Joiner` joins its lines,
  and `cutStack` (`internal/textformat/stack.go`) finds it again in the joined
  line, also at a rebuild, to fill `exception.*` (D-074). A new kind of trace or
  lead line needs both, and a lead that is another thread's log line must stay a
  record of its own.

## Web view (`internal/web`)

- The page (`internal/web/static/`) is embedded with `go:embed`. After editing
  any `app.js`, `app.css` or `index.html`, rebuild the binary (or re-run
  `go run ./internal/web/demo <logfile>`) before checking it in a browser.
  For repeated checks, build the demo once
  (`go build -o <scratch>/lhdemo ./internal/web/demo`) and run that binary
  with a temp `HOME`, rather than `go run` per check.
- Keep the `[hidden]{display:none!important}` rule in `app.css`: a
  `display:flex` rule otherwise overrides the `hidden` attribute and hidden
  panels show.
- The Host guard reads the listener port from `http.LocalAddrContextKey`.
  Handler tests must use `httptest.NewServer`; a request built with
  `httptest.NewRequest` and passed to `ServeHTTP` has no local address and
  gets 403.
- Number values in test records must be `json.Number`: `schema.Convert`
  rejects plain `float64`/`int64` as the wrong type.
- Apply (`#run-query`) is the sidebar's default button: `wireSubmit` runs
  it on Enter in any sidebar input (and the search box's Enter calls it),
  after the field's own handlers. It does not cancel the key, because Enter
  is what fires `change` on LIMIT, a relative From or a field name. Query
  pane controls (all but Mode and View) never run the query themselves:
  they update state and call `markPending()`, which turns Apply green until
  the next `runQuery` (any run takes every pending change; `pendingRange`
  makes it reload the lists and an open aggregate). A filter row reaches
  `state.filters` only when Apply commits it (`submitQuery`).
- A button inside a control that redraws on its input's blur/change must
  `preventDefault` on `mousedown`, or the redraw swallows the click.
- The server requires `plot` and `order` to be count or one of `aggregates`,
  so any edit of the metrics list in the page must also reconcile
  `state.plot` and `state.order` (see `syncAggregates`).
- A customizable select (`appearance: base-select`) leaves its label out of
  its own width: in an `auto` grid track or with `field-sizing: content` it
  shrinks to its arrow. Give a select that isn't `width: 100%` an explicit
  width from its longest option (see `.t-op` in `drawTripleControls`).
- A filter row is validated only by the query that carries it: a refused
  filter's 400 names its place (`filter`, `alt`; `query.FilterError`), and
  `filterRefused` marks the row. Never add a separate validation query: over
  all time each one cost a full scan.
- Filter rows are ANDed, a row's values are ORed (D-076). Which operators take
  several values is decided by `query.MultiValue` and `takesMany`
  (`filterrow.js`): keep them equal. `in` and `not-in` are only read, as `=`
  and `!=` (`query.CanonOp`, `canonOp`): never write them.
- The filter rows' value box (`tagInput` with `exact`) adds its text when it is
  left, but only once the pointer is released (`whenReleased`): the new tag
  moves the rows below, and a pressed button would miss its click.
- Sidebar controls are `.sb-field` rows: a `.sb-l` label in the fixed label
  column, then a `.sb-body`. A new control must use that row shape (with
  `data-views` on the row) or its box won't line up with the others.
- `go:embed` can't reach the repo's `images/`, so
  `internal/web/static/favicon.svg` is a copy of `images/favicon.svg` and
  `internal/web/static/logo-text.svg` (the header's wordmark) a copy of
  `images/Loghorn Logo text.svg`. Edit both, or copy after editing. The
  Windows installer's `packaging/windows/loghorn.ico` and `wizard-*.png`
  are drawn from the favicon too: rerun
  `python packaging/windows/make-icon.py` after a change.
- The SQL view (`state.view` `sql`, `sqlview.js`) keeps `state.sql` out of
  `/api/query` and in `q` only while it shows. A link must never run SQL
  (D-081): `mayRunSQL` (`viewstate.js`) lets it run only when the history
  entry's `ranSQL` equals the text, so call `showSQL` through `runResultsIn`
  only, and put values into the page with `textContent`.
- A SQL view's chart is worked out in serve (`buildChart`, `sqlchart.go`), for
  the page and `show_sql` alike; `sqlchart.js` only draws it. Its notes and
  errors go to the model, so they name columns and counts, never a value.
- Before checking a page in the browser, make sure the server you start is
  the one listening: a demo left on the port makes the new one exit with
  "address already in use" while the browser keeps showing the old build.
  Find it with `lsof -nP -iTCP:<port> -sTCP:LISTEN` and kill it by PID.
- Saved TOML: BurntSushi/toml's `omitempty` keeps a zero int; add `omitzero`
  to any optional int field.
- Schema edits from the page queue one after another; each must re-apply its
  patch when it runs, because the previous save's reload replaces
  `schemaData` (see `saveFieldFormat`).
- Field settings in `<config base>/fields-<source>.toml` are per column
  name: they apply to every record of that source, in every app (D-079), so
  a field save must send only what the user changed. Send `type` and
  `visualizer` only when the user set them; otherwise a label edit
  freezes the type inferred now for every record.
  Any loaded `schemaData` can be stale after a save, also one made under
  another app, and a save sends the whole field: build it from a schema that
  includes the earlier saves, or it undoes them.
- A new way for a Samples or Heatmap list query to fail must call
  `dropToggles()` (`app.js`), or the Columns tab keeps showing clicks that
  never took effect.
- Every async loader in `app.js` (`loadLists`, `loadSchema`,
  `runQuery`) takes a sequence number and drops its answer when a newer call
  superseded it, and its callers bail out on a superseded load. A new loader
  must do the same, or a slow answer for the previous app or range
  overwrites the current state. A guard compared to a counter must also
  check it is nonzero (both start at 0), and a "pending" flag is cleared in
  a `finally` (see `pendingDefault`).
- A column edit that pins must write `fill` explicitly (see `fillOn` in
  `columns.js`). `columns.js` holds the page's pure column logic; its tests
  (`internal/web/jstest/`) run under `go test` as `TestColumnsJS`.
- App favorites belong to the selected app. Read and write them for
  `state.app` only. Under All (`*`) the favorites list shows every app's
  favorites, but writes to app favorites stay refused; global favorites can be
  written under any app. Field settings are every app's and are saved under
  any app, All included.
- Page URLs (`/<app|tests>/<app>[/logs | /<span name>]?…`, D-062) are built
  and read only by `pageurl.js` and `internal/pageurl`, which share
  `internal/pageurl/testdata/cases.json`: add a case there with any change. A
  changed default built-in (`all_spans`, `all_logs`) changes its `defaults`,
  and both modules' defaults, too: a setting at its default is left out of `q`.
- The page's focus is not in `q`: the mode and app are the URL's path, and
  `env` and `branch` are parameters (no `branch` = all, `branch=` = NULL), and
  it is sent with each record request (`focus.js`). A new request that
  selects records must send `focusJSON()`. A URL with no `env` takes the
  app's remembered environment in that mode, else the default; the branch is
  never remembered. The header's group is ordered, mode › app › environment:
  a pick keeps only what still holds below it (`nextFocus` in `envs.js`), and
  the branch is carried if the new place has it.
- The page never picks a branch, and the server's default focus
  (`Store.DefaultFocus`) is the default environment alone.
- A branch pick waits in `focus.js` until `runQuery` applies it, so a new
  request reads `focusJSON()`, never the row. One sent outside
  `runResultsIn` must send nothing while `branchCarried()`.
- The page remembers the place (`loghorn.last`: app, mode, source), each
  app's environment per mode (`loghorn.env.<app>.<app|test>`) and its query
  and open favorite (`loghorn.state.<app>.<app|test>.<source>`, `*` for All),
  each in `sessionStorage` (the tab's, read first) and `localStorage`
  (`lastused.js`); `rememberState` writes them with every `saveURL`. `/`,
  `/app` and `/tests` with no parameter, a mode switch, an app switch and a
  switch between Spans and Logs restore the query, or open the mode's default built-in (`DEFAULT_FAV` in
  `columns.js`); a URL that names an app opens what it says. Unreadable state
  is ignored without a banner. `columns.js` holds the page's pure column and
  favorite logic; its tests in `internal/web/jstest/` run under
  `node --test` from `go test ./internal/web/` (`TestColumnsJS`).
- Tests and demos must not touch the real `~/.config/loghorn`. Point `HOME`
  at a temp dir (`svcconf` puts config under `$HOME/.config/loghorn` when
  `XDG_CONFIG_HOME` is unset).
- A loader's success path calls `clearError` (`runQuery`, `showTraces`,
  `showAggregate`), which wipes a banner another loader just showed. A
  load that must keep its banner runs after the table query (as the Trace
  and Aggregate views do: `runQuery` dispatches to them).
- A browser check of a view with no button yet can call it directly:
  `await import('/static/agg.js')` (or `trace.js`) in Playwright's evaluate
  shares the page's module instance (`showAggregate`, `showTraces`).
- Playwright's evaluate can't drive the field picker (setting a value
  doesn't fire its commit); use `browser_run_code_unsafe` with
  `locator.fill(...)` and then a Tab.
- Headless Chrome never paints a native `<select>` popup. To see its
  options in a screenshot, set `sel.size = n` and capture the listbox.
- A heatmap cell's list narrows with `Query.Cell` (`from <= time < to`,
  `lo <= duration_ms < hi` on the raw number), not with range + filters:
  `Range.To` is inclusive, so a span on a bucket edge would land in two
  cells, and a filter on `duration_ms` is validated against the inferred
  type (an `int` field rejects a float edge). Clip `from` to the result's
  resolved `from`, use the next bucket's start as `to`, and omit `lo` for
  the lowest band (it holds zero and negative durations). Never send `cell`
  on the heatmap request itself: it narrows every view.
- Trace and Aggregate are views (`state.view` `trace`, `aggregate`). A
  link enters one through `openView(view, values, {push, span, focus})`,
  which pushes a history entry, so Back returns to the view and query
  before (a ∑ link replaces the filters with `name = <root name>`). Trace
  shows a fixed row in Filters (`drawViewFilters`) in place of the query's
  filters: `state.trace` (`{ids, op}`), which the page URL's `q` holds
  only while Trace is on show and which survives other views in memory.
  Aggregate's rows are the query's own `state.filters` (`#triples`, Apply,
  `filterRefused`), its GROUP BY a fixed `trace_id` (with a draft
  `trace_id =` row, `syncAggDraft`, while no row names a field). The Trace
  view's span and focus are URL parameters (`traceParts`, `urlSpanFocus` in
  `trace.js`); a focus on a span is its own entry, marked
  `history.state.traceFocus`. There is no view
  stack, breadcrumb or sidebar lock: Back is the browser's.
- Live (`live.js`, `livefeed.js`, `livelist.js`; D-073) is the exception to
  three rules above. Its Search runs in the page as you type and never marks
  Apply. Its loaders drop stale answers by an AbortSignal per lane, checked
  after every `await`, not by a sequence number. Its columns are
  `state.liveColumns`, edited only through `pinEdit`: never write
  `state.columns`, `hide` or `fill` for it.
- Every Live row is `ROW_H` high and is never measured: no wrapping, nothing
  opened inside the list. Check a change to the list with
  `internal/web/demo/livebench.mjs` (headless by default): it takes pictures
  of fast scrolls, because blank rows don't show in the frame times.
- Logs in Samples read downward, from the unset sort (D-075). Whether a query
  does is decided only by `isReading` (`reading.js`), and whether the rows on
  show do only by `readsDown()`: the state may hold an ORDER not applied yet.
  A request for more of those rows starts from the one they were sent with
  (`downQuery`), never from the state.
- Never change the table's class in a way that restyles its cells, or
  alternate measuring and writing, with every row in place: one class on the
  table cost 0.9 s of styles for 1,500 rows and 40 s for 10,000. Measure all,
  then write all (`applyWidths`), and check with
  `internal/web/demo/samplesbench.mjs` (2,500 rows: about 340 ms).
- `document.getSelection()`'s properties force a layout in Chrome: read them
  in a redraw only after `selectionchange` said there is a selection.
- The demo loads spans with `-spans FILE` (one span JSON per line, as
  `loghorn run`'s incoming spool writes them).
- Table and graph groups that tie order by count descending, then by the
  group key's text: a timestamp group sorts by its RFC 3339 string, not by
  time.

## CI and releases

- `test.yml` and `action.yml` test pushes and pull requests, on macOS only for
  pull requests (and manual runs of `action.yml`). `build.yml` tests a commit on
  every release platform and builds its files; `release.yml` (tag `vX.Y.Z`)
  and `nightly.yml` call it and publish. Steps are in `docs/RELEASING.md`.
- `install.sh`, `loghorn-ci/install.sh`, `scripts/homebrew-formula.sh` and the
  Scoop and winget manifests find release files by name. The list is in
  `scripts/release-checksums.sh`, which stops a release that differs from
  it: change a name in all of them.
- `THIRD_PARTY_NOTICES` is generated: after a dependency change, or when code,
  patterns or samples are taken from another project, follow
  `licenses/README.md` and run `scripts/third-party-notices.sh`
  (`notices.yml` fails while the file is stale).
- A workflow that builds or tests loghorn on Linux or macOS first runs
  `scripts/duckdb-without-tpc.sh` into `$GITHUB_ENV`: a plain `go build`
  links DuckDB's TPC extensions, which no release may hold (D-071).
- `loghorn-ci/` is the GitHub action's folder, so `go build ./cmd/loghorn-ci`
  at the root needs `-o` with another path.
- An untracked file in the checkout makes `go build` stamp `+dirty` on the
  version, so the workflows write build output outside it, or after the
  build.

## Go modules

After `go get` of a module with generated protobuf code (e.g.
`go.opentelemetry.io/proto/otlp`), run `go mod tidy`: `go get` alone leaves
go.sum without the entries for its transitive grpc/grpc-gateway imports, and
the build fails on a clean checkout.

To find dead code, run
`golangci-lint run --no-config --default=none -E unused --tests=false ./internal/...`
(it lists unexported functions only tests use), and repeat until it prints
nothing. When deleting code, grep the comments for its names too: comments in
`tosql.go` and `sqlrun.go` once defined SQL behaviour by naming the Go
functions they mirrored.

## Tests that read repository files

CI runs `go test ./...` on a Windows checkout, where git may write CRLF line
ends. A Go test that reads a text file of the repository must turn CRLF into
LF before it compares or parses it.

## Config lookups that walk up the tree

A helper that searches upward for a repo's `.config/loghorn/` must stop at the
git root (`.git` may be a file in a worktree), and outside git must not walk
above its start directory, or it picks up the user-level `~/.config/loghorn`.
Test it with no `.git` and with `HOME` as an ancestor of the start directory
(see `schema.FindConfigDir`).

## DuckDB from tests and tools

loghorn needs cgo (DuckDB), so `CGO_ENABLED=0 go build ./...` fails on every
commit. A no-cgo check can cover only packages that don't import DuckDB.

Unset `AI_AGENT` in the environment of any `duckdb` process loghorn runs:
DuckDB's agent mode changes the `-json` output (see
`internal/query/tosql_duckdb_test.go`). A DuckDB decimal literal such as
`0.95` is a DECIMAL; cast it to DOUBLE wherever the SQL must match Go's
float64 math.

- Write every Parquet archive through `exportParquet`
  (`internal/duckstore/export.go`), never one `COPY (… ORDER BY …)`:
  DuckDB holds about a row group per thread and does not spill a sort of
  whole rows, so a day of wide rows ran out of memory. It sorts by
  `(_time, _id)` in bounded `_time` ranges and sizes row groups from
  `memoryLimit`. Likewise dedup or sort only narrow rows (`_id` and
  hashes, as `compareRows` does), never `_raw` or `attributes`.
- `_ts` (TIMESTAMPTZ, µs) is `_time` as the model's `time` shows it,
  stored so a `time` filter prunes. Every writer of `_time` sets `_ts`
  too: `row()` through `tsMicros` (half away from zero, as DuckDB casts),
  and SQL as `CAST(timezone('UTC', <new _time>) AS TIMESTAMPTZ)` — in an
  `UPDATE`, from the new value, not the column.
  `TestTsMatchesTime` checks it.
- Generated SQL holds the focus as literal column comparisons over the
  model views (`Focus.ModelCond`: `env_key` and the vcs columns, NULL as
  `IS NULL`); `TestFocusCondParity` keeps it equal to `Focus.Bound`.
- Generated SQL re-evaluates an expression at every use: `trim(x,
  schema.Space)` costs about 90 ms per million rows per use, and binding it
  through a one-element list lambda is slower still. Put a cheap test on the
  raw value before trimming (see `durationSQL`).
- The engine's config is locked at the end of `harden()`
  (`lock_configuration`). Tests can't `SET` anything (TimeZone etc.) on
  `e.DB()`, and any new setting must be applied inside `harden()`.
- `Engine.warned` (`warnOnce`/`warnKeyed`) has no lock of its own and is used
  only on the writer under `wmu`. Don't call it from `Store.add` (under
  `s.mu`); use `Engine.Warn` with a once flag on the store side.
- The test hooks `failWrites` and `rejectRow` return one fixed error text for
  every row. Calling `e.write` directly under `e.wmu` gives a test
  deterministic batches.
- `writeRows` tells bad data from a failing part by writing elsewhere: a
  record the file refuses and memory takes moves the session to memory; one
  memory refuses too is bad data, unless `probe` (an empty record, rolled
  back) fails in memory and the file, which gives up on the batch. Never
  judge by error text: a bad row makes its whole batch fail with that row's
  error, and several bad rows may share one. A skipped record is lost.
- `_instances` (one row per instance, pid session, launch and per-day group)
  is upserted in `writeTx`, in the batch's transaction. The pid-session
  cache in `indexer` is writer state under `wmu`, and changes only after
  `COMMIT` (`assign` → `commit`).
- Never publish or delete Parquet archive files by hand: every change goes
  through `commit` (`internal/duckstore/commit.go`: journal, view swap,
  recovery at open). A file of a finished commit can later be replaced or
  evicted, so nothing may infer a commit's completeness from which of its
  files exist. A file put back by hand (or left by a lost journal) whose
  rows a later commit holds is superseded (`markSuperseded`, from names
  alone): never read, warned about at open, deleted by expiry or first by
  the cap. Import files (`.i<gen>`, `importArchiveName`) of one day coexist:
  none supersedes another, and only `archiveDay` (one day, every tag) or a
  merge (a run of days, one tag, `mergeGroups`) replaces them. The
  cap spares today's files; any other file put in by hand is read as current. A merge must
  consume every current file of its tag its range overlaps (`mergeGroups`),
  or the names stop telling which files it replaced. Archives are tagged
  (`.app.`: `_test` false, `.test.`: true; `archiveName`), and `commit`
  refuses an untagged name; untagged (mixed) files come only from earlier
  versions and are superseded once a higher-gen tagged file contains their
  range (rule 4). A current mixed file blocks its week's merges.
- Stored rows are deleted one by one only by `Engine.RemoveReplaced`
  (`remove.go`, `import -replace`), after their newer copy is stored. It
  rewrites whole archive groups through `commit`, the groups
  `markSuperseded` expects, and subtracts the rows from `_fields` and
  `_instances`: a new tally or index column must be handled there too.
- Imports never go through the writer (D-059). `store.ImportRequest`
  numbers its records from id blocks (`Store.TakeIDs`) and writes them to
  the import sink (`ImportSink`, `importsink.go`), whose scratch parts are
  `duckdb-import/import-<n>.duckdb` on a connection of their own.
  `publishImport` (`importpublish.go`) is the only writer of `.i<gen>`
  files: export, journal, rename, side tables once under the
  `import-applied:<gen>` marker, then the scratch file and marker go;
  recovery at open finishes or re-attaches what a crash left. Scratch
  parts carry no version of their own (`CheckVersions` never sees
  `duckdb-import/`): the DuckDB file beside them stands for them, so a part
  of an older schema is refused with its store. Lock order:
  sink mutex → `impMu` → `wmu` → `schemaMu` (`e.mu` a leaf); never take
  the sink mutex under `wmu` or `schemaMu`.
- Each mode reads its own view: `all_app_records` / `all_test_records`
  (`recordsView(tests)`, `RecordsView` from package store) over the hot
  tables and that tag's archives (`archiveSelects(tag)`), with mixed files
  filtered by `_test` (app side `_test IS NOT TRUE`, so a NULL row stays
  visible). `all_records` is their union, for store-wide work only. A new
  record query goes through `Engine.Relation(source, app, tests, …)`, or it
  reads both modes. The cap evicts superseded files, then test files, then
  app and mixed ones, oldest first, keeping the newest of each class
  (`capVictim`).
- A Parquet fixture of wide rows needs a small `ROW_GROUP_SIZE` (about
  1024 rows of 3 KB, as `exportParquet` writes under a low memory limit),
  or a test engine with a 256 MB limit runs out of memory reading it.
- To store an untimed record in a store test, give it a time
  `TimeFits` rejects (year 1600): a zero `Record.Time` is filled in from
  the next timed record, so it never reaches `_time` as NULL.
- DuckDB refuses a whole row, and the record is lost with one warning, when a
  field that is a column isn't valid UTF-8 or the fields can't be marshalled
  as JSON (`±Inf`, `map[any]any`); protobuf likewise refuses a whole batch.
  `Normalize` alone doesn't show it: test an odd line in
  `TestOddLinesAreStored` (`internal/store/lossless_test.go`).
- A record added straight to an engine in a test needs
  `Seq = DayNumber(day)<<32 + n`: the archive reads the arrival day from
  `_id`'s high 32 bits, so a small `Seq` is day 0 and expires at once.
- Open drops and rebuilds any `_instances` table without `env_key`. A test
  of an older index layout must create that table with the old DDL, not
  `ALTER TABLE … DROP COLUMN` a current one.
- A top-N (`ORDER BY … LIMIT n`) over the records sorts every matched
  row's `_raw` and `attributes` along, and pruning sees no bound: 0.5 s
  for 100 of 5.7M test spans. Read the first n in two steps, the nth
  `_time` over `_time` alone, then `_time >=` it, which skips the
  archives (`timeBound` in `internal/query/sqlrun.go`). A test of it must
  not wrap the query in `count(*)`: that drops the wide columns, and it
  looks fast.
- A log's level is `severity_text` (as the source wrote it) and
  `severity_number` (OpenTelemetry's 1 to 24); a span has neither (D-078).
  `adapter.LevelOf` and `textformat` read it, `internal/severity` is the one
  table of names, and `reservedLevel` keeps other values off both names. An
  error is `severity_number >= severity.Error` on logs and `status = 'error'`
  on spans: never test the text, and never give a record a level its source
  didn't. The one exception: Go's failure lines in a failed GitHub job get
  the number 17 and no text (`ghjob.GoFailure`).
- The `status` column is a span's status, stored so that the error test reads
  no `attributes`; a value that isn't a string reads as NULL. On logs it is
  NULL: a log's own `status` (an HTTP status, say) is read from JSON.
- `loghorn.columns` (`columnsView`) marks a column `fast` when `storedRead`
  or `isLogID` reads it from a stored column; the help and the out-of-memory
  hint send callers there, so never hand-write that list elsewhere.
- `log.record.original` (the page's "raw") is computed (`schema.OriginalSQL`),
  not stored for it (D-077). `Store.Schema` has it only when logs carry the
  field themselves, with an inferred type; the web server's `effective`
  always adds it to the log schema, as a string.
- The SQL model's `logs.trace_id` and `logs.span_id` are the stored,
  normalized columns (`isLogID` in `model.go`); a log's own field of that name
  is read through `fieldSQL` in `tosql.go` (`logIDs`; keep the two lists
  equal). If a model column stops matching the page's field of that name,
  change `ToSQL` and `WhereSQL` too, and keep samples reading `FROM logs`
  itself, or `FindTopN` silently stops splitting them.
- `relation` reads a field from its own column where the writer (`row`)
  fills it with exactly what the JSON read gives (`storedRead`); a
  `TestStoredReadParity` case must cover any new one, and a writer change
  to such a column must keep it equal. A JSON fallback for NULL rows goes in
  its own `CASE WHEN c IS NULL THEN json_extract(…) END`, never in the shared
  `json_extract(attributes, [...])` list: that one sits below every filter
  and parses each row's attributes (a trace lookup stayed at 7 s).
- A full-table scan over `attributes` (a check, a removal) must
  walk bounded `_id` ranges, or the 256 MB low-memory tests run out of
  memory.

## GitHub imports (`internal/ghjob`, `internal/ghtrace`, `cmd_import_gh.go`)

- `ghtrace` writes span lines in the OTLP receiver's format by hand (its
  `span` struct mirrors `internal/otlp` `spanLine`). A key added to or renamed
  in `spanLine` must be mirrored there, or GitHub traces and OTLP traces
  disagree in the Spans views. `accept_test.go` feeds every line through
  `record.NormalizeSpan`.
- Both packages' non-test code uses only the standard library. Keep it that
  way. (`ghtrace/accept_test.go` imports `internal/record`.)
- Job and step names and log lines are written by whoever edits the workflow,
  on a public repository anyone opening a pull request: strip control
  characters, escape sequences and bidi marks before they reach the terminal
  or the view (`ghjob.CleanText`, `ghjob.CleanLog` for whole logs; D-041).
- Read logs with `ghjob.EachLine`, not a `bufio.Scanner`: a scanner stops at
  its buffer size and drops the rest of the log without an error.
- Match Go's failure lines (`ghjob.GoFailure`) on the raw line, before
  `CleanText`: the tab after `FAIL` is what sets Go's package line apart from
  Jest's `FAIL src/app.test.js` (D-040).
- A run's logs are fetched one job at a time (`ghLog.take`); a job whose log
  already failed is not fetched again. A trace keeps only each log's
  error and warning lines (`ghtrace.ReadLog`, called as each is fetched);
  the raw logs it reads ahead for `-gh-all-jobs` are kept up to
  `maxHeldLogBytes`. Keep a new path to the logs to that shape, or a large
  run sits in memory whole.
- Every job-log download of a run goes through `fetchJobLogOrStop` (directly,
  or through `fetchJobLog`, which warns on a failure) with the import's
  `ghBudget`, so `-gh-max-mb` counts it; a new path that calls
  `ghjob.FetchLog` directly escapes the limit.
- An artifact's only trusted ID is the resource key `otel.resource.gh.artifact_id`
  (`duckstore.ArtifactResourceKey`), which the importer `Set`s over the file's.
  Clean every value taken from GitHub (`ghjob.CleanText`) before `Set`.
- Artifacts are sent before job logs: only the keys of an artifact serve
  confirmed stored may drop a job-log line (`dupKeys`, D-065).
- Every artifact download is charged to the import's `ghBudget`
  (`addArtifact`), so `-gh-max-mb` counts it.
- A row can hold both a job's and an artifact's keys, so a query for one must
  exclude the other.
- An import record is in the mode of the command, not of its records. To learn
  what a mode holds, use `readCaptures` with `addSelfMarked` or `addAllTests`,
  never one mode's import records (D-068).
- A stored job is known by its span (`StoredSpansSQL`), and a job's log can
  forge one, so a span with a `loghorn.run.id` doesn't count (`HoldsRunSQL`):
  serve gives every log line one. Never put it on the spans `ghtrace` makes,
  or every import stores its jobs again.
- Lines are untrusted: whatever `internal/record` writes per member or per
  collision must stay linear in the line (`prefixBudget`, `freeNested`,
  `shallow`; D-070). Test a change there with a wide object under a long name
  and with many spellings of one path (`prefix_test.go`).
