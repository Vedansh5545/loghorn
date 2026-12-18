# Trace and Aggregate as standalone views — design

Date: 2026-12-18. Status: draft, awaiting approval.

Decided with the user 2026-12-18: approach A; Trace filter fixed to
`trace_id`; same scale by default; Aggregate takes `trace_id in [...]`;
hand-picked traces ignore mode and focus.

## Intent

The trace waterfall and the aggregate ("Aggregate this operation") open today
as layers over the results (`#trace`, `#agg` in `index.html`), stacked by
`nav.js` with a breadcrumb and a locked sidebar. The only way into either is a
click on a row or a button: nothing on the page says that a trace is reached
by its `trace_id`, or an aggregate by an operation name. The user wants both to
be independent views whose sidebar Filters section shows what each needs, so
the way in is visible and editable.

## Goals

- **Trace** and **Aggregate** join Samples, Table, Graph and Heatmap in the
  View picker (`#sb-view`). They are views like the others, not layers.
- **Trace view filters:** one fixed row, `trace_id`, operator `=` or `in`,
  value empty on a cold open. No other rows can be added; the row cannot be
  removed. Several trace IDs show several waterfalls.
- **One waterfall per trace, and per top-level span.** Each starts at zero.
  A trace with several roots shows each root as its own section; each section
  header after the first says its offset from the trace's first root
  ("+340 ms after the first"), so overlap is not hidden.
- **Same scale by default:** every section's axis uses the longest section's
  duration, so lengths compare at a glance. A toggle ("Fill width") gives each
  section the full width instead.
- **Aggregate view filters:** fixed rows `name` (root span name), `app` (an
  app or All) and `trace_id` (`=` / `in`). With `trace_id` given, only those
  traces are merged and `name` is optional; without it, `name` is required and
  the view merges every trace of that operation in From–To, as today.
- Entering from elsewhere fills the rows: a trace link in Samples/Table/heatmap
  opens Trace with `trace_id = <id>`; "Aggregate this operation" and the `∑`
  link open Aggregate with `name` and `app`; an aggregate's slowest-call link
  opens Trace with that ID.
- Browser Back/Forward move between views as they do between queries.

## Non-goals

- Filters that narrow what is shown inside a trace (by app, duration, …): a
  hidden span leaves its parent's time unexplained. "Focus on span" covers the
  useful case.
- Saving a Trace or Aggregate view as a favorite (first version). Save is
  disabled in these views.
- New aggregate statistics or a side-by-side per-trace comparison table.

## Anti-goals

- A view that still behaves like a popup: covers the results, locks the
  sidebar, or needs its own close button to get back.
- Different scales silently mixed: the axis mode in force must always show.

## Current state (for the builder)

- `trace.js` (`openTrace`, `renderTrace`, `showView`/`hideView`), `agg.js`
  (`openAggregate`, `renderAgg`), `nav.js` (crumb stack in
  `history.state.crumbs`, `syncNav`, `lockSidebar`, `LOCK_KEEP`, `NOTES`).
- URL: `trace=`, `span=`, `focus=` for a trace; `agg=`, `aggapp=` (old
  `aggsvc=`) for an aggregate.
- Views: `VIEWS`, `setView`, `state.view` in `app.js`; sidebar rows show by
  `data-views`. Filter rows render into `#triples` (`drawTripleControls`).
- Server: `GET /api/trace?trace=&span=` (one trace; `internal/trace/trace.go`
  builds nodes whose `startMs` is from the trace's earliest time, every root on
  one axis); `GET /api/aggregate?name=&app=&from=&to=&focus=` (`AggOptions`,
  `AggCap` 1000, `Store.AggregateRecords`).

## Approaches

- **A. Real views (chosen).** Trace and Aggregate are `state.view` values; the
  Filters section swaps to each view's fixed rows; Apply runs the view; the URL
  names the view and its values. The crumb stack and the sidebar lock go away.
  Biggest change and biggest cleanup.
- **B. Keep the layers, unlock the sidebar.** Less code, but they remain
  popups — the thing the user asked to remove. Rejected.
- **C. Separate pages (`/trace`, `/aggregate`).** Clean, but loses the shared
  sidebar, focus header and per-app state, or rebuilds them. Rejected.

## Design

### Trace view

- Sidebar: Filters shows the one `trace_id` row (operator select `=`/`in`;
  `in` takes a comma/space/newline separated list, as other `in` rows do).
  The `+` add-filter control is hidden. Search box, Columns and the query
  form's rows that don't apply (LIMIT, sort, granularity, …) are hidden by
  `data-views`. From/To are hidden: a trace is fetched by ID whatever the range.
- Empty state (no ID): a short line in the view pointing at the row: "Enter a
  trace_id in Filters, or click a trace ID in Samples."
- Fetch: one `/api/trace` request per ID, in parallel, under the view's
  sequence-number guard; at most 20 IDs (more is refused at the row with a
  message). A failed or missing trace shows as an error section in its place;
  the others still show.
- Sections: one per top-level node of each trace: a root span, or a
  placeholder for a missing parent. A placeholder is one section, its orphan
  children on a shared axis (they are one unexported caller, e.g. a browser
  span), not one section per child. Header: trace
  ID, root name, start time, duration, counts, and for a later root of the
  same trace its offset from the first. Each section is collapsible.
  The server keeps returning trace-relative `startMs`; the client rebases each
  section by its root's extent (as the focus code already computes a subtree's
  `t0`/`t1`).
- Scale: one `tv.scale` of `"same"` (default) or `"fill"`, a toolbar toggle,
  remembered in `localStorage`. Same: every section's axis length is the
  longest section's duration.
- Toolbar tools (Find, Critical path, Logs & events, Hide/Expand leaves,
  Focus on span, Aggregate this operation) act across all sections; Focus on
  span narrows to that span's section. The detail pane and self-time table
  follow the selected span's trace.
- Untimed logs with no span when a trace has several roots: they go in a
  trailing "unattached" group of that trace's first section (today they become
  extra tops on the shared axis).
- URL: inside `q` (see Navigation); `span=` and `focus=` stay as parameters.

### Aggregate view

- Sidebar: fixed rows `name =`, `app =` (select: the apps, plus All) and
  `trace_id =`/`in`; From/To and Apply stay. With `trace_id` set, From/To are
  hidden (the traces are named).
- Server: `/api/aggregate` takes `trace=<id>` repeated (cap 20 as in the
  trace view). With traces, `name` is optional; each trace's operation root is
  merged: every root of each named trace (root spans, and the first orphan
  child under a placeholder, as `operationRoot` picks), roots of one name
  merged together. With `name` too, only roots of that name are merged, and
  the header lists any named trace that has none ("2 traces had no root
  named …"). If the merged roots differ in name, the answer has a synthetic top
  node "selected traces" with each distinct root name as a child. `AggOptions`
  gains `TraceIDs []string`; `Store` gains a way to read the records of named
  traces (the trace view's reader, per ID).
- Hand-picked traces ignore the page's mode and focus, as the Trace view
  does: they are read with the trace reader (both modes, every app), and the
  `app` row is hidden while `trace_id` is set. Without trace IDs, mode, focus
  and `app` narrow the roots as today. CLAUDE.md's rule ("only a trace and
  `/api/context` show both modes") gains this path.
- Empty state (no name, no trace): "Enter a root span name or trace_id in
  Filters, or use ∑ on a root span in Samples."
- URL: inside `q` (see Navigation).

### Sources

- Trace is offered under both Spans and Logs (a trace holds logs; log rows
  link trace IDs). Aggregate is offered only under Spans, as Heatmap is; a
  page load with `view=aggregate` under Logs falls back to Samples.

### Navigation

- A trace or aggregate link calls the view switch with the rows' values and
  pushes a history entry; Back returns to the previous view and its query.
- `nav.js`'s crumb stack, `#crumbs`, `lockSidebar`, the `← Back` buttons and
  the Esc-closes-view handling are removed. Old URLs carrying `trace=` or
  `agg=` without `view=` open the matching view (one release).
- State model: the views' fixed rows are separate from the query's filters.
  `q` keeps `view` and the query's own `filters`; Trace's and Aggregate's
  values live beside it in `q` as `q.trace` (`{ ids, op }`) and `q.agg`
  (`{ name, app, ids, op }`), so switching back to Samples with the View
  picker (not only Back) restores the query's filters untouched. The URL
  carries them inside `q` like everything else; the `trace=`/`agg=` URL
  parameters become the legacy forms read for one release. `saveURL`
  remembers them per app and mode with the rest of `q`.
- Opening Trace with the picker when the current query has a
  `trace_id =`/`in` filter seeds the row from it.

## Left to the builder

- Exact CSS of section headers and the scale toggle (follow `.trace-head`).
- How `drawTripleControls` is told a row is fixed (a flag on the row object
  is fine).
- Whether `nav.js` is deleted or shrinks to a helper.

## Calls made by Claude (check these)

- Differing root names under hand-picked traces merge under a synthetic
  "selected traces" node rather than being refused.
- Cap of 20 trace IDs per view.
- From/To hidden in Trace, and in Aggregate when trace IDs are given.
- Favorites of these views disabled in the first version.
- Unattached logs of a multi-root trace go with the first root's section.
- A placeholder root is one section, its orphans sharing an axis.
- Hand-picked traces in Aggregate: every root merged by name; with a name,
  only those roots, and traces lacking one are listed.
- Trace offered under Logs too; Aggregate only under Spans.
- The views' rows live in `q.trace` / `q.agg`, beside the query's filters,
  which survive a round trip; a query's trace_id filter seeds the Trace row.
