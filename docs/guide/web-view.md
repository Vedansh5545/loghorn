# The web view

[← README](../../README.md) · Samples, Table and Graph, the Live view, favorites and field settings, the trace waterfall and the aggregate view.

`serve` serves a browser view of the stored records at `http://127.0.0.1:4380/`
(`loghorn ui` opens it), and `import -temp -serve` serves the same page for one finished log. The
server listens on loopback only and refuses requests for any other Host, and writes
that do not come from its own origin. The unix socket is reachable only by you
(mode 0600).

## The records

It shows the records in a table (logs reading downward to the newest, spans newest
first), with typed filters, a time range and text search, and lists favorites — saved queries, each with its count in the range. Fields get types by inference (int, float, bool, string, timestamp,
duration); a value that does not fit its type is shown raw and flagged, and is
left out of comparisons. `serve` loads the stored days when it starts.

The header reads `<app> › <environment>`. The first row under *Filters* is **Branch**:
`all` (the default), `(no branch)` or one branch, chosen from a searchable menu. Like
the other query controls a pick waits for **Apply**, and with a named branch applied the
From box offers "since this branch began". See
[Environments and branches](focus.md#the-branch-row).

The sidebar's Query tab holds the rest of the query: the mode, the view tabs, the time
range and the filters, one row per field / operator / value (a bad value is flagged on
its own row and the other filters keep working). Three modes share it:

- **Samples** — the matching records themselves; click a row for the full
  record, with each SQL or multiline field (a stack trace, or any text with
  line breaks) in its own block above it. A multiline cell shows its first
  line and how many more there are. Hover over a message to see the record's
  stack trace (`exception.stacktrace`) under it.
  The detail also lists the records around it from the same run (or service),
  ignoring the filters, with a button for more.
  Under *Columns* every field has a checkbox, checked while the field is a
  column: click it or the name to show or hide the column. The last column
  on show can't be hidden. Fields that none of the results hold (0%) come last,
  below a line. By keyboard, Tab enters the list, ↑ ↓ Home End move, Space
  shows or hides, → goes to the field's `⋯` and ← back.
  `⋯` beside a column on show, or a click on the column's heading, opens its
  options: hide, move to the start, left, right or to the end, fit width, Sort
  ascending/descending, Copy values, and the column's format: wrap or crop,
  visualizer, unit and label. The format is saved at once, for that column name
  in every service; a field that none of the service's records hold has none to
  set. Esc closes the options.
  *A→Z* orders the columns by the last part of their path (`status` for
  `httpRequest.status`); *restore defaults* brings back the default
  columns. Drag a heading's edge to set its width, which lasts for the
  browser tab; double-click the edge to return to the natural width.
  See [The order of the rows](#the-order-of-the-rows).
- **Table** — one row per group. *Group by* takes one or more fields (records
  with an empty or bad value group as `(empty)`); *Metrics* always includes
  `count` and adds `sum`, `avg`, `min`, `max`, `p50`, `p95` or `p99` of a
  number field (int, float or duration). Beside each `count` and `sum` is its
  percentage of the total over all groups, those *Top* leaves out included;
  the other metrics don't add up to a total, so they have none. Nor does a
  table with no *Group by*, or a `sum` that is negative for any
  group or zero for all of them.
- **Graph** — a line over time per group: the top 10 groups by count, the
  rest folded into `other`. *Plot* picks the metric drawn (`count` or one of
  the metrics); *Granularity* sets the time bucket (`1s` to `1d`), or `auto`,
  which aims for about 100 buckets and shows the size it chose. A range that
  would need more than 2,000 buckets asks for a coarser granularity. Hover
  for each group's value in a bucket.

The [URL](#page-urls) carries the query, and a favorite saves the mode with it.

### The order of the rows

In Samples, logs read downward as a text file does: the newest matches, oldest first,
opened at the last line. Under it stands when it was the newest (with **Refresh** and
**▶ Live**), or that the range ends there. With *timestamp* chosen, ORDER offers three
orders for logs:

- **latest, reading down** — the default.
- **newest first** — from the newest match back.
- **oldest first** — from the first match in the range on.

The last two open at the top, with **Load next** below the rows, and so does an order by
any other field. Spans are newest first unless you choose otherwise.

LIMIT is 2,500 rows for logs in Samples and 100 everywhere else, unless you set it, and
at most 10,000. While earlier matches are left out, a row above the first line says how
many. **Load 2,500 older** there adds that many above without moving the text you are
reading (as many as LIMIT, up to 10,000 rows in all; narrow the time range to see older
ones), and **Go to the start of the range** (**Go to the oldest line** with no From)
shows it oldest first from its first match; Back returns. Copying the table copies every
loaded row, in the order shown.

## Live view

**▶ Live**, beside the search box (or *Live* in the view list), follows new logs or
spans as they arrive, oldest at the top and newest at the bottom. The header's app,
environment and branch and the filters narrow it as they do Samples; it has no time
range, sort or limit.

- **Lines.** Each record is one line of a fixed height. A line break shows as `⏎`, a
  tab as a space, any other control character as `�`, and a cell over 2,048
  characters ends in `…`. Click a line for the whole record.
- **Pause.** Scrolling up, selecting text, opening a line or stepping to a match
  pauses, and so does **Pause** or Space. Nothing on screen moves then; the bar
  counts the new lines. **Resume**, Space, End or scrolling back to the end follows
  again.
- **Search** looks in the text of the columns on show, ignoring case, as you type.
  *Filter* shows only the lines that match, *Find* marks them among the others, and
  ◀ ▶ step through them. It never asks serve: to select by a field you don't show,
  use a filter.
- **Columns.** Live has its own list of columns. Add one under *Columns* or from an
  opened line's fields; the lines already held get its values too. Drag a heading's edge
  to set the width, for the browser tab.
- **What is held.** The page holds the newest 50,000 lines, or fewer when their text
  comes to 100 MB; the oldest go first. If more than 50,000 arrive while you are
  paused, resuming goes to the newest and a row says that lines were skipped: open
  them in Samples. Rows also say when serve restarted or skipped records.

Spans show once they end. Records from `loghorn import` aren't followed: read them in
Samples.

## Page URLs

A page URL says what you are looking at in its path, and how in its parameters:

```
/<app|tests>/<app name>[/logs | /<span name>][?parameters]

/app/shop-api                              all spans
/app/shop-api/checkout.submit              the spans named checkout.submit
/app/shop-api/logs                         logs
/tests/shop-api/checkout.submit            the same spans in test data
/app/*                                     All services
/app/shop-api/checkout.submit?env=local/dev&branch=feature-x&from=1h&view=graph
```

Each part of the path is percent-encoded, so `GET /users/{id}` is
`GET%20%2Fusers%2F%7Bid%7D`.

| Parameter | Meaning | Left out |
|---|---|---|
| `env` | the environment; `*` is all | the page picks one, and writes it |
| `branch` | the branch; empty is `(no branch)` | all branches |
| `from`, `to` | the range: `from` takes `all`, a time such as `1h` or RFC 3339; `to` takes `now` or RFC 3339 | `all`, `now` |
| `view` | `live`, `table`, `graph`, `heatmap`, `trace` or `aggregate` (`heatmap` and `aggregate` for spans only) | Samples |
| `fav` | the open favorite; empty is none | the default favorite (All spans, All logs) |
| `span`, `focus` | the Trace view's selected and focused span | none |
| `q` | JSON of every other setting that differs from its default | all defaults |

The span name in the path is the filter `name = <span name>`. Apply that filter in the
sidebar and it moves into the path; remove it and the path loses it. Any other condition
on `name`, and a span named `logs`, `.` or `..`, stays in `q`.

A URL that names an app opens that app. With no parameters it opens the default settings,
not the query you last had there; the page fills in the environment and writes it, so a
copied link is exact. `/` opens the last app, mode and query, and ignores any parameters.
`/app` and `/tests` alone do the same in that mode; with parameters they open what those
say in the last app (a global favorite's link has this form). The last query also returns
when you switch app, mode or Spans and Logs in the page.

Each tab keeps its own app, mode, environment and query, so `/` or a reload in one tab
doesn't move it to the service another tab used last. A new tab starts from what the
browser used last. The branch is never remembered.

Old `/?q=…` and `/?app=…` URLs are not read.

### A span as a dataset

The span name is how loghorn names a set of records with its own fields. To make one,
give the span its own name (`checkout.submit`), and put every attribute you want to
query on that one span: a child span's attributes aren't on its parent, so a filter or
group on the parent doesn't see them.

## Favorites and field settings

The sidebar's Favorites tab lists every favorite with its description and its count in
the range, under a filter box (name or description). The list starts with built-ins: one per span kind (SERVER, CLIENT,
…), Server · HTTP, Client · DB, Errors, Stack dumps and others, each a set of
filters you can see once it is open. Click one to open it; its ⋯ menu pins it to
the top, renames it, hides a built-in (Hidden lists them), resets an edited
built-in, or deletes your own. A favorite is global or belongs to one app.

Favorites and field settings are saved as TOML in `~/.config/loghorn/`
(`$XDG_CONFIG_HOME/loghorn/` when that is set). A favorite belongs to one
service, in `services/<service>/queries.toml`, or is global, in `queries.toml`.
Field settings (types and display) are global: `fields-log.toml`
for log fields and `fields-otel.toml` for span fields. A field setting applies
to a column name in every service, and can be changed with one service shown or
under *All* services.

A record's service is its `service.namespace`, else its
`service.name` (or a Cloud Logging `resource.labels.service_name`), else
`default`; the lines of a `run` that name none take the run's service (see [Running loghorn](running.md)).
Under *All* services the list shows every service's favorites, and only
global favorites can be saved.

Earlier versions saved field settings per service, in
`services/<service>/fields-log.toml` and `fields-otel.toml`. Those files are no
longer read; to keep a setting, paste its `[[field]]` entry into the global
file of the same name.

Earlier versions saved schemas and favorites in the repo's `.config/loghorn/`;
that is no longer read, and loghorn says so once per repo. To keep the
favorites, copy them to a service by hand. `<key>` is the escaped service key:
bytes other than letters, digits, `.`, `_` and `-` become `%XX`, and a leading
`.` becomes `%2E`.

```sh
mkdir -p ~/.config/loghorn/services/<key> && cp .config/loghorn/queries.toml ~/.config/loghorn/services/<key>/
```

Old `schemas/*.toml` are not converted: re-save their fields one by one in the
page, or paste their `[[field]]` entries into the global `fields-log.toml` /
`fields-otel.toml`. `.config/loghorn/config.toml` stays where it is.

## Trace waterfall

The Trace view shows traces as trees of timed bars, with their log lines,
span events, serial query runs, the critical path and a self-time table. Pick
`Trace` in View, or click a `trace_id` or `span_id` cell. Filters then holds
one fixed row, `trace_id`, with `=` (one ID) or `in` (up to 20, separated by
commas, spaces or newlines); Apply shows them. Each trace, and each top-level
span of a trace, gets its own waterfall starting at zero; a later one says
how long after the first it started. `Same scale` (the default) draws every
waterfall on the longest one's axis; `Fill width` gives each the full width.
Browser Back returns to the view and query you came from. The page URL
carries the view (`view=trace`, the trace IDs in `q`), so it can be shared or reloaded.

## Aggregate operation view

The Aggregate view (Spans mode) merges traces of one operation into a single
tree. Pick `Aggregate` in View, click the `∑` after the name of a root span
(a span with no parent), or press `Aggregate this operation` in a waterfall.
Filters holds three fixed rows: `name` (the root span name), `app` (an app or
All) and `trace_id`. With a name alone it merges every trace of that
operation in the page's From and To, at most the 1000 most recent. With
trace IDs (up to 20) it merges just those traces, whatever the range, app or
mode, and the name is optional; roots of different names go under one
`selected traces` node, and the header lists traces with no root of the
name. Each row is a span name at one path below the
root, with the number of traces holding it, calls per trace, p50 and p95, total
and self time as shares of the operation's time, and an errors badge; `slowest`
opens the slowest trace holding that span. A trace's spans are read from the range
widened on each side by the longest span stored, plus a second, so a span that
starts after its trace's root span has ended (an async follow-up, say) can be left out.

## SQL view

Pick **SQL** in the view list to write a read-only [DuckDB](https://duckdb.org/docs/sql/introduction)
query over `logs` and `spans` and see its rows as a table, for what filters can't express:
a join, a ratio, one period compared with another. Apply or Ctrl+Enter runs it; Enter starts
a new line. `loghorn help query sql` lists the tables and columns.

- **What it reads.** Every app and environment, in the page's mode (app or test data).
  Filter on `app_key` and `env_key` to narrow it. The page's range, filters and search don't
  apply.
- **Limits.** 1,000 rows, 2 KB a value, 4 MB in all and 10 seconds. The page says when it cut
  something. `loghorn query -sql` takes larger limits.
- **Links.** The query is in the page's URL, so it can be shared, but a link never runs by
  itself: the page shows the query and waits for Apply. Reloading the page or going Back to a
  query you ran does run it again. A SQL view can't be saved as a favorite.
- **Traces.** A value in a column named `trace_id` links to its trace.
- **Charts.** Pick a **Chart** and Apply draws the result above its table. When a chart doesn't
  fit the result, the page shows the table and says why.

  | Chart | Needs | Shows |
  | --- | --- | --- |
  | Line | X: a time or a number. Y: one or more numbers | a number over time |
  | Bars | X: a text or a whole number. Y: one or more numbers | a number for each name; at most 50 bars, the first in the query's order (`ORDER BY n DESC` keeps the largest). Texts keep that order, whole numbers are then sorted |
  | Timeline | Label, Start: a time. End, if there is one | when things began and ended; at most 200 rows |

  **Series** splits a line or bars by a column's values, at most 10, with one row for each X and
  series. Group times with `time_bucket(INTERVAL 1 MINUTE, time)`: the line then breaks where a
  bucket has no row, so silence shows as a gap. The page takes the smallest step between two
  times as the bucket and says which it took; when most buckets are empty that can be too wide.
  **From** and **To** are the range that the query reads, as `2026-01-31T14:00:00Z`, for a line over
  time and a timeline. The axis then covers it all, and a note says when nothing came at its start or
  end, or when some times lie outside it. Without them a service that stopped for good looks like a line that merely ends.
  Two times alone, or uneven ones, are drawn as points. Times are local, as in the page's graph; the table's are UTC. A result that was cut
  isn't drawn.

## Views from an AI client

`loghorn mcp` is an MCP server that lets Claude Code, Codex or another local AI client
choose what the page shows. Add it once; the client starts and stops it:

```sh
claude mcp add --scope user loghorn -- loghorn mcp
codex mcp add loghorn -- loghorn mcp
```

Then ask in plain words: "show me the failed checkouts of the last hour", "only the slow
ones", "graph their p95 by name". The client looks up the app and field names
(`list_fields`), then sends the page a view (`show_view`): any of the page's views, with its
time range, filters, search, grouping and metrics. When no view can express the question
("which operation got slower since noon?"), it writes a query and shows the result in the
[SQL view](#sql-view) (`show_sql`), as a table or a chart. `serve` must be running.

- **Where it shows.** On the loghorn page you used last, also when that tab is hidden. It
  opens in a new tab when no page is open or none answers within 2 seconds, and when the page
  has something unfinished: a change that Apply hasn't taken, an incomplete or refused filter,
  a metric with no field, or an open dialog or column menu.
- **It is an ordinary view.** Every filter is in the sidebar for you to read and change, and
  the browser's Back returns to the view before.
- **What the client gets.** The number of records selected, the app and environment, the
  page's URL, and a note when a field doesn't exist. Of a SQL query it gets the number of rows
  and the column names; an error that could quote a record is replaced by its kind. It never
  gets the records. It does see the names of your apps, environments and fields. This is a
  default, not a barrier: a query can be written so that its row count carries a value, and an
  agent with a shell can run `loghorn query`, which is how to let it read records.
- **Which records.** With no app named, those of the checkout the client runs in, as with
  `loghorn ui` (see [Environments and worktrees](focus.md)). A SQL query reads every app unless
  it filters on `app_key` and `env_key`.
- **Limits.** The client doesn't know the values in your records, so a guessed value can
  match nothing. The page runs a SQL query again to show it, so its rows can be newer than the
  count the client got.

### Finding why something broke

Ask a client that has a shell (Claude Code, Codex) "why did checkout fail around 3pm?". It
follows `loghorn help query incident`, which you can also work through by hand:

1. Turn the question into a time range, an app and an environment.
2. Compare the trouble with a healthy period before it.
3. Follow the calls down to the deepest one that failed or slowed.
4. Look for silence that is new: a crashed service sends no error, it stops.
5. Look for what changed: a version, a restart, more calls per request.
6. Test one explanation against its best rival.
7. Report the cause, the evidence, how sure it is, what was ruled out and what is missing.

- **It reads your records.** Unlike the tools above, `loghorn query -sql` returns rows, and
  they go to the client's AI provider. Add `loghorn query` to what the client must ask before
  running if you want to see each query first.
- **Sharing the result.** The report holds its numbers in its text. A loghorn link in it opens
  on your computer only; copy a table with the page's Copy button instead. Both can hold
  values from your records, so read them before you send them.
- **What it can't find.** A cause that no service recorded, such as a wrong answer with status
  OK. When a service sends no data, the report names the last call to it and stops there.
