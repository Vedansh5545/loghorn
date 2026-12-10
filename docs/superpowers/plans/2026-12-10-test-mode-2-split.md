# Test Mode — Plan 2 of 2: split storage, simpler eviction, v5 migration finish

> **For agentic workers:** REQUIRED SUB-SKILL: Use orchestrating-plans (one task-runner subagent per task, each dispatching its own fresh reviewer) to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** App and test records go to separate Parquet files, eviction takes test files first, queries read a per-mode view, and the v5 upgrade carries every existing record over: the process rule applied to old rows (hot and archived) and every mixed archive split into app and test files, verified end to end on a store built by the pre-change binary.

**Architecture:** Archive names carry a tag (`.app.` / `.test.`); producer files and the fairness rule go. `rebuildViews` builds `all_app_records`, `all_test_records` and their union `all_records`. The v5 `Migrate` step from plan 1 (per-file columns) gains a store-wide finish that runs after every file is at 5: it computes test processes from the stored rows with the index rebuild's own SQL, relabels hot rows, and splits mixed archives in split groups, one `commit` each; it resumes after a crash.

**Tech Stack:** Go (cgo, DuckDB), Parquet via `exportParquet`.

**Spec:** `docs/superpowers/specs/2026-12-10-test-mode-design.md` (Part 3, Measurement). Plan 1: `docs/superpowers/plans/2026-12-10-test-mode-1-mode.md` (must be complete first).

## Global Constraints

- Everything in plan 1's Global Constraints holds (worktree path, `CLAUDE.md`, single plain git commands, no heredocs mentioning git, never `XDG_CONFIG_HOME`, `HOME` at a temp dir, Node 24 PATH prefix for `TestColumnsJS`, no private app names, commit trailer below).
- **No second schema bump.** `SchemaVersion` stays 5; the finish is part of the v5 step.
- Every archive change goes through `commit` (journal, view swap, recovery). Every Parquet write goes through `exportParquet`. Dedup and sort narrow rows only (`_id`, hashes, file names), never `_raw`/`attributes`. Scans over `attributes` walk bounded `_id` ranges.
- A merge consumes every current same-tag file its range overlaps (`mergeGroups`), so `markSuperseded` can tell from names alone what was replaced.
- Tests never touch the real serve or data folder. The manual checks of Task 5 run a scratch serve with `LOGHORN_DATA_DIR`, `LOGHORN_SOCKET` (under `/tmp`), `LOGHORN_ALLOW_AGENT=1` and a temp `HOME`, and only ever **read** the user's real data folder to copy it.
- Commit messages end with:
  ```
  Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
  Claude-Session: https://claude.ai/code/session_01BwT7CJtv4oDVc6taBs5XQS
  ```

## Decisions this plan makes (spec left them open)

- **Tags in code:** `archiveFile.tag` is `"app"`, `"test"` or `""` (mixed). `archiveFile.legacyProducer` is true for a 12-hex producer name (mixed too): rules 2 and 3 never apply to it, as today, because merges never consumed producer files.
- **New files are always tagged.** `writeCommit` refuses a name without a tag. Test fixtures that need mixed files write them with `exportParquet` and `archiveName(…, "", …)` directly.
- **markSuperseded**: rule 1 (single-day, higher gen) across all tags; rules 2 and 3 only between files of one tag, legacy producer files excluded; new rule 4: a mixed file is superseded when a tagged file of higher gen contains its whole range.
- **Cap classes:** app and mixed files form one class for the cap (the newest file of that class is kept); test files are the other.
- **Usage:** `Usage{Bytes, Cap int64; KeepDays int; Tags []TagUsage}`, `TagUsage{Tag string; Bytes int64; Oldest int; Capped bool}`, tags in order `app`, `test`, `mixed` (present ones only, superseded files left out).
- **Process set for old rows is computed from the rows**, not read from the old `_instances`: after the per-file step every row's `_test` is its own mark, so "a `dev/test` row in the old index" and "a `deployment.environment.name = 'test'` record" are both "a row with `_test`". `keyedSQL` (the rebuild's own process assignment) gives each row its `(kind, key)`; this works whatever state the old index is in (missing, unstamped, pre-`env_key`).
- **Split groups are overlap chains over all current files of any tag** that contain at least one mixed file (not only mixed files): any current file the group's outputs could supersede by rules 1–3 is then inside the group. Outputs: per distinct range of the group's files, an `.app.` and a `.test.` file (each only when it has rows), all at one gen. A row duplicated across the group's files goes to the range of its highest-gen file.
- **When the finish runs:** in `Migrate`, after the per-file loop, whenever the DuckDB file's `_meta` has `test_split = pending` (written with the v5 stamp by the per-file step) or a current mixed archive exists. It deletes the key last. A new store never has the key.
- **Hot table split:** not in this plan. Task 5 measures; if the spec's threshold is crossed, the runner records the numbers and the orchestrator stops before the final review to ask the user (a follow-up plan).

## Review Focus

1. **A crash in the middle of the split** (after some groups committed, or inside a commit): the next start finishes it, the remaining mixed files are read with the `_test` filter meanwhile, and no row is lost or doubled — Task 4 `TestSplitResumesAfterCrash`, `TestSplitCommitStopped`.
2. **A day with both a shared and producer files, and a merged file with late days**: the group holds all of them, so rule 1/2 never hides a file the split didn't replace — Task 4 `TestSplitDayWithProducerFiles`, `TestSplitMergedWithLateDays`.
3. **A mixed file put back by hand after the split** (lost journal): superseded only when a later tagged file contains its range; otherwise read (filtered) and split at the next start — Task 1 `TestSupersededMixedRule4`, Task 4 `TestSplitHandRestoredMixed`.
4. **A store over its cap made only of test data, or only of app data**: the newest file of each class survives and the cap warns — Task 2 `TestCapOrder`.
5. **Row counts across the whole upgrade on a real-shaped store** (pre-change binary, producer files, merges, late days, a test process split across midnight): app + test after = total before — Task 4 `TestMigrateV4StoreToV5EndToEnd`, Task 5 manual check.

---

### Task 1: Tagged archives — export split by `_test`, no producer files, merge and supersede by tag

**Review: full** (archive commits, supersede rules: data loss risk). Model: default.

**Files:**
- Modify: `internal/duckstore/commit.go` (`archiveName`, `parseArchiveName`, `isProducerKey` kept for legacy names, delete `producerKey`, `producerID`, `kvProducerKey`, `newFile.producer`, `writeCommit` name check and kv)
- Modify: `internal/duckstore/archive.go` (`archiveFile`, `archiveState` loses `names`, `listArchives`, `archiveDay`; delete `heavyProducers`, `heavyProducer`, `heavyRows`, `DefaultHeavyRows`; `archive()` drops `loadProducerNames`)
- Modify: `internal/duckstore/files.go` (`FileOptions.HeavyRows` deleted)
- Modify: `internal/duckstore/superseded.go` (`markSuperseded`), `internal/duckstore/merge.go` (`mergeArchives` buckets, `mergeGroup` name)
- Modify: `internal/duckstore/migrate.go:239` (`archiveKV` no longer asks for `kvProducerKey`)
- Test: `internal/duckstore/archive_test.go`, `superseded_test.go`, `merge_test.go`, `commit_test.go`, `files_test.go` (rewrite producer cases)

**Interfaces:**
- Produces:
  - `const tagApp = "app"`, `tagTest = "test"`; `func tagOf(test bool) string`.
  - `func archiveName(first, last int, tag string, gen int) string` — `records-<first>[_<last>].<tag>.g<gen>.parquet`; tag `""` gives the untagged (mixed shared) form, for fixtures only.
  - `func parseArchiveName(name string) (first, last int, tag string, legacyProducer bool, gen int, ok bool)` — 3rd part `app`/`test` → tag; 12 hex → `legacyProducer`, tag `""`; untagged or legacy → tag `""`.
  - `archiveFile{first, last int; tag string; legacyProducer bool; gen int; path string; bytes int64; superseded bool}`.
  - `newFile{name, src string}`.
  - `archiveDay`: one commit writing `archiveName(day, day, tagApp, gen)` with `src WHERE NOT _test` and `…tagTest…` with `src WHERE _test`, each only when it has rows (one narrow count query `count(*) FILTER (WHERE _test)`, `… NOT _test` over `dedup` of `_id, _test`); replaces every current single-day file of the day, any tag.
  - `markSuperseded` rules as in Decisions.
  - `mergeArchives`: buckets keyed by `(tag, day / mergeBucketDays)` over tagged files; a week holding any current mixed file merges nothing (both tags); `mergeGroup` names `archiveName(first, last, g[0].tag, gen)`.

- [ ] **Step 1: Write failing tests**

```go
// archive_test.go
// TestExportSplitsByTest: day d with 3 app rows and 2 test rows (_test true) -> after Archive(d+1) the
// archive dir holds records-<d>.app.g<N>.parquet (3 rows) and records-<d>.test.g<N>.parquet (2 rows), same gen.
// TestExportNoTestFile: a day without test rows writes only the .app. file.
// TestReExportReplacesBothTags: late rows of d re-export d: both old tagged files replaced, one gen.
// superseded_test.go
// TestSupersededByTag: app merged (d1..d7, g5) and test single-day d3 (g3) -> the test file stays current
//   (rule 2 is per tag); app single-day d3 (g3) is superseded.
// TestSupersededMixedRule4: mixed d3 (g2) + app d1..d7 (g5) -> mixed superseded; mixed d3 (g6) -> current;
//   mixed merged d1..d7 (g2) + test d1..d3 (g5) -> current (not contained).
// TestSupersededLegacyProducer: producer file d3 (g3) + mixed merged d1..d7 (g5) -> producer current.
// merge_test.go
// TestMergeByTag: app and test single-day files of one week merge into one app and one test file.
// TestMergeBlockedByMixed: a week holding a current mixed file merges nothing.
// commit_test.go TestCommitRefusesUntagged: commit of a newFile named archiveName(d,d,"",g) fails.
```

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/duckstore/ -run 'TestExportSplitsByTest|TestExportNoTestFile|TestReExportReplacesBothTags|TestSuperseded|TestMerge|TestCommitRefusesUntagged' -count=1`
Expected: FAIL

- [ ] **Step 3: Implement** per Interfaces. Update the name grammar comment at the top of `commit.go`, the `markSuperseded` comment (rules 1–4), `mergeArchives`' comment, and `CLAUDE.md`'s archive bullets that name producers (one line each).

- [ ] **Step 4: Run tests, then the tree, then dead code**

Run: `go test ./internal/duckstore/ -count=1` → PASS
Run: `go test ./... -count=1` → PASS. `cap.go` gets only the smallest change that compiles (`capVictim` treats every file as shared; `ArchiveUsage.Producers` always empty; producer-file cap tests skipped with `t.Skip("Task 2")`); Task 2 rewrites it.
Run: `golangci-lint run --no-config --default=none -E unused --tests=false ./internal/...` → no output

- [ ] **Step 5: Commit**

```bash
git add -A internal/ CLAUDE.md
git commit -m "feat(duckstore): archives split into app and test files; producer files are gone"
```

---

### Task 2: Eviction by tag, usage per tag

**Review: full** (data deletion). Model: default.

**Files:**
- Modify: `internal/duckstore/cap.go` (`Usage`, `TagUsage`, `ArchiveUsage`, `capVictim`, `enforceCap`, `dropInstances`; delete `ProducerUsage`, `producerName`, `loadProducerNames`; `archiveState.capped` keyed by tag)
- Modify: `cmd_status_storage.go`, `internal/web/storage.go` (if it names fields)
- Test: `internal/duckstore/cap_test.go`, `cmd_status_storage_test.go`, `internal/web/storage_test.go`

**Interfaces:**
- Consumes: `archiveFile.tag`, `legacyProducer` (Task 1).
- Produces:
  - `type Usage struct { Bytes, Cap int64; KeepDays int; Tags []TagUsage }`, `type TagUsage struct { Tag string; Bytes int64; Oldest int; Capped bool }` (`Tag` is `app`, `test` or `mixed`).
  - `func capVictim(files []archiveFile) (archiveFile, bool)` — (1) superseded, oldest first; (2) test files except the newest test file, oldest first; (3) app and mixed files except the newest of that class, oldest first; else none.
  - `func (e *Engine) dropInstances(tag string, first, last int) error` — deletes `_instances` rows with `first_id >= first<<32 AND last_id < (last+1)<<32` and `test` for `test`, `NOT test` for `app`, either for `""`.
  - `enforceCap` warns per evicted file: `loghorn: archive over its cap: dropped the <tag> archive of <dayRange>` (`mixed` for `""`), and the existing over-cap warning when nothing may go.
  - `loghorn status` prints, after the storage line, `  <tag>: <bytes> since YYYY-MM-DD` per tag, with ` (cap)` when `Capped`.

- [ ] **Step 1: Write failing tests**

```go
// cap_test.go TestCapOrder: files (oldest first) app d1, test d1, mixed d2, test d2, app d3, test d3, superseded app d0.
// Successive capVictim picks: superseded d0, test d1, test d2, app d1, mixed d2, then none
// (app d3 and test d3 are the newest of their classes).
// TestCapOnlyTests: only test files over cap -> evicts all but the newest, then warns once.
// TestCapDropsInstancesByTag: evicting the test file of d1 deletes the test _instances rows within d1, keeps app rows.
// TestArchiveUsageByTag: Tags == [{app,…},{test,…}] with bytes and oldest; after a test eviction test.Capped.
// cmd_status_storage_test.go: output has "  test: … since 2026-… (cap)".
```

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/duckstore/ . ./internal/web/ -run 'TestCap|TestArchiveUsage|TestStatusStorage|TestStorage' -count=1`
Expected: FAIL

- [ ] **Step 3: Implement** per Interfaces; update `capVictim`'s and `enforceCap`'s comments.

- [ ] **Step 4: Run tests, then the tree, then dead code**

Run: `go test ./... -count=1` → PASS
Run: `golangci-lint run --no-config --default=none -E unused --tests=false ./internal/...` → no output

- [ ] **Step 5: Commit**

```bash
git add -A .
git commit -m "feat(duckstore): the cap evicts test files first; storage usage is reported per tag"
```

---

### Task 3: Views by mode

**Review: standard.** Model: default.

**Files:**
- Modify: `internal/duckstore/tables.go` (`rebuildViews`), `internal/duckstore/archive.go` (`archiveSelects` by mode)
- Modify: `internal/duckstore/read.go` (`Relation`, `relation` read the mode's view), `internal/duckstore/model.go` (`modelSelect`), `internal/query/sqlrun.go` (`Backend.Relation` signature), `internal/query/counts.go`, `internal/store/store.go:356,587-630` (focus-bearing reads of `all_records`)
- Test: `internal/duckstore/archive_test.go`, `internal/store/pushdown_test.go`, `internal/duckstore/plantest` if its probes name `all_records`

**Interfaces:**
- Consumes: tagged files (Task 1); `Focus.Mode()` (plan 1 Task 3); `modelSelect(t, tests)` (plan 1 Task 4).
- Produces:
  - `func recordsView(tests bool) string` → `memory.main.all_test_records` / `memory.main.all_app_records`.
  - `rebuildViews` makes `all_app_records` (each part `WHERE _test = false`, `.app.` files, mixed files `WHERE _test = false`), `all_test_records` (the same for test), and `all_records` = `SELECT * FROM all_app_records UNION ALL SELECT * FROM all_test_records`. Hot-overlap and expiry conditions apply in both, as `archiveSelects` does today.
  - `func (e *Engine) archiveSelects(tag string) []string` — `tagApp`/`tagTest`: that tag's files plus mixed files with the `_test` filter; `""`: every current file (index rebuild, validation).
  - `func (e *Engine) Relation(source, app string, tests bool, cols []schema.Field, cond string, condArgs []any) (string, []any)`; `relation(source, app string, tests bool, cols, cond, extra, bind)` reads `recordsView(tests)`. Callers pass `q.Focus.Mode()`.
  - `TraceRecords`, `SpanRecords`, `Records`, `rebuildSource`, `MaxSeq`, validation keep `all_records`.

- [ ] **Step 1: Write failing tests**

```go
// archive_test.go TestViewsByMode: archived day d (app file 2 rows, test file 1 row), a mixed file of day
// d-1 (1 app row, 1 test row, written by exportParquet with an untagged name), hot today 1 app + 1 test.
// all_app_records count 4, all_test_records 3, all_records 7; an id in both the hot table and the
// archive is counted once in each view.
func TestViewsByMode(t *testing.T)
```

`internal/store/pushdown_test.go`: `TestPageQueriesPushTimeDown` passes with both an app and a `Tests: true` case (plan 1 added the latter); update `duckstoretest.OpenPushdown`/`plantest` probes if they match the view name.

- [ ] **Step 2: Run to verify it fails**

Run: `go test ./internal/duckstore/ ./internal/store/ -run 'TestViewsByMode|TestPageQueriesPushTimeDown' -count=1`
Expected: FAIL

- [ ] **Step 3: Implement** per Interfaces. `grep -rn all_records internal --include=*.go` and switch each focus-bearing read; leave the ones listed as keeping `all_records`.

- [ ] **Step 4: Run tests, then the tree**

Run: `go test ./... -count=1` → PASS

- [ ] **Step 5: Commit**

```bash
git add -A internal/
git commit -m "feat(duckstore): app and test queries read their own view of hot rows and archives"
```

---

### Task 4: v5 finish — process rule over old rows and the archive split

**Review: full** (migration, archive commits, data loss risk). Model: opus.

**Files:**
- Create: `internal/duckstore/split.go`
- Modify: `internal/duckstore/instances_rebuild.go` (extract `keyedSQL` from `rebuildSQL`)
- Modify: `internal/duckstore/migrate.go` (`run`: check and call the finish; `alterFile`/`fillFile`: write the pending key with the stamp when crossing from 4), `internal/duckstore/files.go` (factor `openFiles` out of `OpenFiles`: everything but `harden` and `start`)
- Test: `internal/duckstore/split_test.go` (new), `internal/store/open_test.go`

**Interfaces:**
- Consumes: v5 column step (plan 1 Task 1); tags, `archiveName`, `markSuperseded` rule 4, `commit` (Task 1); views by mode (Task 3).
- Produces:
  - `func (e *Engine) keyedSQL(src string) string` — the rebuild's `keyed` CTE result: one row per record with `kind, key, _id, env_key, _test` (and the facets `rebuildSQL` aggregates). `rebuildSQL` becomes an aggregate over it; `TestRebuildMatchesLive` stays green.
  - `const testSplitKey = "test_split"` in the DuckDB file's `_meta`; value `pending`. Written in the same transaction as `stampFile(…, 5)` when the file migrates from version ≤ 4.
  - `func (e *Engine) splitPending(dir string) (bool, error)` — read-only: `_meta` has the key, or `listArchives` shows a current (not superseded) file with tag `""`.
  - `func openFiles(in config.Input, warn func(string), o FileOptions) (*Engine, error)` — `OpenFiles` minus `harden`/`start`; `OpenFiles` calls it.
  - `func (m migrator) finishSplit(in config.Input, warn func(string), o MigrateOptions, p *progress) error` — opens `openFiles(…, FileOptions{Dir: o.Dir, NoMerge: true})`, then:
    1. `memory.main.mig_test_ids(_id BIGINT)` = `_id` of rows of `keyedSQL(e.rebuildSource(dest))` whose `(kind, key)` (kind ≠ group) has `bool_or(_test)` and whose own `_test` is false. Two streaming passes (the process set grouped, then a semi join), no window over whole rows beyond what the rebuild already does.
    2. Hot relabel: `UPDATE <dest.ref()> SET _test = true WHERE _id IN (SELECT _id FROM mig_test_ids) AND <range>` per `idRanges(idBounds(…, migrateBatch))`, each range its own transaction.
    3. For each group of `splitGroups(e.arch.files)`: `e.splitGroup(g)`; progress line per group; test hook `failAfterGroups`.
    4. Delete `testSplitKey`; `closeFiles`; close.
    A failure returns an error that `run` wraps as `*MigrationError{File: <dir>/duckdb-archive}`.
  - `func splitGroups(files []archiveFile) [][]archiveFile` — current files only, sorted; overlap chains (as `mergeGroups` builds its sets); keep chains with at least one `tag == ""` file.
  - `func (e *Engine) splitGroup(g []archiveFile) error` — gen `nextGen()`; `losers` = narrow `(_id, filename)` of duplicated ids in all but their highest-gen file (`read_parquet(…, filename = true)` over `_id` only); per distinct `(first, last)` of `g` and per tag, a `newFile` named `archiveName(first, last, tag, gen)` whose src is the columns of that range's files minus losers, with `_test` replaced by `(_test OR _id IN (SELECT _id FROM mig_test_ids))`, filtered to the tag; empty outputs dropped. Before `commit`, check narrowly that the outputs' row count equals `count(DISTINCT _id)` of the group; then `e.commit(out, g, 0, 0)`.
  - `migrator.run`: after the per-file loop (and when `todo` is empty), `if pending := e.splitPending(o.Dir)` → `finishSplit`. Progress header/marker (`loghorn.migrating`) as for the per-file steps.

- [ ] **Step 1: Write failing tests** (`split_test.go`; fixtures built at v4 with plan 1's `downgradeV4` helper or written straight as v5 mixed files through `exportParquet` with untagged/producer names; assert with `count(*)`, `count(DISTINCT _id)`, per-`_id` `_test`, and the archive dir listing)

```go
// TestSplitDayWithProducerFiles: day d as records-d.g3 (shared) + records-d.<12hex>.g3 (producer), mixed.
// After Migrate: only records-d.app.gN / records-d.test.gN; rows = union of both inputs; none superseded.
func TestSplitDayWithProducerFiles(t *testing.T)
// TestSplitMergedWithLateDays: merged mixed d1..d7 (g5) + late mixed d3 (g8) -> app/test files for d1..d7 and
// for d3 at one gen; a row whose _id is in both inputs appears once (in d3's file); totals preserved.
func TestSplitMergedWithLateDays(t *testing.T)
// TestSplitSkipsSuperseded: mixed d2 (g2) beside mixed d2 (g4): only g4's rows split; g2 stays listed superseded.
func TestSplitSkipsSuperseded(t *testing.T)
// TestSplitProcessRuleOldRows: instance I1's child spans in the archive of d, its test span hot today (v4 store,
// own mark only on the test span) -> after Migrate every I1 row is _test = true (archived ones in the .test.
// file), I2's rows false; a process marked only by deployment.environment.name=test likewise; a pid process
// across midnight (rows in d's archive and hot) is test on both sides.
func TestSplitProcessRuleOldRows(t *testing.T)
// TestSplitResumesAfterCrash: three day groups, failAfterGroups: 1 -> Migrate returns *MigrationError, one day
// split, two mixed left; OpenFiles works on that state and all_app_records/all_test_records filter the mixed
// files; second Migrate finishes; totals equal the start; the pending key is gone.
func TestSplitResumesAfterCrash(t *testing.T)
// TestSplitCommitStopped: stopCommitAfter 1, 2 and 3 inside a group's commit, then reopen (recoverCommits) and
// Migrate again -> same final files and rows as an uninterrupted run.
func TestSplitCommitStopped(t *testing.T)
// TestSplitHandRestoredMixed: after a finished split, copy a mixed file back: if its range is contained in a
// later tagged file it is superseded and splitPending is false; a mixed file of a day with no tagged file
// is current, splitPending true, and the next Migrate splits it.
func TestSplitHandRestoredMixed(t *testing.T)
// TestMigrateV5Idempotent: a finished store: Migrate prints nothing and changes no file (names, mtimes).
func TestMigrateV5Idempotent(t *testing.T)
// TestSplitLowMemory: as TestMigrateV4WideArchiveLowMemory (256 MB engine, wide rows), through the split.
func TestSplitLowMemory(t *testing.T)
```

`internal/store/open_test.go`:

```go
// TestMigrateV4StoreToV5EndToEnd: a v4 folder (DuckDB file with today's hot rows and an _instances built by the
// v4 rules; archives: a shared+producer day, a merged week with a late day) -> store.Open -> no error;
// spans count in app mode + test mode == count before; the archive dir has no untagged name; EnsureInstances
// rebuilt the index (stamp "instances 6", test = bool_or(_test)); a second Open migrates nothing.
func TestMigrateV4StoreToV5EndToEnd(t *testing.T)
```

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/duckstore/ ./internal/store/ -run 'TestSplit|TestMigrateV5Idempotent|TestMigrateV4StoreToV5EndToEnd|TestRebuildMatchesLive' -count=1`
Expected: FAIL

- [ ] **Step 3: Implement** per Interfaces. Document the finish in `Migrate`'s comment and in `CLAUDE.md`'s `store.Open` bullet (`Migrate` = per-file steps, then the v5 finish).

- [ ] **Step 4: Run tests, then the tree**

Run: `go test ./internal/duckstore/ ./internal/store/ -count=1` → PASS
Run: `go test ./... -count=1` → PASS
Run: `go test -race ./internal/duckstore/ -run 'TestSplit' -count=1` → PASS

- [ ] **Step 5: Commit**

```bash
git add -A internal/ CLAUDE.md
git commit -m "feat(duckstore): v5 upgrade applies the process rule to stored rows and splits mixed archives"
```

---

### Task 5: End-to-end migration check, measurement, docs

**Review: standard** (reviewer reads the ledger numbers and the doc diff). Model: default.

This task changes docs only in the repo; its main output is evidence in the plan's ledger. Scratch root: `S=/private/tmp/claude-501/s/742591552558/scratchpad/e2e` (export it in each command). Every serve here runs with `HOME=$S/home LOGHORN_DATA_DIR=<folder> LOGHORN_SOCKET=/tmp/lh-e2e.sock LOGHORN_ALLOW_AGENT=1`, every client with the same `LOGHORN_SOCKET`/`LOGHORN_DATA_DIR`/`HOME`. Stop each serve by its own PID. Never pipe into loghorn.

**Files:**
- Modify: `CLAUDE.md` (focus bullet: `Focus.Bound` always carries `_test`; the page's focus has `tests`/`mode=tests`; state key per mode; archive bullets: tags, rule 4, views by mode), `README.md` (storage/eviction paragraph if it describes producer files)

- [ ] **Step 1: Build the pre-change binary and a v4 store with it**

Run `git merge-base HEAD main`, then `git worktree add --detach $S/pre <sha>` (two separate git calls). In `$S/pre`, add an uncommitted `internal/duckstore/zz_fixture_test.go` with `TestWriteFixture` (skipped unless `LOGHORN_FIXTURE_DIR` is set) that, with the pre-change API (`OpenFiles` with `HeavyRows: 50`, `MergeBytes` small, records added with `Seq = DayNumber(day)<<32 + n` as `CLAUDE.md` says, `Archive(day+1)` after each day), writes over 10 days: app spans of apps `shop` and `cart`; a test process per day whose child spans come in a batch before its `test.case.name` span; one test process spanning midnight (children day 5, marker day 6); a process marked only by `otel.resource.deployment.environment.name = test`; records with `otel.resource.cloud.provider = gcp`; enough rows of one producer on day 3 to get a producer file; days 1–7 merged; a late row for day 2 after the merge; and hot rows for "today". It prints the expected totals: all rows, and rows the process rule makes test. Run it: `LOGHORN_FIXTURE_DIR=$S/v4 go test ./internal/duckstore/ -run TestWriteFixture -count=1` in `$S/pre`. Build `go build -o $S/loghorn-pre .` there. List `$S/v4/duckdb-archive` (expect a producer file and a merged file) into the ledger.

- [ ] **Step 2: Count with the pre-change binary**

Start `$S/loghorn-pre serve` on `$S/v4`; run `$S/loghorn-pre query -sql 'SELECT count(*) FROM spans'` and the same for `logs`, and `… FROM loghorn.instances WHERE test`; stop serve. Record the numbers. Copy the folder: `cp -Rc $S/v4 $S/v5`.

- [ ] **Step 3: Migrate with the branch binary**

`go build -o $S/loghorn-new .` in the worktree. Start `$S/loghorn-new serve` on `$S/v5`, capture its stderr to `$S/v5.log`; wait for the socket. Expected in the log: the upgrade header, per-file progress, the split progress, `upgrade done`. Then:
- `loghorn-new query -sql 'SELECT count(*) FROM spans'` + the same with `-tests` = step 2's total; same for `logs`. The `-tests` count equals the fixture's expected test rows (the midnight process's day-5 children included).
- `ls $S/v5/duckdb-archive`: only `.app.`/`.test.` names, no producer or untagged name, no `commit-*.json`.
- `loghorn-new status`: storage lines per tag.
- `loghorn-new query -tests -sql 'SELECT count(*) FROM loghorn.test_cases'` > 0.
- Stop serve, start it again: the log shows no upgrade. Stop it.

Any mismatch: stop, record it, and report BLOCKED with the numbers (do not patch around it here).

- [ ] **Step 4: Measure on a copy of the real store** (spec "Measurement")

Find the real data folder with `internal/datadir` (`Dir()`; `LOGHORN_DATA_DIR` unset in that lookup only). Copy it read-only: `cp -Rc <real> $S/real-pre` (the user's serve may be writing; if the copy then fails to open, record that and skip this step rather than touching the original). `cp -Rc $S/real-pre $S/real-v5`. Time each query of the spec's list warm, median of 5 (`/usr/bin/time -p` around `loghorn query …`): with `loghorn-pre` on `$S/real-pre` using `-focus env=dev/app` (baseline), then with `loghorn-new` on `$S/real-v5` after its migration (also record the migration's duration and app+test totals = baseline total). Query 5's comparison copy: `$S/real-today`, a copy of `$S/real-v5` whose hot table keeps only today's app rows (`DELETE` through `duckdb` on the copy). Record every number in the ledger with no app names. If query 5 on the mixed hot table is more than 1.5× slower than on `$S/real-today` **and** more than 50 ms slower, report DONE_WITH_CONCERNS: "hot-table split called for" with the numbers.

- [ ] **Step 5: Clean up and update docs**

Remove `$S/pre` with `git worktree remove --force $S/pre`. Update `CLAUDE.md` and `README.md` per Files.

Run: `go test . -run 'TestReadmeUsageMatchesHelp|TestQueryUsageExamplesRun' -count=1` → PASS

- [ ] **Step 6: Commit**

```bash
git add CLAUDE.md README.md
git commit -m "docs: test mode, tagged archives and the v5 upgrade"
```

---

## Self-review notes

- Spec coverage (Part 3): tagged names and parsing (T1); export split, producer code deleted (T1); merge by tag, blocked by mixed (T1); supersede rules incl. mixed-contained (T1); cap order and `dropInstances` by test, Usage per tag with both readers (T2); views by mode and `relation` (T3); v5 finish: new `_env`/`_test` (plan 1 T1), process rule over old rows incl. archives (T4), index rebuild (`instancesConfig` bump, plan 1 T1), split groups, superseded left alone, validation, crash resume (T4); measurement and the hot-table decision (T5).
- Migration of existing data, end to end: plan 1 Task 1 (columns on every file), this plan's Task 4 (process rule over hot and archived rows, archive split, `TestMigrateV4StoreToV5EndToEnd`), Task 5 (pre-change binary store, counts before = app + test after, real-store copy).
- Task sizes (non-test, est.): T1 ~280, T2 ~150, T3 ~150, T4 ~350, T5 docs ~60 plus the uncommitted fixture writer.
