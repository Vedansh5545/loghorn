# RFC: standard OTel attributes as typed columns

Status: Proposed. Date: 2026-12-16.

Decisions marked **User** were settled with the user before this RFC.
Those marked **Proposed** are the author's calls and may be changed.

## Summary

Every attribute of a record is stored in one JSON column, `attributes`. A
filter or a group on an attribute parses that JSON in every row in range,
and a Parquet archive can't skip row groups for it. Through `serve`, such a
query over the author's archives takes 2–15 s. The target is 500 ms.

**Recommendation:** add 54 standard OpenTelemetry attributes to
`record.PromotedColumns`, as typed columns of the records table, in the hot
DuckDB table and in every Parquet archive. Each column is named exactly as
its attribute. The attribute also stays in `attributes`. The model views
(`logs`, `spans`) read these columns instead of the JSON. In two earlier
spikes, the same queries on typed columns ran in 3–47 ms.

This is step one. It changes one fixed list, so every file has the same
columns. Ideas that need a different column set per file are listed under
"Later work" and are not proposed here.

## Terms

- **Attribute:** a key of a record's normalized fields, such as
  `http.route`. loghorn stores all of them flat in `attributes` (JSON), with
  a nested object written as dotted keys (`record` package, `pathWriter`).
- **Resource attribute:** an attribute of the process that sent the record.
  loghorn stores it under `otel.resource.<key>`.
- **Promoted column:** a column of the records table named after an OTel
  attribute (`record.PromotedColumns`, `internal/record/promoted.go`).
  Today there are 9: `service.name`, `service.namespace`,
  `service.instance.id`, `deployment.environment.name`, `process.pid`,
  `otel.scope.name`, `span.kind`, `vcs.repository.url.full` and
  `vcs.ref.head.name`.
- **Hot table:** the `records` table in the DuckDB file. It holds about one
  day. Older days are in Parquet archives, written by `exportParquet`
  (`internal/duckstore/export.go`).
- **Model view:** the `logs` and `spans` views that `query -sql` and the
  page read. `modelSelect` (`internal/duckstore/model.go`) builds them over
  `relation` (`internal/duckstore/read.go`).
- **Tallies:** the per-day counts of each field path, per app and source
  (`_fields`, written by `saveTallies` in `internal/duckstore/writer.go`).
  Schema inference (`schema.FromTallies`) and the field picker read them.
- **semconv:** the OpenTelemetry semantic conventions, which name the
  standard attributes and their types.

## Motivation

### The data

The author's archives hold 11.6M records: 10.6M spans and 1.0M logs, with
513 distinct attribute keys and about 33 per record. Most of the
attributes that queries filter and group on are standard OTel keys:
`db.*` is in 9.8M spans, `server.address` in 9.6M and `http.*` in about
540k. The full counts are in the attribute list below.

### Where the time goes

Spike 4 (branch `chdb-spike`, `docs/superpowers/specs/2026-12-13-chdb-spike-report.md`,
not merged) compared embedded ClickHouse with DuckDB on a copy of these
archives. Its verdict: the 30–100× gap came from loghorn's model view
re-parsing `attributes` on every query, not from the engine. The same
queries over typed columns, in the DuckDB CLI:

| query | DuckDB today (serve) | DuckDB, promoted columns |
|---|---|---|
| app/env counts | 189 ms | 19 ms |
| span name: count, avg, p95 | 2455 ms | 28 ms |
| group by `db.operation.name` | 2709 ms | 5 ms |
| `db.query.text ILIKE` (9.7M values) | 1413 ms | 11 ms |
| failing tests by name | 2194 ms | 3 ms |

Spike 5 (branch `duckdb-variant-spike`,
`docs/superpowers/specs/2026-12-13-duckdb-variant-spike-report.md`, not
merged) put DuckDB 2.0's `VARIANT` type through `serve`. Findings that
bear on this RFC:

- With the store's real tallies, queries that name typed model columns
  took 2–15 s through `serve` (for example `GROUP BY "db.operation.name"`:
  7667 ms). The model view parses the JSON for every tallied field in every
  row.
- Its archive option (b), Parquet with the JSON column plus 6 promoted
  typed columns, answered queries on the promoted keys in **8–47 ms**,
  against 1023–1254 ms for today's layout. The file was 1.29 GB against
  1.28 GB. It writes plain Parquet, keeps the help's JSON examples working,
  and needs no driver change.
- The verdict was "Promote typed columns instead", and revisit VARIANT when
  DuckDB's Parquet reader can prune VARIANT paths (duckdb/duckdb#28272) and
  duckdb-go supports VARIANT (duckdb/duckdb-go#71). Both were open.

### The Parquet split experiment

One day of a real app's records (36k rows, 186 attribute paths), copied
30× to 1.1M rows with unique ids. Every attribute was split into its own
Parquet column and compared with the JSON column. DuckDB 2.0 CLI, best of 5.

| | JSON column | Split columns |
|---|---|---|
| File size (real day) | 3.85 MB | 2.95 MB |
| Attributes' share of it | 1.55 MB | 0.65 MB |
| Footer (1.1M rows, 9 row groups) | 35 KB | 326 KB |
| `http.route` = value, count | 137 ms | 2 ms |
| Group by `http.response.status_code` | 151 ms | 2 ms |
| Route filter returning whole rows | 183 ms | 48–59 ms |
| One row by `_id`, all columns | 15 ms | 22–25 ms |
| Route filter over 7 files with different columns (`union_by_name`) | 392 ms | 3 ms |
| List the fields and their row counts | 213 ms (reads every row) | 7 ms (footer null counts) |
| Write cost | 0.65 s | 7.8 s extraction + 2.4 s write |
| Rebuilding the attributes JSON from the columns, every row | — | 930 ms |

Two lessons for the write side:

- Writing the split file with one `json_extract_string` call per path (186
  per row) ran DuckDB out of memory: 38 GB within 5 s, and still out of
  memory with an 8 GB limit. One list call per row,
  `json_extract_string(attributes, [p1, p2, …])`, worked.
- A split of *every* attribute makes each file's column set different.
  That is the later work. A fixed list keeps every file the same.

## Design

### Columns

The 54 columns in the attribute list below are added to
`record.PromotedColumns` and to `columns` (`internal/duckstore/tables.go`),
after `_test`, in list order. `ALTER TABLE … ADD COLUMN` appends, so a
migrated hot file and a new one have the same order. Types are `VARCHAR`
for a semconv string and `BIGINT` for a semconv int. No list has a float
or boolean attribute.

### Values

**User:** the attribute stays in `attributes`. The column holds a typed
copy.

**User:** a value of the wrong type is NULL in the column. The original
stays in the JSON. **Proposed:** the exact rule, written once in Go and once
in SQL, as `envOf`/`envSQL` and `record.Identity`/`attrIdentitySQL` are
today:

| column type | JSON value | column value |
|---|---|---|
| VARCHAR | string | the string; `""` is NULL (as `nullStr` does for today's columns) |
| VARCHAR | number | its JSON text, as written (`42`, `1.50`) |
| VARCHAR | boolean | `true` or `false` |
| VARCHAR | array, object, null | NULL |
| BIGINT | integer literal in int64 range | the integer |
| BIGINT | string that is an integer literal (`[+-]?[0-9]+`) | the integer |
| BIGINT | anything else (`1.5`, `200.0`, `"abc"`, past int64) | NULL |

This is `TRY_CAST` in spirit, but not DuckDB's `TRY_CAST` itself. DuckDB's
`TRY_CAST(1.9 AS BIGINT)` gives 2, and a number cast from JSON to VARCHAR
must keep its text. The BIGINT string rule is the one `conv` already
applies to a string read as an int (`internal/duckstore/sqltype.go`), so
the model shows the same value as before.

**User:** resource attributes take the resource value first.
**Proposed:** that applies only to the two resource attributes in the list,
`host.name` and `vcs.ref.head.revision`. They follow `record.Identity`
exactly, like the existing vcs columns: `otel.resource.<key>`, else
`<key>`, strings only, `""` as NULL. The other 52 are span or log
attributes and read only the record's own key. Reading
`otel.resource.http.route` first would give the model's `http.route`
column a different value from the one it shows today.

### Ingest

`record.PromotedOf` grows to carry the new values. A struct field per
column would make the struct 63 fields long. **Proposed:** keep the named
fields for today's 9 and add a slice `Attrs []any`, in the order of a new
list `record.StandardColumns` (name and type). `PromotedColumns` becomes
today's 9 followed by `StandardColumns`' names. `row()` in `writer.go`
appends `pr.Attrs...` after `_test`. `instances.go` uses only the named
fields and doesn't change.

### Migration (schema version 6)

`SchemaVersion` goes from 5 to 6 (`internal/duckstore/version.go`). Version
6 is a **column step** in `steps` (`internal/duckstore/migrate.go`): no
record is rebuilt, the new columns are computed from `attributes`.

- **Frozen lists.** As `v3ColumnList` and `envV4SQL` are written out in
  `migrate_v4.go`, the step writes out `v5ColumnList` and the version 6
  column list and expressions. It never derives them from `columns` or
  `PromotedColumns`, which will move on.
- **One JSON parse per row.** Every expression comes from one list call,
  `json_extract(attributes, [ptr1, …, ptr54, resource ptrs])`, then an
  index per column. One call per path ran out of memory (see the split
  experiment).
- **Archives.** `migrateArchive` copies each archive through the step's
  `rows` (`copyArchive`, then `exportParquet`), validates it
  (`validateRows`), and renames it over the old file, keeping its name and
  commit key. This is the existing migration path. It runs inside
  `store.Open` before `OpenFiles`, under the data folder's lock, and does not
  go through `commit`'s journal.
- **Hot file.** `alterFile` runs the step's `add` (`ADD COLUMN IF NOT
  EXISTS`, 54 statements in one transaction) and then its `set` as one
  `UPDATE` per bounded `_id` range (`jsonBatch`, `idBounds`, `idRanges`).
  A SET list can't share one list extraction across 54 columns, so `set`
  becomes `UPDATE … SET … FROM (SELECT _id, json_extract(attributes, [...])
  AS js FROM records WHERE <range>) x WHERE records._id = x._id`. The
  `step` struct's `set` is a SET list today; it needs a second form for this.
- **Progress and restarts.** Unchanged: `loghorn.migrating` tells clients an
  upgrade is running, a failure is a `store.SchemaFailure` and the next
  start resumes. loghorn has no users, so the cost is time only. Spike 5's
  plain re-archive of all 11.6M records took 63 s. The extra extraction
  will add to that: the split experiment's 7.8 s extraction was for 186
  paths, not 54. Task 1 measures it.

### Parquet export

`exportParquet` writes the new columns with the rest. Two changes:

- Its row width counts `_raw` and `attributes` only, plus
  `exportRowOverhead` (256 bytes). `db.query.text` is now stored twice, and
  it is often over a kilobyte. **Proposed:** add the promoted VARCHAR
  columns' `strlen` to the size query, so row groups and ranges stay
  bounded. Re-measure memory on a wide day, as the comment there asks.
- Nothing else: the file is still sorted by `(_time, _id)`, zstd 9.

### Validation

- `compareRows` (`archive.go`) hashes `_raw` and `attributes` per row. A
  bug that dropped a promoted column in a merge or an archive would pass.
  **Proposed:** add a third hash over the promoted columns
  (`hash(row(col1, …, col63))`), compared like the other two. It stays a
  narrow row (`_id` and hashes), as the DuckDB rules in `CLAUDE.md`
  require.
- `checkStored` (`archive.go`) already checks that the vcs columns equal
  their attributes' value, in bounded `_id` ranges. It extends to every
  promoted column, again with one list extraction per row and one count
  per range. When a range fails, it names the first wrong column, as it
  does now.

### Reading: the model views and `Relation`

Today `relation` (`read.go`) reads a promoted field as
`to_json(<column>)` and passes it through `jsonConv`, the same CASE over
`json_type` that a JSON field goes through. That keeps values identical,
but a filter on the model column is a filter on a CASE expression. DuckDB
can't prune Parquet row groups with it, and it costs a `to_json` and a
CASE per row.

**Proposed:** when a promoted column's type matches the model field's type
(VARCHAR and `string`, BIGINT and `int`), `relation` reads the column
directly: `vi` is the column and `xi` is `false`. When they differ (the user
set another type in `fields-<source>.toml`, or inference chose `float` or
`duration`), it keeps today's `to_json` path. A filter on a direct column
is a plain comparison on a stored column. Spike 4 found that a typed column
defined in a view is fast in DuckDB (7–30 ms), and the time-pushdown design
(`2026-12-08-time-pushdown-design.md`) found that a comparison on a bare
column reaches both the hot scan and the Parquet scan through the union.

A query that names only promoted columns then reads no JSON. DuckDB should
drop the unused `json_extract(attributes, [...]) AS js` from the inner
SELECT. That is not yet measured through the model view: task 1 checks it
with `EXPLAIN ANALYZE`.

Other readers that change with no extra design:

- `identityColumn` (`model.go`) reads the column for any identity attribute
  in `PromotedColumns`. `host.name` and `vcs.ref.head.revision` become
  columns, so the model's identity columns, `testCaseSelect`'s `"commit"`
  and the instance views stop parsing JSON for them.
- `fieldIdent` (`internal/query/tosql.go`) refuses a field named like a
  non-promoted identity column. Once promoted, `host.name` and
  `vcs.ref.head.revision` can be used as fields.
- `testCaseSelect` (`model.go`) reads `test.case.name`,
  `test.case.result.status`, `test.suite.name`, `exception.type` and
  `exception.message` through `loghorn.attr`. **Proposed:** read the
  columns. This makes the test views faster too.

Unchanged: `promoted` keeps its exception for `span.kind` on logs. The new
columns are filled for both sources. The focus (`Focus.Bound`,
`ModelCond`) doesn't read attributes and doesn't change. `Engine.Relation`'s
signature doesn't change.

### Schema inference and the field picker

No change. Tallies count every path in `r.Fields`, including the promoted
ones, so the picker, `loghorn.fields` and inference work as now. A model
view has a column for a promoted attribute only when it is tallied or a
fixed field (`modelColumnsOf`), as today. **Proposed:** keep it that way.
Adding 54 columns that are always present would widen every view, and
spike 5 found that view width alone costs 150–500 ms of bind time.

**Proposed:** add a `stored` boolean to `loghorn.fields`: true when the
path is a promoted column. An LLM can then tell which filters are fast.

### Help text for LLMs

`sqlHelp` (`help_topics.go`, `loghorn help query sql`) tells LLMs which
columns exist. It gains one paragraph: the standard OTel attributes
(`http.*`, `url.*`, `server.*`, `db.*`, `messaging.*`, `rpc.*`,
`exception.*`, `code.*`, `test.*`, `gen_ai.*` and the others in this list)
are stored columns, so filters and groups on them are fast. Other fields
are read from the JSON on every row. Name the column (`"http.route"`), not
`loghorn.attr(attributes, 'http.route')`: both work, but the second parses
JSON. One example uses a promoted column. `TestQueryUsageExamplesRun` runs
it.

### The 500 ms target

The goal is that a query over all time that filters or groups on promoted
columns, and on no other attribute, finishes in under 500 ms through
`serve` on the author's archives. The spikes' numbers (3–47 ms on the
columns, 31–89 ms of CLI and socket overhead) leave room. A query on a
non-promoted attribute stays as slow as today. The later work covers it.

## The attribute list

Counts are from the author's archives: 11.6M records (10.6M spans, 1.0M
logs). "—" means not seen. Names and types were checked against the
semconv registry, release v1.46.0 (the latest GitHub release on
2026-12-16). The docs pages didn't show a version. Stability is the
registry's: S stable, D development, RC release candidate.

### HTTP, URL, network (13)

| Column | Type | Stab. | Spans seen | Why |
|---|---|---|---|---|
| `http.request.method` | VARCHAR | S | 543k | filter and group HTTP spans |
| `http.response.status_code` | BIGINT | S | 538k | errors by status, group by status |
| `http.route` | VARCHAR | S | 521k | the low-cardinality endpoint name |
| `http.request.body.size` | BIGINT | D | — | large-request searches |
| `http.response.body.size` | BIGINT | D | 36k | large-response searches |
| `url.full` | VARCHAR | S | 12k | client spans' target |
| `url.path` | VARCHAR | S | 526k | server spans' path |
| `url.query` | VARCHAR | S | 10k | |
| `url.scheme` | VARCHAR | S | 526k | |
| `server.address` | VARCHAR | S | 9.6M | which service or database a span called |
| `server.port` | BIGINT | S | 9.6M | |
| `client.address` | VARCHAR | S | 198k | |
| `user_agent.original` | VARCHAR | S | 191k | |

### Database (10)

| Column | Type | Stab. | Spans seen | Why |
|---|---|---|---|---|
| `db.system.name` | VARCHAR | S | 9.8M | |
| `db.namespace` | VARCHAR | S | 9.8M | |
| `db.collection.name` | VARCHAR | S | 7.7M | |
| `db.operation.name` | VARCHAR | S | 9.8M | spike 4/5 benchmark key |
| `db.query.summary` | VARCHAR | S | 9.8M | low-cardinality query name |
| `db.query.text` | VARCHAR | S | 9.8M | `ILIKE` searches (spike 4: 1413 → 11 ms) |
| `db.response.status_code` | VARCHAR | S | 1k | a string in semconv, even for numeric codes |
| `db.response.returned_rows` | BIGINT | D | 6.4M | |
| `db.operation.batch.size` | BIGINT | S | — | |
| `db.stored_procedure.name` | VARCHAR | S | — | |

### Messaging (8)

| Column | Type | Stab. | Spans seen |
|---|---|---|---|
| `messaging.system.name` | VARCHAR | D | 227k |
| `messaging.operation.name` | VARCHAR | D | 226k |
| `messaging.operation.type` | VARCHAR | D | 227k |
| `messaging.destination.name` | VARCHAR | D | 225k |
| `messaging.destination.template` | VARCHAR | D | 243 |
| `messaging.message.id` | VARCHAR | D | 226k |
| `messaging.consumer.group.name` | VARCHAR | D | 45k |
| `messaging.batch.message_count` | BIGINT | D | 405 |

### RPC (3), not seen in this data

| Column | Type | Stab. |
|---|---|---|
| `rpc.system.name` | VARCHAR | S |
| `rpc.method` | VARCHAR | S |
| `rpc.status_code` | VARCHAR | S |

`rpc.system`, `rpc.service`, `rpc.grpc.status_code` (an int) and
`rpc.response.status_code` are deprecated in the registry. `rpc.method` is
now the fully qualified `service/method`.

### Errors and code (6)

| Column | Type | Stab. | Seen |
|---|---|---|---|
| `error.type` | VARCHAR | S | 11k spans |
| `exception.type` | VARCHAR | S | 651 spans, 293 logs |
| `exception.message` | VARCHAR | S | 315 spans |
| `code.function.name` | VARCHAR | S | 910 spans |
| `code.file.path` | VARCHAR | S | 184k logs |
| `code.line.number` | BIGINT | S | — |

### Logs, users, tests (6)

| Column | Type | Stab. | Seen |
|---|---|---|---|
| `event.name` | VARCHAR | see note | 186k logs |
| `user.id` | VARCHAR | D | 63 spans |
| `test.case.name` | VARCHAR | D | 10.3M spans, 976k logs |
| `test.case.result.status` | VARCHAR | D | 184k logs |
| `test.suite.name` | VARCHAR | D | 184k logs |
| `test.suite.run.status` | VARCHAR | D | 119 logs |

`event.name` is deprecated as an attribute: the name now goes in the
LogRecord's own `EventName` field. loghorn's OTLP receiver writes that field
to `event.name` (`otlp.EventName`, `internal/otlp/mapping.go`), so the key
is in every event log either way, and the column keeps it.

`user.id` is the registry's name. The data has almost only `enduser.id`
(370k spans), which is deprecated and "moved to the Client-Side semantic
conventions", with no named replacement. Without a name mapping this column
stays nearly empty here (see "Legacy names").

### GenAI (6), not seen in this data

| Column | Type |
|---|---|
| `gen_ai.operation.name` | VARCHAR |
| `gen_ai.provider.name` | VARCHAR |
| `gen_ai.request.model` | VARCHAR |
| `gen_ai.response.model` | VARCHAR |
| `gen_ai.usage.input_tokens` | BIGINT |
| `gen_ai.usage.output_tokens` | BIGINT |

The main registry marks every `gen_ai.*` key deprecated because the group
moved to the separate GenAI semantic-conventions repository, where these
names are current. `gen_ai.system` was replaced by `gen_ai.provider.name`.
The GenAI registry's YAML could not be fetched (404), so stability there is
unchecked.

### Resource (2), resource value first

| Column | Type | Stab. | Seen |
|---|---|---|---|
| `host.name` | VARCHAR | D | every record |
| `vcs.ref.head.revision` | VARCHAR | RC | every record |

Both are identity columns of the model already (`record.IdentityColumns`),
read from JSON today (`attrIdentitySQL`).

**Total: 54 new columns, 63 promoted columns with today's 9.**

### Left out on purpose

- `exception.stacktrace`: large, and nobody filters on it by equality. It
  stays in the JSON.
- `http.request.header.*`, `http.response.header.*`: the names are
  open-ended (526k rows carry one request-id header). A fixed list can't
  hold them.
- `code.column.number`: rarely sent and rarely filtered.
- Older names (`enduser.id`, `http.method`, `db.statement`, `db.system`,
  `messaging.system`, `net.peer.name`, …): not mapped in step one (**User**).
- Vendor shapes such as a cloud logging format's `httpRequest.*` keys
  (525k logs): later work.
- `cloud.provider`: read by `envSQL`, but `_env` is already a stored column.
- App-specific keys: never in a fixed list.

## Pros and cons

Pros:

- Filters and groups on the attributes queries use most go from seconds to
  tens of milliseconds, in the hot table and in archives.
- Parquet row-group statistics on the columns let a filter skip archive row
  groups.
- One layout for every file: no per-file column sets, no `union_by_name`
  drift, and nothing new for `archiveSelects`, merges or the cap.
- LLM queries keep working. `attributes->>'k'` and `loghorn.attr` still
  read the JSON, and the named columns are the fast path.
- No new engine, no driver change, no new dialect.
- It follows the path of earlier versions: `_ts` (version 3), the vcs
  columns and `_env` (version 4), `_test` (version 5).

Cons:

- Storage grows: each value is stored twice. `db.query.text` is in 9.8M
  spans and often long. Spike 5 measured +1% for six columns. The full
  list's cost is unmeasured (task 1).
- Writes do more work: 54 more values per row in `row()` and the appender,
  and wider row groups in `exportParquet`.
- A wrong-type value shows as missing in the model column, not as "bad".
  The `xi` flag can't see a value the column dropped. The JSON still has it.
- Column names are fixed in the schema. A semconv rename (many of these are
  still "development") needs a new schema version and a rewrite of every
  archive. The JSON copy means no data is lost in the meantime.
- Every promoted column must agree with its JSON. That means one rule in
  Go and one in SQL, a parity test, and a bigger `checkStored`.
- The one-time migration rewrites every archive.

## Implementation trade-offs

### Hot table and archives, or archives only

- (a) Archives only. The hot table stays narrow, and its writes don't
  change. But every reader needs two forms, one per arm of the union, and a
  filter on the column can't push through the union as one expression.
- (b) Both. One layout, one `relation`, one validation.

**Chosen: (b) (User).** The hot table holds about one day, so the extra
write cost is bounded.

### Keep or strip the JSON copy

- (a) Keep the attribute in `attributes`. Readers of the JSON are
  unchanged: `_raw`-based `Rebuild`, `loghorn.attr`, the help's path survey,
  `json_keys`-based test marks (`testKeysSQL`), tallies. A wrong-type value
  survives.
- (b) Strip it. Saves space, but every reader of `attributes` must merge
  the columns back in. The split experiment measured that rebuild at
  930 ms per 1.1M rows. A wrong-type value needs a home.

**Chosen: (a) (User).** Stripping is later work.

### Wrong-type values

- (a) Reject the record. That loses data over one attribute.
- (b) Store the value as text in a VARCHAR column for every attribute. That
  loses typed group-bys and range filters on ints.
- (c) Typed columns, NULL when the value doesn't convert, the original in
  the JSON.

**Chosen: (c) (User),** with the exact rule in "Values" (**Proposed**).

### Resource first

- (a) Resource first for every promoted key, as `PromotedOf`'s `str` does
  for today's resource keys.
- (b) Resource first only for resource attributes (`host.name`,
  `vcs.ref.head.revision`). The other columns read the record's own key.

**Chosen: (b) (Proposed).** (b) is what the background's "resource
attributes take the resource value first" means. It also keeps each model
column's value identical to what the JSON path shows today.

### Legacy names

- (a) Map at ingest: write `http.method`'s value to the
  `http.request.method` column.
- (b) Coalesce in the views.
- (c) Don't map in step one.

**Chosen: (c) (User).** The cost: `user.id` is nearly empty in this data
(63 spans), while `enduser.id` has 370k. Mapping is later work.

### List size

- (a) Without RPC and GenAI: 45 columns, 41 of them seen in the author's data.
- (b) Also RPC (3) and GenAI (6): 54 columns.

**Chosen: (b) (Proposed).** An all-NULL Parquet column costs a few bytes
per row group. Adding a column later costs a new schema version and a
rewrite of every archive. Apps that call LLM APIs or gRPC services are a
likely source of records. The model view only shows a column once it is
tallied, so empty columns cost no view width.

### Storage growth

- `db.query.text` duplicated is the largest cost. Options: leave it out of
  the list (its `ILIKE` search is one of spike 4's largest wins, 1413 →
  11 ms), or keep it and strip the JSON copy later.

**Chosen: keep it (Proposed).** Task 1 measures the growth on the author's
archives. If the archives grow by more than about 25%, revisit before
task 2.

## Alternatives considered

### Split every attribute into per-file columns

Every attribute becomes a column of its day's archive, with a type chosen
from what was seen. The split experiment shows it is the fastest layout for
any attribute (2–3 ms against 137–392 ms) and the smallest file (2.95 MB
against 3.85 MB). Not chosen for step one:

- Each file has its own columns, so `relation` and `modelSelect` must read
  a column where a file has one and JSON where it doesn't.
- Writing costs 15× more (7.8 s extraction plus 2.4 s, against 0.65 s), and
  one extraction per path runs out of memory.
- `compareRows` must compare the split columns, not one hash.
- The footer grows 9× (35 KB to 326 KB).

It builds on step one, so it stays open as later work.

### `attributes` as DuckDB VARIANT

Spike 5 (branch `duckdb-variant-spike`): typed-column queries through
`serve` dropped from 2–15 s to 0.06–1.9 s. But:

- The win needs a specific SQL shape: any subquery or view boundary decodes
  whole VARIANTs.
- Keys in under about 1% of rows aren't shredded (1–5.7 s per 10M rows).
- Writes are 3× slower.
- Parquet VARIANT can't be read selectively in DuckDB 2.0.1 (8 s per
  query), so no archive format works.
- duckdb-go can't append or scan VARIANT.
- `->>`, `json_keys` and the help's path survey fail.

Verdict there: promote typed columns. Revisit VARIANT when
duckdb/duckdb#28272 and duckdb/duckdb-go#71 land.

### Embedded ClickHouse (chDB)

Spike 4 (branch `chdb-spike`): fast (17–80 ms) and simpler storage
(MergeTree replaces the hot table, archives and journal). But there is no
Windows build, the library is 358 MB, it allows one storage path per
process, memory is unbounded unless configured, and LLMs would need a
second SQL dialect. The same spike showed that typed columns in DuckDB are
as fast or faster (3–30 ms).

### Status quo

Queries on attributes stay at 2–15 s through `serve`, well past the 500 ms
target. A faster JSON parse can't fix that: the cost is a parse of every row
in range.

## Later work

Not proposed here. Each needs its own design.

1. **Split the other attributes into per-file columns.** Everything not in
   `PromotedColumns`, typed from what each file holds, with a cap per file
   and a leftover JSON column for paths over the cap, of mixed type, or with
   open-ended names. Extract with one list call per row, archive through
   `exportParquet`, and validate the columns.
2. **Field discovery from the footer.** With split columns,
   `parquet_metadata` gives each field's row count without reading rows (7
   against 213 ms). It could check or replace the tallies for archived days.
   Limits: the footer covers a whole file, not one app or source, and it
   can't show mixed JSON types as `kinds` does.
3. **Stop storing promoted attributes twice.** Saves the `db.query.text`
   copy. Every reader of `attributes` must merge the columns back in, and a
   wrong-type value needs somewhere to go.
4. **Map older semconv names.** `enduser.id` → `user.id`, `http.method` →
   `http.request.method`, `db.statement` → `db.query.text`,
   `net.peer.name` → `server.address`, `messaging.system` →
   `messaging.system.name`. Choose between mapping at ingest and coalescing
   in the views.
5. **Sort archives by kind within a day.** It saved space on the 1.1M-row
   copy (68 → 51 MB) but not on the real day (2.95 → 3.11 MB). It conflicts
   with the `(_time, _id)` order that time pruning and `timeBound` rely on.
   Low priority.
6. **Vendor log shapes.** Map keys such as a cloud logging format's
   `httpRequest.requestMethod`, `.status` and `.requestUrl` onto the HTTP
   columns, so logs and spans filter the same way.
7. **The wide model view.** Spike 5 found that binding the 885 KB view of
   515 tallied fields costs 150–500 ms per query, whatever the query reads.
8. **Stored columns the model reads from JSON.** `relation` reads a field
   from its column only when the field is in `PromotedColumns`. So the
   model's `trace_id`, `span_id`, `parent_span_id`, `severity` and
   `duration_ms` are parsed from `attributes`, though the records table
   stores them. The stored values are normalized (`record.TraceRef`,
   `NormalizeSpanID`) and spans' `message` column holds the span's name, so
   this is not a drop-in switch. It is worth its own look: the "one trace"
   query took 11–15 s through `serve` in spike 5.

## Open questions

1. **RPC status code name.** The registry on `main` names `rpc.status_code`
   (string, stable) and lists `rpc.response.status_code` as deprecated and
   renamed to it. This was read from `model/rpc/registry.yaml` and
   `model/rpc/deprecated/registry-deprecated.yaml` on `main`, not from the
   v1.46.0 tag. Confirm before task 2.
2. **GenAI names.** The GenAI registry YAML could not be fetched (404).
   The names here are the ones the main registry lists as moved. Confirm
   them in the GenAI repository.
3. **`event.name`.** It is deprecated as an attribute, but loghorn fills it
   from the LogRecord's `EventName`. Keep it under this name, or rename the
   column to show it holds the LogRecord field?
4. **`user.id` without mapping.** Keep a column that this data leaves
   nearly empty until names are mapped, or bring `enduser.id` → `user.id`
   into step one?
5. **The wrong-type rule.** The table in "Values" is stricter than DuckDB's
   `TRY_CAST` for BIGINT (no float rounding) and keeps a number's text for
   VARCHAR. Confirm.
6. **Does DuckDB drop the unused JSON extraction?** The design assumes a
   query that names only promoted columns doesn't evaluate the inner
   `json_extract(attributes, [...])`. Task 1 checks it. If it doesn't,
   `relation` must leave the extraction out of a query that needs no JSON
   field.
7. **`loghorn.fields.stored`.** A new column, or a note in the help only?

## Implementation outline

A rough order. The plan (`writing-plans`) sizes the tasks.

1. **Measure first.** On a copy of the author's archives, build version 6
   files with the DuckDB CLI (one list extraction per row). Measure file
   growth, export time and memory, and the queries from spikes 4 and 5
   through a scratch `serve` with a hand-edited model view that reads the
   columns directly. Check with `EXPLAIN ANALYZE` that the JSON extraction is
   dropped and that a filter on a column reaches the Parquet scan. Stop and
   revisit if growth is over about 25% or the queries miss 500 ms.
2. **The list and the rule.** `record.StandardColumns` (names, types,
   resource flag), `PromotedColumns`, `PromotedOf`'s `Attrs`, and the
   typed-value rule in Go and in SQL, with a parity test over edge values
   (empty, wrong type, int64 limits, number text, resource and record
   both set).
3. **Write path and migration.** `columns`, `row()`, schema version 6 as a
   column step with frozen lists, `alterFile`'s range UPDATE with one list
   extraction, `exportParquet`'s width, `checkStored` and `compareRows`.
   Tests: migration from version 5 for an archive and for the hot file, the
   256 MB low-memory migration tests, and a resumed migration.
4. **Read path.** `relation` reads matching-type columns directly;
   `testCaseSelect` reads the columns; `identityColumn` and `fieldIdent`
   follow `PromotedColumns`. Tests: model values unchanged on a fixture that
   covers every column, wrong-type values, a user-set type that differs, and
   a pushdown test that a promoted-column filter reaches the Parquet scan as
   a bare column.
5. **Help and fields.** `sqlHelp`, `loghorn.fields`, README if the help
   copy changes. `TestQueryUsageExamplesRun`.
6. **Verify on real data.** Migrate a copy of the author's store and rerun
   task 1's queries through `serve`. Compare row results with version 5.
