# `loghorn import` Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use agent-orchestration:orchestrating-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace `loghorn open` with `loghorn import`, which stores a finished log or GitHub Actions jobs in the running serve (with job dedup and `-gh-since` windows), or with `-temp` loads them into an in-memory store on a private socket that every client can read (issue #35).

**Architecture:** A stored import streams NDJSON (a header, then framed lines and span lines) to a new socket-only `POST /api/import` on serve, which records through a `Wait` recorder and answers after `Store.Flush`. GitHub jobs are deduplicated by their job span's ID, checked through `/api/sql` before any log download. `-temp` keeps open's in-memory `startView` store, adds a unix socket after the load, and either runs a command with `LOGHORN_SOCKET` set or serves until stopped. GitHub records are test data through a widened duckstore test-mark rule (`gh.job_id`, `gh.run_attempt`, `loghorn.test`).

**Tech Stack:** Go, DuckDB (cgo), net/http over unix sockets, the gh CLI (stubbed in tests).

**Spec:** `docs/superpowers/specs/2026-12-16-import-command-design.md` — every task's implementer reads the sections its task names. Wording of messages, help and usage errors is copied from the spec verbatim.

## Global Constraints

- loghorn is public: never write the private app's name or anything identifying it (`git grep -n -i -e auction -e taa- -e anvil-pulse` must print nothing new).
- Tests never reach a real serve or data folder: set `LOGHORN_SOCKET` (socket dirs from `os.MkdirTemp("/tmp", …)`), `LOGHORN_DATA_DIR`, and `HOME` to a temp dir. Binary tests that start serve append `noAgent` (`loghornCmd`, `newServeEnv`). gh is the `withStubGH` stub; never the real gh.
- `internal/ghjob` and `internal/ghtrace` non-test code imports only the standard library (and each other).
- Input that must not be lost goes through `Store.AddWait` / `recorder.Options{Wait: true}`; never `Store.Add` for a stored import.
- `os.Exit` skips defers: in `-temp`, the socket is created only after the last step that can `os.Exit` (the load). Cleanup is one function called from every exit path.
- A web `http.Server` (and the temp socket's) is stopped with `Close`, never `Shutdown`.
- Workflow-written text (job names, log lines) is cleaned (`ghjob.CleanText`, `CleanLog`) before it reaches the terminal or the store; logs are read with `ghjob.EachLine`.
- stdout rules (User): `-temp -serve` prints exactly one line on stdout, the socket path; `-temp … -- cmd` and stored imports print nothing on stdout. All of import's own messages go to stderr, prefixed `loghorn: `.
- `topHelp` and README.md between `<!-- loghorn help -->` markers stay equal; help text follows the `cli-design` skill (`.claude/skills/cli-design/SKILL.md`) and the `loghorn docs` shape.
- In-place edits on macOS: `perl -pi -e`, not `sed -i`. In a worktree session: no heredocs in Bash, one plain git command per call.
- Commit messages end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. **Dedup visibility:** a stored GitHub import run twice in a row must store nothing the second time — the server's 200 must follow `Store.Flush`, and the dedup SQL must read `_test` spans (`tests: true`). Owned by Tasks 5 and 10 (`TestImportAnswersAfterCommit`, `TestImportGHRunTwiceStoresNothingNew`).
2. **Temp socket left behind:** every way out of `-temp` (command exit, SIGTERM to import, `/api/stop`, a failed load) leaves no `/tmp/loghorn-*.sock`. Owned by Tasks 7 and 8 (`TestImportTempSocketRemoved*`, `TestImportTempFailedLoadLeavesNothing`).
3. **Lost records under back-pressure:** a stored import larger than the writer queue loses nothing (`SetMaxQueue(1)` test in Task 5; client `Line` blocks in Task 6).
4. **The `--` split:** flags after `--` belong to the command (`import -temp f -- loghorn query -tests x`), and a file named like a flag before `--` still parses. Owned by Task 7 (`TestImportSplitDashDash`).
5. **App-mode emptiness surprise:** a GitHub import queried without `-tests` finds nothing; the load/summary line must say "as test data (add -tests to query them)". Owned by Tasks 7 and 10 (asserting the exact line).

---

### Task 1: GitHub records are test data; job span IDs independent of the attempt

Spec sections: "App and mode" (Mode bullet), "What a stored GitHub import stores" (span IDs, `JobSpans`, `RootSpan`).

**Review: full** (the test-mark rule feeds `_test` and the v5 migration's `markSQL`).

**Files:**
- Modify: `internal/duckstore/instances.go` (`isTestRecord`), `internal/duckstore/tables.go` (`testKeysSQL`)
- Modify: `internal/duckstore/migrate_v5_test.go` (`markCases`)
- Modify: `internal/ghtrace/ghtrace.go`, `internal/ghtrace/ghtrace_test.go`
- Modify: `help_topics.go` (`testsHelp` "What makes a test" paragraph)

**Interfaces:**
- Produces (duckstore): a record or resource key exactly `gh.job_id`, `gh.run_attempt` or `loghorn.test` (also as `otel.resource.<k>`) marks a test, whatever its value; `cicd.pipeline.run.id` alone does not. Go and SQL forms agree.
- Produces (ghtrace):
  - `Options.Service string` — when set, the spans' `service.name` (replacing the repository there); repository keeps its role in IDs.
  - `func JobSpanID(repo string, jobID int64) string` = `hexID("github-actions/<repo>/job/<id>", 8)`; step span IDs from `…/job/<id>/step/<n>`.
  - `func JobSpans(jobs []ghjob.Job, j ghjob.Job, log *Log, o Options) [][]byte` — steps first, the job span last, under the run's root (trace ID and root ID from the listed attempt as today); `log` nil = no events. A job with no `started_at` or `skipped` gives nil.
  - `func RootSpan(jobs []ghjob.Job, o Options) (line []byte, ok bool)` — ok false while any job's conclusion is "" (unfinished).
  - `func RootSpanID(jobs []ghjob.Job, o Options) string` — the root's span ID, for dedup.
  - `func RunRepo(jobs []ghjob.Job, o Options) string` — the repo used in IDs (jobs' URL first, then `o.Repo`).
  - `Spans` keeps its signature and output order (root first, then each job span followed by its steps) and is built from the same helpers.
  - Step spans gain attribute `gh.job_id` (string).

- [ ] **Step 1: Failing tests.** In `migrate_v5_test.go` add `markCases` entries: `gh.job_id` record key → test; `otel.resource.gh.run_attempt` → test; `loghorn.test` = "false" → test (presence marks); `cicd.pipeline.run.id` alone → not test. The existing Go/SQL parity test then covers both forms. In `ghtrace_test.go` add `TestJobSpanIDSameAcrossAttempts` (one job listed with `run_attempt` 1 and with 2: same job span ID and step IDs; trace ID and root ID differ), `TestStepSpansCarryJobID`, `TestServiceOverridesRepo` (`Options{Repo:"o/r", Service:"r"}` → every span's `service.name` is `r`, IDs equal those with Service ""), `TestJobSpansMatchSpans` (concatenating `RootSpan` + each `JobSpans` reordered equals `Spans` as a set of lines), `TestRootSpanUnfinished` (a job with conclusion "" → ok false).
- [ ] **Step 2:** `go test ./internal/duckstore -run 'Mark|V5' ./internal/ghtrace` — FAIL.
- [ ] **Step 3: Implement.** duckstore: a `testMarkKeys = []string{"gh.job_id", "gh.run_attempt", "loghorn.test"}` checked exactly (and with the `otel.resource.` prefix) in `isTestRecord`; `testKeysSQL` gains `OR k IN ('gh.job_id','otel.resource.gh.job_id', …)` in the same lambda. Update both doc comments. ghtrace: refactor `Spans` into per-job and root helpers, change the job key to `"github-actions/" + repo + "/job/" + id`, add `gh.job_id` to step attrs, apply `Service`. Update the package doc ("IDs are derived from…"). `testsHelp`: name `gh.job_id`, `gh.run_attempt`, `loghorn.test` and `loghorn import -tests` in "What makes a test" (keep the help's shape; `TestQueryUsageExamplesRun` and the docs tests must stay green).
- [ ] **Step 4:** `go test ./internal/duckstore ./internal/ghtrace . -run 'Mark|V5|Help|Docs|Readme'` and `go test ./internal/ghtrace` — PASS.
- [ ] **Step 5: Commit** `duckstore, ghtrace: GitHub records mark tests; job span IDs keyed by job`.

### Task 2: One tagging rule for JSON records, GitHub prefix included

Spec sections: "Stored: transport" (the `tagRecord` bullets), "App and mode" (GitHub log lines).

**Files:**
- Move: `internal/serve/tag.go` → `internal/ingest/tag.go` (and its tests, if `internal/serve/tag_test.go` exists, → `internal/ingest/tag_test.go`)
- Modify: `internal/serve/router.go`, `internal/serve/adopt.go` (call `ingest.TagRecord`)
- Modify: `internal/ghjob/entries.go`, `internal/ghjob/entries_test.go`

**Interfaces:**
- Produces: `func ingest.TagRecord(rec []byte, service, runID string, attrs map[string]string) []byte` — today's `tagRecord`, plus: when `adapter.StripActionsPrefix(rec)` finds a prefix and the rest is a JSON object, the rest is tagged and the prefix put back in front.
- Produces: `ghjob.EntryOptions.Attrs map[string]string` — written into every emitted line: as fields of a rewritten plain line (sorted keys, after the existing fields), and into a JSON line's object (after `cleanJSON`), prefix kept in front. A key the line already has top-level, as `otel.resource.<k>`, or under `otel.resource` keeps its value. `Job`/`JobID` stay and win over `Attrs` for `gh.job`/`gh.job_id` if both given.

- [ ] **Step 1: Failing tests.** `TestTagRecordActionsPrefix` (ingest): `2026-11-17T17:00:30.0000000Z {"msg":"x"}` with attrs `{"gh.job":"t"}` and runID `R` → same prefix, then a JSON object holding `msg`, `gh.job`, `loghorn.run.id`; a prefixed non-JSON line is unchanged. `TestLogEntriesAttrs` (ghjob): with `Attrs{"cicd.pipeline.run.id":"900","gh.job_id":"12","vcs.ref.head.name":"main"}`, a plain line's JSON has all three; a prefixed JSON line `… {"msg":"m","gh.job_id":"own"}` keeps the prefix, keeps `"own"`, gains the other two; a line under `otel.resource` with `vcs.ref.head.name` keeps its own.
- [ ] **Step 2:** `go test ./internal/ingest ./internal/ghjob` — FAIL.
- [ ] **Step 3: Implement** the move (`git mv`), export, prefix handling; ghjob tagging stays stdlib-only (its own small merge over `map[string]json.RawMessage`, not `ingest`).
- [ ] **Step 4:** `go test ./internal/ingest ./internal/ghjob ./internal/serve` — PASS.
- [ ] **Step 5: Commit** `ingest: TagRecord tags JSON behind GitHub's prefix; ghjob tags log lines with Attrs`.

### Task 3: List a window of runs; recognise rate limits; absolute times

Spec sections: "`-gh-since` listing", "Requests and rate limits", CLI ("`TIME` is read with…").

**Files:**
- Create: `internal/ghjob/runs.go`, `internal/ghjob/runs_test.go`
- Modify: `internal/ghjob/ghjob.go` (`api` error → `ErrRateLimited`)
- Modify: `internal/query/query.go` (export `ParseTime`; keep callers compiling)

**Interfaces:**
- Produces:
  ```go
  type RunFilter struct {
      Repo, Host string // "" = gh's current repository
      Since      time.Time
      Workflow   string // name, file (*.yml/*.yaml) or numeric ID; "" = all
      Branch     string
  }
  type Run struct {
      ID         int64  `json:"id"`
      Name       string `json:"name"`
      HeadBranch string `json:"head_branch"`
      HeadSHA    string `json:"head_sha"`
      Status     string `json:"status"`
      Conclusion string `json:"conclusion"`
      CreatedAt  string `json:"created_at"`
      Attempt    int64  `json:"run_attempt"`
  }
  var ErrRunListCut error  // "the window holds more than 1000 runs"
  var ErrRateLimited error // gh's error carries HTTP 403 or 429 and "rate limit"
  func Runs(f RunFilter) ([]Run, error) // newest first; deduped by ID; text fields CleanText'd
  func (f RunFilter) RunRef(id int64) RunRef
  ```
  Endpoints and query exactly as the spec: `repos/<repo>/actions/runs` or `…/actions/workflows/<W>/runs` (W an ID or `*.yml`/`*.yaml`); a name resolved via `…/actions/workflows?per_page=100` (case-insensitive `name`; no match → error listing the names); `?created=>=<RFC3339 UTC>&status=completed&per_page=100&page=N[&branch=B]`. Pages until `total_count`; past 10 pages (1,000 runs) return what is in with `ErrRunListCut`.
  Every `api` failure whose text matches the rate-limit rule wraps `ErrRateLimited` (`errors.Is`).
- Produces: `func query.ParseTime(v string) (time.Time, error)` (the old `parseTime`).

- [ ] **Step 1: Failing tests** in `runs_test.go` using a stub `gh` script on PATH (same shape as `withStubGH`, local to the package's test): `TestRunsPathsAndQuery` (workflow `ci.yml`, branch `main`: the recorded call is `repos/o/r/actions/workflows/ci.yml/runs?created=>=2026-12-17T10:00:00Z&status=completed&per_page=100&page=1&branch=main`), `TestRunsWorkflowByName` (resolves `CI` via the workflows list to its ID; unknown name → error naming the available ones), `TestRunsCut` (`total_count` 1500 with full pages → 1000 runs and `ErrRunListCut`), `TestRateLimited` (stub exits 1 with `gh: API rate limit exceeded (HTTP 403)` → `errors.Is(err, ErrRateLimited)`).
- [ ] **Step 2:** `go test ./internal/ghjob -run 'Runs|RateLimited'` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** `go test ./internal/ghjob ./internal/query` — PASS.
- [ ] **Step 5: Commit** `ghjob: list a window of runs; ErrRateLimited`.

### Task 4: Sessions know a temporary store; status, run and focus treat it so

Spec sections: "`/api/session`", "What clients see" (status, run), "`/api/focus/locate`".

**Files:**
- Modify: `internal/web/server.go` (`Options.Temp`, `sessionJSON.Temp`), `internal/web/focus.go`
- Modify: `internal/sock/sock.go` (`Session.Temp`, `Session.Source`)
- Modify: `cmd_status.go`, `cmd_run.go`, `cmd_ui.go` (the "nothing from this checkout yet" note)
- Test: `internal/web/focus_test.go` (or the file holding focusLocate tests), `cmd_status_test.go`, `cmd_run_test.go`

**Interfaces:**
- Produces: `web.Options.Temp bool`; `/api/session` JSON `"temp":true` (omitempty); `sock.Session.Temp bool \`json:"temp,omitempty"\``, `sock.Session.Source string \`json:"source,omitempty"\``.
- Produces: with `Temp`, `/api/focus/locate`'s step `none` answers `query.WorktreeFocus(app, env, nil, nil)` (app and env only); serve unchanged.
- Produces: `status` on a Temp session prints `serve: a temporary store of 'loghorn import -temp' (pid N, since T); nothing is stored` then `source:`, `socket:`, `web:` lines, nothing else (no data, storage, incoming, OTel export lines), exit 0.
- Produces: `run` on a Temp session exits 1 before launching anything with `loghorn: the socket <path> is a temporary 'loghorn import -temp' store, which takes no records; unset LOGHORN_SOCKET to record to serve`.
- `ui` with a Temp session whose locate fell to `none`: note `this checkout isn't in the import; opening <app>`.

- [ ] **Step 1: Failing tests.** web handler test `TestFocusLocateTempDropsWorktree` (Temp handler: step none → focus has app and env, no repo/branch; non-Temp keeps the checkout's; matching https repo+branch → step `repo+branch` on both) via `httptest.NewServer`. `TestStatusTempSession` and `TestRunRefusesTempSession`: start a `web.New(web.Options{Temp:true, Socket:p, Source:"capture.json", Store: store.NewWithInput(...)})` on a `sock.Listen` socket under `os.MkdirTemp("/tmp", …)`, set `LOGHORN_SOCKET`, run the command in-process (`runLoghorn`/the existing helpers) and assert the exact lines; for run, `-- touch <file>` and assert the file was not created.
- [ ] **Step 2:** run them — FAIL.
- [ ] **Step 3: Implement.** Find where `run` probes (`cmd_run.go` ~line 113) and refuse right after a successful probe with `sess.Temp`, before `startOneShot` or any launch.
- [ ] **Step 4:** `go test ./internal/web ./internal/sock . -run 'Temp|Status|Focus|Locate'` — PASS.
- [ ] **Step 5: Commit** `web, sock: a session can be a temporary store; status and run know it`.

### Task 5: serve's socket takes `POST /api/import`

Spec section: "Stored: transport" (endpoint, body, handler bullets, 503).

**Review: full** (concurrency/back-pressure, data must not be lost).

**Files:**
- Create: `internal/serve/import.go`, `internal/serve/import_test.go`
- Modify: `internal/serve/serve.go` (`socketHandler` mounts it; keep the memory reason: `memoryWhy string` set beside `s.memory`)
- Modify: `internal/sock/sock.go` (contract types)
- Modify: `internal/store/store.go` (`SetMaxQueue`, `Synced`)

**Interfaces:**
- Produces (sock):
  ```go
  const ImportPath = "/api/import"
  type ImportHeader struct {
      App   string            `json:"app"`
      RunID string            `json:"run_id"`
      Input json.RawMessage   `json:"input,omitempty"` // config.Input as JSON
      Attrs map[string]string `json:"attrs,omitempty"`
  }
  type ImportResult struct{ Records, Spans, Skipped int } // JSON records, spans, skipped
  ```
  Body: `application/x-ndjson`, line 1 the header, then `{"line":"…"}` or `{"span":{…}}` per line.
- Produces (store): `func (s *Store) SetMaxQueue(n int)` (passes to the engine; "for tests and tuning"), `func (s *Store) Synced() bool` (engine `Sync(0)`).
- Handler: input decoded over serve's own `Config.Input` as `router.recorderFor` does; `recorder.New(recorder.Options{Store: s.st, Input: in, Live: true, App: h.App, RunID: h.RunID, Attrs: h.Attrs, Wait: true})`; each line → `rec.Line(ingest.TagRecord(line, "", h.RunID, h.Attrs))`; each span → `record.NormalizeSpan` then `s.st.AddWait`; at the end `s.st.Flush()`, then `200` with the result. Memory-fallback serve: `503` body `serve's store is in memory only (<why>); not importing, as the records would be lost when it stops`. Socket-only: the web port has no such route.

- [ ] **Step 1: Failing tests** (`import_test.go`, against a serve started as the package's existing tests start one): `TestImportStoresLinesWithHeader` (app `capture`, a JSON line with its own `service.name` keeps it, a plain line takes `capture` and carries the run id and an attr), `TestImportSpans`, `TestImportNotOnWebPort` (POST to the web port → 403 or 404), `TestImportUnderTinyQueue` (`SetMaxQueue(1)`, 2,000 lines → all stored), `TestImportAnswersAfterCommit` (`Synced()` true right after the 200), `TestImportTestsAttr` (header attr `loghorn.test` → JSON and plain lines `_test` true; JSON line has the key in `_raw`), `TestImportMemoryServe503`.
- [ ] **Step 2:** `go test ./internal/serve -run Import` — FAIL.
- [ ] **Step 3: Implement.** Count `Skipped` for lines whose `rec.Line` result is not a parsed record nor JSON (follow the recorder's return), and malformed body lines. Read the body with a `bufio.Reader` line loop (no Scanner limit).
- [ ] **Step 4:** `go test ./internal/serve ./internal/store` — PASS.
- [ ] **Step 5: Commit** `serve: socket-only POST /api/import, stored through AddWait`.

### Task 6: The import client stream

Spec section: "Stored: transport" (client paragraph).

**Files:**
- Create: `internal/shipper/importer.go`, `internal/shipper/importer_test.go`

**Interfaces:**
- Consumes: `sock.ImportPath`, `sock.ImportHeader`, `sock.ImportResult` (Task 5).
- Produces:
  ```go
  func Import(sockPath string, h sock.ImportHeader) (*Stream, error) // starts the request
  func (s *Stream) Line(rec []byte) error  // blocks while serve isn't reading
  func (s *Stream) Span(line []byte) error
  func (s *Stream) Close() (sock.ImportResult, error) // ends the body, waits for the answer
  ```
  Writes through an `io.Pipe` into a POST on `sock.ClientWait(path, 0)` (no response timeout). A non-200 answer is an error carrying the body text (trimmed, at most 512 bytes). A broken connection makes the next `Line`/`Span` (or `Close`) return the error.

- [ ] **Step 1: Failing tests** against an `httptest` server on a unix listener under `os.MkdirTemp("/tmp", …)`: `TestImportStreamsHeaderThenLines` (the server sees the header line then `{"line":"a"}`, `{"span":{…}}`), `TestImportBlocksUntilRead` (server sleeps before reading; `Line` of a 1 MB line doesn't error), `TestImportServerError` (503 with text → `Close` error contains the text), `TestImportBrokenConnection` (server closes mid-body → a later `Line` or `Close` errors).
- [ ] **Step 2:** `go test ./internal/shipper -run Import` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** `go test ./internal/shipper` — PASS.
- [ ] **Step 5: Commit** `shipper: Import streams a finished log to serve's socket`.

### Task 7: `loghorn import` replaces `open`; `-temp -- <cmd>`

Spec sections: CLI (all of it), "Data flow", "Temporary store" (Loading, Test mode, Order, Socket, Handler, Cleanup), "`-- <command>`", "Removing `open`".

**Review: full.** **Model: opus** (signals, cleanup ordering, a large move).

**Files:**
- `git mv cmd_open.go cmd_import.go`, `git mv cmd_open_gh.go cmd_import_gh.go`, `git mv cmd_open_test.go cmd_import_test.go`
- Create: `cmd_import_temp.go`, `cmd_import_temp_test.go`
- Modify: `helpers.go` (`webServer`, `startView`), `dispatch.go`, `dispatch_test.go`, `help_topics.go` (`helpOrder`), `cmd_run.go` (`runUsage` sentence), `main.go` (package comment), `README.md` (help block), `gh_test.go`, `e2e_test.go`, `cli_query_e2e_test.go`
- Delete: `internal/ghjob/marks.go`, `internal/ghjob/marks_test.go`; `wrap.Options.Important` and its check in `output.emit` (`internal/wrap/wrap.go`) and its test; `printFailures` and `TestPrintFailures`

**Interfaces:**
- Consumes: Task 1 (`ghtrace.Options.Service`), Task 2 (`EntryOptions.Attrs`, `ingest.TagRecord`), Task 4 (`web.Options.Temp`).
- Produces (package main, used by Tasks 8–11):
  ```go
  type importSrc struct{ kind, value string } // kind: "file", "stdin", "gh-job", "gh-run", "gh-since"
  func importSource(pos, ghJob, ghRun string, since bool) (importSrc, error)
  func splitDashDash(args []string) (flags, command []string, dash bool) // at the first literal "--"
  func defaultApp(src importSrc, repo string) string // -app absent: repo's name part / file base without last ext / "default"
  type importOpts struct {
      src importSrc; app string; tests, temp, serve bool; command []string
      webPort int; gh ghRunOpts; since time.Time; workflow, branch string
  }
  type ghRunOpts struct{ allJobs, trace bool; budget *ghBudget } // budget made once in cmdImport
  type tempStore struct{ ws *webServer; sockPath string; sockSrv *http.Server /* … */ }
  func tempSocketPath() (string, error) // /tmp/loghorn-<10 digits>.sock (os.TempDir() on Windows); draws again while the path exists, up to 10 times
  func (t *tempStore) listen() error   // after the load: sock.Listen, serve mux{POST sock.StopPath, "/": handler}
  func (t *tempStore) cleanup()        // close socket server, web server, store; os.Remove(sockPath)
  func runTempCommand(t *tempStore, argv []string, env cliEnv) int
  func loadLine(n records, spans int, from string, app string, tests bool) string // the spec's "loaded …" line
  ```
  The socket path is drawn before the load (so `web.Options.Socket` is right) and bound after it; a bind failure exits 1 with the error. `startView` gains a `socket string` and `temp bool` (passes `Socket`, `Version: version()`, `Temp`), keeps exiting on a taken port before the load.
- Flags (help strings per cli-design; names from the spec's table): `-temp`, `-serve`, `-app`, `-tests`, `-web-port`, `-gh-job`, `-gh-run`, `-gh-all-jobs`, `-gh-trace`, `-gh-max-mb`, `-gh-since`, `-gh-workflow`, `-gh-branch`. `importUsage` is the spec's CLI block verbatim.
- In this task the stored path (no `-temp`) is wired only as far as: `-gh-since`/stored modes return the usage checks; a stored import prints `loghorn: import without -temp is not built yet` and exits 1 (replaced in Task 9). `-temp -serve` likewise returns `not built yet` (Task 8). Every usage error in the spec's list is implemented here, exact wording.
- `-temp` loading: `tempLog` (from `openLog`) and `tempGHRun` (from `openGHRun`) without `-filter`/`-view`; `ghLogData(data, l)` always `ghjob.LogEntries` with `Attrs` = `cicd.pipeline.run.id`, `gh.job`, `gh.job_id`, `vcs.repository.url.full` (`https://github.com/<repo>`), `vcs.ref.head.name`, `vcs.ref.head.revision` (head SHA when the job listing gives it — else omitted); single jobs too. Store fallback app and `ghtrace.Options.Service` = the import's app. `-tests` on a file: frame through a Sink-only recorder and hand each line to the store's recorder after `ingest.TagRecord(line, "", "", {"loghorn.test":"true"})`, with the store's recorder `Attrs` the same map.
- `-- <cmd>`: `exec.Cmd` with import's stdin/stdout/stderr, env with `LOGHORN_SOCKET=<path>` replacing any; same process group; `signal.Notify` SIGINT/SIGQUIT (ignored by import, the terminal delivers them), SIGTERM/SIGHUP forwarded; exit = child's status, 128+N if signalled, 127 not found, 1 can't start. `/api/stop` answers 409 `this store belongs to 'loghorn import -temp -- <cmd>' and ends with that command`.
- dispatch: `commands()` drops `open`, adds `import`; `migrations` messages and `pipeHint` exactly as the spec's "Removing `open`"; `topHelp` Capture line `import <log>     store a finished log: a file, or GitHub Actions runs or jobs`; README block synced.

- [ ] **Step 1: Failing tests.** `cmd_import_test.go`: `TestImportSource` (table: every combination incl. `-gh-since` + repo URL ok, + file refused, + `-gh-run` refused, with the spec's message), `TestImportSplitDashDash` (`-temp f -- loghorn query -tests x` → flags `[-temp f]`, command `[loghorn query -tests x]`; no `--` → dash false), `TestImportUsageErrors` (table over every usage error in the spec's list: args → exact message, exit 2), `TestImportFilterViewUnknown`, `TestDefaultApp` (`capture.json`→`capture`, `loghorn-2026-11-20.log`→`loghorn-2026-11-20`, stdin→`default`, repo `o/loghorn`→`loghorn`; `-app` wins), `TestGHMaxMBUsage` (reworded: needs `-gh-all-jobs, -gh-trace or -gh-since`; past max). `cmd_import_temp_test.go` (binary tests via `loghornCmd`; `LOGHORN_SOCKET` names a path where nothing listens): `TestImportTempQuery` (stdout is exactly `query -sql 'SELECT count(*) AS n FROM logs'`'s output; stderr has the load line), `TestImportTempTests` (`-tests` file: `-sql -tests` counts every record, plain and JSON; without `-tests` none; load line "as test data in app capture (add -tests to query them)"), `TestImportTempGHRun` (`-gh-run 900 -gh-all-jobs`: records and spans under `-tests`, none without; load line with "as test data (add -tests to query them)"; the stub's prefixed JSON line carries `gh.job`, `gh.job_id`, `cicd.pipeline.run.id` and the prefix's time), `TestImportTempSocketRemoved` (`-- sh -c 'echo "$LOGHORN_SOCKET"; loghorn status'` prints `/tmp/loghorn-…sock` and the temp status line; after exit the file is gone), `TestImportTempExitStatus` (`sh -c 'exit 3'`→3, missing command→127, `sh -c 'kill -TERM $$'`→143), `TestImportTempSIGTERMForwarded` (SIGTERM to import while `sleep 30` runs → import exits, socket gone), `TestImportTempFailedLoadLeavesNothing` (stub fails the job request → exit 1; the set of `/tmp/loghorn-*.sock` is unchanged), `TestImportTempRunRefused` (`-- loghorn run -- touch f` → f not created). Port the existing `open` tests in `gh_test.go`, `e2e_test.go`, `cli_query_e2e_test.go` to `import -temp … -- loghorn query …` per the spec's Test plan; delete the `-filter`/`-view` tests it names; keep `TestGHTraceRefetchesPastTheHeldLimit`; `TestGHMaxMB`, `TestGHTraceMaxMB`, `TestGHTraceAllJobsShareTheLimit` check stderr and stub calls only. `TestUnknownCommandOpen`: `loghorn open x` exit 2 unknown command. `TestMigrationMessages`, `TestNoArgsPrintsHelpExit2` updated to the new wording.
- [ ] **Step 2:** `go test . -run 'Import|GH|Open|Migration|NoArgs|Readme'` — FAIL.
- [ ] **Step 3: Implement.** Order in `cmdImport`: split at `--`, parse flags, usage checks, `loadRepoConfig`, then (temp) `startView` → load → `listen` → command. Delete `-filter` code paths and what only they used (`ghjob.Marks`, `FailureLines`, `wrap.Options.Important`, `printFailures`); run `golangci-lint run --no-config --default=none -E unused --tests=false ./internal/... .` and remove what it lists from this change.
- [ ] **Step 4:** `go test ./...` — PASS (record wall time in the ledger; DuckDB tests are slow).
- [ ] **Step 5: Commit** `import: replace open; -temp loads into a store on its own socket and runs a command`.

### Task 8: `import -temp -serve`

Spec sections: "`-serve`", "`/api/stop`", "Cleanup", the agent decision.

**Review: full.**

**Files:**
- Modify: `cmd_import_temp.go`, `cmd_import_temp_test.go`, `agent_test.go` if it lists commands

**Interfaces:**
- Consumes: `tempStore`, `listen`, `cleanup`, `loadLine` (Task 7).
- Produces: `func serveTemp(t *tempStore, tests bool, env cliEnv) int` — prints the socket path alone on stdout and flushes; on stderr the load line, `loghorn: web view at <url>[?mode=tests]`, `loghorn: query it with`, `  LOGHORN_SOCKET=<path> loghorn query -sql[ -tests] 'SELECT count(*) FROM logs'`, `loghorn: serving until Ctrl-C (pid N); nothing is stored`; serves until SIGINT/SIGTERM/SIGHUP or `POST /api/stop` (202), then `cleanup`, exit 0. Serves whether or not stdin is a terminal. No agent check.

- [ ] **Step 1: Failing tests.** `TestImportTempServeStdout` (stdout exactly one line `<path>\n`, read while serving and after exit; stderr holds the rest), `TestImportTempServeUnderAgent` (`CLAUDECODE=1`, no `noAgent`: read the path from stdout's first line, run the printed query line, `/api/session` has `temp:true`, `dataDir` "", `otlpPort` 0; SIGTERM → exit 0, socket removed), `TestImportTempServeStop` (`POST /api/stop` → 202, exits 0, socket removed), `TestImportTempCommandStop409` (under `-- sleep 30`, `/api/stop` → 409 with the message), `TestImportTempServeModeTests` (GitHub source and file+`-tests`: the web URL has `mode=tests`), stdin a pipe in all of them.
- [ ] **Step 2:** `go test . -run TempServe` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** `go test . -run 'Temp|Agent'` — PASS.
- [ ] **Step 5: Commit** `import: -temp -serve keeps the temporary store up, socket path on stdout`.

### Task 9: Stored import of a file or stdin

Spec sections: "Data flow" (default branch), "Serve down", "Stored: transport" (summary lines), "App and mode" (`-tests`).

**Review: full.**

**Files:**
- Create: `cmd_import_store.go`, `cmd_import_store_test.go`

**Interfaces:**
- Consumes: `shipper.Import` (Task 6), `sock.ImportHeader` (Task 5), `importOpts`, `defaultApp` (Task 7), `otlp.NewRunID`.
- Produces:
  ```go
  func importTarget(env cliEnv) (path string, sess sock.Session, code int, ok bool) // probe; serve down / error / Temp → message, 1
  func storeLog(o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv) int
  func importHeader(app, runID string, in config.Input, attrs map[string]string) sock.ImportHeader
  ```
  `importTarget` runs before anything is read or fetched. Messages exactly the spec's ("Serve down"): `loghorn: <downMessage(path)>.` then `Not importing. Start serve, or rerun with -temp for a temporary store that stores nothing.`; an erroring socket `loghorn: serve on <path>: <err>`; a Temp session `loghorn: <path> is a temporary 'loghorn import -temp' store; not importing into it`.
  `storeLog` frames with `wrap.Pipe(data, wrap.Options{Recorder: recorder.New(recorder.Options{Sink: <stream.Line, error kept>, Input: cfg.Input}), Frame, JoinQuiet: -1 for a file})`; header attrs `{"loghorn.test":"true"}` with `-tests`. Summary on stderr only: `loghorn: stored 18,204 records from capture.json as app capture (import <run id>); web view at <url>` (or `as test data in app capture …?mode=tests`). Thousands separators as the spec shows. A broken stream exits 1 with the error.

- [ ] **Step 1: Failing tests** (against a scratch serve, `newServeEnv`): `TestImportFileTwice` (two imports → count doubles, app mode, stdout empty, summary on stderr), `TestImportFileTests` (`-tests` → `query -sql -tests` finds all, app mode none), `TestImportServeDown` (no serve: exit 1, the two-line message; stdin given as a pipe is not read — write a byte and check it is still readable afterwards, or use a file whose atime is irrelevant: assert by a stdin reader that records whether it was read), `TestImportTempSessionRefused` (`LOGHORN_SOCKET` at a `-temp -serve` socket → refused message), `TestImportUnderAgent` (`CLAUDECODE=1` on the import process → not refused), `TestImportTempWithoutServe` (`import -temp file -- true` works with serve down).
- [ ] **Step 2:** `go test . -run 'ImportFile|ImportServeDown|ImportTempSession|ImportUnderAgent|ImportTempWithoutServe'` — FAIL.
- [ ] **Step 3: Implement** and replace Task 7's "not built yet" for files and stdin.
- [ ] **Step 4:** same command — PASS.
- [ ] **Step 5: Commit** `import: store a file or stdin in serve`.

### Task 10: Stored GitHub import with dedup

Spec sections: "What a stored GitHub import stores", "Which jobs are imported", "Dedup", "`-gh-max-mb`", rate-limit paragraph, summary lines.

**Review: full.** **Model: opus.**

**Files:**
- Create: `cmd_import_store_gh.go`, `cmd_import_store_gh_test.go`
- Modify: `gh_test.go` (`withStubGH` gains attempt-2 jobs, rate-limit and unfinished-job cases)
- Create: a `duckstoretest`/`pushdown_test.go` case for the dedup SQL (`TestDedupQueryPrunesArchives`)

**Interfaces:**
- Consumes: `ghtrace.JobSpans`, `RootSpan`, `JobSpanID`, `RootSpanID`, `RunRepo`, `Options.Service` (Task 1); `EntryOptions.Attrs` (Task 2); `ErrRateLimited` (Task 3); `importTarget`, `importHeader` (Task 9); `shipper.Import` (Task 6); `ghBudget`, `fetchJobLog` (Task 7).
- Produces:
  ```go
  func importableJobs(jobs []ghjob.Job) (in []ghjob.Job, running []ghjob.Job) // drops skipped, never-started, not completed
  func storedSpanIDs(path string, ids []string, from, to time.Time) (map[string]bool, error) // POST /api/sql, tests:true, max_bytes:0, limit:100000; chunks of 500
  type runImport struct{ stored, skipped, running, unread, records, spans, bytes int }
  func storeGHRun(run ghjob.RunRef, jobs []ghjob.Job, o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv) (runImport, error) // error: rate limit or broken stream
  ```
  Per job, one `shipper.Import` request: header app = import's app, attrs = the job's (`cicd.pipeline.run.id`, `gh.job`, `gh.job_id`, `vcs.*`); log via `ghjob.LogEntries(log, EntryOptions{Failed, Job, JobID, Attrs})` lines, then `JobSpans(…, &ReadLog(log), Options{Repo, Service: app})` spans. Root (`RootSpan`, only when ok and its ID not stored) once after the run's jobs, in its own request. Dedup query exactly the spec's SQL (time bound: earliest `started_at` − 1h to latest `completed_at` + 1h); on failure exit 1 `loghorn: can't check which jobs are stored (<err>); not importing, so as not to store them twice`. Rate limit → the spec's message, exit 1. Summary: `loghorn: run 43954926722: stored 3 jobs (41.2 MB, 220,117 records, 61 spans); 2 already stored; 1 still running, not imported` (omit zero clauses). Broken stream mid-job: the spec's message, exit 1. Which jobs: job → that job; run → `pickRunJob`'s choice; `-gh-all-jobs` → all.

- [ ] **Step 1: Failing tests** against a scratch serve: `TestImportGHRunAllJobs` (records and spans in test mode under app `r`; none in app mode), `TestImportGHRunTwiceStoresNothingNew` (second run: no `/logs` call in `calls`, stderr says `2 already stored`), `TestImportGHReRun` (attempt 2 listing with one job re-run (new ID) and one carried over → only the new job's log fetched; attempt-2 root stored), `TestImportGHDedupOneMissing`, `TestImportGHRateLimit` (403 rate limit on the second log → exit 1, first job stored; rerun with the stub fixed stores only the rest), `TestImportGHUnfinished` (a job with status in_progress: named on stderr, not imported, root not stored), `TestImportGHNeverStarted` (completed with no `started_at`: its log never requested), `TestImportGHJob` (single job via `-gh-job` URL: its lines carry `gh.job_id` and are test data). `TestDedupQueryPrunesArchives` per the spec's "Dedup query cost" (`plantest.TimeFilters` over `duckstoretest.OpenPushdown`, bounds inside the part's time range).
- [ ] **Step 2:** `go test . ./internal/store -run 'ImportGH|Dedup'` — FAIL.
- [ ] **Step 3: Implement**, replacing Task 7's "not built yet" for GitHub job and run sources.
- [ ] **Step 4:** same — PASS.
- [ ] **Step 5: Commit** `import: store GitHub jobs and their trace, skipping jobs already stored`.

### Task 11: `-gh-since` windows, stored and `-temp`

Spec sections: "`-gh-since` listing", "`-gh-max-mb`" (one budget, at the limit), "`-gh-trace`" with `-gh-since`.

**Files:**
- Modify: `cmd_import.go`, `cmd_import_gh.go`, `cmd_import_store_gh.go`; tests in `cmd_import_store_gh_test.go`, `cmd_import_temp_test.go`
- Modify: `gh_test.go` (`runs*.json`, `workflows.json` stub cases; a second run 901)

**Interfaces:**
- Consumes: `ghjob.Runs`, `RunFilter`, `ErrRunListCut` (Task 3); `query.ParseAgo`, `query.ParseTime`; `storeGHRun` (Task 10); `tempGHRun` (Task 7); `ghBudget`.
- Produces: `func parseSince(v string, now time.Time) (time.Time, error)` — relative via `ParseAgo` (now − ago), else `ParseTime`; error text `-gh-since %q: want a relative time such as 3d or 12h, or RFC 3339`. `func sinceRuns(o importOpts, repo, host string, stderr io.Writer) []ghjob.Run`. Runs are read newest first; once the budget is full, no further run's jobs are listed. Warnings exactly the spec's (`the window holds more than 1000 runs; …`; `N job logs, and R runs not read: … limit (raise it, or 0 for no limit)` plus `; import again to continue` when stored). Stored summary `loghorn: stored 14 jobs of 9 runs since 2026-12-13T10:00:00Z (412 MB); 31 already stored`. `-temp -gh-since` reads every run into one store (`store.ModeGHRun`), all jobs' logs, `-gh-trace` per run when given; a rate-limit stop keeps what loaded and goes on, saying so.

- [ ] **Step 1: Failing tests.** `TestParseSince` (`3d`, `1d12h`, RFC 3339 ok; `soon` → the message). `TestImportSinceRequest` (`-gh-since 3d -gh-workflow ci.yml -gh-branch main https://github.com/o/r`: the stub's `calls` holds the runs request; both stub runs imported), `TestImportSinceCutWarns` (total_count 1500), `TestImportSinceBudgetSpansWindow` (`-gh-max-mb 1` under logs bigger than 1 MB in run 900: run 901's jobs list and logs never fetched; warning counts `1 run`), `TestImportTempSince` (two runs in one store; a tiny `-gh-max-mb` still runs the command).
- [ ] **Step 2:** `go test . -run 'Since'` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4:** `go test ./...` — PASS.
- [ ] **Step 5: Commit** `import: -gh-since imports a window of runs under one -gh-max-mb budget`.

### Task 12: Docs and agent notes

Spec section: "Removing `open`" (docs list, CLAUDE.md bullets).

**Files:** `docs/guide/running.md`, `docs/guide/commands.md`, `docs/guide/data.md`, `docs/guide/configuration.md`, `docs/guide/query.md`, `docs/guide/web-view.md`, `README.md` (prose and guide table; the help block is Task 7's), `CLAUDE.md`. Not `docs/DECISIONS.md`, `docs/PROJECT_STATUS.md`, `docs/reviews/`, earlier specs/plans.

- [ ] **Step 1:** `git grep -n -w open -- docs/guide README.md CLAUDE.md` and rewrite each command use per the spec ("Import a finished log" with `-temp -- <cmd>` and `-temp -serve` examples; commands.md flag and migration tables, `loghorn -filter < file` row → `loghorn run -filter < file`). CLAUDE.md: `cmd_open_gh.go` → `cmd_import_gh.go`; "the run's `ghBudget`" → "the import's `ghBudget`"; delete the `-filter` sees-`CleanLog` note; the agent paragraph adds that `import -temp -serve` does not check for an agent, and why (no data folder, own socket, system-picked port).
- [ ] **Step 2:** `go test . -run 'Readme|Docs|Help'` and `go run . docs > /dev/null` — PASS; `git grep -n "loghorn open" -- docs/guide README.md CLAUDE.md` prints nothing.
- [ ] **Step 3: Commit** `docs: import replaces open`.
