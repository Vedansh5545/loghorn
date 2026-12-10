# Test Mode — Plan 1 of 2: columns, process rule, mode switch, test favorites

> **For agentic workers:** REQUIRED SUB-SKILL: Use orchestrating-plans (one task-runner subagent per task, each dispatching its own fresh reviewer) to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Store a real environment (`<provider>/<name>`) and test-ness (`_test`) as two columns, classify tests by process, and make app vs test data an explicit mode in the CLI (`-tests`), SQL, the page and favorites.

**Architecture:** Schema v5 is introduced here as a column step (`_env` recomputed, `_test` added with each record's own mark). The writer applies the process rule (a marked process's earlier hot rows are relabelled in the same transaction). `query.Focus` gains `Tests`; `Bound`/`ModelCond` always carry `_test`, and the mode reaches All-apps queries too. Plan 2 then splits the archive by `_test`, finishes the v5 migration (process rule over old rows, archive split) and runs the end-to-end migration check.

**Tech Stack:** Go (cgo, DuckDB), vanilla JS under `go:embed`, `node --test` for pure JS modules.

**Spec:** `docs/superpowers/specs/2026-12-10-test-mode-design.md` (Parts 0, 1, 1b, 2). Executors read both.

**Order:** this plan, then `docs/superpowers/plans/2026-12-10-test-mode-2-split.md`, back to back on branch `test-mode`. The branch lands on main in one go.

## Global Constraints

- Work only in `/Users/jim/code/loghorn/.claude/worktrees/test-mode` (branch `test-mode`). Never touch `/Users/jim/code/loghorn` or the user's running serve.
- Repo `CLAUDE.md` is binding (startup ordering, `_ts` writers, `exportParquet`, bounded `_id` scans over `attributes`, loader sequence numbers, `.sb-field` rows, `noAgent`, test isolation).
- Run git as single plain commands: no `&&`/`;` chains with git, no heredocs that mention git, `git add <paths>` then `git commit -m ...` as separate calls.
- Never set `XDG_CONFIG_HOME`. Tests and demos point `HOME` at a temp dir; tests set `LOGHORN_SOCKET` and `LOGHORN_DATA_DIR`; socket paths under `os.MkdirTemp("/tmp", …)`.
- JS tests as CI runs them: `PATH=/opt/homebrew/opt/node@24/bin:$PATH go test ./internal/web/ -run TestColumnsJS -count=1`.
- loghorn is public: no private app names anywhere (test apps are `shop`, `cart`, …).
- Exactly one schema bump on the branch: `SchemaVersion` 4 → 5 happens in Task 1; plan 2 extends the same v5 step. Intermediate commits need not be safe on real data but must be green (`go test ./... -count=1`).
- Env formula (verbatim): `coalesce(nullif(cloud.provider, ''), 'local') || '/' || coalesce(nullif(deployment.environment.name, ''), 'dev')`, both read resource first, used as received, never split on `/`. All-defaults env is `local/dev`.
- A record **marks** a test when it has a key starting `test.` or `otel.resource.test.`, or its `deployment.environment.name` is `test`. The **process** (`_instances` `(kind, key)`, kinds instance/pid/launch) is the unit; per-day groups keep the per-record rule.
- Focus conditions read columns only (`_env`, vcs columns, `_test`), never `attributes`/`_raw`, and sit in the record query's innermost `WHERE`.
- Old values `dev/app` / `dev/test` are read for one release only (mapping rules in Task 3/5).
- Commit messages end with:
  ```
  Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
  Claude-Session: https://claude.ai/code/session_01BwT7CJtv4oDVc6taBs5XQS
  ```

## Decisions this plan makes (spec left them open)

- **One schema version** (v5) for parts 0–3. Task 1 adds its column step; plan 2 adds the store-wide finish (process rule over old rows, archive split) to the same version.
- **The old v4 env SQL is frozen** as `envV4SQL` in `migrate_v4.go` (written out), so the v3→v4 step keeps its meaning; `envSQL` in `tables.go` becomes the new formula.
- **Model column** for `_test` is `test` (placed right after `env_key`); `"test"` joins `modelColumns` in `duckstore/model.go` and `query/tosql.go`, so a user field literally named `test` gets no model column (as `env_key`).
- **Nil focus means app mode.** `(*Focus)(nil).Bound()` returns `_test = ?` bound to `false`; `ModelCond` returns `test = false`. A query that takes no focus can't mix modes by accident. `TraceRecords`/`SpanRecords` take no focus and see both modes (User).
- **All apps keeps the mode.** `Focus.ForApp(app)` drops the facet constraints for `""`/`"*"` but keeps `Tests`; every place that today skips the focus for All apps (`sqlrun.go`, `counts.go`, `tosql.go`, `store.focusOf`, `store.aggregateWhere`, `web.focusFor`) uses it instead.
- **Focus JSON / URL:** JSON key `"tests": true` (absent = app); the legacy string `"tests":"only"` also means test mode. Page/handler URL key `mode=tests`. CLI flag `-tests`.
- **CLI with a page URL:** if the URL's mode (from `mode=tests`, `tests=only`, or legacy `env=dev/test`) differs from `-tests`, `query` exits 2 with a message naming `-tests`.
- **Default env** (Go `defaultEnvOf` / JS `defaultEnv`): newest env starting `local/`, else newest; computed over the current mode's rows.
- **`loghorn.fields` covers both modes** (its tallies have no mode); `help tests` says so.
- **Page:** the mode lives in `focus.tests` (bool); the word "mode" in `app.js` already means Spans/Logs, so the code calls it `tests`, never `mode`.
- **Test built-ins in the page:** Test failures and Slowest tests. Flaky tests and regressions are SQL only (`loghorn.flaky_tests`, `loghorn.test_regressions`), shown in `help tests`.
- **Slowest tests groups by span `name`** (a table favorite can't group by a fallback expression; in test mode `name` is the test name for most instrumentations). `loghorn.test_cases` applies the full `test.case.name` → `name` fallback.
- **Regression baseline:** `/api/sql` gains `"base_branch"`; the CLI fills it from `git symbolic-ref --short refs/remotes/origin/HEAD` minus `origin/`, else `main`. `loghorn.test_regressions` lists every branch ≠ baseline; filter by `branch` in SQL.

## Review Focus

1. **A test's child spans arriving before the test span, across batches and a serve restart:** all of that process's hot rows end up `_test = true`, the restart reloads the mark from `_instances`, and a rolled-back batch leaves the cache unmarked — Task 2 `TestProcessMarkLateMarker`, `TestProcessMarkSurvivesRestart`, `TestProcessMarkRollback`.
2. **An All-apps page or CLI query in test mode** (no app constraint, so today no focus): it returns only test rows, never app rows — Task 3 `TestAllAppsKeepsMode`.
3. **Old links and remembered state** (`env=dev/test`, `env=dev/app`, `tests=only`, `loghorn.state.<app>.<source>`): each lands in the right mode with the default env, never an empty view with no way out — Task 3 `TestFocusLegacyEnvMode`, Task 5 `envs.test.mjs` legacy cases, Task 6 `columns.test.mjs` state-key fallback.
4. **Env values loghorn didn't expect** (`cloud.provider` only on the record not the resource, a number, `""`, a name containing `/`, sender's own `local`): Go and SQL agree and nothing is rewritten — Task 1 `TestEnvOfMatchesSQL`.
5. **A plain query that finds nothing on a test-dominated store:** the user learns `-tests` exists (the hint), and the hint never fires when the other mode is empty — Task 4 `TestNoResultsHint`.

---

### Task 1: Schema v5 columns — new `_env`, `_test` (own mark), model `test`

**Review: full** (schema, migration). Model: default.

**Files:**
- Modify: `internal/record/identity.go` (add `AttrCloudProvider = "cloud.provider"`, `EnvDefault = "local/dev"`; doc `EnvDevApp`/`EnvDevTest` as legacy, read for one release)
- Modify: `internal/duckstore/tables.go` (`columns` gains `{"_test", "BOOLEAN"}` last; `envSQL` new formula; add `markSQL`)
- Modify: `internal/duckstore/instances.go` (`envOf`, add `isTestMark`; `row` uses them; `instancesDDL` comment: test = the process is a test)
- Modify: `internal/duckstore/writer.go` (`row(r, test)`, `appendTo(..., test []bool)`)
- Modify: `internal/duckstore/instances_rebuild.go` (`instancesConfig` → `"instances 6"`; `test` = `bool_or(_test)`)
- Create: `internal/duckstore/migrate_v5.go`; Modify: `internal/duckstore/migrate_v4.go` (freeze `envV4SQL`, `v4ColumnList`), `migrate.go` (`steps`), `version.go` (`SchemaVersion = 5`)
- Modify: `internal/duckstore/archive.go` (`checkStored`: `_test IS NULL`)
- Modify: `internal/duckstore/model.go` (`modelSelect` adds `_test AS test` after `env_key`, passes `_test` in `extra`; `modelColumns` gains `"test"`), `internal/query/tosql.go` (`modelColumns` gains `"test"`)
- Test: `internal/duckstore/migrate_v5_test.go` (new), `ts_test.go`, `model_test.go`, `migrate_v4_test.go`, `instances_test.go`; every store/query/web test whose fixture relied on `test.*` keys making `_env = 'dev/test'`.

**Interfaces:**
- Produces:
  - `const envSQL` = `coalesce(` + `attrIdentitySQL(record.AttrCloudProvider)` + `, 'local') || '/' || coalesce(nullif("deployment.environment.name", ''), 'dev')`.
  - `const markSQL` = `(` + `testKeysSQL` + ` OR coalesce("deployment.environment.name" = 'test', false))`.
  - `func envOf(r record.Record) string` — `record.Identity(r.Fields, record.AttrCloudProvider)` or `local`, `/`, `record.PromotedOf(r).DeploymentEnvironmentName` or `dev`.
  - `func isTestMark(r record.Record) bool` — `isTestRecord(r.Fields) || record.PromotedOf(r).DeploymentEnvironmentName == "test"`.
  - `func row(r record.Record, test bool) []driver.Value` — appends `test` after `envOf(r)`.
  - `func (e *Engine) appendTo(catalog, table string, recs []record.Record, test []bool) error` — `test == nil`: each record's `isTestMark`. `appendRows(p, recs, test []bool)` passes through. Task 2 passes the process flags.
  - Records columns end `…, _env VARCHAR, _test BOOLEAN`. Model views `logs`/`spans`: `seq, "time", app_key, env_key, test, raw, …`.
  - `const v4ColumnList` (written out: `v3ColumnList` + `"vcs.repository.url.full", "vcs.ref.head.name", _env`), `const envV4SQL` (today's `envSQL` text, written out).
  - v5 step `{from: 4, rows: addTestRows, add: addTestCols, set: addTestSet}`: `addTestRows(old)` = `SELECT <v4ColumnList with _env replaced by envSQL AS _env>, markSQL AS _test FROM (old)`; `addTestCols = []string{"_test BOOLEAN"}`; `addTestSet = "_env = " + envSQL + ", _test = " + markSQL`.

- [ ] **Step 1: Write failing tests**

`internal/duckstore/migrate_v5_test.go` (mirror `migrate_v4_test.go`'s helpers; `downgradeV4` drops `_test` from archives via `COPY … EXCLUDE` with `ROW_GROUP_SIZE 1024` and from the DuckDB file by `ALTER TABLE DROP COLUMN`, sets `_env` with `envV4SQL`, stamps 4):

```go
// TestMigrateV5Columns: writeV4Folder (DuckDB file + two archives), app "shop":
//  r1 {"test.case.name":"T"}                                   -> _env 'local/dev',  _test true
//  r2 {"otel.resource.deployment.environment.name":"test"}     -> 'local/test',      true
//  r3 {"otel.resource.cloud.provider":"gcp","otel.resource.deployment.environment.name":"staging"} -> 'gcp/staging', false
//  r4 {"cloud.provider":"aws"}                                 -> 'aws/dev', false (record-level read when no resource key)
//  r5 {"otel.resource.cloud.provider":"", "deployment.environment.name":""} -> 'local/dev', false
//  r6 {"otel.resource.deployment.environment.name":"a/b"}      -> 'local/a/b', false
//  r7 {"otel.resource.deployment.environment.name":"local"}    -> 'local/local', false
//  r8 {"shop.test.file":"x"}                                   -> 'local/dev', false
// After Migrate: every file stamped 5; columns == columnList(); per _id _env/_test as above;
// row count and _raw/attributes hashes unchanged (compareRows).
func TestMigrateV5Columns(t *testing.T)
func TestMigrateV2ToV5(t *testing.T)               // writeV2Folder -> 5 in one run, _ts/_env/_test set
func TestMigrateV5ResumesAfterFailure(t *testing.T) // failAfterFiles: 1 -> first archive at 5, rest at 4; rerun finishes; no *.tmp
func TestMigrateV5WideArchiveLowMemory(t *testing.T) // as TestMigrateV4WideArchiveLowMemory, from v4
```

`ts_test.go`:

```go
// TestEnvOfMatchesSQL: for r1..r8 above plus {"otel.resource.cloud.provider":7},
// envOf(rec) == SELECT envSQL over a one-row table built by row(rec, false), and
// isTestMark(rec) == SELECT markSQL over it.
func TestEnvOfMatchesSQL(t *testing.T)
// TestCheckStoredTest: checkStored fails with "rows with _test NULL" after UPDATE … SET _test = NULL on one row.
func TestCheckStoredTest(t *testing.T)
```

`model_test.go` `TestModelViews`: `logs`/`spans` columns include `env_key VARCHAR, test BOOLEAN` after `app_key`; r1 reads `test = true`, `env_key = 'local/dev'`.
`instances_test.go`: `TestRebuildMatchesLive` still passes with r1–r3 shapes (rebuilt `test` = `bool_or(_test)`); `TestInstancesEnvKeySplit` is rewritten so the split comes from `deployment.environment.name` (`staging` vs none → `local/staging`, `local/dev`), not from a `test.*` key.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/duckstore/ -run 'TestMigrateV5|TestMigrateV2ToV5|TestEnvOfMatchesSQL|TestCheckStoredTest|TestModelViews' -count=1`
Expected: FAIL (undefined `markSQL`, `isTestMark`, `envV4SQL`; no `_test` column).

- [ ] **Step 3: Implement** per the Interfaces block. `rebuildSQL`'s `r` CTE selects `_test AS test` instead of `testKeysSQL`. Every `appendTo` caller outside the writer (migration `put`s, `chain`) passes `nil`. Update comments that describe `_env` as `dev/app|dev/test` (`tables.go`, `instancesDDL`, `envOf`).

- [ ] **Step 4: Fix fixtures, then the tree**

Tests across `internal/store`, `internal/query`, `internal/web` and the root package that expected `dev/test`/`dev/app` env values from `test.*` keys: give such records `deployment.environment.name` (e.g. `staging`) where the test is about env splits, or expect `local/dev`. The legacy-key tests (`tests=only` → `dev/test` parsing) stay as they are until Task 3. `internal/query/tosql_duckdb_test.go`'s `duckFocusLoad` computes `_env` with the new formula.

Run: `go test ./internal/duckstore/ -count=1` → PASS
Run: `go test ./... -count=1` → PASS

- [ ] **Step 5: Commit**

```bash
git add -A internal/
git commit -m "feat(duckstore): schema v5 stores the real environment and the record's test mark"
```

---

### Task 2: Classify tests by process in the writer

**Review: full** (write transaction, cache vs rollback). Model: opus.

**Files:**
- Modify: `internal/duckstore/instances.go` (`indexer`, `assign`, `row`, `newIndexer`, add `loadTest`, `relabel`)
- Modify: `internal/duckstore/writer.go` (`writeTx`)
- Modify: `internal/duckstore/engine.go` (`newIndexer` call), `instances_rebuild.go` (`EnsureInstances` also clears the mark cache)
- Test: `internal/duckstore/process_test.go` (new)

**Interfaces:**
- Consumes: `isTestMark`, `row(r, test)`, `appendRows(p, recs, test)` (Task 1).
- Produces:
  - `type procKey struct{ kind, key string }`.
  - `type markedProc struct { procKey; app, service, runID string; pid int64 }` — what `relabel` matches on.
  - `type batchIndex struct { rows []instRow; test []bool; marked []markedProc }` — `rows` one per `(kind, key, env_key)` with `test` = the process's test; `test` per record (aligned with `recs`); `marked` = processes test in this batch that were not known test before it.
  - `func newIndexer(load func(pidKey) (pidSession, bool), loadTest func(procKey) bool) *indexer`; `indexer.tests map[procKey]bool` caches both answers (only this writer marks, so a cached `false` stays right until it marks).
  - `func (x *indexer) assign(recs []record.Record) (b batchIndex, commit func())` — two passes: rows first, then each process's test = any record of it in the batch `isTestMark` OR cached/loaded; a group row's test is its own records' marks. `commit` applies sessions **and** marks to the caches.
  - `func (e *Engine) loadTest(k procKey) bool` — `SELECT coalesce(bool_or(test), false) FROM memory.main.all_instances WHERE kind = ? AND key = ?` on the writer's connection; an error warns once and counts as false.
  - `func (e *Engine) relabel(p *part, m []markedProc) error` — in the open transaction, per process: bounds `lo, hi` = `min(first_id), max(last_id)` of `p`'s `_instances` rows of `(kind, key)`; `UPDATE <p.ref()> SET _test = true WHERE _test = false AND _id BETWEEN lo AND hi AND <identity>` with identity: instance `"service.instance.id" = key`; pid `_app_key = app AND "service.name" IS NOT DISTINCT FROM service AND "process.pid" = pid`; launch `_app_key = app AND "service.name" IS NOT DISTINCT FROM service AND ` + `runIDSQL` + ` = runID`; then `UPDATE <p.instancesRef()> SET test = true WHERE kind = ? AND key = ?`. Only part `p` (DuckDB refuses writes to two catalogs in one transaction; a memory-fallback batch can't reach the file anyway).
  - `writeTx` order: `assign` → `appendRows(p, recs, b.test)` → `saveTallies` → `saveInstances(p, b.rows)` → `relabel(p, b.marked)` → `COMMIT` → `commit()`.

- [ ] **Step 1: Write failing tests** (`process_test.go`; use the engine helpers of `instances_test.go`, writing batches with `e.write` under `e.wmu` for determinism)

```go
// TestProcessMarkLateMarker: instance I1 writes child spans c1,c2 (no marker) in batch 1,
// then the test span (test.case.name) in batch 2: all three rows _test = true; every
// _instances row of (instance, I1) has test = true. A second instance I2 with no marker stays false.
func TestProcessMarkLateMarker(t *testing.T)
// Same for a pid session (no instance id) and a launch (loghorn.run.id, no pid).
func TestProcessMarkPidAndLaunch(t *testing.T)
// TestProcessMarkSameBatch: child before marker inside one batch -> both true, no relabel UPDATE needed.
func TestProcessMarkSameBatch(t *testing.T)
// TestProcessMarkSurvivesRestart: batch 1 marks I1; close; reopen (fresh indexer); batch 2's
// unmarked span of I1 is written _test = true (loaded from _instances).
func TestProcessMarkSurvivesRestart(t *testing.T)
// TestProcessMarkPidReuse: pid 42 marked at t0; pid 42 again at t0+PidGap+1m (new session) -> false.
func TestProcessMarkPidReuse(t *testing.T)
// TestProcessMarkRollback: rejectRow refuses batch 2 (the marker batch) -> rows of batch 1 stay
// false and the cache doesn't hold the mark; batch 3 = the marker again -> all true.
func TestProcessMarkRollback(t *testing.T)
// TestProcessMarkTwoEnvs: I1's records in local/dev and local/staging; marker in local/staging ->
// every I1 row true in both envs; both _instances rows test = true; _env unchanged.
func TestProcessMarkTwoEnvs(t *testing.T)
// TestProcessMarkArchivedRowsStay: I1's child archived on day d (Archive(d+1)), marker on d+1 ->
// the archived row stays _test = false, hot rows true.
func TestProcessMarkArchivedRowsStay(t *testing.T)
// TestGroupKeepsRecordRule: two identity-less records of one group, one marked -> only that one true.
func TestGroupKeepsRecordRule(t *testing.T)
```

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/duckstore/ -run 'TestProcessMark|TestGroupKeepsRecordRule' -count=1`
Expected: FAIL

- [ ] **Step 3: Implement** per Interfaces. Update the `indexer` doc comment (marks move only after `COMMIT`, like sessions) and `instancesDDL`'s `test` description.

- [ ] **Step 4: Run tests, then the tree**

Run: `go test ./internal/duckstore/ -count=1` → PASS (incl. `TestRebuildMatchesLive`: the rebuilt `test` must equal the live one for a late-marker process)
Run: `go test ./... -count=1` → PASS

- [ ] **Step 5: Commit**

```bash
git add -A internal/duckstore/
git commit -m "feat(duckstore): a process with any test mark is a test, earlier hot rows included"
```

---

### Task 3: The mode in the focus (query, store, web server)

**Review: standard.** Model: opus (one meaning threaded through query, store and server; legacy rules).

**Files:**
- Modify: `internal/query/focus.go` (`Focus.Tests`, `ForApp`, `Bound`, `ModelCond`, JSON, `FocusFromValues`, `Values`, `ParseFocusFlag`, `Key`, `String`, `Validate`)
- Modify: `internal/query/sqlrun.go:25,99-102`, `internal/query/counts.go:79-86`, `internal/query/tosql.go:631-639` (use `ForApp`, never skip the focus)
- Modify: `internal/store/focus.go` (`focusOf`, `focusWhere` adds `test = ?`), `internal/store/facets.go` (`DefaultFocus`, `Locate`, `LocateRequest`, `locRow`, `locRows`, `locEnv` → `defaultEnvOf`, `noneApp`), `internal/store/store.go:356,587` (mode in counts and `aggregateWhere`)
- Modify: `internal/web/focus.go` (`focusFor`, `focusLocate` reads `tests`, `focusURL` writes `mode=tests`)
- Test: `internal/query/focus_test.go`, `internal/query/tosql_focus_test.go` (`TestFocusCondParity` cases), `internal/store/facets_test.go`, `internal/store/env_scope_test.go`, `internal/store/pushdown_test.go`, `internal/web/focus_test.go`

**Interfaces:**
- Consumes: `_test` column, model `test` column (Task 1); process rule (Task 2).
- Produces:
  - `Focus{App string; Tests bool; Constraints map[Facet]*string}`.
  - `func (f *Focus) ForApp(app string) *Focus` — `f` for a single app; for `""`/`"*"` `&Focus{App: app, Tests: f.Tests}`; nil stays nil.
  - `func (f *Focus) Mode() bool` — `f != nil && f.Tests`.
  - `Bound()` always ends with `_test = ?` (arg `f.Mode()`), nil included; `ModelCond()` always ends with `test = true|false`.
  - JSON: `MarshalJSON` writes `"tests":true` only when set; `UnmarshalJSON` reads `tests` as bool, or the legacy string `"only"` as true; `env` `"dev/test"` → `Tests = true`, env dropped; `"dev/app"` → env dropped.
  - URL: `FocusFromValues` reads `mode=tests` → Tests; `tests=only` → Tests; `env=dev/test`/`dev/app` as JSON does. Returns a focus (not nil) whenever any of these is present. `Values()` writes `mode=tests` when set, never `tests`.
  - `ParseFocusFlag`: `env=dev/test` → error `focus: env=dev/test was removed: test data is a mode now; add -tests`; `env=dev/app` → `focus: env=dev/app was removed: app data is the default; drop env= or use env=local/dev`; `tests=` → `focus: tests= was removed: add -tests`.
  - `Key()` includes `mode=tests` when set; `String()` appends ` (tests)` when set.
  - `func defaultEnvOf(rows []envRow) string` (store; `envRow{env string; last time.Time}`): newest env with prefix `local/`, else newest, else `""`.
  - `func (s *Store) DefaultFocus(ctx context.Context, app string, tests bool) (*query.Focus, error)` — over `all_instances WHERE app_key = ? AND test = ?`: the default env by `defaultEnvOf`, the worktree of that env's newest row; result has `Tests: tests`.
  - `LocateRequest` gains `Tests bool`; `locRow` gains `test bool`; `Locate` keeps only rows with `test == r.Tests` before any step; with none at all the step is `none` and the app the checkout's directory name, as today; `LocateResult.Focus.Tests = r.Tests`.
  - `GET /api/focus/locate?…&tests=1`; `focusFacets`' focus JSON carries `tests`, and `focusWhere` filters `test = ?`, so env and worktree lists are per mode.
  - `func focusURL(app string, f query.Focus) string` appends `&mode=tests` when `f.Tests`.
  - `web.focusFor(ctx, app, f)`: All apps → `f.ForApp(app)`; single app with no constraints → `DefaultFocus(ctx, app, f.Mode())`.

- [ ] **Step 1: Write failing tests**

`internal/query/focus_test.go`:

```go
func TestFocusLegacyEnvMode(t *testing.T) {
	// FocusFromValues(env=dev/test): Tests true, Env() == ""
	// FocusFromValues(env=dev/app):  Tests false, Env() == "", focus not nil
	// FocusFromValues(tests=only):   Tests true
	// FocusFromValues(mode=tests&env=gcp/staging): Tests true, Env() == "gcp/staging"
	// UnmarshalJSON(`{"env":"dev/test"}`) -> Tests true; `{"tests":"only"}` -> true; `{"tests":true}` -> true
	// ParseFocusFlag("env=dev/test") error contains "add -tests"; ParseFocusFlag("env=gcp/staging").Env() == "gcp/staging"
	// Values() of {Tests:true} has mode=tests and no tests key; MarshalJSON has "tests":true
}
func TestBoundCarriesMode(t *testing.T) {
	// (*Focus)(nil).Bound() == ("_test = ?", [false]); {Tests:true}.Bound() ends "_test = ?" with true last
	// ModelCond of nil == "test = false"
	// (&Focus{App:"shop",Tests:true,Constraints:{env:"local/dev"}}).ForApp("*") has Tests and no constraints
}
```

`internal/query/tosql_focus_test.go`: `worktreeFixture` gains a test-process record (`_test` true) per worktree; `worktreeFocuses` gains the same focuses with `Tests: true`, expected seqs only the test rows; `TestFocusCondParity` runs them (Bound vs ModelCond).

`internal/store/env_scope_test.go`:

```go
// TestAllAppsKeepsMode: apps shop and cart each with an app span and a test-process span.
// Query{App:"*", Focus:&Focus{Tests:true}} returns only the two test spans; Focus nil only the two app spans.
func TestAllAppsKeepsMode(t *testing.T)
// TestTraceShowsBothModes: TraceRecords of a trace holding an app span and a test span returns both.
func TestTraceShowsBothModes(t *testing.T)
```

`internal/store/facets_test.go`:

```go
// TestDefaultFocusByMode: app rows local/dev (older), gcp/staging (newest) and a test process in
// local/test -> DefaultFocus(app,false).Env()=="local/dev"; with only gcp/staging -> "gcp/staging";
// DefaultFocus(app,true).Env()=="local/test", Tests true.
// TestLocateByMode: server app "srv" (app rows) and test app "srv-test" (test rows) on one repo/branch:
// Locate{Tests:false} -> App "srv"; Locate{Tests:true} -> App "srv-test", Focus.Tests; Locate{Tests:true}
// on a store with no test rows -> StepNone, App = checkout dir name.
// TestFacetValuesByMode: FacetValues(env) under Tests lists only test-process envs.
```

`internal/store/pushdown_test.go`: add case `{"focus tests", record.SourceOtel, query.Query{Range: rng, Focus: &query.Focus{App: "shop", Tests: true}, Limit: 20}}`.

`internal/web/focus_test.go`: `focusURL("shop", Focus{Tests:true})` contains `mode=tests`; `/api/focus/locate?…&tests=1` returns `focus.tests == true`.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/query/ ./internal/store/ ./internal/web/ -run 'TestFocusLegacyEnvMode|TestBoundCarriesMode|TestFocusCondParity|TestAllAppsKeepsMode|TestTraceShowsBothModes|TestDefaultFocusByMode|TestLocateByMode|TestFacetValuesByMode|TestPageQueriesPushTimeDown|TestFocusURL' -count=1`
Expected: FAIL

- [ ] **Step 3: Implement** per Interfaces. The doc comment on `Focus` (focus.go:108-111) lists the places a field must be threaded through; thread `Tests` through each (the page's are Task 5).

- [ ] **Step 4: Run tests, then the tree**

Run: `go test ./internal/query/ ./internal/store/ ./internal/web/ -count=1` → PASS
Run: `go test ./... -count=1` → PASS

- [ ] **Step 5: Commit**

```bash
git add -A internal/
git commit -m "feat(query): the focus carries the app/test mode into every record query"
```

---

### Task 4: `-tests` in the CLI, `/api/sql` by mode, the no-results hint, `help tests`

**Review: standard.** Model: default.

**Files:**
- Modify: `main.go` (`opts.tests`), `cmd_query.go` (flag, usage line, URL-mode check, `runSQL` request), `cmd_ui.go`, `cmd_here.go` (flag `-tests`), `workspace.go` (`repoFocus` mode, `defaultBranch`)
- Modify: `internal/web/sql.go` (`sqlRequest.Tests`, `.BaseBranch` (used by Task 7), hint), `internal/web/server.go` (`runQuery` hint)
- Modify: `internal/store/sql.go` (`Store.SQL` mode), `internal/store/store.go` (add `HasMode`), `internal/duckstore/model.go` (`Model.Tests`; `modelSelect` cond; `instancesView` filtered)
- Modify: `help_topics.go` (new `tests` topic; `focus` topic's env values), `dispatch.go` `topHelp` + `README.md` (topic list, focus/env paragraphs)
- Test: `cmd_query_test.go`, `cmd_query_sql_test.go`, `cmd_here_test.go`, `cmd_ui_test.go`, `internal/web/sql_test.go`, `internal/store/sql_test.go`, `internal/web/server_test.go`

**Interfaces:**
- Consumes: `Focus.Tests`, `/api/focus/locate?tests=1`, `focusURL` `mode=tests` (Task 3).
- Produces:
  - `func repoFocus(client *http.Client, base string, sess sock.Session, cwd string, tests bool) (located, gitInfo, bool, error)`.
  - `func defaultBranch(root string) string` (workspace.go): `git -C root symbolic-ref --short refs/remotes/origin/HEAD` minus `origin/`, else `"main"`.
  - `/api/sql` body gains `"tests": bool` and `"base_branch": string`.
  - `func (s *Store) SQL(ctx context.Context, q string, max int, favs []SQLFavorite, opt SQLOptions) (SQLResult, error)` with `type SQLOptions struct { Tests bool; BaseBranch string }` (`BaseBranch` "" → `"main"`).
  - `duckstore.Model` gains `Tests bool` and `BaseBranch string`; `modelSelect(t, tests)` passes cond `_test = true|false` (literal) to `relation`; `instancesView` adds `WHERE test = <mode>`.
  - `func (s *Store) HasMode(ctx context.Context, tests bool) bool` — `SELECT EXISTS (SELECT 1 FROM all_instances WHERE test = ?)`; error → false.
  - Hint header `X-Loghorn-Note` on a zero-row `/api/query` (any format) or `/api/sql` answer when `HasMode(ctx, !mode)`: app mode `no app records matched; test records are separate: add -tests`; test mode `no test records matched; app records are separate: drop -tests`. Joined with other notes by `"; "`.
  - CLI: `query -tests`, `ui -tests`, `here -tests`. `query` with a URL whose focus mode ≠ `-tests` exits 2: `loghorn: this link is in <test|app> mode: <add|drop> -tests`. `-sql -tests` sends `"tests": true`.

- [ ] **Step 1: Write failing tests**

```go
// cmd_query_test.go
// TestQueryTestsFlag: against a test serve (newServeEnv) holding an app span and a test-process span,
// `query` prints only the app span; `query -tests` only the test span; `query -sql 'SELECT count(*) FROM spans'`
// prints 1 and with -tests prints 1 (the other row).
// TestQueryURLModeMismatch: `query 'http://…/?app=shop&env=dev/test'` exits 2 naming -tests;
// with -tests it runs; `query -tests '…&env=dev/app'` exits 2.
// TestNoResultsHint (internal/web/server_test.go): a store with only test rows: app-mode /api/query
// with zero rows has header "no app records matched; test records are separate: add -tests";
// a store with no test rows: no header. Same for /api/sql (`SELECT * FROM spans`).
// cmd_here_test.go TestHereTests: `here -tests` prints the test app's focus ending "(tests)".
// cmd_ui_test.go TestUITests: `ui -tests -print` prints a URL with mode=tests.
// internal/store/sql_test.go TestSQLByMode: SQL(..., SQLOptions{Tests:true}) over spans and
// loghorn.instances sees only test rows/processes; favorite views follow (favorites read spans).
```

`cmd_query_sql_test.go`: `TestQueryUsageTeachesSQL` requires topic `tests` to contain `-tests`, `test`, `loghorn.fields`; the usage stays ≤ 30 lines.

- [ ] **Step 2: Run to verify they fail**

Run: `go test . ./internal/web/ ./internal/store/ -run 'TestQueryTestsFlag|TestQueryURLModeMismatch|TestNoResultsHint|TestHereTests|TestUITests|TestSQLByMode|TestQueryUsageTeachesSQL' -count=1`
Expected: FAIL

- [ ] **Step 3: Implement** per Interfaces. `queryUsage` gains one line: `-tests  test data instead of app data (loghorn help tests)`. The `tests` topic explains: two modes, `-tests` on `query`/`ui`/`here`, what marks a test (keys `test.*`, env name `test`, whole process), env stays a facet (`-focus env=gcp/staging` with `-tests`), `-sql` tables follow the mode, `loghorn.fields` covers both, traces by id show both, the legacy `dev/*` values. The `focus` topic and README describe `<provider>/<name>` envs (`local/dev`). Keep `topHelp` and README equal (`TestReadmeUsageMatchesHelp`). `helpExamples` (cmd_query_sql_test.go:173) also extracts `loghorn query -tests -sql '…'`, and `TestQueryUsageExamplesRun` runs those with `-tests`.

- [ ] **Step 4: Run tests, then the tree**

Run: `go test . ./internal/web/ ./internal/store/ -count=1` → PASS
Run: `go test ./... -count=1` → PASS

- [ ] **Step 5: Commit**

```bash
git add -A .
git commit -m "feat(cli): -tests switches query, ui and here to test data; a hint when the other mode has records"
```

---

### Task 5: The page's App / Tests switch

**Review: standard.** Model: opus (loader sequencing, adoption order, legacy URLs).

**Files:**
- Modify: `internal/web/static/envs.js` (`defaultEnv`, `envFromParams`, `dropLegacyFocus`, `nextFocus`, add `testsFromParams`)
- Modify: `internal/web/static/focus.js` (`focus.tests`, `focusParams`, `focusJSON`, `focusFromParams`, `rememberFocus`/`recalledFocus`, `adoptEnv`, `loadEnvs`/`fetchWorktrees` carry the mode, add `pickTests`)
- Modify: `internal/web/static/index.html` (`#ctx-tests` first in `#ctx-path`), `app.css`, `app.js` (`loadLists` order, `focusChanged` on a switch)
- Test: `internal/web/jstest/envs.test.mjs`

**Interfaces:**
- Consumes: focus JSON `"tests": true`; `/api/focus/facets` with that focus lists the mode's envs (Task 3).
- Produces (`envs.js`):
  - `defaultEnv(list)` → first entry starting `local/`, else `list[0]`, else `""` (`list` is newest first).
  - `testsFromParams(p)` → `true` when `p.get("mode") === "tests"` or `p.get("tests") === "only"` or `p.get("env") === DEV_TEST`; else `false`.
  - `envFromParams(p)` → `null` for `dev/app`/`dev/test` (dropped: the default applies); otherwise as today (no `tests=only` mapping any more).
  - `dropLegacyFocus(p)` also deletes `env` when it is `dev/app` or `dev/test`, after `testsFromParams` read it.
  - `nextFocus(focus, part, value, worktrees)` gains part `"tests"` first in the order tests › app › environment › worktree: a mode pick keeps app, clears env (re-picked by the default) and the worktree.
- Produces (`focus.js`): `focus.tests` bool; `focusParams()` adds `mode=tests` when set; `focusJSON()` adds `tests: true` when set; the remembered focus (`loghorn.focus.<app>`) stores `tests`; `pickTests(on)` applies `nextFocus(…, "tests", on)` then `focusChanged()`.
- `index.html`: `<span id="ctx-tests" class="sb-seg"><button data-tests="0">App</button><button data-tests="1">Tests</button></span>` as the first child of `#ctx-path`, `aria-pressed` on the active button.

- [ ] **Step 1: Write the failing JS tests** (`envs.test.mjs`; replace the `dev/app`-preference and `tests=only`→`dev/test` cases)

```js
test("defaultEnv prefers the newest local env", () => {
  assert.equal(defaultEnv(["gcp/staging", "local/dev", "local/test"]), "local/dev");
  assert.equal(defaultEnv(["gcp/staging", "aws/prod"]), "gcp/staging");
  assert.equal(defaultEnv([]), "");
});
test("legacy env values become a mode", () => {
  assert.equal(testsFromParams(new URLSearchParams("env=dev/test")), true);
  assert.equal(testsFromParams(new URLSearchParams("tests=only")), true);
  assert.equal(testsFromParams(new URLSearchParams("mode=tests&env=gcp/staging")), true);
  assert.equal(testsFromParams(new URLSearchParams("env=dev/app")), false);
  assert.equal(envFromParams(new URLSearchParams("env=dev/test")), null);
  assert.equal(envFromParams(new URLSearchParams("env=gcp/staging")), "gcp/staging");
  const p = new URLSearchParams("env=dev/app&repo=r"); dropLegacyFocus(p);
  assert.equal(p.has("env"), false);
});
test("picking a mode clears env and worktree, keeps the app", () => {
  const f = nextFocus({ tests: false, constraints: { env: "local/dev", repo: "r", branch: "b" } }, "tests", true, []);
  assert.equal(f.tests, true);
  assert.deepEqual(f.constraints, {});
});
```

- [ ] **Step 2: Run to verify they fail**

Run: `PATH=/opt/homebrew/opt/node@24/bin:$PATH go test ./internal/web/ -run TestColumnsJS -count=1`
Expected: FAIL

- [ ] **Step 3: Implement** per Interfaces. In `loadLists`, the mode is known before `loadEnvs` (from the URL or the remembered focus), so the env list and the default are the mode's. `syncBranchBanner`'s `env.startsWith("dev/")` test becomes `startsWith("local/")`. The switch is a `.sb-seg`-style pair (check `app.css` for the existing segmented control used by `#sb-mode` and reuse its class).

- [ ] **Step 4: Run tests**

Run: `PATH=/opt/homebrew/opt/node@24/bin:$PATH go test ./internal/web/ -count=1` → PASS
Run: `go test ./... -count=1` → PASS

- [ ] **Step 5: Check it in a browser**

Write `/private/tmp/claude-501/s/742591552558/scratchpad/mode-spans.jsonl`: app `shop`, instance `I1` with a span carrying `test.case.name` and a child span without; instance `I2` with one plain span; one span with `otel.resource.cloud.provider` `gcp` and `otel.resource.deployment.environment.name` `staging`. Free the port (`lsof -nP -iTCP:8790 -sTCP:LISTEN`, kill by PID), then `HOME=$(mktemp -d) go run ./internal/web/demo -port 8790 -spans /private/tmp/claude-501/s/742591552558/scratchpad/mode-spans.jsonl`. With Playwright at `http://127.0.0.1:8790/?app=shop`: the header reads `App|Tests › shop › local/dev › …`; App shows only I2's span; Tests shows both I1 spans and writes `mode=tests`; `/?app=shop&env=dev/test` opens in Tests with env `local/dev`; `/?app=shop&env=dev/app` opens in App; All apps in Tests shows only I1's spans; the env box in App lists `local/dev` and `gcp/staging`. Screenshot the header.

- [ ] **Step 6: Commit**

```bash
git add -A internal/web/
git commit -m "feat(web): App / Tests switch first in the focus group; old dev/* links map to a mode"
```

---

### Task 6: Favorites belong to a mode

**Review: standard.** Model: default.

**Files:**
- Modify: `internal/favorites/favorites.go` (`Favorite.Modes`, `ModeApp`, `ModeTest`, `InMode`, `Book.List`), `internal/favorites/builtins.go` (modes of existing built-ins)
- Modify: `internal/web/server.go` (`listFavorites` `?tests=1`; POST/PUT keep `modes`), `internal/web/sql_favorites.go` (`sqlFavorites(tests bool)`), `internal/web/sql.go` (passes the mode)
- Modify: `internal/web/static/columns.js` (`stateKey`), `app.js` (`rememberState`/`readState` per mode with legacy fallback; favorites request carries `tests=1`; a saved favorite gets `modes: [mode]`; a mode switch restores the mode's state or opens `DEFAULT_FAV`)
- Test: `internal/favorites/favorites_test.go`, `builtins_test.go`, `internal/web/favorites_test.go`, `internal/web/sql_favorites_test.go`, `internal/web/jstest/columns.test.mjs`

**Interfaces:**
- Consumes: `Focus.Tests` (Task 3), `/api/sql` `tests` (Task 4), `focus.tests` (Task 5).
- Produces:
  - `Favorite.Modes []string` `toml:"modes,omitempty" json:"modes,omitempty"`; `const ModeApp = "app"`, `ModeTest = "test"`; `func (f Favorite) InMode(mode string) bool` (empty Modes = `[ModeApp]`); `func ModeOf(tests bool) string`.
  - `func (b *Book) List(app, mode string) ([]Listed, error)` — only favorites `InMode(mode)`; global overrides by built-in ID apply in every mode.
  - Built-ins with `Modes: []string{ModeApp, ModeTest}`: `all_spans`, `all_logs`, `span_errors`, `span_stack_dumps`, `log_errors`, `log_stack_dumps`. All others app only.
  - `GET /api/favorites?…&tests=1`.
  - `stateKey(app, source, tests)` → `"loghorn.state." + (app || "default") + "." + (tests ? "test" : "app") + "." + source`; `legacyStateKey(app, source)` = the old form, read only for app mode when the new key is absent.

- [ ] **Step 1: Write failing tests**

```go
// favorites_test.go TestListByMode: a queries.toml app favorite with no modes, one with modes=["test"],
// one with ["app","test"] -> List(app,"app") has 1st and 3rd; List(app,"test") 2nd and 3rd; round-trip
// through TOML keeps modes and omits it when empty.
// builtins_test.go TestBuiltinModes: List(app,"test") built-ins == {all_spans, all_logs, span_errors,
// span_stack_dumps, log_errors, log_stack_dumps}; kind_server not in it; a global override hiding
// span_errors hides it in both modes.
// web/favorites_test.go TestFavoritesByMode: GET /api/favorites?app=shop&tests=1 lists only test-mode
// favorites, counted under the test focus; POST with "modes":["test"] stores it.
// web/sql_favorites_test.go: /api/sql with tests=true defines favorite views only for test-mode favorites.
```

`columns.test.mjs`: `stateKey("shop","otel",true) === "loghorn.state.shop.test.otel"`; `stateKey("shop","otel",false) === "loghorn.state.shop.app.otel"`; `legacyStateKey("shop","otel") === "loghorn.state.shop.otel"`.

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/favorites/ ./internal/web/ -run 'TestListByMode|TestBuiltinModes|TestFavoritesByMode|TestSQLFavorites' -count=1` and the JS command from Global Constraints.
Expected: FAIL

- [ ] **Step 3: Implement** per Interfaces.

- [ ] **Step 4: Run tests, then the tree**

Run: `PATH=/opt/homebrew/opt/node@24/bin:$PATH go test ./internal/favorites/ ./internal/web/ -count=1` → PASS
Run: `go test ./... -count=1` → PASS

- [ ] **Step 5: Commit**

```bash
git add -A internal/
git commit -m "feat(favorites): favorites and remembered page state belong to a mode"
```

---

### Task 7: Test built-ins and the test SQL views

**Review: standard.** Model: opus (SQL design of the views and their fallbacks).

**Files:**
- Modify: `internal/favorites/builtins.go` (`test_failures`, `test_slowest`)
- Modify: `internal/duckstore/model.go` (views `loghorn.test_cases`, `loghorn.flaky_tests`, `loghorn.test_regressions` in `ModelDDL`'s core, after `instancesView`), `cmd_query.go` (`runSQL` sends `base_branch: defaultBranch(root)`)
- Modify: `help_topics.go` (`tests` topic examples), `README.md` if it lists the loghorn schema views
- Test: `internal/favorites/builtins_test.go`, `internal/duckstore/model_test.go`, `internal/store/sql_test.go`, `cmd_query_sql_test.go`

**Interfaces:**
- Consumes: `Model.Tests`, `Model.BaseBranch`, `SQLOptions.BaseBranch` (Task 4); `Modes` (Task 6).
- Produces:
  - `test_failures` (spans, samples, `Modes: [ModeTest]`, `ShowEmpty`): filter `Or: [test.case.result.status = fail, severe()]`; pins `time`, `test.case.name`, `name`, `test.suite.name`, `status_message`, `exception.message`, `duration_ms`.
  - `test_slowest` (spans, table, `Modes: [ModeTest]`, `ShowEmpty`): `GroupBy` `name`, `Aggregates` `max(duration_ms)`, `p95(duration_ms)`, `Order` `p95 duration_ms` descending.
  - `loghorn.test_cases` columns: `"time", trace_id, span_id, test, suite, status, error, duration_ms, "commit", branch, env_key`. Rows: spans with `test.case.name`, plus root spans (`parent_span_id IS NULL`) of traces with no `test.case.name` span. `test` = `coalesce(test.case.name, name)`; `status` = `test.case.result.status` when `pass`/`fail`, else `'fail'` when severity is ERROR or worse, else `'pass'`; `error` = `coalesce(status_message, exception.message, exception.type)`; `"commit"` = `vcs.ref.head.revision`; `branch` = `"vcs.ref.head.name"`. Reads only FixedFields/SpanFixedFields columns, identity columns, and `loghorn.attr(attributes, '<key>')` for anything else, so it builds on any store.
  - `loghorn.flaky_tests` columns `test, suite, "commit", passed, failed, last`: per test and commit (commit not NULL), both counts > 0.
  - `loghorn.test_regressions` columns `test, suite, branch, failed_at, error, trace_id, base_branch, base_passed_at`: per test and branch ≠ base, latest result on branch is `fail` and latest on base is `pass`. Base is `Model.BaseBranch` as a literal.

- [ ] **Step 1: Write failing tests**

```go
// model_test.go TestTestViews (test mode model): spans:
//  A: test.case.name "TestA", status fail, commit c1, branch feat, trace t1
//  B: test.case.name "TestA", status pass, commit c1, branch feat (later)        -> flaky on c1
//  C: no test.case.name, root span "TestB", severity ERROR, branch feat (latest)  -> test "TestB", status fail
//  D: name "TestB", root, severity unset, branch main                             -> pass on base
//  E: child span of C's trace (parent set)                                         -> not a test case
// test_cases has A,B,C,D (not E); flaky_tests one row (TestA,c1,1,1);
// test_regressions with BaseBranch "main" one row (TestB, feat).
// The views build on a store whose spans have none of the test.* fields.
func TestTestViews(t *testing.T)
// builtins_test.go TestTestBuiltins: test_failures/test_slowest validate (query.Validate) and are test-only.
```

`cmd_query_sql_test.go`: `TestQueryUsageExamplesRun` runs the `tests` topic's examples (at least one each over `loghorn.test_cases`, `loghorn.flaky_tests`, `loghorn.test_regressions`, written `loghorn query -tests -sql '…'`).

- [ ] **Step 2: Run to verify they fail**

Run: `go test ./internal/duckstore/ ./internal/favorites/ . -run 'TestTestViews|TestTestBuiltins|TestQueryUsageExamplesRun|TestModelViews|TestTablesListsModel|TestStoreSQLOneTablePerSource' -count=1`
Expected: FAIL

- [ ] **Step 3: Implement** per Interfaces; update the three `loghorn.tables` assertions named in `ModelDDL`'s comment.

- [ ] **Step 4: Run tests, then the tree**

Run: `go test ./... -count=1` → PASS

- [ ] **Step 5: Commit**

```bash
git add -A .
git commit -m "feat(favorites): test-mode built-ins and the test_cases, flaky_tests and test_regressions views"
```

---

## Self-review notes

- Spec coverage: Part 0 env/`_test` columns, `_instances` meaning, `instancesConfig` (T1); focus mode, default env, legacy values in URL/JSON/CLI (T3, T5); Part 1 CLI flags, `/api/sql` mode, `/api/focus/locate` mode, hint, help, page switch (T3–T5); Part 1b mark rule, process unit, writer, relabel, rollback, restart, archived rows stay app (T2); Part 2 modes, built-ins, state per mode, views (T6–T7). Part 3, the v5 finish and the measurement are plan 2.
- Task sizes (non-test, est.): T1 ~180, T2 ~200, T3 ~330, T4 ~300, T5 ~280, T6 ~180, T7 ~220.
- Migration of existing data: T1 (column step over the DuckDB file and every archive: new `_env`, `_test` = own mark); the process rule over old rows, the archive split and the end-to-end check are plan 2 Tasks 4–5.
