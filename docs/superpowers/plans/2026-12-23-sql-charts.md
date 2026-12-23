# SQL view charts Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A SQL view can draw its result as a line, bar or timeline chart above its table, chosen by the user or by `show_sql`.

**Architecture:** serve turns the rows into a chart that is ready to draw (`internal/web/sqlchart.go`): it checks the columns, sorts, and marks gaps. So the page and `show_sql` get the same verdict from one place. The page (`sqlchart.js`) only draws, and holds the controls' pure logic. Lines reuse `graph.js`; bars and the timeline are new renderers.

**Tech Stack:** Go, plain JavaScript and SVG, DuckDB, node --test.

**Spec:** `docs/superpowers/specs/2026-12-22-mcp-views-sql-design.md`, "Charts" and 2b.

## Global Constraints

- `chart` is `{type: line|bar, x, y: [..], series}` or `{type: timeline, label, start, end}`; no chart, or `table`, is the table alone.
- `line` takes a time or a number for x, `bar` a text or a whole number.
- A repeated (x, series) doesn't fit. A row with a null x is dropped, with a note.
- Series are the y columns times the values of `series`; more than 10 don't fit.
- At most 50 bars and 200 timeline rows, with a note.
- A line never joins across a missing time bucket or a null.
- A timeline row with no `end` is drawn open to the last time shown.
- No chart from a cut result.
- When a chart doesn't fit, the page shows the table and says why; `show_sql` refuses with the reason, so the model can mend it.
- No chart message holds a value of a record: only column names, types and counts.
- Values reach the DOM through `textContent` or attributes only.

## Decisions the spec leaves open

- **The bucket** is the smallest step between two times. Times that aren't whole steps apart (raw event times) have no bucket, so nothing tells a gap from a pause: they are drawn as points, not joined, with a note. Days and months vary in length (DST, 28 to 31 days), so their steps get slack.
- **Text bars keep the query's order**, not x's: `ORDER BY n DESC` is the point of most of them.
- **`end` may be left out**: events that have only a start.
- **DATE and TIMESTAMP have no zone**: they are labelled as written, TIMESTAMPTZ in local time.
- **The chart sits above the table**, never in place of it.

## Review Focus

- A result with one row, or one time: a chart still draws, no division by zero.
- Every value null, negative values, and all zeros.
- Long labels and hostile text (`<img onerror>`) in series and bar names.
- Column names repeated, renamed by DuckDB, or gone after the SQL is edited.
- A narrow window, and the page switched to another view while a chart is up.

---

### Task 1: The chart of a result, in serve

**Files:** create `internal/web/sqlchart.go`, `internal/web/sqlchart_test.go`; modify `internal/web/sqlview.go`, `internal/web/show.go`, `internal/web/show_sql_test.go`

**Interfaces — produces:**
- `sqlView.Chart *chartSpec` (`json:"chart,omitempty"`); `chartSpec{Type, X string; Y []string; Series, Label, Start, End string}` with `check() error`
- `buildChart(spec chartSpec, cols []sqlColumn, rows [][]any, truncated bool) (*sqlChart, []string, error)`: the chart, its notes, why it doesn't fit
- `sqlAnswer.Chart *sqlChart` (`chart`), `sqlAnswer.ChartError string` (`chart_error`)
- `sqlChart{Type; XKind "time"|"number"|"text"; Zoneless bool; Joined bool; X []any; Series []chartSeries{Label, Values []*float64}; Rows []chartRow{Label, Start float64, End *float64}; From, To float64}`; times are ms since 1970

- [ ] Tests: a table of fits and misfits for each rule above, a missing minute (a null column between), irregular times, a DST day, months, one row, null y, NaN, big integers; the endpoint answers rows and `chart_error` together; `/api/show` refuses a misfit without `MARKER`.
- [ ] See them fail; implement; `go test ./internal/web -run 'Chart|SQL|Show'` passes; commit.

### Task 2: The page draws it

**Files:** create `internal/web/static/sqlchart.js`, `internal/web/jstest/sqlchart.test.mjs`; modify `graph.js`, `sqlview.js`, `viewstate.js`, `app.js`, `index.html`, `app.css`

**Interfaces — consumes** Task 1's JSON. **Produces:**
- `chartFromQ(raw)`: a clean chart, or null; `sqlFromQ` carries `chart` only when it isn't null
- `defaultChart(type, columns)`: the columns that a newly picked type starts with
- `drawSQLChart(container, chart)`, `dropChart(container)`
- `xTicks(t0, t1, pixels, zoneless = false)`; `drawGraph` draws points alone when `graph.joined === false`

- [ ] Node tests for the pure functions; see them fail; implement; JS tests pass.
- [ ] Controls: Chart type, then X, Y (checkboxes), Series, or Label, Start, End. They change `state.sql.chart` and call `markPending`; the title stays. An edit of the SQL keeps the chart.
- [ ] Browser check of every item under Review Focus, light and dark; commit.

### Task 3: `show_sql` takes a chart, and the docs

**Files:** modify `cmd_mcp.go`, `cmd_mcp_test.go`, `README.md`, `docs/guide/web-view.md`, `docs/DECISIONS.md` (D-056), `docs/features.md`, `CLAUDE.md`, the spec's status

- [ ] Test: `show_sql` with a chart puts it in the URL; a misfit is an error that names the columns, opens nothing and holds no `MARKER`; the schema lists the types.
- [ ] See it fail; implement; pass; docs; commit.

Then: the full suite, race runs, a live MCP check, one independent review of the branch.
