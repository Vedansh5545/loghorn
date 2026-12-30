# Imports go straight to Parquet Implementation Plan

> **For agentic workers:** execute with the `orchestrating-plans` skill. Steps use checkbox (`- [ ]`) syntax.

**Goal:** Waiting producers stop blocking live records (Part 1). Then a stored import's rows go into a scratch DuckDB file and are published as Parquet, and never enter `loghorn.duckdb` (Part 2).

**Architecture:** Part 1 moves the queue wait out from under `s.mu` and makes it a reservation of half the queue. Part 2 adds an import sink in `duckstore`. It has its own connection and indexer and writes into an attached scratch part that every view reads. A publish step exports the part, takes a gen under `wmu`, renames, and upserts the side tables once (a `_meta` marker in the same transaction). Recovery at open finishes or undoes a publish. A `store.ImportRequest` numbers the records from id blocks taken from the live counter. serve's `/import` uses it. `loghorn import -gh-since` downloads newest first into a temp folder, then stores the runs oldest first.

**Tech Stack:** Go, DuckDB 2.0.1 (`github.com/duckdb/duckdb-go/v2 v2.20001.0`), Parquet.

**Spec:** docs/superpowers/specs/2026-12-20-import-archive-design.md

**Verified facts the plan rests on (checked 2026-12-25 against this branch's base `f63950d`; don't re-verify):**
- DuckDB 2.0.1 CLI, the same version as the binding: after `harden()`'s `allowed_directories` + `enable_external_access = false` + `lock_configuration`, `ATTACH '<data dir>/duckdb-import/import-1.duckdb'` still works, and so do `CREATE TABLE`, `INSERT`, `CHECKPOINT`, `DETACH` and re-`ATTACH`. One transaction that writes two catalogs is refused ("a single transaction can only write to a single attached database"). One transaction that writes `loghorn_db` from `INSERT … SELECT` over an attached part works.
- `Engine.AddWait` has one caller: `Store.add` (`internal/store/store.go:154-157`). `Store.AddWait` callers: `cmd_import_gh.go:129` (`-temp`, unchanged), `internal/recorder/recorder.go:140`, `internal/serve/import.go:92`, `internal/serve/serve.go:402` (spool adoption).
- `listArchives` (`archive.go:84-116`) already deletes every `*.parquet.tmp` at open. So an import's gen-less `import-<n>.<day>.<tag>.parquet.tmp` is removed by the code that is there now. `listArchives` is also called by `storedFiles` (`version.go:175`) before migration.
- `EnsureInstances` rebuilds from `rebuildSource` (`instances_rebuild.go:126-128`), which reads the file part and the archives only, never other parts.
- `Store.add`'s every branch calls `put` exactly once (`store.go:181-197`).
- No reader needs a day's ids to be contiguous. The export's dedup, the commit check's distinct count and the hot anti-join need only uniqueness. `Engine.Context` (`read.go:279`) orders neighbours by `_id`, which gaps don't change.

## Global Constraints

- Work only in `/Users/jim/code/loghorn/.claude/worktrees/import-parquet` (branch `import-parquet`). Run git as single plain commands. Stage explicit pathspecs, never `git add -A`/`.`. End every commit message with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Do not push.
- The repository is public. Name no private project in code, tests, docs or commits.
- Every Go change passes `gofmt -l .` (prints nothing) and `go vet ./...`. A task that touches locking also runs its focused tests with `-race`.
- Tests never reach a real serve or the real data folder. They use `t.TempDir()` stores, the duckstore helpers (`openFiles`, `addSync`, `logRec`, `spanRec`, `withSeq`, `archDay`, `hotCount` in `files_test.go`/`archive_test.go`/`engine_test.go`), serve's `start(t, testOpts(t))`, and the root package's `newServeEnv`/`withStubGH`.
- A record added straight to an engine in a test needs `Seq = day<<32 + n` (CLAUDE.md).
- `Engine.warned` (`warnOnce`/`warnKeyed`) is used only under `wmu`. Code off the writer (the sink, a background publish) warns through `e.warn` with its own once flags.
- Every Parquet file is written through `exportParquet`. Dedup and sort only narrow columns.
- Values copied from the spec: `importIDBlock = 4096`; `importBatchBytes = 256 << 20` (256 MiB of `_raw`); idle publish `30 * time.Second`; the Part 1 reservation stops at half the queue; the read-cost threshold is **50 ms** added.
- Lock order, everywhere: sink mutex (`ImportSink.mu`) → `wmu` → `schemaMu`. Never take the sink mutex while holding `wmu` or `schemaMu`. `e.mu` (the queue) is a leaf.
- `-temp` imports (`tempSince`, `cmd_import_gh.go:232`; `st.AddWait` at `cmd_import_gh.go:129`) stay as they are.
- No new flags or settings. `importBatchBytes` and the idle time are package variables so tests can lower them (the spec leaves "settings" to the builder: they stay non-settings).

## Review Focus

- A waiting producer and a live `SetTime` fill interleave. Expect ids to reach the writer in id order, and the leading untimed records to get the next real time.
- One import request spans a part rotation (256 MiB reached mid-request) or midnight. Expect its records split across two parts and, after midnight, two days, every record published exactly once with tallies counted once.
- A publish runs while the writer archives the same day at midnight, or merges, or enforces the cap. Expect no import file superseded, evicted or read twice after a reopen.
- A crash between any two publish steps, including after the scratch file or the journal is deleted but before the marker is. Expect every row once and `_fields`/`_instances` counted once after the next open.
- A scratch file that can't be attached, or a journal whose scratch file is gone. Expect the open to fail naming the file (the first), or recovery to finish step 4 (the second). Expect never a silent reuse of the scratch file's ids.

Each line has its test in the owning task: 1 (Task 1), 2 (Tasks 6 and 8), 3 (Task 6), 4 and 5 (Task 7).

---

## Part 1 — waiting producers never block live records

Task 1 is the whole of Part 1. It leaves the tree green and lands on its own.

### Task 1: Reserve queue room before `s.mu`

Model: opus
Review: full

**Files:**
- Modify: `internal/duckstore/engine.go` (`Engine` fields `:64-73`, `Add`/`AddWait`/`add` `:247-279`, `close` `:376-396`)
- Modify: `internal/store/store.go` (`add` `:151-198`)
- Modify: `docs/DECISIONS.md` (append D-058 after D-057, before `## Open questions` at `:975`)
- Modify: `CLAUDE.md` (the "Input that is deleted once recorded …" bullet, `:139-142`: add that the wait happens before `s.mu`)
- Test: `internal/duckstore/engine_test.go`, `internal/store/store_test.go`

**Interfaces:**
- Produces (`duckstore`):
  - `func (e *Engine) Reserve()`: under `e.mu`, waits on `e.cond` while `len(e.queue)+e.reserved >= max(1, e.maxQueue/2) && !e.closing`, then `e.reserved++`. The `max(1, …)` keeps `SetMaxQueue(1)` working (`TestAddWaitNeverSkips`, serve's `TestImportUnderTinyQueue`).
  - `func (e *Engine) AddReserved(r record.Record)`: under `e.mu`: `e.reserved--`, `e.added++`; if closing `e.committed++` and return; else append, `Broadcast`. Never skips.
  - `func (e *Engine) Unreserve()`: `e.reserved--`, `Broadcast`.
  - `func (e *Engine) PauseWriter() (resume func())`: takes `wmu` (for tests, like `SetMaxQueue`).
  - `func (e *Engine) Queued() int`: `len(e.queue)` under `e.mu` (for tests).
  - New field `reserved int` beside `queue`.
  - `Engine.AddWait` and `add`'s `wait` parameter are removed. `Add` keeps skipping only at `maxQueue`.
- `Store.add(r, received, day, wait)` keeps its signature. With `wait`, it calls `s.e.Reserve()` **before** `s.mu.Lock()`, uses `s.e.AddReserved` as `put`, and a deferred `s.e.Unreserve()` runs if it returns without calling `put`.

- [ ] **Step 1: Write the failing tests**

`internal/duckstore/engine_test.go`:
- `TestReserveLeavesLiveHalf`: memory engine, `SetMaxQueue(10)`, `resume := e.PauseWriter()`. Three goroutines each loop `e.Reserve(); e.AddReserved(rec)` 50 times. Poll until `e.Queued() == 5` (bounded 5 s). Then 5 calls to `e.Add` each return (done channel) within 1 s, and `e.Queued() == 10`. A 6th `e.Add` is skipped (`e.skipped == 1`). `resume()`, `e.Sync(time.Minute)`. Stored count = 150 + 5.

`internal/store/store_test.go`:
- `TestLiveAddNotBlockedByAddWait`: `New(ModeLive)`, `SetMaxQueue(10)`, `resume := s.e.PauseWriter()`. Three goroutines `s.AddWait` 100 records each. Poll until `s.e.Queued() == 5`. Five `s.Add` calls each return within 1 s (before the change they block on `s.mu` forever). `resume()`, `Flush`. `mustInfo(t, s).Count == 305`.
- `TestIDOrderWithWaitingProducer`: writer running, `SetMaxQueue(8)`. One goroutine `s.AddWait`s 2,000 records while the test `s.Add`s 500. After `Flush`, `SELECT _id FROM memory.main.records ORDER BY rowid` (on `s.e.DB()`) is strictly increasing.
- `TestFillOrderWithWaitingProducer`: as `TestBackfillLeading` (`store_test.go:63`), but with a goroutine saturating `s.AddWait` (`SetMaxQueue(8)`). Three leading untimed live records followed by a timed one all end with the timed one's time.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/duckstore/ ./internal/store/ -run 'TestReserveLeavesLiveHalf|TestLiveAddNotBlockedByAddWait|TestIDOrderWithWaitingProducer|TestFillOrderWithWaitingProducer' -count=1`
Expected: the build fails (no `Reserve`/`PauseWriter`/`Queued`). Once they exist but before `Store.add` changes, `TestLiveAddNotBlockedByAddWait` fails on its 1 s timeout.

- [ ] **Step 3: Implement the engine methods and the `Store.add` change**

Update `Engine.Add`'s and `AddWait`'s doc comments: there is no engine `AddWait` any more. Store's `AddWait` now waits before taking `s.mu`.

- [ ] **Step 4: Run the focused tests with the race detector, plus the existing ones that use tiny queues**

Run: `go test -race ./internal/duckstore/ ./internal/store/ ./internal/serve/ -run 'TestReserveLeavesLiveHalf|TestLiveAddNotBlockedByAddWait|TestIDOrderWithWaitingProducer|TestFillOrderWithWaitingProducer|TestAddWaitNeverSkips|TestReplayNeverSkips|TestImportUnderTinyQueue|TestImportAnswersAfterCommit|TestSkippedRecordsAreLost' -count=1`
Expected: PASS.

- [ ] **Step 5: Write D-058**

`## D-058 Waiting producers reserve queue room before s.mu`, in D-057's shape (Date 2026-12-25; Decision; Why; Alternatives; Would reopen it):
- Decision: `Store.AddWait` (spool adoption, replays, the text upgrade, imports until Part 2) reserves a queue slot before `s.mu`, and reservations stop at half the queue. Live `Add` still skips only at the full queue.
- Why: waiting under `s.mu` blocked every live `Store.Add`, and an SDK whose OTLP request timed out dropped its batch. The ordering rule (records reach the writer in id order and in order with `SetTime`) is kept.
- Alternatives: relaxing the order (numbering outside `s.mu`). Rejected: a day the writer already closed would send records to memory only.

- [ ] **Step 6: Commit**

```bash
git add internal/duckstore/engine.go internal/duckstore/engine_test.go internal/store/store.go internal/store/store_test.go docs/DECISIONS.md CLAUDE.md
git commit -m "fix(store): waiting producers reserve queue room before s.mu"
```

---

## Part 2 — imports build Parquet in a scratch file

### Task 2: Measure the read cost of today's import files

**Files:**
- Create: `internal/duckstore/import_cost_test.go`
- Modify: `internal/duckstore/archive.go` (`archiveSelects` `:154-200`: the `g.overlap` branch at `:190-192` skips the `NOT IN` when the new test field `noHotFilter` is set)
- Modify: `internal/duckstore/engine.go` (the test field `noHotFilter bool` beside `failHotDays`)

**Interfaces:**
- Produces: the measured numbers, written in the test's doc comment and in the runner's one-line result. Task 2b runs only if either query's median rises by more than 50 ms.

- [ ] **Step 1: Write `TestImportFilesReadCost`**

Skip unless `LOGHORN_SPEED` is set, as `TestSpeedAtScale` does (`internal/store/bench_test.go:31`). Setup:
- `openFiles(t, dir, nil)`. Add 200,000 hot rows of today (`archDay`): a mix of logs and spans, `_test` true, ids `archDay<<32 + 1…`. Then `Sync`.
- Build one test-tagged Parquet of about 14 MB (wide spans, ~3 KB `_raw`) with `exportParquet` from a scratch table. Copy it 19 times with `COPY (SELECT * REPLACE (_id + <k * 4096 * 50> AS _id) FROM read_parquet(f)) TO …` so the 20 files' id ranges interleave with the hot ids.
- Append the 20 as `archiveFile{first: archDay, last: archDay, tag: tagTest, gen: 100+k, path, bytes}` straight to `e.arch.files` (bypassing `markSuperseded`, which would supersede all but one until Task 4). Then rebuild the views under `schemaMu`.

Queries, each timed as the median of 5 runs, with `e.noHotFilter` false and then true (rebuild the views between):
- Dedup, the predicates `store.StoredSpansSQL` lowers to: `SELECT span_id FROM memory.main.all_test_records WHERE _source = 'otel' AND span_id IN (<40 ids from the files>) AND _ts >= ? AND _ts < ?` over a 2 h window.
- Page, `timeBound`'s first step: `SELECT _time FROM memory.main.all_test_records WHERE _source = 'otel' ORDER BY _time DESC LIMIT 1 OFFSET 99`.

Print `t.Logf("dedup %v → %v, page %v → %v", …)`.

- [ ] **Step 2: Run it**

Run: `LOGHORN_SPEED=1 go test ./internal/duckstore/ -run '^TestImportFilesReadCost$' -count=1 -v -timeout 30m`
Expected: PASS with the four times logged. Without `LOGHORN_SPEED`: SKIP.

- [ ] **Step 3: Record the result**

Put the four medians and the machine (`sysctl -n machdep.cpu.brand_string` / RAM) in the test's doc comment, and state "Task 2b needed" or "not needed" in the result line.

- [ ] **Step 4: Commit**

```bash
git add internal/duckstore/import_cost_test.go internal/duckstore/archive.go internal/duckstore/engine.go
git commit -m "test(duckstore): measure the hot anti-join over today's import files"
```

### Task 2b: Narrow the hot filter per file (only if Task 2 measured over 50 ms)

Run this task only when Task 2's result says "needed". Otherwise the runner reports "skipped: Task 2 measured under 50 ms" and changes nothing.

**Files:**
- Modify: `internal/duckstore/archive.go` (`archiveFile` `:28-36`, `listArchives` `:84-116`, `archiveSelects` `:154-200`)
- Modify: `internal/duckstore/commit.go` (`writeCommit` `:341-342`, where `added` entries are built)
- Test: `internal/duckstore/archive_test.go`, `internal/duckstore/import_cost_test.go`

**Interfaces:**
- `archiveFile` gains `minID, maxID int64` (0, 0 = unknown), read from the file's Parquet statistics (`parquet_metadata`, column `_id`) when it is listed or added.
- In an overlap group, each file with known bounds gets its own `SELECT … FROM read_parquet([f]) WHERE _id NOT IN (SELECT _id FROM <hot> WHERE _id BETWEEN minID AND maxID)`. A file with unknown bounds keeps the whole-set filter.

- [ ] **Step 1:** Add `TestPerFileHotFilterReadsOnce` to `archive_test.go`: a hot row whose `_id` sits inside one file's range, and the same id also in that file. Expect the views to read it once. A hot id outside every file's range leaves each file's rows all read.
- [ ] **Step 2:** Run `go test ./internal/duckstore/ -run 'TestPerFileHotFilterReadsOnce|TestUnknownHotDaysCountNothingTwice|TestArchiveMergesRowsLeftHot' -count=1`. Expect FAIL on the new test.
- [ ] **Step 3:** Implement the per-file filter.
- [ ] **Step 4:** Re-run the focused tests and `LOGHORN_SPEED=1 … -run '^TestImportFilesReadCost$'`. Expect PASS, with the new medians recorded in the cost test's comment.
- [ ] **Step 5:** Commit `internal/duckstore/archive.go internal/duckstore/commit.go internal/duckstore/archive_test.go internal/duckstore/import_cost_test.go`: `perf(duckstore): narrow the hot filter per archive file`.

### Task 3: Write path and export take a connection and an indexer

A refactor with no change in behaviour. It lets the sink (Task 5) and the publish (Task 6) run the same code on a connection other than `wc`.

Review: full

**Files:**
- Modify: `internal/duckstore/writer.go` (`write` `:26-42`, `writeRows` `:55-91`, `probe` `:95-107`, `writeTx` `:113-146`, `appendRows`/`appendTo` `:274-299`, `saveTallies`/`insertTallies` `:309-358`, `exec` `:385-391`)
- Modify: `internal/duckstore/instances.go` (`loadSession` `:432`, `loadTest` `:458`, `relabel` `:476`, `saveInstances` `:523-562`)
- Modify: `internal/duckstore/engine.go` (`open` `:193`, the indexer's loaders)
- Modify: `internal/duckstore/export.go` (`exportParquet` `:48`, `exportBounds` `:128`)
- Modify: `internal/duckstore/archive.go` (`compareRows` `:444`)
- Modify: `internal/duckstore/commit.go` (`writeCommit` `:304-370`)
- Modify: every other caller. Find them with `grep -n "writeTx\|appendTo(\|appendRows(\|saveTallies\|insertTallies\|saveInstances\|relabel(\|probe(\|exportParquet(\|exportBounds(\|compareRows(" internal/duckstore/*.go` (migrate, split, merge, archive and tests).

**Interfaces (produced; Tasks 5–7 rely on these exact names):**
- `func execOn(c *sql.Conn, q string, args ...any) error`. `e.exec(q, args...)` becomes `execOn(e.wc, q, args...)`.
- `func (e *Engine) writeTx(c *sql.Conn, ix *indexer, p *part, recs []record.Record) error`
- `func (e *Engine) appendTo(c *sql.Conn, catalog, table string, recs []record.Record, test []bool) error`; `appendRows(c *sql.Conn, p *part, recs []record.Record, test []bool) error`
- `func (e *Engine) saveTallies(c *sql.Conn, p *part, recs []record.Record) error`; `insertTallies(c *sql.Conn, p *part, tl tallies) error`
- `func (e *Engine) saveInstances(c *sql.Conn, p *part, rows []instRow) error`, with its upsert tail moved to `const instancesUpsert` (the `ON CONFLICT (kind, key, env_key) DO UPDATE SET …` text, including the coalesce list). Task 6 reuses it.
- `const fieldsUpsert = " ON CONFLICT DO UPDATE SET n = n + excluded.n, kinds = kinds | excluded.kinds"` (from `insertTallies` `:351`).
- `func (e *Engine) relabel(c *sql.Conn, p *part, m []markedProc) error`; `probe(c *sql.Conn, p *part) error`
- `func (e *Engine) loadSessionOn(c *sql.Conn, warn func(string), k pidKey) (pidSession, bool)`; `loadTestOn(c *sql.Conn, warn func(string), k procKey) bool`. `open` builds `e.ix` with closures over `e.wc` and `e.warnOnce`.
- `func (e *Engine) exportParquet(c *sql.Conn, src, path, opts string) error`; `exportBounds(c *sql.Conn, src string, rows int64) ([]int64, error)`; `compareRows(c *sql.Conn, src, dst string, attrs, once bool) error`
- `func (e *Engine) writeFiles(c *sql.Conn, dir string, out []newFile, commitJSON []byte) ([]archiveFile, error)`: `writeCommit`'s lines 324-361 (export each `out` as `<name>.tmp` with `kvMetadata(SchemaVersion, kvCommitKey, commitJSON)`, compare with the sources, check one row per `_id`, sync, chmod, sizes; remove the temporaries on failure). `writeCommit` keeps its name check, calls `writeFiles(e.wc, …)`, then writes the journal. `newFile.name` may be a temporary-free name or any name. `writeFiles` does not parse it, so Task 6 can pass gen-less `import-…` names.
- The engine methods that stay on `wc` (`write`, `writeRows`, `archiveDay`, merge, migrate) pass `e.wc, e.ix`. The test hooks `failWrites`, `rejectRow` and `failArchive` keep their meaning.

- [ ] **Step 1:** Refactor. No new test: behaviour is unchanged.
- [ ] **Step 2:** Run the whole package, which covers every caller: `go test ./internal/duckstore/ -count=1 2>&1 | tail -3` and `go vet ./internal/duckstore/`. Expect `ok`.
- [ ] **Step 3:** Commit the touched `internal/duckstore/*.go` files by name: `refactor(duckstore): writes and exports take a connection and an indexer`.

### Task 4: Import file names, superseded rule 1, the cap, and the collapse of closed days

Review: full

**Files:**
- Modify: `internal/duckstore/commit.go` (`archiveName` `:45-57`, `parseArchiveName` `:62-108`, `nextGen` `:160-175`, `writeCommit`'s name check `:309-319`)
- Modify: `internal/duckstore/archive.go` (`archiveFile` `:28-36`, `listArchives` `:99-103`, `archive` `:263-307`)
- Modify: `internal/duckstore/superseded.go` (`markSuperseded` `:31-63`, and the rule text in its comment `:12-30`)
- Modify: `internal/duckstore/cap.go` (`capVictim` `:83-103`, `enforceCap` `:111`)
- Modify: `CLAUDE.md` (the "Never publish or delete Parquet archive files by hand" bullet, `:383`: import files `.i<gen>` coexist, and only `archiveDay` replaces a day's files; the cap spares today)
- Test: `internal/duckstore/commit_test.go`, `internal/duckstore/superseded_test.go`, `internal/duckstore/cap_test.go`, `internal/duckstore/archive_test.go`

**Interfaces:**
- `func importArchiveName(day int, tag string, gen int) string` → `records-<YYYY-MM-DD>.<tag>.i<gen>.parquet`. Single day, tag `app`/`test` only.
- `parseArchiveName(name) (first, last int, tag string, legacyProducer bool, gen int, imported bool, ok bool)`: a last part `i<n>` sets `imported`. It requires three parts with a tag and one day. Update every caller (`listArchives`, `nextGen`, `writeCommit`, tests).
- `archiveFile.imported bool`, set by `listArchives`.
- `writeCommit` refuses an imported name (only a publish writes those, Task 6).
- `markSuperseded`: rule 1's `top` counts only single-day files that are **not** imported. An imported file is never in `top`, so it supersedes nothing. A lower-gen file of the day, imported or not, is superseded by a higher-gen non-imported single-day file. Rules 2–4 are unchanged and apply to imported files too.
- `func capVictim(files []archiveFile, today int) (archiveFile, bool)`: never picks a file with `f.last >= today`. `func (e *Engine) enforceCap(today int) error`, called from `archive(today)`.
- `func (e *Engine) collapseDays(today int, done map[int]bool) []int`: the closed days (`< today`) not in `done` with more than one current (not superseded) single-day file of one tag. `archive` builds `done` from the `closedDays` it exported. When `e.dest.file`, it calls `archiveDay(e.dest, d)` for each collapse day before `expireArchives`. `archiveDay` already takes every current single-day file of the day, imported ones included, and with no hot rows its source is just the files.

- [ ] **Step 1: Write the failing tests**
- `TestImportArchiveNameRoundTrip` (commit_test): `importArchiveName(archDay, tagTest, 7)` parses back with `imported`. `records-2025-11-23_2025-11-24.test.i7.parquet`, an untagged `…i7…` and `…app.i0…` are rejected. `nextGen` counts an `i` gen.
- `TestImportFilesCoexist` (superseded_test): files `{day D, app, g5}`, `{D, test, i6}`, `{D, test, i7}`. None is superseded. Add `{D, app, g8}` (an `archiveDay`): all three earlier files are superseded, and `{D, test, i9}` published after it is not.
- `TestCapSparesToday` (cap_test): over the cap with only today's files plus one older test file. Only the older one goes. Then a warning, no further eviction.
- `TestDayOfOnlyImportsCollapses` (archive_test): a file engine with no hot rows. Put three `importArchiveName(archDay, tagTest, g)` files (`exportParquet` of rows with `_test` true, disjoint ids) and one app import file in the archive dir, then reopen. `e.Archive(archDay+1)` leaves exactly one `.test.` and one `.app.` file for `archDay`, every row read once (`count(*) = count(DISTINCT _id)` = total), and no superseded warning at the next open.
- `TestRestartKeepsImportFilesCurrent` (archive_test): the same three files, reopened with today = `archDay`. No warning, nothing superseded, `_instances` stamp unchanged (no rebuild), no eviction under a cap smaller than their total.

- [ ] **Step 2:** Run `go test ./internal/duckstore/ -run 'TestImportArchiveNameRoundTrip|TestImportFilesCoexist|TestCapSparesToday|TestDayOfOnlyImportsCollapses|TestRestartKeepsImportFilesCurrent' -count=1`. Expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run those tests plus `go test ./internal/duckstore/ -run 'Superseded|Cap|Archive|Commit|Merge|Expiry' -count=1`. Expect PASS.
- [ ] **Step 5:** Commit the touched files: `feat(duckstore): import archive names that coexist within a day`.

### Task 5: The import sink writes into an attached scratch part

Model: opus
Review: full

**Files:**
- Create: `internal/duckstore/importsink.go`
- Modify: `internal/duckstore/tables.go` (`part` `:86-90`: add `imported bool`)
- Modify: `internal/duckstore/archive.go` (`hotIDs` `:203-209` skips imported parts, which also covers `hotDays` `:213`)
- Modify: `internal/duckstore/files.go` (`closeFiles` `:202-206` checkpoints `p.file || p.imported`)
- Modify: `internal/duckstore/engine.go` (fields `imp *ImportSink`, `impMu sync.Mutex`, test hook `failImport bool`)
- Test: `internal/duckstore/importsink_test.go`

Before writing code, re-list every loop over `e.parts` on this branch: `grep -n "e.parts" internal/duckstore/*.go`. On the base those are `archive.go:204,494`, `cap.go:187`, `files.go:117,202`, `spanbound.go:21-23`, `tables.go:123`, `writer.go:373`. Place each one, and say in the commit body where each landed:
- Skip imported parts: `hotIDs`/`hotDays` (explicit `!p.imported`). `applyFill` (`writer.go:373`) needs no change: an import part has `writable: false`. Likewise `expireTallies` (`archive.go:494`) and `dropInstances` (`cap.go:187`): they need `file && writable`.
- Include imported parts: `rebuildViews` (`tables.go:123`), `MaxSpanDuration` (`spanbound.go:23`), `closeFiles` (`files.go:202`, changed as above).
- `closedDays`, `relabelHot` (`split.go:188`), `EnsureInstances`/`rebuildSource` and `commit`'s hot delete use `e.dest` only, so nothing changes there.

**Interfaces (produced):**
- `const ImportDir = "duckdb-import"` (in `e.files.Dir`). A scratch file is `import-<n>.duckdb`, with `n` one more than the largest in the folder or given out this run. Alias `import_<n>`.
- `type importPart struct { p *part; n int; path string; rawBytes int64; closed bool }`, with `p = &part{alias: "import_<n>", imported: true}` (`writable: false`, `file: false`).
- `type ImportSink struct { e *Engine; mu sync.Mutex; c *sql.Conn; ix *indexer; open *importPart; pending []*importPart; running int; closed bool; idle *time.Timer; warned map[string]bool }`. Its conn comes from `e.db.Conn(bg)`. `ix = newIndexer(…loadSessionOn(k.c, k.warnf, …), …loadTestOn(k.c, k.warnf, …))`, with `runAttrs` copied from `e.ix.runAttrs` under `wmu`. `k.warnf` warns once per first line through `e.warn`.
- `func (e *Engine) Import() (*ImportSink, error)`: an error when `e.files == nil`, or after `closeImports`. Creates the sink on first use (under `e.impMu`), counts a request begun (`running++`), and stops the idle timer (Task 6).
- `func (k *ImportSink) Write(recs []record.Record) (refused int, err error)`: under `k.mu`.
  - With no open part, it opens one (`openPart`): `os.MkdirAll(ImportDir)`. On `k.c`, `ATTACH`, then `tableDDL`/`fieldsDDL`/`instancesDDL` with the part's refs. Then, under `wmu` then `schemaMu`, it appends to `e.parts`, calls `rebuildViews` and bumps `e.version`.
  - It then holds `e.schemaMu.RLock()` while it runs `e.writeTx(k.c, k.ix, ip.p, recs)`. On failure it retries one record at a time with `writeTx`. A record refused alone is counted in `refused`. After a refused record, `e.probe(k.c, ip.p)`: if the probe fails, `Write` returns the error (the file is at fault). It never calls `fileFailed`, never touches `e.dest`, and never writes `e.mem`.
  - After a write: `ip.rawBytes += Σ len(r.Raw)`, `e.version.Add(1)`. If `ip.rawBytes >= importBatchBytes`, `k.rotate()`.
- `func (k *ImportSink) rotate()` (sink mutex held): `open.closed = true`, move it to `pending`, `open = nil`. Task 6 starts the publish here.
- `func (k *ImportSink) Done()`: `running--`. Task 6 adds the idle timer.
- `var importBatchBytes int64 = 256 << 20`.
- Test hook `failImport`: `writeTx` and `probe` on an imported part fail with "import write refused (test)".

- [ ] **Step 1: Write the failing tests** (`importsink_test.go`, file engines from `openFiles`)
- `TestImportRowsVisibleAtOnce`: `Write` 10 test spans and 10 logs of today. `all_test_records` counts 20 right after `Write` returns. `hotCount(t, e) == 0`. `loghorn_db.main._instances` and `_fields` have no rows. `memory.main.all_instances` has the import's rows.
- `TestImportPartNotHot`: a test archive file of today is in the listing and the only rows of today are in an import part. `e.archiveSelects(tagTest)` holds no `NOT IN`.
- `TestImportLeavesFillsAndExpiryAlone`: `applyFill` with an id in the part leaves the part's row untouched. `expireTallies` deletes nothing from the part's `_fields`.
- `TestImportSpanBound`: a 90 s imported span raises `MaxSpanDuration` to ≥ 90 s.
- `TestImportRefusedRecordSkipped`: `rejectRow` refuses one of 5 records. `refused == 1`, 4 stored, `e.Failed()` false, `e.dest.file` true.
- `TestImportFailingPartFailsWrite`: `failImport = true`. `Write` returns an error. Live `e.Add`+`Sync` still lands in `loghorn_db`, and `e.Failed()` is false.
- `TestImportDoesNotBlockWriter`: `Write` 20,000 records in a goroutine while the test `Add`s 1,000 live records with `Sync`. Both complete, and the live rows are in `loghorn_db`.
- `TestImportPartCheckpointedAtClose`: after `Write` and `e.close(e.closeFiles)` with no publish (Task 6 adds publish to `Close`; this test calls the inner `close`), `import-1.duckdb` exists and no `import-1.duckdb.wal` remains.
- `TestImportRotatesAtBatchBytes`: with `importBatchBytes = 1000`, two `Write`s of 800 raw bytes each go to two parts (`import_1` and `import_2` both in `e.parts`).

- [ ] **Step 2:** Run `go test ./internal/duckstore/ -run 'TestImport' -count=1`. Expect FAIL (no sink).
- [ ] **Step 3:** Implement `importsink.go` and the loop changes.
- [ ] **Step 4:** Run `go test -race ./internal/duckstore/ -run 'TestImport' -count=1` and `go vet ./internal/duckstore/`. Expect PASS.
- [ ] **Step 5:** Commit: `feat(duckstore): an import sink writing into attached scratch parts`.

### Task 6: Publish a scratch part as import files

Model: opus
Review: full

**Files:**
- Create: `internal/duckstore/importpublish.go`
- Modify: `internal/duckstore/commit.go` (`commitMeta` `:131-139`: add `Import string \`json:"import,omitempty"\``)
- Modify: `internal/duckstore/importsink.go` (triggers)
- Modify: `internal/duckstore/engine.go` (`Close` `:372-374` calls `closeImports` first; fields `importIdle time.Duration`, test hooks `stopImportAfter int`, `afterImportExport func()`)
- Test: `internal/duckstore/importpublish_test.go`

**Interfaces:**
- Consumes: Task 3's `writeFiles`, `execOn`, `instancesUpsert`, `fieldsUpsert`. Task 4's `importArchiveName`, `archiveFile.imported`. Task 5's `importPart`, `ImportSink`.
- `const importAppliedKey = "import-applied:"`. The `_meta` key is `importAppliedKey + strconv.Itoa(gen)`, with value `""`, in `loghorn_db.main._meta` (`MetaTable`; `noteSuperseded` creates the table at open).
- `func (e *Engine) publishImport(ip *importPart) error`, step for step (the spec's "Publishing a batch"):
  0. Under `wmu`: if `e.failed`, warn once ("loghorn: DuckDB: not publishing import <name>: the database file failed this run; it stays in duckdb-import/ and is published at the next start") and return nil, leaving the part attached and pending.
  1. On a connection of its own (`e.db.Conn(bg)`, closed after; the sink's conn keeps taking writes), with no engine lock: list `(day, test)` pairs with `SELECT DISTINCT _id >> 32, _test IS TRUE FROM <part>`. For each, a `newFile{name: "import-<n>.<YYYY-MM-DD>.<tag>.parquet", src: "SELECT <columnList> FROM <part.ref> WHERE _id >= lo AND _id < hi AND <_test IS NOT TRUE | _test>"}`. Call `writeFiles(conn, archiveDir, out, json(commitMeta{Import: "import-<n>.duckdb", Files: []string{}, Replaces: []string{}}))`. This leaves `<name>.tmp` files. Then the `afterImportExport` hook.
  2. Under `wmu`, then `schemaMu`: `gen := e.nextGen()`. Write the journal `commitMeta{Gen: gen, Files: <final names>, Replaces: []string{}, Import: "import-<n>.duckdb"}` with `writeJournal` (hook 1). Rename each `.tmp` to `importArchiveName(day, tag, gen)`, then `syncFile(dir)` (hook 2). Rewrite the journal with `Published: true` (hook 3). On a rename or sync failure, `unpublish` and return the error. The part stays pending.
  3. Still under both locks: `applyImport(ip, gen, added)`, one transaction on `wc`: `INSERT INTO loghorn_db.main._fields SELECT * FROM <part>._fields` + `fieldsUpsert`; `INSERT INTO loghorn_db.main._instances (instanceColumns) SELECT instanceColumns FROM <part>._instances` + `instancesUpsert`; the marker row; `COMMIT` (hook 4). Then remove `ip.p` from `e.parts`, append `added` (`imported: true`) to `e.arch.files` (`sortArchives`), `rebuildViews`, and `e.version.Add(1)`. Then the writer's indexer: for each `(kind, key)` in `SELECT kind, key FROM <part>._instances WHERE test`, set `e.ix.tests[procKey{kind, key}] = true`. For each pid row (`kind = record.IndexPid`), `delete(e.ix.sessions, pidKey{app, host, service, pid})`.
  4. `finishImport(gen int, scratch string)`: `DETACH`, `os.Remove` of the scratch file and its `.wal`, `syncFile(ImportDir)` (hook 5). Remove the journal and `syncFile(archiveDir)` (hook 6). Delete the marker row on `wc` (under `wmu`).
  The hooks `stopImportAfter == k` return `errStopped` at the points marked (hook k).
- Triggers (in `importsink.go`):
  - `rotate()` starts one background publisher if none is running: `go k.publishPending()`. It publishes `pending` parts one at a time, oldest first, taking `k.mu` only to pop the next one, never while holding `wmu`. A failed publish warns once and leaves the part in `pending`, retried at the next trigger.
  - `Done()`: with `running == 0`, `k.idle = time.AfterFunc(e.importIdle, k.idlePublish)`. `Import()` stops it. `idlePublish` rotates a non-empty open part when `running == 0`, then publishes pending.
  - `var defaultImportIdle = 30 * time.Second`, copied into `e.importIdle` at open (tests lower it).
  - `func (e *Engine) closeImports()`, called first in `Close`: it marks the sink closed (`Import`/`Write` then fail with "import: serve is stopping"), stops the timer, waits for the publisher, rotates the open part and publishes every pending part. Then `close(closeFiles)` checkpoints whatever is left.
- In this task, the engine's `Close` publishes. Task 5's checkpoint test keeps calling the inner `close`.

- [ ] **Step 1: Write the failing tests** (`importpublish_test.go`)
- `TestPublishMovesRowsToImportFiles`: `Write` 1,000 test records of today (2 apps), then `publishImport`. Views: same 1,000 rows (`count(*) = count(DISTINCT _id)`). `archive/records-<day>.test.i<gen>.parquet` exists. `duckdb-import/` is empty. `loghorn_db._fields` sums and `_instances` `n` sums equal the part's before. `hotCount == 0`. No `import-applied:*` row and no `commit-*.json` remain.
- `TestPublishTakesGenAfterExport`: with `afterImportExport` set to call `e.archive(archDay+1)` on a day archDay with one live hot row, then reopen. Every row of the import and the live row is read exactly once, and the import file is not superseded. This is Review Focus line 3. Add the same with a merge (`mergeArchives`) and with `enforceCap` running in the hook.
- `TestPublishRefreshesWriterIndexer`: the import marks process P a test. After publish, a live record of P (`e.Add`, `Sync`) is stored with `_test` true.
- `TestPublishSkippedWhenFileFailed`: `e.failed = true` (under `wmu`). `publishImport` returns nil, the part stays in `e.parts`, the scratch file stays, and one warning is given.
- `TestPublishAtBatchBytes`: `importBatchBytes = 1000`. One request (`Import`, several `Write`s, no `Done`) crosses it. The first part is published in the background while the second takes writes (wait for `duckdb-import/` to hold one file). Every record is read once. This is Review Focus line 2, the rotation half.
- `TestPublishWhenIdle`: `e.importIdle = 50 * time.Millisecond`. After `Write` and `Done`, within 5 s, `duckdb-import/` is empty and the import file is listed.
- `TestPublishAtClose`: `Write`, then `Close`. Reopen: an import file holds the rows, and `duckdb-import/` is empty.
- `TestPublishBatchAcrossMidnight`: one part with rows of days D and D+1, both tags. The publish makes 4 files sharing one gen.

- [ ] **Step 2:** Run `go test ./internal/duckstore/ -run 'TestPublish' -count=1`. Expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run `go test -race ./internal/duckstore/ -run 'TestPublish|TestImport' -count=1`, then `go test ./internal/duckstore/ -count=1 2>&1 | tail -3`. Expect PASS.
- [ ] **Step 5:** Commit: `feat(duckstore): publish import parts as Parquet, side tables applied once`.

### Task 7: Recovery at open: scratch files and import journals

Model: opus
Review: full

**Files:**
- Modify: `internal/duckstore/files.go` (`openFileEngine` `:59-83`: `e.attachImports()` after `attachFiles`, before `loadArchives`)
- Modify: `internal/duckstore/commit.go` (`recoverCommits` `:420-486`)
- Modify: `internal/duckstore/archive.go` (`listArchives` `:84-116`, `loadArchives` `:68-78`)
- Modify: `internal/duckstore/version.go` (`storedFiles` `:175`: adjust to `listArchives`' new return)
- Modify: `internal/duckstore/importpublish.go`, `internal/duckstore/importsink.go`
- Test: `internal/duckstore/importrecover_test.go`

**Interfaces:**
- `func (e *Engine) attachImports() error`: attaches every `ImportDir/import-<n>.duckdb` as an imported part (in `n` order), appends it to `e.parts`, and seeds the sink's next `n` above them. A file that can't be attached fails the open: `fmt.Errorf("%s: %w", path, err)`. That makes `OpenFiles` fail as `ready` does (`internal/store/open.go:116-130`).
- `func recoverCommits(dir string, files []archiveFile) ([]archiveFile, []commitMeta, error)`: a journal with `Import != ""` is not finished or undone here. It is returned in the second slice. Ordinary journals are unchanged. `listArchives(dir) ([]archiveFile, []commitMeta, error)` passes the slice through. `storedFiles` ignores it.
- `func (e *Engine) recoverImports(js []commitMeta) error`, called in `loadArchives` after `e.arch.files = files` and **before** `noteSuperseded`. That is before `EnsureInstances`, which `store.openWriter` calls later (`open.go:93`). For each journal:
  - Every `Files` name present, or `Published`: the batch is published. With no marker `import-applied:<Gen>`: `applyImport` from the attached part named `Import` (not attached and no marker → return an error naming it), then `finishImport`. With the marker: `finishImport` only (the scratch file may already be gone).
  - Otherwise: undo. Remove its present files from disk and from `e.arch.files`, sync, and remove the journal. The scratch part stays attached, to be published later.
  - Then delete every `import-applied:*` marker with no journal, and re-run `markSuperseded(e.arch.files)`.
- The imported parts still attached after recovery become the sink's `pending` (creating the sink). `start()` arms the idle timer when `pending` is non-empty, so they publish `importIdle` after open, or at `Close`.

- [ ] **Step 1: Write the failing tests** (`importrecover_test.go`). Each crash is `stopImportAfter = k` on a publish, then `e.close(nil)` (no `closeImports`, no checkpoint), then `openFiles` again.
- `TestImportCrashAtEveryStep`: table-driven over a crash in step 1 (an `afterImportExport` hook that returns `errStopped` after the temporaries exist) and over hooks 1–6. After reopen and a `Close`+reopen (to let the next publish run): every one of N rows read once (`count(*) = count(DISTINCT _id) = N`), `_fields` `n` sum = expected, `_instances` `n` sum = expected, `duckdb-import/` empty, no `commit-*.json`, no `import-applied:*`, no `*.parquet.tmp`. This is Review Focus line 4.
- `TestImportRecoveryBeforeInstancesRebuild`: crash at hook 3 (published, side rows not applied). Unstamp `_instances` (`unstampInstances`) before reopen. After open + `EnsureInstances`, `_instances` `n` sums are counted once.
- `TestImportScratchAttachFailsOpen`: overwrite `import-1.duckdb` with garbage. `OpenFiles` returns an error containing `import-1.duckdb`. This is Review Focus line 5, first half.
- `TestImportJournalWithScratchGone`: crash at hook 5 (scratch deleted, journal and marker left). Reopen finishes: no journal, no marker, rows once. This is Review Focus line 5, second half.
- `TestImportScratchIdsSeedMaxSeq`: crash with an unpublished part holding ids up to `archDay<<32 + 9000`. After reopen, `e.MaxSeq(archDay) >= 9000`.
- `TestImportUnpublishedPartReadAfterReopen`: a part with no journal is in the views after reopen, and publishes within `importIdle`.

- [ ] **Step 2:** Run `go test ./internal/duckstore/ -run 'TestImportCrash|TestImportRecovery|TestImportScratch|TestImportJournal|TestImportUnpublished' -count=1`. Expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run those tests with `-race`, plus `go test ./internal/duckstore/ -count=1 2>&1 | tail -3`. Expect PASS.
- [ ] **Step 5:** Commit: `feat(duckstore): recover import parts and journals at open`.

### Task 8: Imports number from id blocks; serve's `/import` uses the sink

Model: opus
Review: full

**Files:**
- Create: `internal/store/import.go`
- Modify: `internal/store/store.go` (constants beside `seqUnread` `:204`)
- Modify: `internal/recorder/recorder.go` (`Options` `:20-46`, `store` `:114-143`)
- Modify: `internal/serve/import.go` (`handleImport` `:24-77`, `importOne` `:79-104`)
- Modify: `CLAUDE.md` (the AddWait bullet `:139-142`: imports now go through `store.ImportRequest`, not `AddWait`)
- Test: `internal/store/import_test.go`, `internal/store/facets_test.go`, `internal/serve/import_test.go`

**Interfaces:**
- Consumes: `duckstore.(*Engine).Import`, `(*ImportSink).Write`/`Done` (Task 5), and `duckstore.MaxBatch`, a new exported `= maxBatch` in `engine.go`.
- `const importIDBlock = 4096`
- `func (s *Store) TakeIDs() (day, first, n int)`: under `s.mu`, `day = max(DayNumber(s.now()), s.liveDay)`, `s.liveDay = day`, `readSeq(day)` when `!s.seqRead[day]`, `first = s.seq[day] + 1`, `s.seq[day] += importIDBlock`, `n = importIDBlock`.
- `type ImportRequest struct { s *Store; sink *duckstore.ImportSink; day, next, end int; last time.Time; fallback string; buf []record.Record; refused int; err error }`
- `func (s *Store) BeginImport() (*ImportRequest, error)`: `s.e.Import()`, and `fallback` read under `s.mu`.
- `func (q *ImportRequest) Add(r record.Record, received time.Time)`. It takes a new block when `q.next > q.end`, or when `DayNumber(q.s.now()) > q.day` (a request across midnight drops its block). `r.Seq = q.day<<32 + q.next`. `AppKey` falls back to `q.fallback`. A zero time sets `TimeInherited` and takes `received`, else `q.last`. A time that `TimeFits` sets `q.last`; one that doesn't is stored untimed, with no fill. It never touches `s.last`/`s.pending`. When `len(q.buf) == duckstore.MaxBatch`, it writes the buffer (`sink.Write`), adds `refused`, and keeps the first error (later `Add`s then drop).
- `func (q *ImportRequest) Flush() (refused int, err error)`: writes the rest. `func (q *ImportRequest) End()`: `sink.Done()` (the request's block is dropped with it).
- `recorder.Options` gains `Import *store.ImportRequest` (doc: when set, stored records go to it, not to `Store`). `store()` checks `r.o.Store != nil || r.o.Import != nil`, and with `Import` set calls `r.o.Import.Add(rc, received)`.
- `handleImport`: `req, err := s.st.BeginImport()`. On an error, 503 with "import: " + the error. `defer req.End()`. The recorder gets `Import: req` (no `Store`, no `Wait`). `importOne` stores spans with `req.Add(sp, s.o.Now())`. At the end, and on an early end, `refused, err := req.Flush()`. An error answers 500 `"import: storing failed: " + firstLine(err)`. Otherwise `res.Skipped += refused` and 200. Update the comment `:24-27`: the answer follows the sink's commit, not `Store.Flush`.

- [ ] **Step 1: Write the failing tests**

`internal/store/import_test.go`, file stores (`Open(Options{Mode: ModeLive, Dir: t.TempDir(), Now: clock, …})`):
- `TestImportBlocksFollowArrival`: live `Add` ×3, then a request `Add`s 10, then live `Add` ×1, all `Flush`ed. Ids: live 1–3, import 4–13, live 4100 (past the block). A second request starts at 4101+, above every earlier id.
- `TestConcurrentRequestsOwnBlocks`: two requests interleave `Add`s. Their ids are disjoint, each within its own blocks.
- `TestImportBlockAcrossMidnight`: the clock moves to D+1 mid-request. The later records carry day D+1, and the next live record of D+1 is above them.
- `TestImportTimeStateIsItsOwn`: an import `Add`s a record of 2026-01-01 then one with no time and zero `received`, which takes 2026-01-01. Then a live `Add` with no time and `received = now` gets `now`, not 2026-01-01. A live record with no time and zero `received` after that takes the previous live time. This is the bug on `main` the spec names.
- `TestImportIdsAboveAfterRestart`: import (published at `Close`), reopen. The next live id and the next `TakeIDs` block are above the import's largest id.

`internal/store/facets_test.go`:
- `TestDefaultFocusFollowsArrival`: live run in env A, then import in env B (test mode, same app): `DefaultFocus` picks B. Live run in A again: A. A second import in env C: C. A later live run in A: A.

`internal/serve/import_test.go`:
- `TestImportSeenRightAfterAnswer`: after `postImport` returns 200, `records(s)` holds every line. After the idle publish (`importIdle` lowered through the store's engine), the same count, and `duckdb-import/` is empty.
- `TestImportRefusedRecordCounted`: a body with one record the sink refuses (test hook) → 200, `res.Skipped == 1`.
- Update `TestImportAnswersAfterCommit` (`:151`) to assert the rows are readable right after the 200. `Synced` no longer covers imports. Keep `TestImportUnderTinyQueue` passing as it is.

- [ ] **Step 2:** Run `go test ./internal/store/ ./internal/serve/ -run 'TestImport|TestConcurrentRequestsOwnBlocks|TestDefaultFocusFollowsArrival' -count=1`. Expect FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run the same with `-race`, then `go test ./internal/store/ ./internal/serve/ ./internal/recorder/ -count=1 2>&1 | tail -5`. Expect PASS.
- [ ] **Step 5:** Commit: `feat(store): imports number from id blocks and write through the sink`.

### Task 9: `-gh-since` downloads newest first, stores oldest first

**Files:**
- Modify: `cmd_import_store_gh.go` (`storeSince` `:118-188`, `storeGHRun` `:234-351`, `storeJob` `:372-402`)
- Test: `cmd_import_store_gh_test.go`

**Interfaces:**
- `type pendingJob struct { h sock.ImportHeader; logPath string; spans [][]byte; jobID int64 }`. `logPath` is a file in the temp folder holding `ghLogData`'s bytes, or "" for none.
- `type fetchedRun struct { run ghjob.RunRef; created string; jobs []pendingJob; root *pendingJob; res runStored }`
- `func fetchGHRun(run ghjob.RunRef, jobs []ghjob.Job, only int64, withRoot bool, o importOpts, path string, cfg config.Config, env cliEnv, dir string) (fetchedRun, error)`: `storeGHRun`'s current body up to each `storeJob` (dedup check, budget, rate limit, warnings), writing each job's log to `dir` instead of sending it. It returns `errRateLimit` with `res.left` as today, and the fetched run alongside.
- `func sendGHRun(f fetchedRun, path string, cfg config.Config) (runStored, error)`: `storeJob` for each job (reading `logPath`), then the root. It uses the same error texts as today (`storeFailure`, the root's message).
- `storeGHRun` keeps its signature (`storeGH` `:85` is unchanged): `os.MkdirTemp("", "loghorn-import-")`, `fetchGHRun`, `sendGHRun`, and a deferred `os.RemoveAll`.
- `storeSince`: one `os.MkdirTemp`, with a deferred `os.RemoveAll`. The loop runs as now (newest first, `budget.full()`, `windowJobs`), collecting `fetchedRun`s. It breaks on the rate limit, recording the stop, and on another error. Then it sorts by `created` ascending (ties by run ID ascending) and sends each run with `sendGHRun`, adding up the totals. It prints `rateLimitStop` (exit 1) or the error after sending, and otherwise the summary as now. The doc comment says download newest first, store oldest first.

- [ ] **Step 1: Write the failing tests**
- `TestImportSinceStoresOldestFirst`: the stub's two runs (900 newer, 901 older; check `withStubGH`'s `created_at`s). After import, `query -sql "SELECT … FROM spans ORDER BY _id"` (with `-tests`) lists every span of the older run before every span of the newer one.
- `TestImportSinceBudgetStoresNewestOldestFirst`: as `TestImportSinceBudgetSpansWindow` (`:301`), with `TMPDIR` (and `TMP` on Windows) in the command's env set to a fresh `t.TempDir()`. The stored run is the newest. The temp dir is empty after the command.
- Update `TestImportSinceRateLimit` (`:325`): the jobs downloaded before the stop are stored, and the message is unchanged.
- [ ] **Step 2:** Run `go test . -run 'TestImportSince|TestImportGH' -count=1`. Expect FAIL on the new ones.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Re-run the same command. Expect PASS.
- [ ] **Step 5:** Commit `cmd_import_store_gh.go cmd_import_store_gh_test.go`: `feat(import): store a -gh-since window oldest first`.

### Task 10: Acceptance at scale, D-059, docs

**Files:**
- Create: `internal/store/import_scale_test.go`
- Modify: `cmd_import_store_gh_test.go` (or the root e2e test file holding `newServeEnv` users)
- Modify: `docs/DECISIONS.md` (D-059 after D-058), `docs/PROJECT_STATUS.md` (one line on the import path), `CLAUDE.md` (a `duckstore` bullet: imports write scratch parts in `duckdb-import/`; `publishImport` is the only writer of `.i<gen>` files; the lock order sink → `wmu` → `schemaMu`)

**Interfaces:** consumes `Store.BeginImport`, `ImportRequest` (Task 8) and the bench RSS helpers in `internal/store/bench_rss_other_test.go`.

- [ ] **Step 1: Write `TestImportAtScale`** (skip unless `LOGHORN_SPEED`). A file store. Synthesize one build of about 212 MB of `_raw` (job log lines and spans, as GitHub imports make them, `_test` true; `LOGHORN_SPEED_N` scales it). Import it five times on one day through `BeginImport`. The second to fifth runs first query `StoredSpansSQL` for the build's job span ids and skip every id it returns. Meanwhile one goroutine `Add`s live records at 1,000/s and records each `Add`'s latency. Assert and log:
  - `loghorn.duckdb` grows by under 1 MB (after `CHECKPOINT`).
  - `duckdb-archive` grows about 14 MB, from the first import only.
  - `duckdb-import/` is empty after `Close`.
  - Peak RSS ≤ the engine's memory limit + 512 MiB.
  - Imports 2–5 store 0 records.
  - No live record skipped.
  - The live `Add`'s max latency ≤ the same goroutine's max with no import + 50 ms.
- [ ] **Step 2: Write `TestImportFilesSurviveRestart`** (root package, `newServeEnv`/`withStubGH`). Import a run, stop serve, import the second run, restart serve. Serve's log has no "superseded" warning and no "indexing runs" line. `ghCounts` is unchanged across the restart. A day of only imports collapsing to one file per tag is Task 4's `TestDayOfOnlyImportsCollapses`; don't repeat it here.
- [ ] **Step 3:** Run `go test . -run '^TestImportFilesSurviveRestart$' -count=1`, then `LOGHORN_SPEED=1 go test ./internal/store/ -run '^TestImportAtScale$' -count=1 -v -timeout 60m`. Expect PASS. Put the logged sizes, RSS and latencies in D-059.
- [ ] **Step 4: Write D-059**, `## D-059 Imports publish from scratch files and number from blocks of the live counter`, in D-057's shape:
  - Decision: an import's rows go to a scratch DuckDB file in `duckdb-import/` and are published as `.i<gen>` Parquet files. Its ids come from blocks of 4,096 of the live counter, one request at a time, so ids follow arrival. A multi-run `-gh-since` import downloads newest first and stores oldest first.
  - Why: the 212 MB / 14 MB figures; "latest" means arrival (the user); the scale numbers from Step 3; the read-cost result from Task 2 (and 2b if it ran).
  - Alternatives: A (through the writer, then archived) and C (rewrite one file per day), as the spec gives them.
  - Would reopen it: a reader that needs contiguous ids, or a day's import files measured over 50 ms on a query.
- [ ] **Step 5:** Commit `internal/store/import_scale_test.go`, the e2e test file, `docs/DECISIONS.md`, `docs/PROJECT_STATUS.md` and `CLAUDE.md`: `test(import): imports at scale and across restarts; D-059`.

---

## Spec coverage (for the final reviewer)

| Spec item | Task |
|---|---|
| Part 1: `Reserve`/`AddReserved`/`Unreserve`, `Store.add`, tests | 1 |
| D-058 | 1 |
| Read cost measured, narrowed past 50 ms | 2, 2b |
| `writeTx` etc. take connection and indexer; loaders take a connection | 3 |
| `.i<gen>` names, rule 1 narrowed, cap spares today, collapse without hot rows | 4 |
| Import part in `e.parts`, `imported` flag, placement of every `e.parts` loop | 5 |
| `Engine.Import`, sink's own connection, indexer, write-failure rule | 5 |
| `PublishImport` steps 0–4, marker, indexer refresh, triggers (256 MiB, 30 s, stop) | 6 |
| Gen taken after export (midnight race) | 6 |
| Recovery: re-attach before `MaxSeq`, attach failure fails open, journal rules, before `noteSuperseded`/`EnsureInstances` | 7 |
| `Store.TakeIDs`, block per request, day change, own time state, `AppKey` fallback, recorder interface | 8 |
| Done-when "query right after the 200 sees its rows, and after publish" | 8 |
| Done-when default focus follows arrival | 8 |
| `-gh-since` download newest first, store oldest first, temp folder removed | 9 |
| Done-when five imports at scale; live run unaffected | 10 |
| Done-when restart keeps import files current; one `.test.` file after archiving | 4, 10 |
| Done-when crash at each publish step | 7 |
| D-059 | 10 |

Builder-level choices settled here (the spec left them open, or this plan departs from its wording on purpose):
- `writeTx` stays one function, with the connection and indexer as parameters (Task 3).
- The recorder gets a second field, `Options.Import` (Task 8).
- Per-request buffering, time state and blocks live in `store.ImportRequest`. The `duckstore` sink takes whole batches (`Write`), so a refused record counts in its own request's result. The spec's `ImportSink.Add`/`Flush` map to `ImportRequest.Add`/`Flush`.
- The publish runs on a connection of its own, not the sink's: a `*sql.Conn` isn't safe for concurrent use, and the sink keeps writing during a publish.
- The publish trigger lives in the engine, with `importIdle` and `importBatchBytes` as package-level test knobs, not settings.
- An import part is `writable: false, file: false, imported: true`. `applyFill`, `expireTallies` and `dropInstances` then skip it through their existing checks, and only `hotIDs` and `closeFiles` need an explicit `imported` test.
- A record refused by the scratch part is added to `ImportResult.Skipped`, with no new field.
