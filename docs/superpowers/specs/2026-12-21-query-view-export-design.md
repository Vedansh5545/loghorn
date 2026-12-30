# `loghorn query` exports the Trace and Aggregate views

Status: approved, 2026-12-21. Issue #8. Amended 2026-12-23 for the
filter-based Aggregate view (see "Amendment" at the end).

## Problem

`loghorn query <url>` prints the data of the page view a URL names, but only
for Samples, Table, Graph and Heatmap. Since the Trace and Aggregate views
became views (`q.view` `trace` and `aggregate`; Trace's row is `q.trace`,
Aggregate's rows are the query's own filters), a URL copied from either one fails outright:

    loghorn: view "trace": want samples, table, graph or heatmap

(`Query.validateExplore`). The older "is not exported; exporting the main
view" notes in `cmd_query.go` read the legacy `trace=` / `agg=` parameters and
no longer fire for a current page URL.

An LLM coding agent has only the CLI. Without these two views it rebuilds a
trace tree or an operation's breakdown in hand-written `query -sql`, and gets
it subtly wrong without saying so: self time needs the union of overlapping
child intervals, the merge needs the path of span names, serial runs need
ordering inside each parent, and a filter or `LIMIT` that drops spans leaves a
tree that looks complete.

## The insight: the output follows the view

`query` already means "print the data of the view this URL names", and each
view has its own output shape. Trace and Aggregate are two more views, so they
get two more shapes: no new verb, and the same Go code the page uses
(`trace.Build` and `analyze`, `trace.Aggregate`). A pasted URL carries its
view, so that case is fully determined.

`-sql` is the hard case. Its result can have any shape and names no view, and
for the tree views rendering its rows directly is wrong: the views are
computed from complete traces. So for these views the SQL does not supply the
data. It **picks the traces**, and loghorn reads each picked trace whole.

## Design

### 1. URL export

- `view: "trace"`: for each ID in `q.trace.ids`, the answer of
  `/api/trace?trace=<id>` (plus the URL's `span` parameter, which only
  selects; the export is the whole trace).
- `view: "aggregate"`: the URL's query as the page sends it to
  `/api/aggregate`: its range, search, filters, app and focus select spans,
  and the merge is of the most recent `AggCap` traces holding one
  (`Store.AggregateRecords`, read in the focus's mode). The export and the
  page call the same function, so they merge the same traces.
- The CLI reaches both through serve's socket, as it reaches `/api/query`
  now. The URL path and the direct path below call the same handlers, so
  their output for the same traces is identical.
- Remove the dead legacy-parameter notes; a legacy URL is out of scope (no
  users, so no shims: cli-design rule 15).

### 2. The direct form: a set of traces

```
loghorn query -view trace     -trace 4bf9a1c2
loghorn query -view aggregate -trace 4bf9a1,77e0d3,9a1c3e
loghorn query -view aggregate -trace @ids.txt      # one per line, or commas
loghorn query -view aggregate -trace @-            # stdin
loghorn query -view aggregate -sql "SELECT trace_id FROM spans WHERE …"
```

- `-view` takes the URL's own values (`trace`, `aggregate`), so the flag and
  the URL agree. A later rename of the views renames both.
- `-trace` is a **set** of trace IDs: commas, whitespace and newlines
  separate (as the page's `parseIds`), duplicates are ignored, and the order
  does not change the output (a test: shuffled input, identical output).
- **Any number of traces**, bounded by `AggCap` (1000), not by the page's
  `MAX_IDS` / `trace.MaxPicked` (20). A set that resolves to more than the
  bound is refused with the count it matched: silently keeping 1000 of a set
  the user chose would change the answer (rule 11).
- `-trace` and `-sql` are the literal and the query form of the same set;
  give one. With `-sql`, the result must have a `trace_id` column (other
  columns are ignored); without one it is a usage error that names the
  column (exit 2). A shape loghorn cannot use is refused, never rendered as
  best it can.
- Without `-view`, `-sql` prints its rows as it does now.
- The direct aggregate merges exactly the resolved set, read by trace ID
  (cheap: one lookup per set, as `/api/trace` reads one trace), every app,
  no range, and **both modes**: a set chosen by ID is not narrowed by mode,
  as `-view trace` is not. It shares `trace.Aggregate` and the export with
  the URL form, so for traces of one mode an Aggregate URL with filter
  `trace_id in <the IDs>` gives identical output.
- `-tests` picks only the tables `-sql` reads. An Aggregate URL keeps the
  page's rule: its filters select spans in the focus's mode.

### 3. Prefix matching

Each `-trace` entry matches **by prefix** (`starts_with(trace_id, ?)`), in one
scan for the whole list, with the safeguards of git's short hashes:

- a minimum length of 6 hex digits, or `-trace 4` matches a
  sixteenth of the store;
- one prefix, one trace: a prefix matching several is a usage error listing
  the first few and asking for more digits;
- a prefix matching nothing is an error naming it, not a smaller set;
- stderr says what was resolved ("3 prefixes → 3 traces"); the output header
  lists the full IDs.

Prefixes match trace IDs only, never span IDs, so a prefix has one meaning.
The page's Trace row gains the same rule (a "starts with" op beside `=`
and `in`), so a list pasted from a log or a ticket opens there too.
Aggregate's rows are ordinary filters, which have no prefix op; a prefix
list for an aggregate goes through the CLI, which resolves it first.

Cost: archives are sorted by time, so trace-ID statistics prune nothing and a
prefix is a scan of the `trace_id` column; one scan for the list keeps it near
today's exact lookup (about 0.8 s after #33). Estimate, to be measured.

### 4. Trace output

One row per node, in tree order (`trace.Trace.Nodes`, pre-order):

| Column | From | Why |
|---|---|---|
| depth, name (indented in `md`) | `Depth`, `Name` | the tree's shape |
| kind | `Kind`: span, log, event, missing | logs and exceptions are part of the story |
| app | `App` | which service did the work |
| offset | `StartMs` | when it started, from the trace's start |
| start, end | `Start` + `StartMs` (+ `DurationMs`) | absolute times, to line up with logs and other queries |
| duration, self | `DurationMs`, `SelfMs` | where the time went |
| wait | derived (below) | time in the parent before this span started, with nothing else running |
| critical | `Critical` | on the path that set the trace's length |
| serial | `SerialRuns` membership | queries that ran one after another (N+1) |
| error, severity, message | `Error`, `Severity`, `Message` | what failed |
| skew | `SkewMs` | a clock correction moved this span |
| span id, parent id, trace id | `ID`, `Parent` | to join with `query -sql` |

**wait** is a span's start minus the latest of its parent's start and the end
of every sibling that started before it, floored at 0. It is 0 when a sibling
was still running (parallel work is not waiting), and empty for logs and
events. Summed under one parent it is the parent's self time up to its last
child's start (the tail after the children end is not counted); `self` says
how much, `wait` says where. Time since the
parent started is `offset` minus the parent's `offset`, so it gets no column.

A header carries the trace ID, start, duration, span, log and event counts,
apps and `Truncated`; after the rows come the two summaries `analyze` already
computes, serial runs and self time by name. `md` writes a section per trace;
`json` an array of traces; `jsonl`, `csv` and `tsv` one row per node with
`trace_id` on each.

### 5. Aggregate output

One row per merged node (`trace.Operation.Nodes`, pre-order), with the
`OpNode` fields: path (indented name), apps, traces, calls, calls per trace,
p50, p95, total and self time and share, errors, serial calls and share, and
the slowest call's trace and span IDs. The header carries the operation's name,
the range, `Traces` / `Matched`, `Capped`, `IncompleteTraces`, `TruncatedTraces`,
`OutsideSpans` and `NodesTruncated`; whatever is cut or partial is also said
on stderr (rule 8, rule 11). Over a single trace the percentiles are one
sample, so they print as duration.

### 6. Bounding the aggregate

Measured on a 12M-record store (2026-12-21): the Go merge of 1000 traces of
50 spans takes 57 ms (`BenchmarkAggregate`). The old by-name aggregate read
every candidate trace whole before keeping 1000: 39 s for an operation with
61k roots, and DuckDB out of memory (4 GB) at 110k. Main's filter-based
aggregate already picks the most recent `AggCap` trace IDs first over the
trace ID column alone (`query.TraceSet`), then reads those traces whole, so
this spec adds no bound of its own. The export runs under `-timeout`, and
says when it stopped.

## Later: comparing two sets

Comparing two sets of traces (this week against last, slow requests against
fast) is the same merge on each side with nodes matched by name path: paired
columns, a delta, nodes added or removed. A single `-sql` can name both sides
with a boolean `base` column. Out of scope for this spec; the set and prefix
rules above are its foundation.

## Not in scope

- Renaming the Trace and Aggregate views.
- Span attributes in the Trace export: `trace.Node` carries none for spans
  (only for events). Agents would often want `db.statement`; an opt-in column
  is a follow-up.
- Aggregate filters from flags (`-filter`, `-app`, a range): an aggregate
  over arbitrary filters stays reachable through a URL for now.
- A "starts with" op for ordinary filters.

## Settled

- 2026-12-21: the minimum prefix length is 6 hex digits.
- 2026-12-21: `-trace` without `-view` means `-view trace`; `-view aggregate`
  must be given.
- 2026-12-21: the `wait` column as defined in section 4.
- 2026-12-23: the direct aggregate (`-trace`, `-sql`) reads both modes.

## Testing

- A URL from each view and the direct form for the same IDs give identical
  output, in every format.
- Shuffled and duplicated `-trace` lists give identical output.
- Prefix errors: too short, ambiguous (lists matches), no match.
- `-sql` without a `trace_id` column is exit 2 naming it.
- A set over the bound is refused with its count.
- An Aggregate URL from the page and `-view aggregate -trace` for the same
  traces give identical output.
- `-view aggregate -trace` over one app-data and one test-data trace
  merges both, without `-tests`.
- `TestQueryUsageExamplesRun` covers any new help example; the help stays
  within its 30 lines, with detail in a `loghorn help query` topic.

## Decision record

D-055 in `docs/DECISIONS.md` (D-049 to D-054 were taken on main): query's output follows the view; `-sql`
picks traces for the tree views and never supplies their rows; trace IDs
match by unique prefix. Rejected: a separate `aggregate` verb (the output
already follows the view, and the word collides with Table's and Graph's
metrics, `query.Aggregate`); rendering `-sql` rows as a tree (partial traces
render as complete ones); two fixed sides of one trace each (the aggregate
takes any number).

## Amendment, 2026-12-23

The branch that first built this (`query-view-export`) was cut before main
replaced the by-name aggregate (`q.agg {name, app, ids}`) with one over the
query's filters (`e9ee3c8`, `4c4772e`, `50c51f6`). What changed here:

- The URL form sends the URL's query, not `q.agg`.
- The direct form reads its set by trace ID (no filter); `/api/view`
  takes no name, app, range or focus.
- The by-name bound (old section 6) is dropped: main's `TraceSet` does it.
- The direct aggregate reads its set by trace ID in both modes (decided
  2026-12-23: the set is chosen by ID, and the ID lookup is cheap); an
  Aggregate URL reads its focus's mode, as the page does.
- The page's "starts with" applies to the Trace row only; there is no
  Aggregate ID row any more.
- `-focus` with a URL applies as it does for the other views, since an
  aggregate is an ordinary record request on main; with the direct form it
  is still refused (the set is chosen by ID).

Unchanged: the insight, the set and prefix rules, `-sql` picking traces, the
Trace and Aggregate output shapes and the `wait` column.
