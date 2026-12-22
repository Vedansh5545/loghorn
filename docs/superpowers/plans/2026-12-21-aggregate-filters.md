# Aggregate filters Implementation Plan

> **For agentic workers:** execute with agent-orchestration:orchestrating-plans. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The Aggregate view's traces are chosen by the query's ordinary filters (grouped by `trace_id`), scoped by the header's app, mode and focus and by From/To, through one server path.

**Architecture:** A new `query.TraceSet` runs the query's relation and filters and returns the most recent distinct `trace_id`s. `Store.AggregateRecords` reads those traces whole from the focus's mode view. `trace.Aggregate` merges any set of traces (today's picked path, generalized), and `POST /api/aggregate` takes the page's query JSON. The page drops its fixed Aggregate rows and sends `request(state)`.

**Tech Stack:** Go, DuckDB (cgo), vanilla JS modules, `node --test` via `go test ./internal/web/`.

**Spec:** `docs/superpowers/specs/2026-12-21-aggregate-filters-design.md` (amends `2026-12-18-standalone-trace-agg-views-design.md`).

## Global Constraints

- The trace set is the most recent `trace.AggCap` (1000) distinct `trace_id`s, ordered by `max(_time)` of the matching spans, descending.
- No filters is valid: every trace with a span in range (capped).
- Traces are read whole (every app) but only from the focus's mode view (`duckstore.RecordsView(f.Mode())`).
- Every record query goes through `Backend.Relation` / `Engine.Relation` with `q.Focus.ForApp(q.App).Bound()` as the cond (CLAUDE.md).
- The trace-set statement selects narrow columns only (`trace_id`, `_time`); never `_raw` or `attributes`.
- No users: remove the `GET /api/aggregate` form outright; convert old page state (`q.agg`, `agg=`/`aggapp=`/`aggsvc=`) once.
- Performance target: 500 ms for a result.
- loghorn is a public repo: no private app names in code, tests or commits.

## Review Focus

1. A `trace_id` filter (`=` or `in`) outside From/To matches nothing — expected under the spec; the page's ∑/legacy conversion must not silently produce an empty view without the "no traces" message. (Task 3 test: legacy `q.agg` with ids converts to a `trace_id in` filter.)
2. A refused filter in Aggregate must mark its row (400 with `filter`/`alt`), like /api/query. (Task 2 test `TestAggregateAPIRefusedFilter`.)
3. Test-mode page (`"tests":true`) must aggregate test traces only. (Task 1 test `TestAggregateRecordsMode`.)
4. A trace with a matching span whose other spans started before From must still come whole (the widened outer bound). (Task 1 test `TestAggregateRecordsKeepsSpansBeforeRange`, adapted.)
5. Under All apps a trace spanning two apps merges both apps' spans. (Task 1 test `TestAggregateRecordsWholeAcrossApps`.)

---

### Task 1: Trace set and trace reader (query + store)

**Review: full** (query and DuckDB read path)

**Files:**
- Modify: `internal/query/sqlrun.go` (add `TraceSet`)
- Modify: `internal/duckstore/read.go` (add `ModeRecords`)
- Modify: `internal/store/store.go:589-671` (replace `AggregateRecords`/`aggregateWhere`; keep `padNanos`, `spanSlack`; delete `TracesRecords` only if Task 2 removes its last caller — leave it here)
- Test: `internal/query/sqlrun_test.go` or a new `internal/query/traceset_test.go`, `internal/store/aggregate_test.go`, `internal/store/pushdown_test.go`, `internal/store/focus_test.go`, `internal/store/env_scope_test.go`, `internal/store/bench_test.go`

**Interfaces:**
- Produces:
  - `func TraceSet(ctx context.Context, b Backend, s schema.Schema, q Query, now time.Time, limit int) (TraceSetResult, error)` in package `query`.
  - `type TraceSetResult struct { IDs []string; Capped bool; From, To time.Time }`: IDs normalized as stored, most recent first, at most `limit`; `Capped` when more than `limit` traces match; From/To the resolved range (To zero when open).
  - `func (e *Engine) ModeRecords(ctx context.Context, tests bool, where string, args ...any) ([]record.Record, error)`: as `Records`, over `RecordsView(tests)`.
  - `func (s *Store) AggregateRecords(ctx context.Context, sch schema.Schema, q query.Query, now time.Time, limit int) (AggregateSet, error)` with `type AggregateSet struct { Records []record.Record; TraceIDs []string; Capped bool; From, To time.Time }` in package `store`.

- [ ] **Step 1: Write failing tests.**
  - `query`: `TestTraceSet` over the package's existing DuckDB test backend: three traces, filter `duration_ms > 100` matches spans of two → `IDs` those two, newest first; `limit 1` → one ID, `Capped true`; spans with NULL `trace_id` never appear; no filters → every trace in range.
  - `store`: rewrite `TestAggregateRecordsScoped` to take a `query.Query` (filters `name = GET /orders`, App, Range) and assert `TraceIDs` and that every span of each trace is in `Records`; keep `TestAggregateRecordsKeepsSpansBeforeRange` with the new signature; add `TestAggregateRecordsMode` (a test-mode focus returns only `_test` traces, app mode only app ones) and `TestAggregateRecordsWholeAcrossApps` (App `shop`, a trace whose child span is app `pricing`: the child is in `Records`).
  - `pushdown_test.go`: add case `"aggregate trace set"` (source otel, Range rng, Filters `name = …`) running `query.TraceSet`, and keep `TestAggregateRecordsPushTimeDown` for the whole-trace read.
- [ ] **Step 2: Run** `go test ./internal/query/ ./internal/store/ -run 'TraceSet|AggregateRecords|PushTimeDown'` — expected FAIL (undefined).
- [ ] **Step 3: Implement `TraceSet`.** Reuse `newSQLRun` (with `q.View` cleared so no sort/group columns are added); `tid := x.need(schema.Field{Path: "trace_id", Type: schema.TString})` before the WITH is built; statement `x.with + "SELECT v<tid> FROM m WHERE v<tid> IS NOT NULL GROUP BY v<tid> ORDER BY max(_time) DESC NULLS LAST, v<tid> LIMIT ?"` with `limit+1`.
- [ ] **Step 4: Implement `ModeRecords` and `AggregateRecords`.** Under `s.read()` and `s.e.ReadOnly` as `run` does: focus `q.Focus.ForApp(q.App)`; `TraceSet`; if no IDs return an empty set; then `ModeRecords(ctx, f.Mode(), "_source = 'otel' AND trace_id IN (?,…) AND <outer bound>", …)` where the outer bound is today's `aggregateWhere` padding by `MaxSpanDuration + spanSlack` (extract it as `func (s *Store) outerBound(ctx, from, to time.Time) (string, []any)`; untimed spans always kept). Delete `aggregateWhere`. Update callers in store tests and `bench_test.go`; leave `internal/web` compile errors to Task 2 — if `go build ./...` must pass at commit, add a temporary adapter in `server.go` that Task 2 replaces (keep the GET handler compiling by building a `query.Query{Source:"otel", App: app, Range: rng, Focus: focus, Filters: name = name}`).
- [ ] **Step 5: Run** `go test ./internal/query/ ./internal/store/ ./internal/duckstore/` and `go build ./... && go vet ./...` — expected PASS.
- [ ] **Step 6: Commit** `git commit -m "store: aggregate selects traces by the query's filters" -- <paths>`.

### Task 2: One merge, POST /api/aggregate

**Review: full**

**Files:**
- Modify: `internal/trace/aggregate.go` (one entry; drop name path, `MaxPicked`, `AggOptions.Name`/`App`/`TraceIDs`)
- Modify: `internal/web/server.go:137,725-830` (route, handler; delete `aggregatePicked`)
- Modify: `internal/store/store.go` (delete `TracesRecords` if now unused)
- Test: `internal/trace/aggregate_test.go`, `internal/web/server_test.go`, `internal/web/focus_test.go`, `internal/web/errors_test.go`

**Interfaces:**
- Consumes: `store.AggregateSet`, `Store.AggregateRecords` (Task 1).
- Produces:
  - `func Aggregate(recs []record.Record, o AggOptions) (Operation, bool)` with `type AggOptions struct { TraceIDs []string; Capped bool; From, To time.Time }`: every root of each listed trace merged by name, the synthetic `pickedName` root when names differ (today's `aggregatePicked`, without the `MaxPicked` limit). `Operation` keeps its JSON shape; `name` is the merged root's name, or `"selected traces"`; `matched` = `len(TraceIDs)`, `capped` = `o.Capped`, `cap` = `AggCap`; `missing` lists listed traces with no root.
  - `POST /api/aggregate`, body: the page's query JSON (as `/api/query`), `source` must be `otel` (400 `"aggregate needs spans"` otherwise). Validation and errors as `runQuery`: decode, focus validate, `effective` schema, `q.Validate` with `FilterError` → 400 `{"error","filter","alt"}`, `focusFor`. 404 `"no traces match"` when the set is empty. Answer: the `Operation` JSON.

- [ ] **Step 1: Write failing tests.**
  - `trace`: fold the `TestAggregatePicked*` tests into `TestAggregate*` over the new options (same-name merge, every root, second root same name, orphan root, zero duration, unknown → false); delete `TestAggregateApp`, `TestAggregateRange`, `TestAggregatePickedWithName`, `TestAggregatePickedIgnoresAppAndRange`; `TestAggregateCap` asserts `capped` and `cap` pass through; `TestAggregateFixture`/`JSONShape` adapted.
  - `web`: rewrite `TestAggregateAPI`, `TestAggregateAPIRange`, `TestAggregateFocusParam`, `TestAggregateAPIPicked` (now `"trace_id in [...]"` filter), focus_test's aggregate calls and errors_test's entry as POSTs with a query body; add `TestAggregateAPIRefusedFilter` (a filter on `duration_ms` with value `"abc"` → 400 with `"filter":0`), `TestAggregateAPIAnyFilter` (`duration_ms > N` selects traces whose roots differ → name `"selected traces"`), `TestAggregateAPILogsRefused`. Delete `TestAggregateAPIPickedLimit`, `TestAggregateAPIPickedIgnoresFocus` and the name-length/`name is required` cases.
- [ ] **Step 2: Run** `go test ./internal/trace/ ./internal/web/ -run Aggregate` — expected FAIL.
- [ ] **Step 3: Implement** `trace.Aggregate` and the handler (share `runQuery`'s decode/validate prefix as `func (s *server) parseQuery(w, r, body) (query.Query, schema.Schema, bool)` used by both). Remove the Task 1 adapter.
- [ ] **Step 4: Run** `go test ./internal/... && go vet ./...` and `golangci-lint run --no-config --default=none -E unused --tests=false ./internal/...` until it prints nothing — expected PASS.
- [ ] **Step 5: Commit** `git commit -m "web: POST /api/aggregate takes the query" -- <paths>`.

### Task 3: Page — filters drive Aggregate

**Files:**
- Modify: `internal/web/static/app.js` (`drawViewFilters`, `syncFixedRows`, `commitViewRow`, `openView`, `stateQ`/`saveURL` around 462 and 553-593, the ∑ link at 2193, `runQuery` dispatch at 3059, `syncView`)
- Modify: `internal/web/static/agg.js` (`aggPath` → POST body, `showAggregate` signature, header in `renderAgg`, `EMPTY_TEXT`)
- Modify: `internal/web/static/viewstate.js` (remove `normAgg`; `legacyView` and a new `aggToFilters`)
- Modify: `internal/web/static/trace.js:142` ("Aggregate this operation")
- Modify: `internal/web/static/index.html:131` (`#sb-group` `data-views` gains `aggregate`), `app.css` (greyed fixed chip)
- Modify: `CLAUDE.md` (the two rules the spec's "Docs to change" names)
- Test: `internal/web/jstest/viewstate.test.mjs`

**Interfaces:**
- Consumes: `POST /api/aggregate` (Task 2).
- Produces:
  - `export function aggToFilters(agg) -> Filter[]` in `viewstate.js`: `{name, ids, op}` → `[{field:"name", op:"=", value:name}]` if name, plus `{field:"trace_id", op: ids.length>1 ? "in" : "=", value…}` in the shape `state.filters` uses; app dropped.
  - `export async function showAggregate(body, { reload })` in `agg.js`: `body` is `request(state)` with the record-view-only keys (columns, groupBy, aggregates, sort, limit, offset) removed; the cache key is `JSON.stringify(body)`.
  - `openView("aggregate", { name })` replaces `state.filters` with the one `name` row (history pushed first).

- [ ] **Step 1: Write failing tests** in `viewstate.test.mjs`: `aggToFilters({name:"GET /x", app:"api", ids:[], op:"="})` → one name filter; with two ids → name filter plus `trace_id in`; one id → `trace_id =`; empty → `[]`; `legacyView(new URLSearchParams("agg=GET%20%2Fx&aggapp=a"))` → `{ view: "aggregate", filters: [name filter] }`. Remove the `normAgg` assertions.
- [ ] **Step 2: Run** `go test ./internal/web/ -run TestColumnsJS` — expected FAIL.
- [ ] **Step 3: Implement.** Aggregate uses `#triples` (`ownView` true only for Trace in `drawViewFilters`); `#sb-group` in Aggregate shows a fixed `trace_id` chip (titled "Aggregate merges the traces the filters match") and never reads or writes `state.groupBy`; From/To always visible in Aggregate; reading `q.agg` or legacy params converts once via `aggToFilters` into `state.filters`; ∑ and Trace's link call `openView("aggregate", { name })`. `renderAgg` header: name as returned, scope app (header's), range, `N filters` (rows in title), count with "(capped, most recent)"; drop the `picked` scope. Every new async path keeps the sequence guard.
- [ ] **Step 4: Run** `go test ./internal/web/` — expected PASS. Rebuild (`go build ./...`) and check in a browser per CLAUDE.md (demo with `-spans`, own port, `lsof` check): Samples → add `duration_ms > 100` → switch to Aggregate → merged tree; Group by row shows `trace_id` greyed; no app row; Back from a ∑ link restores filters. Screenshot path in the ledger.
- [ ] **Step 5: Update CLAUDE.md** (the hand-picked-traces-show-both-modes rule; `state.agg` in the Trace/Aggregate paragraph).
- [ ] **Step 6: Commit** `git commit -m "web: Aggregate view takes the query's filters" -- <paths>`.
