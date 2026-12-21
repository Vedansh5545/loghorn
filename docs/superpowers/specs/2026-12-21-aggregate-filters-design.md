# Aggregate view: ordinary filters, grouped by trace_id — design

Date: 2026-12-21. Status: draft, for the user's review.

Amends `2026-12-18-standalone-trace-agg-views-design.md` (its "Aggregate
view" section and the calls about hand-picked traces). The Trace view is
unchanged.

Decided with the user 2026-12-21: the Aggregate view's Filters are the
query's ordinary filter rows; the view is shown as grouped by `trace_id`;
the `app` row goes (the header picks the app); `name` is a plain filter, so
it may match a child span; trace IDs follow the same scope as every other
filter.

## Intent

The Aggregate view shipped with three fixed rows (`name`, `app`,
`trace_id`) and two server paths behind them: name + app + range, or
hand-picked IDs that ignore range, app and mode. The user reads the view as
a query: *filters select spans; the view merges the traces those spans
belong to*. Said in the query's terms, its output is `trace_id` and its
GROUP BY is `trace_id`. Any filter can choose the traces
(`duration_ms > 500`, `status = error`, `name = checkout`), and the app
comes from the header like everywhere else.

## Goals

- **Filters are the query's filters.** In Aggregate, the Filters section
  shows `#triples`, the same rows as Samples/Table/Graph/Heatmap (add,
  remove, any field, any operator). Switching from Samples to Aggregate
  keeps them, so "filter spans, then switch to Aggregate" works.
- **Grouped by trace_id, shown fixed.** The `#sb-group` row shows in
  Aggregate as a read-only `trace_id` (greyed, titled "Aggregate merges the
  traces the filters match"). Columns, Metrics, Order, Top, LIMIT and Sort
  stay hidden. From/To always show.
- **No app row.** The header's app (and mode, focus) scope the spans the
  filters match, as for every record request (`focusJSON()`).
- **One server path.** The traces merged are the distinct `trace_id`s of
  matching spans, the most recent `AggCap` (1000) by the matching span's
  `_time`. Each is read whole (every span, every app), then merged. Roots of
  different names go under the synthetic root, as hand-picked traces do
  today.
- **Entry links seed filters.** `∑` on a root span in Samples and
  "Aggregate this operation" in Trace open Aggregate with the query's
  filters replaced by `name = <root name>`; the header app is left as it is.

## Non-goals

- Merging more than `AggCap` traces (that needs the merge in SQL).
- A `starts-with` operator.
- Saving Aggregate as a favorite (still disabled).

## Anti-goals

- A second set of filter state for the view. The rows are `state.filters`.
- A scope exception: a `trace_id` filter is narrowed by range, app, mode and
  focus like any other.

## Design

### Page

- `drawViewFilters` / `viewRows` / `commitViewRow` keep only the Trace
  case; `ownView` covers Trace alone for the Filters swap. Aggregate uses
  `drawTripleControls`, `markPending`, Apply and `filterRefused` unchanged.
- `#sb-group` gets `aggregate` in `data-views`; in that view it renders a
  fixed `trace_id` chip in place of the editor and touches no
  `state.groupBy`. `sb-cols-note` stays.
- `state.agg` and `q.agg` go. A `q` or remembered state that still carries
  `agg` (or the legacy `agg=`/`aggapp=` parameters) is read once into
  filters: `name = <name>` if set, `trace_id in [ids]` (`=` for one) if
  set; the old `app` is dropped. `normAgg` and its callers go with it.
- `openView("aggregate", { name })` sets `state.filters` to the one `name`
  row and pushes a history entry, so Back restores the previous filters.
- Empty state: none needed. No filters means every trace in range (capped);
  that is a valid, useful answer ("what does this app do").
- Header (`renderAgg`): the operation name is the merged root's name when
  there is one, else "selected traces"; the scope shows app, range and the
  filter count ("3 filters", the rows in its title), then
  "N of M traces (capped, most recent)" as today. The `picked` scope and the
  "had no root named" note go.

### Server

- `POST /api/aggregate` takes the page's query JSON (as `/api/query`:
  filters, range, app, focus, mode), parsed and validated by the same code,
  so a refused filter's 400 names its row. The `GET` form and
  `aggregatePicked` go (no users; nothing to keep).
- `Store.AggregateRecords(q)`: the trace set is
  `SELECT trace_id FROM <relation> WHERE <filters, focus, range, source otel>
  AND trace_id IS NOT NULL GROUP BY trace_id ORDER BY max(_time) DESC
  LIMIT AggCap+1`, through `Engine.Relation(source, app, tests, …)` so mode
  and focus sit in the innermost `WHERE`. Count of all matching traces
  (`matched`) comes from the same relation only if cheap; otherwise report
  `capped` without a total ("1000+").
- The traces' records are read whole as `TracesRecords` reads them (both
  modes' views are not needed: a trace's spans share its mode; read the
  focus's mode view, `RecordsView(f.Mode())`, bounded by the range widened
  by `MaxSpanDuration` + `spanSlack` as `aggregateWhere` does now).
- `trace.Aggregate` keeps one entry: merge the given traces' roots, by name,
  under the synthetic root when they differ (today's picked path, with
  `AggCap` in place of `MaxPicked`). `AggOptions.Name` goes.

### Speed

- The trace-set query is a GROUP BY over narrow columns (`trace_id`,
  `_time`): it must not carry `_raw` or `attributes`. Target 500 ms for a
  week of spans; measure on the real store before and after.
- Add a `TestPageQueriesPushTimeDown` case for the trace-set query.

### Docs to change

- CLAUDE.md: "an aggregate over hand-picked traces (`/api/aggregate?trace=`)
  shows both modes" is no longer true; Aggregate is an ordinary
  mode-and-focus record request.
- CLAUDE.md's Trace/Aggregate paragraph: `state.agg` is gone; Aggregate's
  rows are `state.filters`.

## Calls made by Claude (check these)

- The trace set is the most recent 1000 by the latest matching span.
- No filters is allowed: every trace in range, capped.
- `∑` and "Aggregate this operation" replace the filters rather than add to
  them (Back restores them).
- Old `q.agg` state converts to filters once; its `app` is dropped.
- The `GET /api/aggregate` form is removed, not kept for a release.
- Traces are read from the focus's mode view only.
