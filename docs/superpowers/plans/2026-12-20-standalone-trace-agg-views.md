# Trace and Aggregate as Standalone Views Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use agent-orchestration:orchestrating-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Trace and Aggregate become entries of the View picker, entered through fixed Filters rows (`trace_id`; `name`/`app`/`trace_id`), with one same-scale waterfall per trace and per top-level span.

**Architecture:** The server's aggregate learns to merge hand-picked traces. A new pure module (`viewstate.js`) holds ID parsing, view-value normalization, legacy-URL mapping and the waterfall's section split and scale, all node-tested. `app.js` treats `trace` and `aggregate` as `state.view` values with their own fixed sidebar rows and dispatches `runQuery` to `trace.js` / `agg.js`, which stop being layers; `nav.js`'s crumb stack, the sidebar lock and the Back/Esc closing go away.

**Tech Stack:** Go (net/http, internal/trace, internal/store over DuckDB), vanilla ES modules, `node --test` via `go test ./internal/web/` (`TestColumnsJS`).

**Spec:** `docs/superpowers/specs/2026-12-18-standalone-trace-agg-views-design.md`

## Global Constraints

- At most **20** trace IDs per view (Trace and Aggregate); more is refused at the row, and by the server with 400 `"at most 20 traces"`.
- Trace view's only row: field `trace_id`, operator `=` or `in`; it cannot be removed and no row can be added.
- Aggregate view rows: `name =`, `app =` (apps + All), `trace_id =`/`in`.
- Scale default `"same"`; toggle to `"fill"`; remembered in `localStorage` key `loghorn.traceScale`.
- Copy, verbatim: Trace empty state "Enter a trace_id in Filters, or click a trace ID in Samples."; Aggregate empty state "Enter a root span name or trace_id in Filters, or use ∑ on a root span in Samples."; section offset "+<dur> after the first"; synthetic aggregate root name "selected traces"; scale toggle labels "Same scale" / "Fill width".
- Trace offered under Spans and Logs; Aggregate under Spans only (a `view: "aggregate"` under Logs reads as Samples).
- Hand-picked traces (Aggregate with `trace_id`) ignore mode, focus and the `app` row; without IDs, mode, focus and `app` narrow the roots as today.
- `stateQ` writes `trace` only when `view` is `trace`, `agg` only when `view` is `aggregate`; in-memory values survive switching away within the session. `MODIFIED_KEYS` is unchanged.
- Save (`#fav-save`) is disabled in Trace and Aggregate.
- Legacy URLs (`trace=`, `span=` without `q.view`; `agg=`, `aggapp=`, `aggsvc=`) open the matching view, for one release.
- Every piece of log data reaches the DOM through `textContent` or attributes, never `innerHTML` (existing rule of trace.js/agg.js).
- Every async loader takes a sequence number and drops superseded answers (CLAUDE.md).

## Review Focus

1. **Messy pasted IDs** — `" 4BF9…, 4bf9… \n81c2"`, a trailing comma, the Cloud Trace form (`projects/x/traces/<id>`): split, trimmed, deduped case-insensitively, empty pieces dropped; the server's normalization stays the authority. (Test: `parseIds` cases, Task 2.)
2. **One bad ID among good ones** — a 404 or 500 for one trace shows an error section in its place; the others render and no global banner hides them. (Test: Task 4 browser check, step 6.)
3. **A zero-length section** (a trace of one log line, or every root of duration 0) under same scale with others, and when all sections are zero — no NaN widths, the axis shows only 0. (Test: `sectionScales` zero cases, Task 2.)
4. **Back after a link click** — clicking a trace ID in Samples with filters set, then Back, returns to Samples with those filters and results; Forward returns to the trace. (Test: Task 3 browser check.)
5. **Rapid Apply with different IDs, or a mode/app switch while in Trace** — the newest answer wins; a mode or app switch keeps the Trace view and its IDs (a trace shows both modes). (Test: Task 3 browser check, step 7.)

---

### Task 1: Aggregate over hand-picked traces (server)

Model: opus. Review: full (merge semantics over the store's both-modes reader).

**Files:**
- Modify: `internal/trace/aggregate.go` (`AggOptions`, `Operation`, `Aggregate`)
- Modify: `internal/store/store.go` (new `TracesRecords`)
- Modify: `internal/web/server.go` (`aggregate` handler, ~line 722)
- Modify: `CLAUDE.md` (the "Only a trace and `/api/context` … show both modes" bullet)
- Test: `internal/trace/aggregate_test.go`, `internal/web/server_test.go`, `internal/store/store_test.go` (or the file holding `TraceRecords` tests)

**Interfaces:**
- Produces:
  - `trace.AggOptions.TraceIDs []string` — when non-empty, only these traces are candidates; `App`, `From`, `To` are ignored; `Name` optional.
  - `trace.Operation.TraceIDs []string \`json:"traceIds,omitempty"\`` (normalized, as merged) and `Missing []string \`json:"missing,omitempty"\`` (named IDs with no merged root: absent, or no root named `Name`).
  - `trace.MaxPicked = 20`.
  - `(*store.Store).TracesRecords(ids []string) ([]record.Record, error)` — records of every named trace, both modes, every app (`trace_id IN (…)` over normalized IDs; empty list → nil, nil).
  - `GET /api/aggregate?trace=<id>&trace=<id>…[&name=]` — with `trace`, `name` optional; `app`, `from`, `to`, `focus` ignored. 400 `"at most 20 traces"` past 20; 404 `"none of those traces has a root span"` (or `"…named <name>"` with a name) when nothing merges.

- [ ] **Step 1: Write failing tests in `internal/trace/aggregate_test.go`**

  - `TestAggregatePickedSameName`: two traces, each one root `GET /x` → `Traces == 2`, one root node named `GET /x`, `TraceIDs` both, `Missing` empty.
  - `TestAggregatePickedEveryRoot`: one trace with two roots `a` and `b` (no parent) and one root `a` in a second trace → `Nodes[0].Name == "selected traces"`, `Nodes[0].Depth == 0`, its children named `a` (Traces 2) and `b` (Traces 1), `Traces == 2`.
  - `TestAggregatePickedOrphanRoot`: a trace whose top spans have a missing parent → the root merged is the first orphan child (same rule as `operationRoot` in trace.js / the current candidate rule).
  - `TestAggregatePickedWithName`: name `a` over traces T1 (root `a`) and T2 (root `b` only) → one root `a`, `Traces == 1`, `Missing == [T2]`.
  - `TestAggregatePickedIgnoresAppAndRange`: `App: "other"`, `From`/`To` excluding every span → still merges the picked traces.
  - `TestAggregatePickedUnknown`: an ID with no records → reported in `Missing`; all unknown → `ok == false`.
  - Existing `TestAggregate*` stay green unchanged (no-IDs path).

- [ ] **Step 2: Run them to see them fail**

  Run: `go test ./internal/trace/ -run 'TestAggregatePicked' -v`
  Expected: FAIL (unknown field `TraceIDs`).

- [ ] **Step 3: Implement in `internal/trace/aggregate.go`**

  With `TraceIDs` set: candidates are every span of a named trace whose parent is absent from that trace (or is itself), filtered by `Name` when given; no cap other than `MaxPicked`; all candidate roots of a trace are merged (a second root of the same name in one trace is a second call of that node, as nested calls are counted today). When the merged roots carry more than one distinct name, prepend a synthetic node: `Name "selected traces"`, `Type "span"`, `Depth 0`, `Parent ""`, `Traces` = traces merged, `Calls` = `Traces`, `P50Ms`/`P95Ms`/`TotalMs` over each trace's extent (earliest root start to latest root end), `TotalPct 100`, `SelfPct 0`; the per-name roots become its children at depth 1 and every descendant's depth shifts by one. `OpTotalMs` is the summed trace extents in that case. `Operation.Name` is `Name` or, when empty, the single root name, else `"selected traces"`.

- [ ] **Step 4: Run the trace tests**

  Run: `go test ./internal/trace/ -v -run 'TestAggregate'`
  Expected: PASS.

- [ ] **Step 5: Store reader test and implementation**

  Test `TestTracesRecords` beside the existing `TraceRecords` test: two traces, one app-mode and one test-mode, plus an unrelated trace → both named traces' records, not the third; mixed-case input IDs normalize. Implement `TracesRecords` with `record.NormalizeTraceID` per ID (drop empties, dedupe) and one `s.e.Records(ctx, "trace_id IN (?,?,…)", ids...)` under `s.read()`.

  Run: `go test ./internal/store/ -run TestTracesRecords -v` → PASS.

- [ ] **Step 6: Handler tests in `internal/web/server_test.go`**

  - `TestAggregateAPIPicked`: `?trace=A&trace=B` with no `name` → 200, `traceIds` has both.
  - `TestAggregateAPIPickedLimit`: 21 `trace` params → 400 `"at most 20 traces"`.
  - `TestAggregateAPIPickedIgnoresFocus`: a test-mode trace picked with `focus={"tests":false}` → still merged.
  - `TestAggregateAPIPickedNone`: unknown IDs → 404.
  - Existing `TestAggregateAPIErrors` keeps "name is required" when there is no `trace`.

- [ ] **Step 7: Implement the handler branch**

  `q["trace"]` non-empty → validate count (≤ `trace.MaxPicked`) and each length (≤ 256, as `/api/trace`), `name` ≤ 1024, read `TracesRecords`, call `trace.Aggregate` with `TraceIDs` and `Name`; skip range, app and focus parsing. Update the handler's doc comment.

- [ ] **Step 8: Update CLAUDE.md**

  In the bullet "Every record request, facet list and app list carries the mode…", change "Only a trace and `/api/context` (a log's neighbours) show both modes" to "Only a trace, an aggregate over hand-picked traces (`/api/aggregate?trace=`) and `/api/context` (a log's neighbours) show both modes".

- [ ] **Step 9: Run the packages**

  Run: `go test ./internal/trace/ ./internal/store/ ./internal/web/`
  Expected: PASS.

- [ ] **Step 10: Commit**

  `git commit -m "aggregate: merge hand-picked traces (?trace=), mode and focus aside"` with the touched files.

---

### Task 2: `viewstate.js` — the views' pure logic

Model: sonnet. Review: standard.

**Files:**
- Create: `internal/web/static/viewstate.js`
- Test: `internal/web/jstest/viewstate.test.mjs` (picked up by `TestColumnsJS`'s glob)

**Interfaces:**
- Produces (all exported, no DOM, no globals):
  - `MAX_IDS = 20`
  - `parseIds(text: string | string[]): string[]` — split strings on commas, whitespace and newlines; trim; drop empties; dedupe case-insensitively keeping the first spelling; keep order. Does not lowercase or strip a `projects/…/traces/` prefix (the server normalizes).
  - `normTrace(raw): { ids: string[], op: "=" | "in" }` — from `q.trace`; bad input → `{ ids: [], op: "=" }`; `op` `"="` with more than one ID becomes `"in"`.
  - `normAgg(raw): { name: string, app: string, ids: string[], op: "=" | "in" }` — `app` `""` reads `"*"`.
  - `legacyView(params: URLSearchParams): { view: "trace", trace: {ids, op}, span: string, focus: string } | { view: "aggregate", agg: {name, app, ids, op} } | null` — `trace=`/`span=` → trace (ids from `trace`, `span` kept); `agg=` with `aggapp` (else `aggsvc`, else `"*"`) → aggregate; neither → null.
  - `seedTrace(filters: object[]): { ids: string[], op } ` — the values of the first filter whose `field` is `trace_id` and `op` is `=` or `in`; else `{ ids: [], op: "=" }`.
  - `splitSections(data): Section[]` where `Section = { traceId, rootId, nodeIds: string[], t0, t1, offsetMs, index }` — `data` is one `/api/trace` answer (`nodes` in pre-order with `depth`, `kind`, `startMs`, `durationMs`). Each depth-0 node of kind `span` or `missing` starts a section holding it and its subtree; depth-0 leaves (`log`, `event`) join the first section at its end; a trace with no depth-0 span or placeholder is one section of everything. `t0`/`t1` are the min start / max end over the section's nodes; `offsetMs = t0 − first section's t0`; `index` counts from 0 within the trace.
  - `sectionScales(sections: Section[], mode: "same" | "fill"): number[]` — the axis length per section: `"same"` → the max of `t1 − t0` over all sections, `"fill"` → each its own; any length ≤ 0 becomes `0.001` (so widths stay finite).

- [ ] **Step 1: Write `viewstate.test.mjs`**

  Cases, with exact expectations:
  - `parseIds(" 4BF9, 4bf9 \n81c2,,")` → `["4BF9", "81c2"]`; `parseIds(["a b", "c"])` → `["a","b","c"]`; `parseIds("")` → `[]`.
  - `normTrace({ ids: ["a","b"], op: "=" })` → `{ ids: ["a","b"], op: "in" }`; `normTrace(null)` → `{ ids: [], op: "=" }`.
  - `normAgg({ name: "GET /x", app: "" })` → `{ name: "GET /x", app: "*", ids: [], op: "=" }`.
  - `legacyView(new URLSearchParams("trace=abc&span=s1&focus=f"))` → trace view, ids `["abc"]`, span `"s1"`, focus `"f"`; `legacyView(new URLSearchParams("agg=GET%20%2Fx&aggsvc=api"))` → aggregate, app `"api"`; empty → `null`.
  - `seedTrace([{ field: "app", op: "=", values: ["x"] }, { field: "trace_id", op: "in", values: ["a","b"] }])` → `{ ids: ["a","b"], op: "in" }`.
  - `splitSections`: two depth-0 spans at 0–100 and 340–400 with a child each → 2 sections, second `offsetMs` 340, `t0` 340, `t1` 400; a depth-0 log at 50 → in the first section's `nodeIds`, last; a depth-0 `missing` with two children → one section; logs only → one section.
  - `sectionScales` of lengths `[100, 60]`: same → `[100, 100]`, fill → `[100, 60]`; lengths `[0, 0]` → `[0.001, 0.001]` in both modes.

- [ ] **Step 2: Run to see it fail**

  Run: `go test ./internal/web/ -run TestColumnsJS`
  Expected: FAIL (cannot find module `viewstate.js`).

- [ ] **Step 3: Implement `viewstate.js`** with the signatures above.

- [ ] **Step 4: Run**

  Run: `go test ./internal/web/ -run TestColumnsJS`
  Expected: PASS.

- [ ] **Step 5: Commit** — `web: viewstate.js, the trace and aggregate views' pure logic`.

---

### Task 3: Trace becomes a view

Model: opus. Review: standard (Opus reviewer: over 40 lines).

The waterfall still renders one trace as today (sections come in Task 4), but it is now `state.view === "trace"`, entered from the picker or a link, with a fixed sidebar row. The aggregate stays a layer until Task 5; its slowest-call link and the trace's "Aggregate this operation" button keep working across the change.

**Files:**
- Modify: `internal/web/static/app.js` (`VIEWS`, `applyQuery`, `stateQ`, `saveURL`, `syncView`, `setView`, `runQuery` dispatch, `followURL`, `traceLinked`, `submitQuery`, the Esc handler at ~line 1060, Save button state, `init`)
- Modify: `internal/web/static/trace.js` (drop `openTrace`'s layer/crumb logic; new exports)
- Modify: `internal/web/static/agg.js` (slowest link → `d.openView`)
- Modify: `internal/web/static/heatmap.js` if it opens traces (grep `openTrace`)
- Modify: `internal/web/static/index.html` (`<option value="trace">Trace</option>` in `#sb-view`; `#view-filters` container in `#sb-filters` after `#triples`; remove `#trace-close`; data-views on `#sb-from`, `#sb-to`, search bar)
- Modify: `internal/web/static/nav.js` (trace crumbs gone: `LOCK_KEEP.trace`, `NOTES.trace`, `crumbFromURL`'s trace branch)
- Modify: `internal/web/static/app.css` (fixed row style)

**Interfaces:**
- Consumes: Task 2's `MAX_IDS`, `parseIds`, `normTrace`, `legacyView`, `seedTrace`.
- Produces:
  - `app.js` `openView(view: "trace" | "aggregate", values, { push = true, span = "", focus = "" } = {})` — sets `state.view` and `state.trace` (or `state.agg`), redraws the sidebar, `pushState` when `push` (else `replaceState`), runs `runQuery()`. Passed to trace.js/agg.js as `deps.openView`. Task 5 adds the `"aggregate"` branch.
  - `state.trace: { ids, op }`, written by `stateQ` only while `state.view === "trace"`.
  - `trace.js` exports `showTraces(values: { ids, op }, { span, focus }): Promise<void>` (fetches, renders, guarded by its sequence number; with no ids and a `span`, fetches `/api/trace?span=` and then calls `d.setTraceIds([traceId])`), `hideTraces()`, `traceURLParams(): string` (only `&span=`/`&focus=`), `followTraceURL()` (applies `span`/`focus` of the current URL to the loaded trace without a fetch). `openTrace`, `restoreTraceFromURL`, `cancelTrace`, `traceLoading` are removed; `agg.js` imports none of them afterwards (`openAggregate` no longer calls `cancelTrace`, and `aggRangeChanged` drops its `traceLoading()` check).
  - `deps` added to `initTrace`: `openView`, `setTraceIds(ids: string[])`.

- [ ] **Step 1: State and URL**

  `VIEWS` gains `"trace"`. `applyQuery` sets `state.trace = normTrace(q.trace)` (keeping the in-memory value when `q.trace` is absent); `stateQ` deletes `full.trace` unless `full.view === "trace"` (and `full.agg` unless `"aggregate"`). `loadURL`: when `q.view` is not set and `legacyView(params)` names a trace, set `state.view = "trace"`, `state.trace`, and keep `span`/`focus` as URL params. `saveURL` keeps appending `traceURLParams()`.

- [ ] **Step 2: Fixed rows**

  `drawViewFilters()` in app.js renders into `#view-filters` (and hides `#triples` and the add-filter control) when `state.view` is `trace`: a row shaped like a filter row (`.triple` classes) with a static `trace_id` label in place of the field picker, an operator select (`=`, `in`) and a value box (`input` for `=`, `tagInput` for `in`). Edits update a pending copy and call `markPending()`; `submitQuery` commits it to `state.trace` through `normTrace({ ids: parseIds(...), op })`. More than `MAX_IDS` IDs → the row shows its inline error "at most 20 trace IDs" and Apply does not run. Placeholder of the empty input: `trace ID`.

- [ ] **Step 3: View switching**

  `syncView` shows `#trace` and hides `#bar`, `#results`, `#results-head` when the view is `trace`, and the reverse otherwise; rows with `data-views` follow as now (give `#sb-from`, `#sb-to` `data-views` listing every view but `trace`; the LIMIT/sort/group/… rows already list theirs). Disable `#fav-save` in `trace`. `setView("trace")` seeds `state.trace` from `seedTrace(state.filters)` when `state.trace.ids` is empty. `runQuery` with `state.view === "trace"` calls `showTraces(state.trace, urlSpanFocus())` and returns (no record query); `state.trace.ids` empty → the view shows only the empty-state line "Enter a trace_id in Filters, or click a trace ID in Samples." in `#trace-rows`, toolbar disabled. The trace option is offered under both sources.

- [ ] **Step 4: Links and history**

  `traceLinked` calls `openView("trace", { ids: [v], op: "=" })` for a trace ID and `openView("trace", { ids: [], op: "=" }, { span: v })` for a span ID; same in heatmap.js and agg.js's slowest-call link (`openView("trace", { ids: [n.slowest.traceId], op: "=" }, { span: n.slowest.spanId })`). `followURL`: drop the `currentCrumbs()` early return; when `q`, `fav` and mode are unchanged and the view is `trace`, call `followTraceURL()` and return. `focusOn` pushes an entry whose `history.state` is `{ traceFocus: true }`; `unfocus` calls `history.back()` when `history.state?.traceFocus`, else rewrites the URL without `focus`.

- [ ] **Step 5: Remove the trace layer's closing**

  Delete `#trace-close`, `closeTrace`, trace.js's Esc handler and its `popstate` handler, `showView`/`hideView` (replaced by `syncView` + `hideTraces`), and the trace parts of `nav.js` (`LOCK_KEEP.trace`, `NOTES.trace`, `crumbFromURL`'s trace branch, crumb labels for `kind: "trace"`). Remove `!$("trace").hidden` from app.js's Esc guard. Grep: `rg -n "openTrace|closeTrace|restoreTraceFromURL|cancelTrace|traceLoading|trace-close" internal/web/static` → no hits.

- [ ] **Step 6: Tests and build**

  Run: `go test ./internal/web/ && go build ./...`
  Expected: PASS, builds.

- [ ] **Step 7: Browser check** (demo: `go run ./internal/web/demo -spans <spans file> <logfile>` with `HOME` pointed at a temp dir; see CLAUDE.md for port and stale-server checks)

  1. Pick Trace with no ID → empty-state line; Filters shows only the `trace_id` row; From/To, Columns, search bar hidden; Save disabled.
  2. Samples with a `trace_id = X` filter → pick Trace → row seeded with X, trace shows.
  3. Click a trace ID in Samples (with another filter set) → Trace with that ID; Back → Samples with the filter and results; Forward → the trace.
  4. Click a span ID → the trace opens with that span selected and the row shows its trace ID.
  5. Focus on span → Back unfocuses; reload a focused URL → focused.
  6. A legacy URL `/?trace=<id>` opens Trace.
  7. Apply ID A then quickly ID B → B shows; switch mode App↔Tests while in Trace → still Trace with B.
  8. Aggregate layer's slowest-call link opens the Trace view.

- [ ] **Step 8: Commit** — `web: Trace is a view, entered by a fixed trace_id row`.

---

### Task 4: Several traces, one section per root, same scale

Model: opus. Review: standard (Opus reviewer).

**Files:**
- Modify: `internal/web/static/trace.js` (`tv`, `setData`, `renderTrace`, `traceRow`, `selectNode`, find, critical, self table, `operationRoot` use)
- Modify: `internal/web/static/index.html` (`#trace-scale` toggle button in `#trace-tools`)
- Modify: `internal/web/static/app.css` (`.trace-section-head`, collapsed section, `.trace-section-error`)

**Interfaces:**
- Consumes: Task 2's `splitSections`, `sectionScales`; Task 3's `showTraces`, `followTraceURL`, `deps.openView`.
- Produces: `tv.traces: Array<{ traceId: string, data: object | null, error: string }>` in ID order; `tv.scale: "same" | "fill"`. `byId` spans every loaded trace (IDs are deduped by `parseIds`; on a node ID collision across traces the first trace's node wins — documented in a comment).

- [ ] **Step 1: Fetch several**

  `showTraces` issues one `GET /api/trace?trace=<id>` per ID in parallel (`Promise.allSettled`) under one sequence number; a rejected one becomes `{ traceId, data: null, error: err.detail || err.message }`. Only when every ID fails is the page's error banner used; otherwise `clearError()`. A trace already loaded with the same ID is reused on a pure re-render (same IDs, Reload button forces a fetch).

- [ ] **Step 2: Sections**

  For each loaded trace, `splitSections(data)`; draw, per section in order: a header row spanning the grid (`.trace-section-head`: twisty to collapse the section, trace ID (first section of a trace only), root name, local start time, duration, span/log counts for the first section of a trace, and for `index > 0` "+<fmtMs(offsetMs)> after the first"), an axis row of that section's scale, then its rows with bars positioned by `(startMs − t0) / D`. An error trace draws one `.trace-section-error` row: trace ID and its error text. Collapsed sections persist in `tv.collapsedSections` (`traceId + ":" + rootId`) until the ID list changes.

- [ ] **Step 3: Scale toggle**

  `#trace-scale` button, text "Same scale" when `tv.scale === "same"` (`aria-pressed="true"`), "Fill width" otherwise; click flips, stores `loghorn.traceScale`, re-renders. The header shows the mode in force (the button label), per the anti-goal "different scales silently mixed".

- [ ] **Step 4: Tools across sections**

  Find, Critical path, Logs & events, Hide/Expand leaves and Expand all act on every section. Focus on span shows only that span's section, rebased to the span's subtree (existing `t0`/`t1` code), scale `fill`. The detail pane and the self-time table follow the selected node's trace (no selection: the first loaded trace). "Aggregate this operation" uses the selected node's trace's `operationRoot` (else the first trace's) and calls `d.openAggregate` as before (Task 5 swaps it for `openView`). The header (`#trace-head`) shows, with several traces, "N traces" and the IDs' count of errors; with one trace, as today.

- [ ] **Step 5: Tests and build**

  Run: `go test ./internal/web/` → PASS (viewstate tests cover the split and scale).

- [ ] **Step 6: Browser check**

  1. `trace_id in [A, B]` where B is 7× A → two sections, same scale: B's bars run the full width, A's about a seventh; toggle Fill width → both full width; reload keeps the mode.
  2. A trace with two roots (the demo fixture or a hand-made spans file: two spans without parents, the second starting 340 ms later) → two sections, the second's header "+340 ms after the first", each axis from 0.
  3. A trace with a missing parent → one section for the placeholder and its children.
  4. A log-only trace beside a span trace, same scale → no NaN, its axis shows 0.
  5. `in [A, nonexistent]` → A renders, a section row for the bad ID with its 404 text, no banner.
  6. Find across two traces steps through matches in both; selecting a span in B shows B's self-time table.

- [ ] **Step 7: Commit** — `web: several traces and roots, each its own zeroed section, same scale by default`.

---

### Task 5: Aggregate becomes a view; the crumb stack goes

Model: opus. Review: standard (Opus reviewer).

**Files:**
- Modify: `internal/web/static/app.js` (`VIEWS` + `"aggregate"`, `applyQuery`/`stateQ` for `state.agg`, `openView`'s aggregate branch, `drawViewFilters` for the three rows, `syncView`, `runQuery` dispatch, `aggLinked`, `markPending`'s `aggRangeChanged` call, `rootLabel`, `init`)
- Modify: `internal/web/static/agg.js` (`showAggregate`, `hideAggregate`; request with `trace=`; `Missing` note; drop layer, Esc, popstate, `closeAgg`, `restoreAggregateFromURL`, `aggRangeChanged`, `cancelAggregate`, `aggURLParams`)
- Modify: `internal/web/static/trace.js` ("Aggregate this operation" → `d.openView("aggregate", …)`)
- Delete or shrink: `internal/web/static/nav.js` (builder's choice per spec); remove `#crumbs`, `#sb-note` from `index.html`, their CSS, `#agg-close`
- Modify: `internal/web/static/index.html` (`<option value="aggregate">Aggregate</option>`)
- Modify: `CLAUDE.md` (replace the "The trace and aggregate views stack…" bullet with one describing `openView`, `state.trace`/`state.agg` written only in their view, and `history.state.traceFocus`)
- Modify: `docs/guide/web-view.md`, `docs/features.md` (Opening: the View picker and its rows; several traces; same scale)

**Interfaces:**
- Consumes: Task 1's `/api/aggregate?trace=…` and `traceIds`/`missing`; Task 2's `normAgg`, `legacyView`, `parseIds`, `MAX_IDS`; Task 3's `openView`, `drawViewFilters`.
- Produces: `state.agg: { name, app, ids, op }`; agg.js exports `initAggregate(deps)`, `showAggregate(values, range): Promise<void>`, `hideAggregate()`.

- [ ] **Step 1: State, rows, switching**

  `applyQuery` sets `state.agg = normAgg(q.agg)` and reads `view: "aggregate"` under Logs as `"samples"`; the Aggregate option is hidden and disabled under Logs (as Heatmap). `drawViewFilters` for `aggregate`: `name` row (`=` only, text input, placeholder "root span name"), `app` row (`=` only, a select of the app list plus All, value `"*"`), `trace_id` row (`=`/`in`, as in Trace). While `trace_id` has IDs, the `app` row and From/To are hidden. Apply commits through `normAgg`; neither name nor IDs → empty-state line "Enter a root span name or trace_id in Filters, or use ∑ on a root span in Samples." Save disabled. Legacy `agg=`/`aggapp=`/`aggsvc=` URLs map through `legacyView`.

- [ ] **Step 2: Fetch**

  `showAggregate` builds `/api/aggregate?…`: with IDs, `trace=<id>` repeated plus `name` if set (no range, app or focus); without, as today (name, app, from, to, focus). Sequence-guarded; reuse the cached answer when its key matches, as now. `missing` non-empty → a note in `#agg-head`: "<n> traces had no root" + (name ? " named " + name : "") with the IDs in its title.

- [ ] **Step 3: Links**

  `aggLinked` → `openView("aggregate", { name: v, app: state.app === "*" ? "*" : state.app, ids: [], op: "=" })`; the trace's "Aggregate this operation" → `openView("aggregate", { name: root.name, app: root.app || "*", ids: [], op: "=" })`. A range change (Apply with a new From/To) re-runs the aggregate through `runQuery`; delete `aggRangeChanged` and its call.

- [ ] **Step 4: Remove the stack**

  Remove `#crumbs`, `#sb-note`, `#agg-close`, `lockSidebar`, `LOCK_KEEP`, `NOTES`, `navState`, `currentCrumbs`, `goTo`, `back`, `syncNav` and their callers; app.js's Esc handler loses its `$("agg").hidden` guard. Then: `rg -n "syncNav|navState|currentCrumbs|crumbs|sb-note|agg-close|openAggregate|aggURLParams" internal/web/static` → no hits; and for each remaining `export` of trace.js, agg.js and nav.js (if kept), `rg` finds an importer.

- [ ] **Step 5: Docs**

  Update CLAUDE.md's Web view bullet (see Files) and the CLAUDE.md "A loader's success path calls `clearError` (`runQuery`, `openTrace`, `openAggregate`)" bullet to name `showTraces`/`showAggregate`, and "A browser check of a view with no button yet…" if it names removed functions. Update `docs/guide/web-view.md` and `docs/features.md` "Opening" lines.

- [ ] **Step 6: Tests and build**

  Run: `go test ./internal/web/ ./internal/trace/ && go vet ./internal/web/...`
  Expected: PASS.

- [ ] **Step 7: Browser check**

  1. Pick Aggregate cold → three rows, empty-state line.
  2. `∑` on a root span in Samples → Aggregate with name and app filled, From/To shown; change From and Apply → re-aggregated.
  3. Add two trace IDs (one of the other mode) → app row and From/To hide; merged over both; a third ID with no root named the name → the "had no root named" note.
  4. Two picked traces with different root names → top node "selected traces".
  5. Slowest-call link → Trace view; Back → Aggregate with its rows.
  6. Switch source to Logs while in Aggregate → Samples; the picker offers Trace but not Aggregate.
  7. Legacy `/?agg=GET%20%2Fx&aggapp=api` opens Aggregate.
  8. No breadcrumb, no locked sidebar, Esc does nothing in either view.

- [ ] **Step 8: Commit** — `web: Aggregate is a view; the view stack and sidebar lock are gone`.
