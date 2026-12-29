# The web view

[← README](../../README.md) · Samples, Table and Graph, favorites and field settings, the trace waterfall and the aggregate view.

`serve` serves a browser view of the stored records at `http://127.0.0.1:4380/`
(`loghorn ui` opens it), and `import -temp -serve` serves the same page for one finished log. The
server listens on loopback only and refuses requests for any other Host, and writes
that do not come from its own origin. The unix socket is reachable only by you
(mode 0600).

## The records

It shows the records in a table, newest first, with typed filters, a time range and
text search, and lists favorites — saved queries, each with its count in the range. Fields get types by inference (int, float, bool, string, timestamp,
duration); a value that does not fit its type is shown raw and flagged, and is
left out of comparisons. `serve` loads the stored days when it starts.

The sidebar's Query tab holds the rest of the query: the mode, the view tabs, the time
range and the filters, one row per field / operator / value (a bad value is flagged on
its own row and the other filters keep working). Three modes share it:

- **Samples** — the matching records themselves; click a row for the full
  record, with each SQL or multiline field (a stack trace, or any text with
  line breaks) in its own block above it. A multiline cell shows its first
  line and how many more there are.
  The detail also lists the records around it from the same run (or service),
  ignoring the filters, with a button for more.
  Click a column name (in the header or under *Columns*) for its
  menu: visualizer, unit and label (saved to the app's field settings at once),
  Hide, Sort ascending/descending, *Add / Move* (put a field not shown, or
  another column, right of this one; columns hidden in this query come
  first), and Move to start. The trash icon in a header hides the column.
  *A→Z* orders the columns by the last part of their path (`status` for
  `httpRequest.status`); *restore defaults* brings back the default
  columns. Drag a header's edge to set its width, which is saved in the
  schema too; double-click the edge to return to the natural width.
- **Table** — one row per group. *Group by* takes one or more fields (records
  with an empty or bad value group as `(empty)`); *Metrics* always includes
  `count` and adds `sum`, `avg`, `min`, `max`, `p50`, `p95` or `p99` of a
  number field (int, float or duration).
- **Graph** — a line over time per group: the top 10 groups by count, the
  rest folded into `other`. *Plot* picks the metric drawn (`count` or one of
  the metrics); *Granularity* sets the time bucket (`1s` to `1d`), or `auto`,
  which aims for about 100 buckets and shows the size it chose. A range that
  would need more than 2,000 buckets asks for a coarser granularity. Hover
  for each group's value in a bucket.

The URL carries the query, and a favorite saves the mode with it.

## Favorites and field settings

The sidebar's Favorites tab lists every favorite with its description and its count in
the range, under a filter box (name or description). The list starts with built-ins: one per span kind (SERVER, CLIENT,
…), Server · HTTP, Client · DB, Errors, Stack dumps and others, each a set of
filters you can see once it is open. Click one to open it; its ⋯ menu pins it to
the top, renames it, hides a built-in (Hidden lists them), resets an edited
built-in, or deletes your own. A favorite is global or belongs to one app.

Favorite queries and field settings (types, display and column widths)
are saved as TOML per service, in `~/.config/loghorn/services/<service>/`
(`$XDG_CONFIG_HOME/loghorn/services/<service>/` when that is set):
`queries.toml` (global ones in `~/.config/loghorn/queries.toml`), and `fields-log.toml` / `fields-otel.toml` for
log and span fields. A field setting applies to every record of its source in
that service. A record's service is its `service.namespace`, else its
`service.name` (or a Cloud Logging `resource.labels.service_name`), else
`default`; the lines of a `run` that name none take the run's service (see [Running loghorn](running.md)).
Under *All* services the list shows every service's favorites, and only
global favorites can be saved.

Earlier versions saved schemas and favorites in the repo's `.config/loghorn/`;
that is no longer read, and loghorn says so once per repo. To keep the
favorites, copy them to a service by hand. `<key>` is the escaped service key:
bytes other than letters, digits, `.`, `_` and `-` become `%XX`, and a leading
`.` becomes `%2E`.

```sh
mkdir -p ~/.config/loghorn/services/<key> && cp .config/loghorn/queries.toml ~/.config/loghorn/services/<key>/
```

Old `schemas/*.toml` are not converted: re-save their fields one by one in the
page, or paste their `[[field]]` entries into `fields-log.toml` /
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
carries the view, so it can be shared or reloaded.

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
