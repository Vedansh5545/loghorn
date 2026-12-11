# OTel data as SQL tables an LLM can discover — design

Date: 2026-11-26
Status: draft for Jim's review

## Intent

Claude does its best investigative work when it can ask "what tables are
there, and what is in each?" and get a short, meaningful answer. That answer
points it to data it did not know to look for. Scuba made this easy because
every table had a predefined schema. OpenTelemetry does not: every log record
and span carries a flat bag of attributes, and over a week a service emits
hundreds of distinct keys, most of them on a small share of the records.
Listing them all is noise; listing none hides what is there.

This design gives loghorn's OTel data a small set of **conceptual tables**:
SQL views with predefined, meaningful columns, much as Scuba tables have. It
also gives two ways to discover them: loghorn commands built for an LLM, and
plain catalog views reachable from SQL. The same design answers two storage
questions: how one query reads both the hot DuckDB table and the Parquet
archives, whose columns may differ, and how a schema can be reported for a
date range when the columns present depend on that range.

## Goals

- A caller (Claude first, people second) can find out, in two or three short
  calls, which tables exist for a time range, what each table is for, which
  columns matter, and how the tables join.
- Common questions are answerable in plain SQL that reads the same as SQL
  for PostgreSQL: snake_case column names, real typed columns, no
  loghorn-specific functions, macros or syntax.
- A table's listed columns are the ones relevant to that table: predefined
  OTel semantic-convention columns plus non-standard keys present on a large
  share of that table's rows. Rare keys are summarized, not listed.
- One query reads hot and archived data together. The same column name and
  type works for every day in the range, whether the value is stored in a
  real column or inside `attributes`.
- The schema reported for a range matches what a query over that range can
  see, and matches the real views exactly.

## Non-goals

- An MCP server. The commands below are shaped so one can wrap them later,
  but this change ships CLI commands and HTTP endpoints only.
- Writes through SQL. All SQL access is read-only.
- Rules that sort spans into app-specific tables (deferred in the span-streams
  design; still deferred). Custom spans are described by span name inside the
  `custom_spans` table instead.
- Changing the web view's query path (`internal/query` → `/api/query`). It
  keeps working on `records`; moving it onto the conceptual tables is
  separate work.
- Indexes on attributes. DuckDB's row-group min/max statistics on real
  columns do the pruning.

## Anti-goals

- **A dialect Claude must learn.** If a common query needs a loghorn-specific
  function, a macro, a quoted dotted name or a JSON path, the design failed
  for that query. Only rare keys may need `attributes->>'key'`.
- **A schema that lies.** A described column that the view lacks, or a type
  that differs from the view's, is worse than no description. The description
  is generated from the views themselves.
- **Types decided by accident.** A key's column type must never change
  because one file or one day held an odd value (which is what
  `read_parquet(..., union_by_name = true)` does today when types conflict).
- **Unbounded output.** No discovery call returns hundreds of keys unless
  asked for one namespace prefix.

## Constraints

- DuckDB is the engine. Callers are told the dialect is DuckDB, which Claude
  knows well; nothing beyond stock DuckDB SQL is required.
- One physical `records` table holds logs and spans (`internal/duckstore`);
  closed days are archived to `records-YYYY-MM-DD.parquet`. The view
  `all_records` already unions them.
- `serve` owns the data folder. Every SQL query from a client goes through
  serve, found through its socket (`sock.DefaultPath()`), never by opening
  the DuckDB file.
- The per-day tally table `_fields (day, service, source, kind, path, n,
  kinds)` already records, for each day, service, source and stream, how many
  records hold each field path and which value kinds were seen. It is kept as
  long as the archives are.
- Spans are already sorted by semantic-convention rules (`SpanStream` in
  `internal/record/span.go`) into `gen_ai`, `messaging`, `rpc`, `db`,
  `http.server`, `http.client` and `span`; the category is the span's
  `span.type` field.
- Result latency target: 500 ms for interactive queries over the retained
  range.

## Approaches considered

### Reading hot and archived data together

1. **`union_by_name` over all Parquet files (today).** Simple, and harmless
   while every archive has the same fixed columns. Once archives carry typed
   promoted columns it reads every file footer at every bind, widens a
   column's type to the widest seen in any file (one VARCHAR day turns a
   BIGINT column into VARCHAR for all days), and gives callers whatever
   physical columns happen to exist.
2. **A planner that rewrites attribute references per file** (ClickHouse /
   SigNoz style: users write the map lookup, the planner substitutes the
   promoted column). Powerful, but it only helps queries that go through
   loghorn's own planner; raw SQL from Claude would still see physical
   columns.
3. **Generated views with per-branch projection (chosen).** loghorn writes
   each conceptual view as a `UNION ALL` of branches: the hot table, and one
   branch per group of archive files that share the same promoted columns.
   Every branch exposes the same logical columns with the same types: a real
   column where the file has one, a cast of the JSON value where it does not.
   DuckDB pushes an outer filter into each branch, where it becomes a plain
   column filter (with statistics pruning) in the branches that have the
   column. This is approach 2's rewrite, done once in the view definition
   instead of per query, so it also works for raw SQL.

DuckLake (a catalog over Parquet with field ids) was ruled out: it handles
added columns but does not fall back to a value inside JSON, and it adds a
catalog to maintain. DuckDB's VARIANT type (1.5+) splits values into typed
sub-columns automatically when writing Parquet and is worth measuring later
against the latency target, but it does not give callers stable column names,
so it would sit underneath this design, not replace it.

### Discovery

1. **Return every attribute key.** Rejected: hundreds of keys, mostly
   irrelevant; this is the problem being solved.
2. **Only standard catalog (`DESCRIBE`, `information_schema`).** It cannot
   take a time range, so it cannot say which columns have data in the range
   or how common they are.
3. **Both layers (chosen, Jim's call):** loghorn commands that return a
   range-aware schema as commented DDL, plus catalog views
   (`loghorn_tables`, `loghorn_columns`, `loghorn_relationships`) and
   `COMMENT ON` descriptions, so a caller with only a SQL connection can find
   the same facts in plain SQL.

Rejected inside this choice: a DuckDB table macro such as
`describe_range('http_server', ...)`. It is a real DuckDB feature but a
custom function Claude must be told about, which brings back the dialect
problem.

## Design

### 1. The conceptual tables

Each table is a view in serve's DuckDB session, over hot and archived records
(section 3). Spans and logs never share a table.

| Table | Rows | Selected by |
|---|---|---|
| `http_server` | incoming HTTP request spans | `span.type = 'http.server'` |
| `http_client` | outgoing HTTP call spans | `span.type = 'http.client'` |
| `db` | database client spans | `span.type = 'db'` |
| `rpc` | RPC spans | `span.type = 'rpc'` |
| `messaging` | messaging spans | `span.type = 'messaging'` |
| `gen_ai` | generative-AI spans | `span.type = 'gen_ai'` |
| `custom_spans` | spans matching no convention (custom instrumentation) | `span.type = 'span'` |
| `spans` | every span, core columns only | all spans |
| `traces` | one row per trace | aggregated from spans (section 4) |
| `logs` | log records | `_source` is a log source |
| `exceptions` | exception events | spans' `exception` events and log records with `exception.*` |

`spans` holds every span, so a parent span can be found whatever table it
lives in (`parent_span_id` may point into any span table, in any service).
The convention tables are subsets of it, so a caller who only reads `spans`
still sees everything. *(Names chosen so `spans` means every span, as a
reader expects.)*

`exceptions` is the one table not cut straight from `records`; if span events
are not yet stored in a form a view can unnest, it ships later and is left
out of `tables()` until then (builder's call, said in the plan).

A table with no rows in the requested range is still listed by `tables()`
with a row count of 0, so the caller learns it exists; `describe` on it
returns only the core and convention columns, marked as having no data.

**Counts are per whole day, from the tallies.** `_fields` is keyed by the
UTC day a record *arrived* (from its `_id`), not its own time. `tables` and
`describe` widen the requested range to whole arrival days and say so in
their header (`days 2026-11-25 – 2026-11-26`); exact counts for an exact
range are a `SELECT count(*)` away. This keeps discovery off the record
scans and inside the latency target. *(My call; late or imported data can
make the two disagree slightly, and the header makes that visible.)*

### 2. Columns: three groups

Every conceptual table's columns come from three groups. Names are
snake_case; the OTel name goes in the column's comment.

**Core columns** (every span table; logs has its own core set):
`start_time TIMESTAMP`, `end_time TIMESTAMP`, `duration_ms DOUBLE`,
`service VARCHAR`, `name VARCHAR` (span name), `kind VARCHAR` (OTel span
kind), `status VARCHAR`, `status_message VARCHAR`, `trace_id VARCHAR`,
`span_id VARCHAR`, `parent_span_id VARCHAR`, `attributes JSON`. For `logs`:
`time`, `service`, `stream`, `severity`, `message`, `trace_id`, `span_id`,
`attributes`. The `_`-prefixed internals of `records` (`_id`, `_raw`,
`_time_inherited`, …) are not exposed in the conceptual tables;
`all_records` remains for loghorn's own use.

**Convention columns**: for each table, the attributes the OpenTelemetry
semantic conventions define for that kind of span (for `http_server`:
`http.request.method`, `http.route`, `http.response.status_code`,
`url.path`, `url.scheme`, `server.address`, `client.address`,
`user_agent.original`, `error.type`, …). They are a fixed, versioned list
shipped in loghorn with type and one-line description, taken from the OTel
attribute registry (see `docs/otel-schema.md`). Renamed attributes (§2.7 of
that doc) map both old and new keys into one column:
`coalesce(new, old)`.

**Dense observed keys**: any other key present on at least **10% of the
table's rows** in the range, per the tallies, with a type from
`schema.TallyType`. `describe` lists them prominently, with the exact
expression to read each one; they become view columns only once promoted to
the registry (below).

Everything else stays in `attributes` and is read with
`attributes->>'key'` (or `TRY_CAST(attributes->>'key' AS BIGINT)`).

The view always contains the convention columns and the **registry** columns
(section 3), so its shape does not change with the range (decided: stable
views, not views generated per request).

**`service`** is loghorn's `_service`, the same service the web view and
`-service` use (`record.ServiceKey`: `service.namespace` first, a run's
service for its records, `default` when none). The OTel `service.name`
resource attribute is a separate convention column, `service_name`. *(My
call: keeps CLI, web and SQL agreeing on what a service is.)*

**Naming rule:** lowercase, every character outside `[a-z0-9_]` becomes `_`,
leading digit gets a `_` prefix. When two keys map to the same name, the key
with the higher row count keeps the name and the other gets `_2`, `_3`, …
(stable once assigned: stored in the registry). A name that collides with a
core column gets the `attr_` prefix.

**Types:** a convention column's type is fixed by the shipped list. A
registry column's type is fixed when the key is promoted. A value of the
wrong type is not stored in the column (it stays in `attributes`), and the
column reads NULL for that row; `describe` reports how many such rows exist
in the range from the tally's kind bits (see `type_conflict` below).

### 3. Physical layer: one logical shape over hot and archived data

**Promotion registry.** A table in the database file, `_promoted (key, table,
column, type, since_day)`, lists every key that has its own physical column.
Convention columns are always in it. A non-standard key is added when it is
dense (≥ 10%) in a table for 3 consecutive days (builder may tune). A key is
never removed or retyped once promoted; this is what keeps column types
stable.

**Archives.** When a day is archived, every registry key that occurs that
day is written as its own typed Parquet column (named by its registry
column). The value is also kept in `attributes` in this first version, so a
raw `attributes->>'key'` still finds it; dropping the copy is a later
space optimization. Each archive records the registry columns it holds in
its Parquet key-value metadata, and serve keeps that list in memory.

**Hot table.** The hot `records` table keeps its fixed columns; registry
keys are read from `attributes` with a cast. (Adding physical columns to the
hot table is possible later and fits the same view shape.)

**View generation.** For each conceptual table, serve generates:

```sql
CREATE OR REPLACE VIEW http_server AS
SELECT <core>,
       TRY_CAST(attributes->>'http.request.method' AS VARCHAR) AS http_request_method,
       ...
FROM records WHERE <hot selector>
UNION ALL
SELECT <core>,
       http_request_method,          -- real column in these files
       ...
FROM read_parquet(['records-2026-11-20.parquet', 'records-2026-11-21.parquet'])
WHERE <archive selector>
UNION ALL
SELECT <core>,
       TRY_CAST(attributes->>'http.request.method' AS VARCHAR) AS http_request_method,
       ...
FROM read_parquet(['records-2026-11-14.parquet'])   -- archived before promotion
WHERE <archive selector>
```

Files are grouped by the set of registry columns they hold; each group is
one branch with an explicit column list, so `union_by_name` is not used.
Views are regenerated when a file is archived or expired and when the
registry changes (the existing `rebuildViews` hook). Shared conversion
expressions (the `TRY_CAST(attributes->>...)` per type) come from one Go
function used by the archiver and by view generation, so the two cannot
disagree.

**Pruning.** A `start_time` filter reaches every branch and drops branches
whose statistics rule them out. A filter on a registry column becomes a
plain column filter in branches that hold the column, so row-group statistics
apply there; branches reading from JSON scan. Builder checks with `EXPLAIN`
that both happen.

### 4. Relationships (foreign keys)

Relationships are reported **explicitly**, because they are the strongest
hint for widening an investigation (from slow requests to the queries they
made to the log lines around them).

DuckDB views cannot carry `FOREIGN KEY` constraints, and OTel's keys are
not enforced (spans may be unsampled, logs may lack a trace). So:

**Keys are pairs.** A trace id is shared by every service that worked on the
same request; it is not owned by one service. A span id is only guaranteed
unique within its trace. So every link to a span uses `(trace_id, span_id)`,
and a parent link uses `(trace_id, parent_span_id)`. In practice span ids
are random 64-bit values and rarely collide, but the pair is the correct
key, and `trace_id` also narrows the join.

- **In `describe` output** (DDL text that is read, never run), each
  relationship is written as a table-level `FOREIGN KEY` clause, the form
  Claude recognizes best, with a comment saying it is not enforced:

  ```sql
  FOREIGN KEY (trace_id) REFERENCES traces (trace_id),
  FOREIGN KEY (trace_id, parent_span_id) REFERENCES spans (trace_id, span_id)
                                          -- the caller; any span table; not enforced
  ```

- **In SQL**, `loghorn_relationships (from_table, from_columns, to_table,
  to_columns, cardinality, meaning)` lists the same facts.
- **In `tables()`**, a short "joins" section lists them once for all tables.

**`traces`** gives `trace_id` a real target: one row per trace **across all
services**, with `trace_id`, `start_time`, `end_time`, `duration_ms`,
`root_service`, `root_name`, `span_count`, `error_count` and `services` (the
list of services that took part). It has no single `service` column; a
`-service` filter on `traces` keeps traces whose `services` include it. How
it is kept fast is an open question (below).

The relationship list is fixed:

| From | To | Meaning |
|---|---|---|
| every span table `(trace_id)` | `traces (trace_id)` | the trace the span belongs to |
| every span table `(trace_id, parent_span_id)` | `spans (trace_id, span_id)` | the calling span, possibly in another service |
| `logs (trace_id)` | `traces (trace_id)` | log written during that trace |
| `logs (trace_id, span_id)` | `spans (trace_id, span_id)` | the span the log was written inside |
| `exceptions (trace_id, span_id)` | `spans (trace_id, span_id)` | span that recorded the exception |

### 5. Row counts for coverage

Coverage is key rows ÷ table rows for the range. `_fields` counts key rows
but not table rows. The writer adds one tally row per (day, service, source,
stream) under the reserved path `""` with `n` = records written, and the
tally is kept and expired with the rest of `_fields` (which lives in
`loghorn.duckdb`, not in the archives, and is deleted with the archives of
the same day by `expireArchives`). Coverage for a table sums `n` over
the streams that feed it (all of `span.type = 'http.server'` etc.). Because
unclassified spans' stream is their span name, the `custom_spans` table's per-name
breakdown (section 6) comes from the same tallies.

### 6. Discovery layer A: loghorn commands

Three commands, each also an HTTP endpoint on serve (so an MCP server can wrap
them later), each with `-from`/`-to` (default: the last 24 hours) and
`-service` (default: all):

**`loghorn tables`** → `GET /api/sql/tables`. Short text: the dialect line,
then each table with a one-line description and its row count in the range,
then the joins.

```
Dialect: DuckDB. Tables for 2026-11-25 16:00 → 2026-11-26 16:00, all services.
  http_server   48,210  incoming HTTP requests
  db            201,554 database calls made by the services
  logs          912,003 log records
  custom_spans  3,410   custom spans (by span name: checkout.reserve, cache.fill, …)
  …
Joins (not enforced; a trace spans services, a span id is unique within its trace):
  <any span table or logs>.trace_id                   → traces.trace_id
  <span table>.(trace_id, parent_span_id)             → spans.(trace_id, span_id)
  logs.(trace_id, span_id), exceptions.(trace_id, span_id) → spans.(trace_id, span_id)
Next: loghorn describe <table>
```

**`loghorn describe TABLE`** → `GET /api/sql/describe?table=…`. Commented
DDL, as below. It is generated from DuckDB's `DESCRIBE` of the real view
plus the tallies, so names and types cannot drift.

```sql
-- http_server: incoming HTTP requests (OTel http.server spans).
-- 48,210 rows, 2026-11-25 16:00 → 2026-11-26 16:00, all services.
-- Filter on start_time; it prunes archived days.
-- A read-only view; shown as CREATE TABLE so the types and keys read naturally.
CREATE TABLE http_server (
  start_time  TIMESTAMP,
  duration_ms DOUBLE,
  service     VARCHAR,         -- 3 values: api, worker, web
  name        VARCHAR,
  status      VARCHAR,         -- OK, ERROR, UNSET
  trace_id       VARCHAR,
  span_id        VARCHAR,
  parent_span_id VARCHAR,
  http_request_method       VARCHAR,  -- http.request.method · 100% · GET, POST
  http_route                VARCHAR,  -- http.route · 97% · /api/orders/{id}
  http_response_status_code INTEGER,  -- http.response.status_code · 100%
  cart_item_count           BIGINT,   -- app.cart.item_count (custom) · 64%
  attributes  JSON,  -- every other key: attributes->>'key'
  FOREIGN KEY (trace_id) REFERENCES traces (trace_id),                -- not enforced
  FOREIGN KEY (trace_id, parent_span_id) REFERENCES spans (trace_id, span_id)
);
-- Also dense in this range, read from attributes:
--   attributes->>'app.tenant'             VARCHAR · 41%
-- Sparse keys by prefix (loghorn describe http_server -prefix app.cart):
--   app.cart.*      14 keys · 3% of rows
--   feature_flag.*   6 keys · 1% of rows
-- Example:
-- SELECT http_route, count(*) AS n, quantile_cont(duration_ms, 0.95) AS p95
-- FROM http_server WHERE start_time >= now() - INTERVAL 1 HOUR
-- GROUP BY 1 ORDER BY p95 DESC LIMIT 20;
```

Rules for the output:
- Convention and registry columns with no data in the range are left out of
  the DDL and summarized in one line (`-- 9 more convention columns with no
  data in this range: …`); the view still has them.
- Coverage and up to three sample values per column, in the comment. Sample
  values come from a bounded query (`LIMIT` over the range, at most 50 ms;
  skipped if over budget) and only for VARCHAR columns.
- A key whose tally shows more than one kind in the range gets
  `type_conflict: BIGINT on 5 days, VARCHAR on 1` in its comment, and its
  example expression uses `TRY_CAST`.
- `-prefix P` lists every key under `P.` with coverage, type and expression,
  capped at 200 with a "narrow with a longer prefix" line when cut.
- For `custom_spans` and `logs`, a section lists the top 20 span names (or
  `event.name` / stream for logs) by row count, each with its own dense keys,
  because in custom instrumentation one span name carries one set of
  attributes.
- One working example query per table, from a fixed list shipped with
  loghorn.

**`loghorn sql 'QUERY'`** → `POST /api/sql`. Runs one read-only statement in
serve's session against the conceptual tables and catalog views, with a row
cap (default 1,000, `-limit`) and a time cap. Output formats are the same
as `loghorn query`'s `-format` (tsv default, csv, md, json, jsonl, yaml,
toon). This is the command Claude runs after `describe`.

Read-only is enforced by statement type only: exactly one statement, and its
type (duckdb-go's `StatementType()`, from DuckDB's own parse, not string
matching) must be a select or explain; `DESCRIBE`, `SHOW` and `SUMMARIZE`
parse as selects. The query runs on a connection of serve's existing
instance, so it sees the session views. *(My call: loghorn targets
single-user dev machines, and the caller can already read any file the
`SELECT` could reach with `read_text`, so `enable_external_access` and a
second instance are not worth their cost.)*

The CLI reaches serve over the unix socket, which skips the web guard. For
HTTP clients on the TCP port, `POST /api/sql` joins `POST /api/query` as a
request that may omit `Origin` (`guard` in `internal/web/server.go`).

**Errors that teach.** When DuckDB rejects a query, `loghorn sql` rewrites
the common cases:
- Unknown column: suggest the closest column names in that table (edit
  distance over column names and OTel names, so `http.route` and `path` both
  find `http_route`), and keys in `attributes` that match, each with its
  expression.
- Unknown table: list the tables.
- Empty result when the query used `attributes->>'k'` for a key with no
  tally in the range: append a note with the last day the key was seen and
  similar keys.
- Conversion error: point to `TRY_CAST` and the key's type conflict.

The original DuckDB message is always included below the hint.

**What `describe` shows and hides.** It shows each view's interface: column
names, types, the OTel name in the comment, and keys. It never shows the
view's body (the `UNION ALL` branches, which column is real in which
archive, the `TRY_CAST(attributes->>...)` fallbacks). The body is loghorn's
storage detail; showing it would invite callers to copy JSON paths and
bypass the stable columns. The OTel name is the provenance that matters,
because it is the name Claude already knows from the semantic conventions.
The form is `CREATE TABLE`, not `CREATE VIEW`: DuckDB's `CREATE VIEW`
accepts no column types or `FOREIGN KEY` clauses, and DDL that is valid as
written reads more reliably than DDL with invented syntax. The header comment
says it is a read-only view.

### How a query on a conceptual table runs

loghorn does not translate queries. `http_server` is a real DuckDB view in
serve's session, generated by loghorn (section 3). `loghorn sql` checks the
statement type and passes the text to DuckDB unchanged; DuckDB expands the
view, pushes the `WHERE` into each branch, and prunes. loghorn's only other
part is around the query: the row cap and time cap, and rewriting error
messages (section 6). The time range given to `describe` does not change the
view; the query's own `WHERE start_time ...` does. A caller who wants to see
the body can read it with `SELECT sql FROM duckdb_views()`; nothing stops
that, it is just not advertised.

### 7. Discovery layer B: catalog views in SQL

For a caller with only SQL, the same facts are plain views in the session:

- `loghorn_tables (table_name, description, day, service, row_count)`
- `loghorn_columns (table_name, column_name, otel_name, type, source,
  description, day, service, key_rows, table_rows, kinds)` where `source` is
  `core`, `convention`, `registry` or `attribute`; `attribute` rows give
  `expression` instead of a column.
- `loghorn_relationships` (section 4).

Plus `COMMENT ON VIEW` / `COMMENT ON COLUMN` on every conceptual view, so
`duckdb_columns()` and `DESCRIBE` show the OTel name and description.

Coverage for a range is then ordinary SQL:

```sql
SELECT column_name, otel_name, sum(key_rows) / sum(table_rows) AS coverage
FROM loghorn_columns
WHERE table_name = 'http_server' AND day >= DATE '2026-11-20'
GROUP BY ALL ORDER BY coverage DESC;
```

`loghorn sql` and `loghorn describe` read the same views, so layer A is
layer B formatted.

### 8. How a caller is told to use it

The instructions stay short, because the design removes the differences
rather than documenting them. The `loghorn sql -h` text and README section
say, in about five lines: the dialect is DuckDB; run `loghorn tables`, then
`loghorn describe <table>`; filter on `start_time`; keys not listed as
columns are `attributes->>'key'`; read-only. The rest is taught by the
`describe` output and the error hints.

## Relation to earlier designs

- Supersedes the line in `2026-11-23-duckdb-storage-design.md` that said not
  to create per-stream views. It follows the SQL-surface direction settled on
  2026-11-25 (generated per-stream views over hot JSON and archived typed
  Parquet columns, with shared conversion code for archiver and views).
- `all_records` stays as loghorn's internal union; the conceptual views are
  built beside it and do not change `internal/query` or the web view.

## Existing data

*(My calls.)* Existing archives are not rewritten: they hold no registry
columns, so view generation treats them as the "archived before promotion"
branch, which reads every key from `attributes`. Archives without the
Parquet key-value metadata are treated the same way. Existing days have no
row-count tallies; on first start serve backfills them once with a
`count(*)` per day, service, source and stream over `all_records`, and
records that it did so. Only `_fields` is written by the backfill.

## Left to the builder

- The exact convention-column list per table and its source format (a Go
  table generated once from the OTel registry is fine).
- The promotion threshold's days and how the registry is seeded.
- The time cap for `loghorn sql` and sample-value queries.
- Whether `exceptions` ships in the first plan.
- How Parquet groups are keyed (registry-column set hash is enough).

## Open questions

- **Span basics as real columns.** `span.type`, `status`, the OTel span
  kind and the end time live only in `attributes` today, so table selectors
  and the most common filter (`status = 'ERROR'`) read JSON on every row, and
  the tallies (keyed by stream, which for an unclassified span is its name)
  count a custom span named `db` into the `db` table. Recommendation: add
  `span_type`, `span_kind`, `status`, `end_time` to `records` (ALTER TABLE
  plus a one-time UPDATE from `attributes`), to new archives, and
  `span_type` to the tallies. Alternative: treat them as registry keys (real
  columns in archives only), which keeps the hot table unpruned and the
  miscount.
- **Keeping `traces` fast.** As a view grouping `spans` by trace, a
  `start_time` filter applies only after grouping, so any query touching
  `traces` scans every span. Recommendation: a `_traces` table in
  `loghorn.duckdb` that the writer upserts per batch (as it does the
  tallies), merging spans from every service and run; it is never archived
  to Parquet (a trace's spans arrive in different batches and may cross
  midnight), and rows expire by their latest day. Alternatives: leave
  `traces` out of the first plan (`trace_id` then references `spans`), or
  keep the view and document the full scan.
- **MCP.** Out of scope here; the HTTP endpoints are its seam.
