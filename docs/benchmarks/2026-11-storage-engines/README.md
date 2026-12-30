# Storage engine benchmarks, November 2026

Raw output of the three spikes that led loghorn to DuckDB with a daily Parquet
archive. They are a historical record: loghorn's schema and queries have
changed since. The summary, the data sets and the conclusions are under
"Investigations" in the
[architecture working notes](../../superpowers/specs/2026-11-19-architecture-working-notes.md).

All runs were on an 18-core Apple M5 Pro with 48 GB, in normal use at the time.
The benchmark code was never merged; the commits below are on local spike
branches and may no longer exist. Local paths and the user name in the output
were replaced with `<scratch>` and `<user>`; no number was changed.

## 1-synthetic (spike 1, commit b9d73a8)

Go benchmarks over 50,000 and 500,000 generated HTTP-style records.

| File | Holds |
|---|---|
| `bench_ui.txt` | the browser's queries (samples, table, graph) |
| `bench_inv.txt` | the investigation queries (join, before/after, distinct, window, JSON, REGEXP) |
| `gauge_1x.txt` | a first pass at one iteration each, with the check that the engines agree |

Engines: `native` (`query.Run`), `gms` (go-mysql-server reading records in
place), `gmsmem` (go-mysql-server's own tables), `sqlite`, and `sqliteidx`
(SQLite with indexes).

## 2-real-logs (spike 2, commit 53acc4c)

Two runs of 772,654 real log records each, about 1.1 GB. A file is named
`<engine>-<batch>`: rows per insert batch, where `0` is a bulk load.
`duckdb-threads1.txt` is DuckDB on one thread, `clickhouse-async-1000.txt` uses
async inserts, and `size.txt` is the binary size with each engine linked in.

| Query | What it does |
|---|---|
| Q1, Q1b | newest 100 matching records, on a small and on the largest stream |
| Q2 | table: count, average and p95 by two fields, top 10 |
| Q3 | graph: count and average per second for the top 10 groups |
| Q4 | join of failed requests to their database queries |
| Q5 | run A against run B, per endpoint |
| Q6 | distinct request IDs per stream |
| Q7 | errors per second with a moving average |
| Q8 | text search over the raw records of every stream |

## 3-multiday (spike 3, commit 93129e9)

One run replayed as 7 days, 5.4M records. Q1 to Q8 are as above, except that
Q5p compares today with yesterday. Q0 matches no rows, to show planning
overhead, and Q9 counts records by stream by day.

| File | Holds |
|---|---|
| `build.txt` | load, export and merge times, and disk use |
| `query.txt` | every query in every layout, and the check that they agree |
| `query-threads4.txt` | layouts A, B and Bday on 4 threads |
| `explain.txt` | `EXPLAIN ANALYZE` of Q2 |
| `drift-folders-concur.txt` | columns that change between days, 6 to 365 day folders, and reading while another process writes |

| Layout | Meaning |
|---|---|
| A | all 7 days in one DuckDB file |
| H | today's DuckDB file alone, queried directly |
| B | today in DuckDB, 6 days in Parquet, joined by views |
| Bday | B with a `day` predicate added |
| Bnu | B without `union_by_name` |
| C | Parquet only |
| …16k | Parquet row groups of 16,384 rows |
| …+mc | with DuckDB's Parquet footer cache on |
