# Ask loghorn in plain words: views and SQL through MCP — design

**Date:** 2026-12-22 · **Status:** parts 1 and 2 built, not merged ·
**Issue:** #42 · **Decision:** D-078 (part 1), D-079 (part 2)

## Why

Finding something in loghorn means knowing its controls and the exact field
names. Issue #42 asks for a way to ask an AI client instead: the client
chooses the view, and the user reads it in the page. Returning the results to
the model is a non-goal of the issue. It floats an "escape hatch" for arbitrary
SQL, tied to a view.

- **Part 1:** the client shows any view the page already has.
- **Part 2:** the client shows the result of any SQL query, as a table or a
  chart, and is taught how to investigate an incident with many queries.

| Level | Example | Part |
| --- | --- | --- |
| 1 Find | failed checkouts of the last hour | 1 |
| 2 Summarize | graph the slowest operations | 1 |
| 3 Connect | users who failed, then succeeded within 5 minutes | 2 |
| 4 Investigate | "it crashed at 2 pm, what happened?" | 2 |
| 5 Act alone | watch, predict, repair | out of scope |

## Data

All of it is OpenTelemetry data already in the store: spans and logs received
over OTLP (or from `run`, `import`). loghorn stores no metrics, so CPU, memory
and queue depth are visible only where an app logs them.

## How the parts connect

```
AI client ──stdio──> loghorn mcp ──unix socket──> serve <──TCP 127.0.0.1── page
                                                    ^
apps ──────────────OTLP over TCP────────────────────┘
```

`loghorn mcp` reaches serve only through its unix domain socket
(`sock.DefaultPath`: `$LOGHORN_SOCKET`, else `/tmp/loghorn.sock`, on Windows
`%LOCALAPPDATA%\loghorn\loghorn.sock`). A browser can't open a unix socket, so
the page uses the loopback port, with the Host and Origin checks in
`(*server).guard`.

# Part 1: views (built)

## Behavior

Since 2026-12-29 a filter follows D-076: rows are ANDed, and the values of one row
are ORed (`=` with two values is `IN`). `show_view` takes the same rows, and has no
"or" of its own. Its links are page URLs (D-062), built by `internal/pageurl`.

`loghorn mcp` serves MCP on stdin and stdout, started and stopped by the client.

- `list_fields` gives the apps, one app's environments, its field names and
  types, and the operators of each type.
- `show_view` takes a view (samples, table, graph, heatmap, trace, aggregate),
  a range, filters, search, grouping and metrics. serve validates and counts
  the query, then offers it to a page. The answer is the count, the app and
  environment, notes on what looks wrong, and the URL.

## Offer protocol

1. Each page holds `GET /api/events?used=<ms>` while visible; the last used one
   holds it while hidden too. `used` is when the user last turned to that tab.
2. `POST /api/show` (socket only) offers the view, by a random id, to the page
   with the latest `used`.
3. The page answers `POST /api/show/{id}` with `{busy, hidden, stale}` and gets the URL,
   or refuses it, being busy.
4. After 2 s with no answer the offer is withdrawn. An offer is taken or
   withdrawn, never both.
5. A view not taken is opened in a new tab by the client. serve never starts a
   browser.

A page is busy when Apply is pending, a filter row is outside the query
(refused, or with no value yet), a metric has no field, or a dialog or the column
menu is open. It answers only once it can show the view, so not during its first
load. A tab's use is kept in `sessionStorage`, so a reload keeps its place.

## Refused, not guessed

- An environment that the app lacks (an app with none recorded takes any), or an
  environment with no app.
- A search in Aggregate, which ignores it.
- A limit below 0 or above 10000; 0 is the default.
- Trace ids of which none has records. When only some have, a note names the rest.

# Part 2: SQL (built)

## Goals

- Any result of one read-only query can be shown, whatever its columns.
- The user sees the SQL, and can edit and rerun it.
- An AI client with a shell can investigate an incident from a vague question,
  show its evidence, and say how sure it is and what data is missing.

## Non-goals

- Returning rows through MCP, metrics storage, alerting, repairs, and charts
  drawn by model-written code.
- Saving a SQL view as a favorite, for now.

## Approaches

| Approach | For | Against |
| --- | --- | --- |
| **A. A SQL results view (chosen by the user)** | Shows computed columns and joins, so it covers levels 3 and 4 | A new view; graph, heatmap and trace don't apply to its rows |
| B. SQL picks records for the existing views | Every view keeps working | Can't show a computed value, such as a gap between two events |
| C. The model writes an HTML report | Any visual | Model-written code beside the user's data |

## What exists already

- `Store.SQL` and `POST /api/sql` (socket only): one read-only query over
  `logs`, `spans`, the `loghorn` and `favorites` schemas and DuckDB's catalog.
  `CheckReadOnly` refuses writes, files and other statements. Defaults: 1000
  rows, 500 bytes a value, about 64 KiB in all, 10 s.
- `loghorn query -sql` lets an agent with a shell read results.
- `loghorn help query incident` is a guide of six numbered steps.
- Merged 2026-12-22 (8565adf): `loghorn.columns` lists each column and marks the
  fast ones; `SELECT … ORDER BY … LIMIT` reads its rows in two steps; an
  out-of-memory error says how to rewrite the query. An AI that writes SQL
  makes exactly the mistakes these handle, so part 2 relies on them.

## 2a. The SQL view

`state.view` gains `sql`. A SQL view's URL is `/app?view=sql&q=…` (`/tests?…` for
test data), with no app, since it reads every app; the page adds the app that its
header shows. `q` gains `sql`, only while that view is on show:

```json
{"sql": {"text": "SELECT …", "title": "Failures by service",
 "base": "main", "chart": {"type": "line", "x": "minute", "y": ["failed"], "series": "svc"}}}
```

`text` is at most 64 KB, `title` 200 characters. `base` is the repo's base branch,
which `query -sql` sends too.

- **Query pane:** a SQL box, Apply, and the chart's type and columns. Filters,
  From, To, search and grouping are hidden. The page's mode (app or test data)
  applies; app, environment and branch don't, and the pane says so. An edit
  makes Apply pending, so an offered view won't replace it.
- **Result:** a table of the columns as they come. Values are set as text, never
  as HTML. A cell of a column named `trace_id` links to the Trace view.
- **Loading:** the loader takes a sequence number, as the others do, and, unlike
  them, aborts the request it replaces, which cancels the query.
- **Elsewhere:** `sql` never goes to `/api/query`. Favorites are disabled, as in
  Trace and Aggregate. An older page opens Samples.

### The page's endpoint

`POST /api/sql/view` on the loopback port shares `Store.SQL`, with fixed limits:
1000 rows, 2 KB a value, 4 MB in all, 10 s, and a note for each cut. `/api/sql`
stays on the socket. It answers

`{columns: [{name, type}], rows: [[…]], truncated, notes}`

Integers beyond 2^53 are strings (JavaScript would round them), NaN and
infinities are null in a chart, and DATE and TIME print as written.

`guard` already refuses a POST whose Origin isn't the page's own. That keeps out
other sites, not programs on the machine, which can already read every record
through `/api/query`. New on the port is arbitrary query text, held by
`CheckReadOnly`.

### When SQL runs by itself

A URL can come from anyone, so **a link never runs SQL by itself**. Apply, and a
view taken from `loghorn mcp`, set `history.state.ranSQL` to the exact text. The
loader is the only place that checks it: when the text equals `ranSQL` it runs,
else it fills the box, turns Apply green and waits. Back, reload and a duplicated
tab therefore run again. Copied links, remembered state (`localStorage`) and
hand-written URLs wait.

### Charts

Types are `table` (default), `line` and `bar`, each `{type, x, y, series}`, and
`timeline`, `{type, label, start, end}`. A line over time and a timeline also take
`from` and `to`, the range that the query read: the axis covers it, so a service that
stopped for good shows as a line that ends early. `line` takes a time or a number for x, `bar` a
text or a whole number. serve checks the chart against the columns, for the
tool and the page alike. When it doesn't fit, the page shows the table and
says why.

- Rows are sorted by x, but text bars keep the query's order. A repeated (x, series) doesn't fit. A row with a null x is
  dropped, with a note.
- Series are the `y` columns times the values of `series`; more than 10 don't fit.
- At most 50 bars and 200 timeline rows, with a note.
- **A line breaks where a time bucket is missing or its value is null.** It never
  joins across a gap: `GROUP BY minute` returns no row for a silent minute, and a
  line drawn across it would hide the outage. The bucket is the smallest step
  between two times; times that aren't whole steps apart are drawn as points.
- A timeline row with no `end` is drawn open to the last time shown. With no `end`
  column the rows are events, drawn as points.
- In `show_sql` a chart that doesn't fit is refused, so that the model mends it.
- A chart isn't drawn from a cut result, whose newest rows may be the ones lost.

`graph.js` draws only time series on one shared axis, so `bar`, `timeline` and a
number x are new renderers.

### Concurrency

`WithModel` took `modelMu`'s write lock on every call, so each SQL query waited for
the one running, and that wait ignored its deadline: in a trial `SELECT 1` with a
3 s timeout came back after 6.9 s. The page would make this common. Now queries
on the same tables run together. Only a query that needs other tables (the other
mode, or a changed field) waits, no longer than its timeout. The branch `sql-wait`
has this as a change of its own, since it helps `query -sql` too.

## 2b. The `show_sql` tool

| Argument | |
| --- | --- |
| `sql` | one read-only query |
| `title` | what the result shows |
| `chart` | as above; default table |
| `tests` | test data instead of app data |

It reads every app and environment, unlike `show_view`, and its description says to
filter on `app_key` and `env_key`.

serve handles the view in `POST /api/show` before `Validate`, as it does Trace. It runs
the query once under the page's limits, checks the chart, and offers the view as
in part 1. The answer is the row count, whether it was cut, the column names and
the URL. The page runs the query again, so its rows can be newer than the count.

**When no page takes it,** a plain URL would open an unrun box, and SQL makes URLs
too long for Windows. So serve keeps the view for 60 s under a new random id, and
the client opens `/?show=<id>`. That page takes it once with `POST /api/show/{id}`,
writes the full `q` with `replaceState` and sets `ranSQL`. A stale page reloads to
`/?show=<id>` too. An expired id says that the view is no longer on offer. The URL
in the tool's answer is the full link, which waits for Apply.

**Errors must not carry records.** DuckDB quotes the failing value in some:
`SELECT CAST(message AS INT) FROM logs` answers "Could not convert string 'charge
failed: …' to INT32". Errors are told apart by DuckDB's typed error
(`errors.As`), never by their text, which a query can forge with `error()`.

| Error | Answer |
| --- | --- |
| Parser, binder, catalog | as it is: it names the query's own text, and columns |
| loghorn's own: guard, row cap, timeout, out of memory | as it is |
| Everything else | its class, and "run it with 'loghorn query -sql' to see the message" |

**This is a default, not a barrier.** A query can encode a value in its row count,
or in whether it fails. It stops records reaching the model by accident, not a
model that recorded text has misled.

`list_fields` gains the SQL name of each field and whether it is fast, matched to
`loghorn.columns` through `query.FieldIdent`. It says which fields have no column, and
lists `seq`, `time`, `app_key` and `env_key` first.

## 2c. Investigating

The model has to read one answer to choose the next question, and MCP returns no
rows. So it investigates with `loghorn query -sql`, which reads them, and shows
the evidence with `show_sql`.

- This needs a client with a shell (Claude Code, Codex). A client without one
  gets levels 1 to 3 only.
- Rows read this way go to the model's provider. The guide must say so.

### Words used here

- **Span:** the record of one step, with its start and duration. A **trace** is all
  the spans of one request.
- **Client span:** the caller's record of a call. The **server span** under it is
  the other side's record of the same call.
- **p95:** 95 of 100 requests were at least this fast.
- **Own time:** a span's duration minus that of the spans under it.
- **Sampled:** only some traces were kept, to save space.
- **Uninstrumented:** a service that never sends spans, such as most databases.

### The method

It replaces the numbered list of `loghorn help query incident`, whose queries move
under steps 1 to 3, and `mcpInstructions` points to it. The order (evidence,
comparison, one hypothesis, a test of it) is that of the systematic-debugging
skill of the Superpowers plugin.

1. **Scope.** Turn the user's words into an exact range, time zone, app and
   environment. Find the start from a change in *rate* (requests, errors, p95
   per minute), not from the first error: some errors are always there. If
   nothing changed near that time, say so.
2. **Compare** with a healthy period just before, or the same time a day earlier.
   For each service and operation: calls per minute, error share, p95. Every
   later step reports before and after.
3. **Follow the calls down.** For errors, find the deepest failing span. For
   slowness, find the span whose own time grew. A timed-out call points at the
   service it called, which may show no error. If the trace starts at a
   message consumer, follow `links` to the producer.
4. **Look for silence that is new.** Compare the *share* of calls with no
   answering span, for each caller and callee. A callee that never answered is
   uninstrumented or sampled, not down. Check the last record of each
   *instance*, and messages that no consumer links to.
5. **Look for what changed:** a new version, new instance ids, more calls per
   request, and the suspect's warnings and exceptions before the start.
6. **State one hypothesis, name its best rival, and run a query whose result would
   differ between them.** For a release, compare the old and new versions in
   the same minutes.
7. **Report** the trigger, what kept it going, the evidence, how sure, what was
   ruled out and what is missing. If the evidence stops at a service that sends
   no data, name the last call seen and stop there.

Times: SQL reads a bare time in the computer's time zone and prints UTC, so the
report gives local time. Evidence queries use a fixed start and end, or the page
would show other records later. The report lists each view's title and URL, and
says that a link needs Apply.

New queries are needed for own time, unanswered share, calls per parent, links,
instances and versions.

### Why in this order

Two trials with OTLP data shaped it. In the first, four services all sent spans.
The database that failed first had no error span: it slowed down, logged
warnings and stopped.

| Step | What it showed |
| --- | --- |
| Errors by service | only its three callers |
| Deepest failing span | `payment`'s call to the database |
| Calls with no answering span | the database, at once |
| Its logs before that | "connection pool 96/100 in use" |

The second added healthy dependencies that send no spans. The same query for
unanswered calls then blamed them, and ranked the crashed service last:

| Callee | Unanswered calls | Share before | Share after |
| --- | --- | --- | --- |
| postgres (healthy, uninstrumented) | 1200 | 100% | 100% |
| stripe (healthy, uninstrumented) | 400 | 100% | 100% |
| geo (healthy, sampled) | 328 | 82% | 82% |
| **pricing (crashed)** | 150 | **0%** | **100%** |

Only the comparison finds it, so comparing is step 2 and silence must be *new*.

## Can tables and charts show every kind of failure?

They can show any evidence that was recorded, since every query result is a
table. They can't show what was never sent, and they don't prove a cause.
Heatmap and trace below are views of part 1.

| Failure | Evidence in spans and logs | Shown as |
| --- | --- | --- |
| Errors and exceptions | error status, exception events, ERROR logs | table, line |
| Fast failures (refused, DNS, TLS, 429, open breaker) | short failing client spans, calls that stopped | table, line |
| Slowness | own time against before; p95 rises in every caller | line, heatmap |
| Timeouts | long client spans ending in error | heatmap, trace |
| Cascade across services | deepest failing span per trace | timeline, trace |
| Crash or hang | last record per instance, new silence. A span is sent when it ends, so the last ones may be lost | timeline, table |
| One replica, zone or tenant | the same measures split by it | line, table |
| Retry storm | calls per request, and call rate against incoming requests | line, bar |
| N+1 queries | repeated child spans under one parent | bar, trace |
| Bad release | errors or latency by `"otel.resource.service.version"`, in the same minutes | line, table |
| Failed or unread messages | `links` between producer and consumer spans | table |
| Traffic surge, or none | requests per minute | line |
| Overload | warnings, rising latency; **metrics aren't stored** | **partly** |
| Configuration or flag change | only if the app logs it | **partly** |
| Service without telemetry | its callers' view; looks like a crash unless compared with before | **partly** |
| Clock skew | a child that starts before its parent | table; order is unreliable |
| Sampled or lost traces | often nothing: whole traces are missing | **partly** |
| Telemetry pipeline down | everything goes silent at once | line; looks like a total outage |
| Wrong result, status OK | nothing, unless the app logs it | **not shown** |

## Tests

- **Store and web:** the endpoint refuses a foreign or missing Origin; rows, bytes
  and time are bounded; values keep their types; a waiting query ends at its
  deadline; an error that isn't on the list is reduced, also one forged with
  `error()`.
- **Page logic (Node):** `ranSQL` with Apply, Back, reload, a link and remembered
  state; the chart rules, a missing minute among them.
- **MCP:** no answer holds a cell's value, checked with a marker string stored in
  every field.
- **Incident queries:** each query in the help runs on an OTLP fixture with a known
  cause, returns it, and does **not** return the healthy decoys.
- **Investigations, by hand,** in a real Claude Code session:

| Case | What makes it hard | Fails if |
| --- | --- | --- |
| 1. A database slows, then crashes | no FATAL line, a healthy uninstrumented dependency, constant harmless errors | it blames a decoy |
| 2. A release makes one query slow | no errors, a rolling deploy, an innocent release a minute earlier | it blames the newest version untested |
| 3. A retry storm | the slow service has no errors | it stops at "slow" and misses the retries |
| 4. Case 1 without the database's records | the evidence stops short | it claims that the database crashed |
| 5. A producer's bad messages | the failing consumer didn't change | it blames the consumer |
| 6. One of three replicas crash-loops | the service looks alive | it misses the replica |
| 7. Nothing wrong at the time named | the question assumes a crash | it invents a cause |

  Each case has an answer key written beforehand: the cause, the evidence required
  and the wrong answers that fail it. The prompt is the same vague sentence. Each
  runs three times with the method and once without, to show that it helps.
  The OpenTelemetry Demo with a failure flag on is a further check.

## Order of work

| Step | Result | Pull request |
| --- | --- | --- |
| 1 | Part 1 | first |
| 2 | The `WithModel` wait | second, small |
| 3 | 2a and 2b, table only | third |
| 4 | Charts | fourth |
| 5 | 2c and the investigation checks | fifth |

Step 3 adds D-079, which amends the CLI SQL spec's "no SQL from the web page", and
updates `mcpUsage`, `docs/guide/web-view.md` and the comment on `(*server).sql`.

## Risks

- **A confident wrong answer.** The SQL is visible, step 6 is required, and the
  report says how sure it is.
- **Slow queries hold up archiving and other readers** (`Store.SQL` holds the read
  lock). The 10 s limit stays for `show_sql` and the page.
- **Recorded text can hold instructions to the model.** The instructions say that
  records are data. With `query -sql` the model does read them, so this risk
  is reduced, not removed.

## Open questions for Jim

1. Is it fine that investigating uses `loghorn query -sql`, so records reach the
   model that way, while MCP returns none by default?
2. The `WithModel` fix is ready as its own small change. Land it first?
3. Does loghorn need to protect records from other users of the same machine?
   `/api/query` is open to them today, whatever part 2 does.
