# Import a GitHub run's telemetry artifacts — Implementation Plan

> **For agentic workers:** execute with the `orchestrating-plans` skill. Steps use checkbox (`- [ ]`) syntax.

**Goal:** `loghorn import -gh-run` and `-gh-since` also store the logs and spans in a run's artifacts, and `import` reads the same files from a folder or a file.

**Architecture:** `internal/ghjob` lists, range-reads and downloads artifacts through `gh`. A new package `internal/capture` finds OTLP/JSON files in a zip, folder or file and maps them with the receiver's own mapper. The root package sends each source as one `/api/import` request between a start and a finish record, checks those records to skip or mend, and drops job-log lines an artifact also holds. `duckstore.RemoveReplaced` learns to delete an artifact's earlier copy.

**Tech Stack:** Go (`archive/zip`, `google.golang.org/protobuf/reflect/protoreflect`), DuckDB 2.0.1, the GitHub CLI.

**Spec:** docs/superpowers/specs/2026-12-26-import-artifacts-design.md

**Verified facts (checked 2026-12-26; don't re-verify):**
- `gh api -H "Range: bytes=A-B" repos/O/R/actions/artifacts/ID/zip` returns exactly those bytes. A suffix range (`bytes=-N`) is ignored: the whole file comes back.
- `GET …/actions/runs/RUN/artifacts?per_page=100&page=N` answers `{"total_count":…, "artifacts":[{"id","name","size_in_bytes","expired","created_at",…}]}`.
- `/api/sql`'s `logs` view has the columns `"otel.scope.name"` (stored), `"event.name"` and `attributes` (JSON with flat keys), so `attributes ->> '"otel.resource.gh.artifact_id"'` works on a store that never held the key. A scan by `"otel.scope.name"` took 0.6 s on a store with over 10M records.
- `MapLogs`/`MapSpans` put resource attributes under `otel.resource`, stored flat as `otel.resource.<key>`. `isReserved` keeps a log's own attributes and body keys from using `otel.*` names.
- `go list -deps ./internal/otlp` has no DuckDB.

## Global Constraints

- Work only in `/Users/jim/code/loghorn/.claude/worktrees/import-artifacts` (branch `import-artifacts`). Stage explicit pathspecs, never `git add -A`/`.`. End every commit message with `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`. Do not push.
- The repository is public. Name no private project in code, tests, docs or commits.
- Every Go change passes `gofmt -l .` (prints nothing) and `go vet ./...`.
- Tests never reach a real serve, the real data folder, GitHub or the network: use `t.TempDir()`, `newServeEnv`, `withStubGH`. Run loghorn with `</dev/null`, never with piped input.
- `internal/ghjob`'s non-test code uses only the standard library. `internal/capture` must not import DuckDB, `ghjob`, `recorder` or `store`.
- Artifact contents and names are untrusted. No file is ever written under a name from a zip. Names and text reach the terminal only through `ghjob.CleanText`.
- Values from the spec: probe an artifact over **1 MB** (`1 << 20`); range chunk **64 KiB**; look inside at most **32** entries; longest line **128 MiB**; limit `-gh-max-mb` (default 1024).
- Names from the spec: `gh.artifact_id`, `gh.artifact_name`, `loghorn.import` (scope), `loghorn.import.started`, `loghorn.import.finished`, `loghorn.import.run_ids`, `.logs`, `.spans`, `.metrics_skipped`, `.lines_skipped`; flag `-gh-no-artifacts`.
- The artifact ID that later steps trust is only the **resource** key, stored as `otel.resource.gh.artifact_id`.
- stdout carries data only; every message here goes to stderr. A message says what to do next.
- Imports go through `POST /api/import` only, never `Store.Add`/`AddWait` (except `-temp`, as today).

## Review Focus

- A hostile artifact: a forged `gh.artifact_id` (as an attribute, as a nested `gh` map, or with an escape sequence in the key), a forged import record, a job's span ID. Expect no effect outside that artifact's own records.
- Sizes that lie: an entry that unpacks to more than it states, a huge zip directory, a range answer that is the whole file. Expect reading to stop at the stated size or the remaining limit.
- An import killed or refused partway, then run again. Expect every record once, with more than one committed batch in the first try.
- Deleting an earlier copy. Expect only test records of that artifact below `Before` to go, and `_fields`/`_instances` to match.
- A dropped job-log line. Expect it only when an artifact record that serve has confirmed stored matches it, one for one.

Owning tasks: 1 → Tasks 3, 4 and 5; 2 → Tasks 1, 2 and 6; 3 → Task 6; 4 → Task 4; 5 → Task 7.

---

### Task 1: List, range-read and download artifacts

**Files:**
- Create: `internal/ghjob/artifacts.go`, `internal/ghjob/artifacts_test.go`
- Modify: `internal/ghjob/ghjob.go` (`runGH` `:248`, `api` `:276`: share the error text and rate-limit detection)

**Interfaces — produces:**
```go
type Artifact struct {
    ID        int64  `json:"id"`
    Name      string `json:"name"` // cleaned with CleanText
    Size      int64  `json:"size_in_bytes"`
    Expired   bool   `json:"expired"`
    CreatedAt string `json:"created_at"`
}
var ErrArtifactListCut error                     // more than 1,000 artifacts
func Artifacts(r RunRef) ([]Artifact, error)     // paged as Jobs is; no artifacts is not an error
func DownloadArtifact(r RunRef, a Artifact, path string) error // to a new file, 0600
var ErrRange error                               // the answer wasn't the range asked for
func ArtifactReader(r RunRef, a Artifact) io.ReaderAt
```
- `var streamGH = func(w io.Writer, args ...string) error` beside `runGH`: runs `gh` with stdout to `w`. A write error from `w` kills the process and is returned. Its other errors read as `runGH`'s do, and rate limits wrap `ErrRateLimited`.
- `DownloadArtifact` stops with an error once more than `a.Size` bytes arrive, and fails when fewer do. On any error it removes the file.
- `ArtifactReader.ReadAt` fetches aligned-to-the-end chunks of 64 KiB (the last chunk is `[Size-65536, Size)`), several adjoining missing chunks in one request, and keeps them. An answer longer or shorter than asked is `ErrRange`, and it reads at most one byte too many before stopping.

- [ ] **Step 1: Write the failing tests** (stub `streamGH`/`runGH` as `stubGH` does):
  - `TestArtifactsPaged`: `total_count` 101 over two pages gives 101; an ID on both pages is kept once; a name with `\x1b[31m` is cleaned; `expired` is read.
  - `TestArtifactsNone`: `{"total_count":0,"artifacts":[]}` gives an empty list, nil error.
  - `TestDownloadArtifact`: exact bytes, mode 0600; one byte too many, one too few and a `gh` failure each give an error and leave no file; HTTP 403 "rate limit" is `ErrRateLimited`.
  - `TestArtifactReaderRanges`: over a 200,000-byte artifact, `zip`-style tail reads issue `Range: bytes=134464-199999` once; a second read of the same bytes issues none.
  - `TestArtifactReaderWholeFile`: a stub that ignores the range and writes 10 MB gives `ErrRange`, and the writer accepted at most 65,537 bytes.
- [ ] **Step 2: See them fail.** `go test ./internal/ghjob/ -run 'Artifact' -count=1` → build failure.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Verify.** `go test ./internal/ghjob/ -count=1` passes; `go list -deps ./internal/ghjob | grep '\.' | grep -v loghorn` prints nothing but the standard library's own `vendor/` and `golang.org` internals.
- [ ] **Step 5: Commit** `ghjob: list, range-read and download a run's artifacts`.

### Task 2: `internal/capture`: find telemetry in a zip, folder or file

**Files:** Create `internal/capture/source.go`, `internal/capture/source_test.go`

**Interfaces — produces:**
```go
// Source is telemetry found in one place. Close releases the zip.
type Source struct { /* unexported */ }
func OpenZip(path string) (*Source, error)
func OpenDir(path string) (*Source, error)   // recursive; regular files only; follows no links; sorted paths
func OpenFile(path string) (*Source, error)  // one file; Empty() when it isn't telemetry
func (s *Source) Empty() bool                // no telemetry file
func (s *Source) Bytes() int64               // stated unzipped size of the telemetry files
func (s *Source) Summaries() map[string]Summary // by run_id
func (s *Source) Close() error

type Summary struct {
    Version int; RunID, Started, Ended string
    RefusedRequests, CutOffRequests, SpansMissingParent, FailedWrites int
}
func (m Summary) Incomplete() string // "" when whole, else why: "the command was cut off", "2 requests refused", …

// Probe looks for telemetry in a zip without reading it whole. sure is false
// when more than maxEntries entries would have to be read.
func Probe(r io.ReaderAt, size int64, maxEntries int) (found, sure bool, err error)
```
- A file is telemetry when its first bytes (at most 4 KiB read) begin a JSON object whose first key is `resourceLogs`, `resourceSpans` or `resourceMetrics`. Leading whitespace is allowed.
- A summary is a `*.collect.json` of at most 1 MiB with `"version": 1`; any other version is ignored, as if it were missing.
- The zip directory is read through a wrapper that fails after 32 MiB, so a huge directory is an error, not a memory problem.
- `Probe` reads non-empty regular entries, those ending `.jsonl` or `.json` first, and stops at the first telemetry file.

- [ ] **Step 1: Write the failing tests.** `TestOpenZipFindsByContent` (telemetry named `x.txt` found, `logs.jsonl` holding other JSON ignored, a nested zip ignored, an entry named `../x` read and nothing written outside); `TestOpenZipCorrupt`; `TestOpenZipHugeDirectory` (error, not a crash); `TestOpenDir` (subfolders found, a symlink to a telemetry file ignored, a FIFO doesn't block; skip links and FIFOs on Windows); `TestOpenFile`; `TestSummaries` (missing, version 2, truncated JSON, `ended` absent → `Incomplete()` non-empty); `TestProbe` (telemetry as entry 33 of 40 non-telemetry names → `false, false`; 5 entries without → `false, true`; the reader sees under 200 KiB of a 20 MB zip).
- [ ] **Step 2: See them fail.** `go test ./internal/capture/ -count=1` → build failure.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Verify.** `go test ./internal/capture/ -count=1` passes; `go list -deps ./internal/capture | grep -c duckdb` prints 0.
- [ ] **Step 5: Commit** `capture: find OTLP/JSON telemetry in a zip, folder or file`.

### Task 3: `internal/capture`: read telemetry as records

Model: opus
Review: full

**Files:** Create `internal/capture/read.go`, `internal/capture/read_test.go`

**Interfaces:**
- Consumes: Task 2's `Source`; `otlp.UnmarshalJSON`, `MapLogs`, `MapSpans`, `CountRecords`, `FillResource`, `ResourceAttr`.
- Produces:
```go
const ImportScope = "loghorn.import"
type Options struct {
    Clean    func(string) string  // nil = leave text alone; applied line by line
    Set      []otlp.ResourceAttr  // replace what the file says
    Fill     []otlp.ResourceAttr  // where absent
    SkipRuns map[string]bool      // loghorn.run.ids already stored
    Now      func() time.Time
}
type Sink struct{ Log, Span func(line []byte) error } // lines as MapLogs/MapSpans make them
type Stats struct {
    Logs, Spans, Metrics int
    LinesSkipped  int      // undecodable or over-long lines, and forged import records
    RunIDs        []string // stored, sorted, at most 1,000
    RunsSkipped   []string // in SkipRuns, sorted, at most 1,000
}
func (s *Source) Read(o Options, k Sink) (Stats, error) // error only from the sink or the disk
```
- Per line, in this order: decode; **clean** every string of the request (walk it with `protoreflect`, keys and values, split on `\n` so line breaks stay, `bytes` fields untouched); drop scopes named `ImportScope`; drop resources whose `loghorn.run.id` is in `SkipRuns`; **Set**; **Fill**; map; sink.
- `Set` removes every resource attribute with that key **or with a key that is a dotted parent of it** (`gh`, `cicd`, `cicd.pipeline`, …, since a map value there flattens to the same name), then adds one.
- An entry is read through a limit of its stated size; more than that ends the file with one skipped line.
- A line over 128 MiB (`maxLine`, a variable so tests can lower it) is skipped without being held in memory. A last line without a newline is ignored and not counted.

- [ ] **Step 1: Write the failing tests.** `TestReadMatchesReceiver` (lines equal `MapLogs`/`MapSpans` of the same request plus `Set`/`Fill`); `TestReadCutOffLastLine`; `TestReadBadLineGoesOn`; `TestReadLongLine`; `TestReadLyingSize`; `TestReadMetricsCounted`; `TestReadCleans` (escape gone from a key, a value, a scope name, a span event; a stack trace keeps its `\n`); `TestReadForgedArtifactID` (as a resource attribute, twice, as `gh` = map, with `\x1b[0m` inside the key, as a log attribute, a body key and a span attribute → stored through `record.NormalizeSpan`/`record.Normalize`, the flat `otel.resource.gh.artifact_id` is always the importer's); `TestReadForgedImportScope` (also with an escape in the name); `TestReadSkipRuns` (two captures in one file, one skipped).
- [ ] **Step 2: See them fail.** `go test ./internal/capture/ -run TestRead -count=1`.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Verify.** `go test ./internal/capture/ -race -count=1` passes.
- [ ] **Step 5: Commit** `capture: read telemetry files as the receiver's records`.

### Task 4: Store side: the artifact mark, and deleting an artifact's earlier copy

Model: opus
Review: full

**Files:**
- Modify: `internal/duckstore/instances.go:371` (`testMarkKeys`), `internal/duckstore/tables.go:41` (`testKeysSQL`), `internal/duckstore/remove.go` (`Replaced`, `RemoveReplaced`, `findReplaced`), `internal/sock/sock.go:191` (`ReplaceRequest`), `internal/serve/import.go` (`handleReplace`), `internal/store/sql.go:531` (`StoredSpansSQL`)
- Test: the packages' existing test files (`remove_test.go`, the tests that cover `testKeysSQL`, serve's import tests)

**Interfaces — produces:**
- `gh.artifact_id` in `testMarkKeys`, and in `testKeysSQL` with its `otel.resource.` form.
- `duckstore.Replaced.ArtifactIDs []string`; `sock.ReplaceRequest.ArtifactIDs []string` (`json:"artifact_ids,omitempty"`). Either alone makes a request non-empty.
- Finding an artifact's rows (logs and spans, test view, `_id < Before`): take the rows with `"otel.scope.name" = 'loghorn.import'` whose `attributes` hold the ID under `otel.resource.gh.artifact_id` and no `gh.job_id`. Each `loghorn.import.started` row opens an `_id` range that ends at the next `loghorn.import.finished` row of the same artifact, or, without one, at the end of the day after it. Within the ranges, through `eachRange`, select rows by the resource key. No other day's `attributes` are parsed.
- `StoredSpansSQL` leaves out spans that hold `otel.resource.gh.artifact_id`. The JSON read must run only on rows the `span_id` filter kept (check with `EXPLAIN`, or fetch the key beside `span_id` and drop it in the client).

- [ ] **Step 1: Write the failing tests.** `TestArtifactMarksTest` (log and span, record and resource form, Go and SQL agree); `TestRemoveReplacedArtifact` (two artifacts; an earlier whole copy and an earlier cut-off copy of one of them; only its rows below `Before` go, spans included; `_fields` and `_instances` equal those of a store that never held the copy); `TestRemoveReplacedArtifactAcrossMidnight`; `TestRemoveReplacedArtifactForged` (a job-log record with scope `loghorn.import`, a `gh.job_id` and the artifact's ID opens no range); `TestStoredSpansIgnoreArtifacts`; serve's `TestReplaceArtifacts` over the socket.
- [ ] **Step 2: See them fail.** `go test ./internal/duckstore/ ./internal/store/ ./internal/serve/ -run 'Artifact' -count=1`.
- [ ] **Step 3: Implement.** Update `RemoveReplaced`'s and `findReplaced`'s comments.
- [ ] **Step 4: Verify.** `go test ./internal/duckstore/ -run 'Remove|Mark|Test.*Env|Instances|Ts' -count=1`, `go test ./internal/store/ ./internal/serve/ -run 'Import|Replace|Stored|SQL|Artifact' -count=1`; the first set again with `-race`.
- [ ] **Step 5: Commit** `duckstore: gh.artifact_id marks a test; delete an artifact's earlier copy`.

### Task 5: `import DIR` and `import FILE` of telemetry, with import records

Model: opus

**Files:**
- Create: `cmd_import_telemetry.go`, `cmd_import_telemetry_test.go`
- Modify: `cmd_import.go` (source kind `dir`, `defaultApp`, `importUsage`), `cmd_import_store.go` (`storeLog` hands a folder or telemetry file over)

**Interfaces:**
- Consumes: Tasks 2 and 3.
- Produces:
```go
type importIndex struct {
    finished, started map[string]bool // artifact IDs
    runs              map[string]bool // loghorn.run.ids in finish records
}
func storedImports(path string, tests bool) (importIndex, error) // one /api/sql query, limit 0
type telemetry struct {
    src   *capture.Source
    label string              // "artifact NAME" or the path, cleaned
    app   string
    set, fill []otlp.ResourceAttr
    clean func(string) string
    skip  map[string]bool
    onLog func(line []byte)   // nil, or told each log line sent (Task 7)
}
type telemetryStored struct { capture.Stats; FirstID int64; Refused int }
func sendTelemetry(path string, t telemetry, cfg config.Config) (telemetryStored, error)
func telemetryLine(label string, bytes int64, s capture.Stats) string // the "artifact …: 1,204 logs, 310 spans (8.1 MB); …" line
```
- `sendTelemetry` is one request: start record, everything `Read` gives, finish record, `Close`. The two records are built as an `ExportLogsServiceRequest` with scope `capture.ImportScope` and mapped by `otlp.MapLogs`, with the same `set`/`fill`. The finish record is INFO; WARN when a stored run's summary is `Incomplete()` or missing its end, whose reason goes in the message and on stderr; DEBUG with zero counts for a source without telemetry.
- `storedImports` reads scope `loghorn.import` rows without a `gh.job_id`, in the mode the import writes to (`tests`).
- Folder and file: `Fill` = a new `loghorn.run.id` and `service.name` = the app; `Set` = `loghorn.test=true` with `-tests`; `skip` = `runs`; `clean` nil. When every capture is skipped nothing is sent: "loghorn: DIR is already stored (N captures)", exit 0. A folder with no telemetry exits 1 with the spec's text. A cut-off import prints `storeFailure`'s sense for a folder: what serve stored is kept, and importing again stores it again.
- A positional is `dir` when it is a folder. A file goes this way when `capture.OpenFile` finds telemetry; any other file imports exactly as today.
- Summary line: "loghorn: stored 1,204 logs and 310 spans from DIR as app X (import ID); web view at URL", with the metrics clause and captures already stored when there are any.

- [ ] **Step 1: Write the failing tests** (`newServeEnv`; write files with `otlp.MarshalJSON`): `TestImportDir` (counts; an app that names itself keeps its name; `-tests` marks spans too, so `query` without `-tests` finds none); `TestImportDirTwice` (second stores nothing, exit 0); `TestImportDirNoTelemetry` (exit 1); `TestImportTelemetryFile`; `TestImportDirCutOffCapture` (no `ended` → WARN finish record and stderr line); `TestImportDirForgedFinish` (a file with a finish record naming another run ID; that run's folder still imports); `TestImportPlainJSONFileUnchanged`; `TestImportDirReplaceRefused`.
- [ ] **Step 2: See them fail.** `go test . -run 'TestImportDir|TestImportTelemetry|TestImportPlainJSON' -count=1`.
- [ ] **Step 3: Implement**, with `importUsage` saying a folder or file of OTLP/JSON is read.
- [ ] **Step 4: Verify.** `go test . -run 'TestImport|Usage|Help|Readme' -count=1`.
- [ ] **Step 5: Commit** `import: read a folder or file of OTLP/JSON telemetry`.

### Task 6: `-gh-run` and `-gh-since` store the run's artifacts

Model: opus
Review: full

**Files:**
- Create: `cmd_import_artifacts.go`, `cmd_import_artifacts_test.go`
- Modify: `cmd_import.go` (flags), `cmd_import_gh.go` (`ghBudget`, `ghRunOpts`, `limitWarning`), `cmd_import_store_gh.go` (`fetchedRun`, `fetchGHRun`, `sendGHRun`, `replacing`, `runStored`, `storeGH`, `storeSince`, `runSummary`, `rateLimitStop`), `gh_test.go` (`withStubGH`: artifact list, zip and `Range`)

**Interfaces:**
- Consumes: Tasks 1, 2, 4 and 5.
- Produces:
```go
type fetchedArtifact struct {
    a     ghjob.Artifact
    path  string // the zip; "" = looked at, no telemetry
    bytes int64  // unzipped telemetry
    again bool   // serve has an earlier copy to delete
}
func fetchArtifacts(run ghjob.RunRef, ix importIndex, o importOpts, dir string, stderr io.Writer) (got []fetchedArtifact, n artifactCounts, err error)
type artifactCounts struct{ stored, skipped, expired, unread, logs, spans int }
```
  `fetchedRun.artifacts []fetchedArtifact`, `runStored.artifacts artifactCounts`, `ghRunOpts.noArtifacts bool`.
- Flags: `-gh-no-artifacts` needs `-gh-run` or `-gh-since` (else a usage error). `-gh-max-mb` is allowed with any `-gh-run`; its help says "job logs and artifacts".
- `storedImports(path, true)` runs once a command, before any run is fetched, and not with `-gh-no-artifacts`. An error stops the import, as the job check's does.
- `fetchArtifacts` follows the spec's "Finding and downloading" and "The limit": skip `finished` ones (unless `-replace`); count expired; smallest first; leave out one whose size exceeds what remains; probe one over 1 MB with `capture.Probe(ArtifactReader, size, 32)`, downloading it when `!sure` or on `ErrRange`; download; `OpenZip`; charge `max(a.Size, Bytes())` and leave it out if that doesn't fit. A download or zip error is a warning. A rate limit returns `errRateLimit` with what was fetched. Range reads aren't charged.
- Job logs are fetched before artifacts, artifacts are **sent** before job logs. Artifacts use `o.gh.budget` even when a single job's log doesn't.
- Per artifact: `Set` = `gh.artifact_id`, `gh.artifact_name`, `cicd.pipeline.run.id`; `Fill` = the run's `vcs.*` (`runAttrs`), a new `loghorn.run.id`, `service.name` = the app; `clean` = `ghjob.CleanText`; `skip` = `ix.runs`, or nil with `-replace`.
- `again` = `started` without `finished`, or either with `-replace`. `replacing` gains the artifact IDs, so one request deletes jobs and artifacts together.
- Messages as in the spec's "Output" and "The limit". A run with no artifacts prints nothing about them. The rate-limit message says artifacts are left when they are.

- [ ] **Step 1: Extend `withStubGH`**: `*"/actions/runs/900/artifacts?"*` prints `artifacts900.json`, or an empty list; `*"/actions/artifacts/"*"/zip"` prints `artifact<ID>.zip`, or only the bytes a `Range: bytes=A-B` argument names; the ranges go to `calls` too. The existing tests must pass unchanged.
- [ ] **Step 2: Write the failing tests.** `TestImportGHRunArtifacts` (logs and spans stored as test data, spans included, with the run's `vcs.*`); `TestImportGHArtifactsTwice` (second run: no `/zip` call); `TestImportGHArtifactNoTelemetry` (3 MB without telemetry: only range calls; the second import makes none); `TestImportGHArtifactExpired`; `TestImportGHArtifactCorrupt` (warning, the job is stored); `TestImportGHArtifactLimit` (over by download size, over by unzipped size, larger than the whole limit: each message; the next import continues); `TestImportGHArtifactCutOff` (kill the client after the first committed batch, `duckstore.MaxBatch`+ records, then import again: each record once, partial copy gone); `TestImportGHReplaceArtifacts` (one copy of each; an expired one keeps its stored copy); `TestImportGHNoArtifacts` (no list call); `TestImportSinceArtifacts`; `TestImportArtifactAfterFolder` (the same capture from a folder with `-tests` first: not stored twice); usage errors.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Verify.** `go test . -run 'TestImport|TestLimit' -count=1`; the cut-off test 5 times (`-count=5`).
- [ ] **Step 5: Commit** `import: store a GitHub run's telemetry artifacts`.

### Task 7: Drop job-log lines an artifact also holds

Review: full

**Files:** Create `cmd_import_dedup.go`, `cmd_import_dedup_test.go`; modify `cmd_import_store_gh.go` (`sendGHRun`)

**Interfaces:**
- Consumes: `telemetry.onLog` (Task 5), `sendGHRun`'s order (Task 6).
- Produces:
```go
type dupKeys struct { /* map[uint64]uint32 */ }
func (d *dupKeys) add(line []byte)                 // a line as MapLogs makes it
func (d *dupKeys) filter(entries []byte, in config.Input) (kept []byte, dropped int)
```
- Key: time cut to the millisecond, message through `ghjob.CleanText` line by line, span ID through `record.NormalizeSpanID`. A line without all three has no key. For a job-log line, parse only its JSON object, without GitHub's stamp, with serve's parser, so that only a time of its own counts.
- One `dupKeys` a run. A source's keys join it only after `sendTelemetry` succeeded. A match uses one up.
- The run and window summaries end with "; N job-log lines also in an artifact, not stored twice" when N > 0.

- [ ] **Step 1: Write the failing tests.** `TestDupKeysOneForOne` (three records, four equal lines → one left); `TestDupKeysNeedsAll` (no span ID, no own time, plain text with the same message: all kept); `TestDupKeysFormats` (epoch-millisecond `time` with `msg`, RFC 3339 `timestamp` with `message`, `spanId`); `TestImportGHArtifactDuplicates` (e2e: the kept copy is the artifact's; plain lines all stored); `TestImportGHArtifactSendFails` (serve refuses the artifact: no line dropped).
- [ ] **Step 2: See them fail.** `go test . -run 'TestDupKeys|TestImportGHArtifactDup|TestImportGHArtifactSend' -count=1`.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Verify.** The same command passes, then `go test . -run TestImportGH -count=1`.
- [ ] **Step 5: Commit** `import: store a record once when the job log and an artifact both have it`.

### Task 8: `-temp` reads artifacts, folders and telemetry files

**Files:** Modify `cmd_import_temp.go` (`importTemp`, `tempLog`), `cmd_import_gh.go` (`tempGHRun`, `loadRun`, `tempSince`); test `cmd_import_temp_test.go`

**Interfaces:**
- Consumes: `fetchArtifacts` with an empty `importIndex`, `Source.Read`, `dupKeys`.
- Produces: `func loadTelemetry(st *store.Store, t telemetry, cfg config.Config) (capture.Stats, error)`: log lines through a `recorder` with `Wait: true`, spans through `record.NormalizeSpan` and `st.AddWait`. No import records.
- `-gh-run` with neither `-gh-all-jobs` nor `-gh-trace` also loads artifacts, unless `-gh-no-artifacts`. A run's artifacts load before its job logs, so the duplicate rule works as in Task 7. Artifacts are downloaded to `importTempDir()`, gone before the command runs. The load line counts their records and spans.

- [ ] **Step 1: Write the failing tests.** `TestImportTempArtifacts` (each of plain `-gh-run`, `-gh-all-jobs`, `-gh-since`); `TestImportTempArtifactDuplicates`; `TestImportTempDir`; `TestImportTempNoImportRecords`; `TestImportTempArtifactsLimit`.
- [ ] **Step 2: See them fail.** `go test . -run TestImportTemp -count=1`.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Verify.** The same command passes.
- [ ] **Step 5: Commit** `import -temp: read artifacts and telemetry folders`.

### Task 9: Documentation, decisions, and a check against real runs

**Files:** Modify `docs/guide/ci.md:24`, `loghorn-ci/README.md:102`, `docs/guide/running.md:180-255`, `docs/guide/commands.md:15`, `docs/DECISIONS.md`, `CLAUDE.md`, `help_topics.go:442` and `dispatch.go` (`topHelp`) with `README.md:235` if their text changes, `docs/superpowers/specs/2026-12-26-import-artifacts-design.md` (Status: built)

- [ ] **Step 1: Docs.** `ci.md` and `loghorn-ci/README.md` show `loghorn import -gh-run ID` and `loghorn import DIR` in place of "not built yet". `running.md` covers artifacts, `-gh-no-artifacts`, the shared limit, import records, and what is not deduplicated. The tests topic names `gh.artifact_id`.
- [ ] **Step 2: Decisions**, from the next free number on `main` and on branch `branch-row` (D-061 is taken there): (a) artifacts are stored between a start and a finish record, checked by artifact ID; (b) `RemoveReplaced` deletes artifacts too, which reopens D-060; (c) a job-log line is dropped only on time, message and span ID; (d) artifacts over 1 MB are looked into before download. Each with its rejected alternatives from the spec and what would reopen it.
- [ ] **Step 3: `CLAUDE.md`**, "GitHub imports": the resource key is the only trusted artifact ID; clean before `Set`; artifacts are sent before job logs; every artifact download is charged to `ghBudget`.
- [ ] **Step 4: Real check** (reads GitHub through `gh`; allowed). Build to the scratchpad. Start a scratch serve with its own `LOGHORN_SOCKET` (under `/tmp`), `LOGHORN_DATA_DIR` and `XDG_CONFIG_HOME`, on free ports, with `LOGHORN_ALLOW_AGENT=1` for that serve only. Import run 51863274813 of `jimbeveridge/loghorn` with `-gh-all-jobs`, twice; then run 51995897643 (release build: no telemetry), twice. Expect: telemetry in `query -tests`; no `/zip` download on either second import; no whole download of an artifact over 1 MB in the release run. Stop that serve by its PID. Put the output in the task report. If GitHub can't be reached, report `ENV service`.
- [ ] **Step 5: Verify.** `go test . -run 'Usage|Help|Readme|Docs' -count=1`; `git grep -n 'not built yet\|can.t import these files' docs loghorn-ci` prints nothing.
- [ ] **Step 6: Commit** `docs: importing a GitHub run's telemetry artifacts`.
