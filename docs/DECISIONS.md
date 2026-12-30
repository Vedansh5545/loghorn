# Decisions

Technical decisions for the DuckDB storage work, newest last. Earlier
architecture decisions live in
`docs/superpowers/specs/2026-11-19-architecture-working-notes.md` (cited
below as "notes #N") and are not repeated here.

**Rules for this file:** never edit an entry's decision after it is
accepted. To change one, add a new entry and mark the old one
`Superseded by D-NNN`.

**Status values:** Proposed · Accepted (provisional, until the design doc
is approved) · Accepted · Superseded · Rejected.

**Decided by:** *user*, the person directing this work; *author*, the
loghorn maintainer, via the notes; *Claude*, a proposal the user accepted
or has not yet answered.

---

## D-001 Store logs and traces in DuckDB, in two files (superseded by D-030)

- **Date:** 2026-11-19, confirmed 2026-11-23 · **Status:** Superseded by D-030 (one file, `loghorn.duckdb`, for both signals; DuckDB stays the engine); accepted by D-011 before that · **Decided by:** user
- **Decision:** Replace the web view's in-memory record list with DuckDB:
  one file for logs, one for traces. Metrics stay discarded.
- **Why:** Faster filters and queries in the web view. The author already
  chose DuckDB as the only engine (notes #5, spikes 2 and 3).
- **Alternatives:** Keep the in-memory store (slow, about 3 GB RAM per run,
  spike 2); one DuckDB file for both signals; SQLite or ClickHouse
  (rejected by the author's spikes).
- **Consequences:** cgo builds. DuckDB lets one process write a file, so
  one loghorn process owns both files.

## D-002 Layout B: a schema per service, a table per stream, typed columns (superseded by D-025, D-030)

- **Date:** 2026-11-23 · **Status:** Superseded by D-025 (fixed columns, other fields in JSON), then D-030 (one `records` table); accepted by D-011 before that · **Decided by:** user (picked from A/B/C)
- **Decision:** Inside each file, a schema per service key and a table per
  stream, with one typed column per field, named by its dotted path.
- **Why:** It matches notes #16 ("database = service") and is the layout
  spike 2 measured at 1–17 ms on about 1 GB.
- **Alternatives:** A: one table per signal, attributes in one JSON column
  (fixed shape, but JSON parsing on every filter; speed not measured).
  C: A plus promoted typed columns (most moving parts).
- **Consequences:** Tables and columns are created as data arrives.
  Cross-stream reads need generated views (D-004). Type changes need rules
  (D-005).

## D-003 Span tables by span type; the span name is a column (superseded by D-025)

- **Date:** 2026-11-23 · **Status:** Superseded by D-025 (no table per span type; the displayed kind is `_stream`, a span's name is `message`); accepted by D-011 before that · **Decided by:** Claude
- **Decision:** In the traces file, one table per span type (`db`,
  `http.server`, …, and catch-all `span`). The displayed kind (the span
  name, for unclassified spans) is a `stream` column.
- **Why:** Unclassified spans are listed under their own name today
  (`internal/record/span.go`), so one table per name could mean thousands of
  tables.
- **Alternatives:** A table per displayed kind; one spans table (the
  2026-11-19 proposal, see D-009).
- **Consequences:** The web view's kind list reads the `stream` column.

## D-004 The shared format is a set of generated views (superseded by D-025)

- **Date:** 2026-11-23 · **Status:** Superseded by D-025 (`all_records` is a plain `UNION ALL` of the table and the archives; no view per stream). D-031 later adds views per stream over `records`, for SQL. Accepted by D-011 before that · **Decided by:** Claude
- **Decision:** loghorn generates `all_records` (the columns every
  `record.Record` has) and one view per stream over both files. The web
  view reads only views.
- **Why:** `record.Record` is already the shared format every view uses
  (`internal/record/record.go`). Views keep that shape, so web code changes
  stay small.
- **Alternatives:** A third DuckDB file holding a merged copy (duplicates
  the data); merging in Go after separate queries.
- **Consequences:** Views must be rebuilt when a table or column appears.

## D-005 Schema evolution and bad values (superseded by D-025)

- **Date:** 2026-11-23 · **Status:** Superseded by D-025 (no columns added or widened; fields are converted from JSON at query time). Its rule that a bad value is NULL and stays visible in `_raw` still holds. Accepted by D-011 before that · **Decided by:** author (notes #19, #21)
- **Decision:** A new field adds a column. A changed type widens the column
  (integer → decimal → text). A value that doesn't fit is empty (NULL) in
  that column and stays visible in `_raw`.
- **Why:** Logs are never dropped or hidden.
- **Consequences:** Every table keeps `_raw`. Long text columns are
  compressed with zstd (spike 2).

## D-006 Per-repo, per-day files in `.loghorn/` (superseded by D-030)

- **Date:** 2026-11-23 · **Status:** Superseded by D-030, by way of D-026: one file, `loghorn.duckdb`, in serve's data folder, written only by `loghorn serve`; closed days go to Parquet (D-028). Accepted by D-011 before that · **Decided by:** Claude
- **Decision:** `.loghorn/logs-YYYY-MM-DD.duckdb` and
  `.loghorn/traces-YYYY-MM-DD.duckdb`, written by the run that holds
  `loghorn.lock`, rotated at midnight, kept 3 days like the text files.
- **Why:** It fits today's code and lock. DuckDB files don't shrink after
  DELETE, so expiry drops whole days. The author also chose a file per day
  (notes #39).
- **Alternatives:** A central store owned by a new `loghorn serve` (notes
  #4, #20): the long-term direction, but a separate project.
- **Consequences:** `serve` can take the same layout over later. Queries
  spanning days read several files.

## D-007 Text files stay the source of truth; no ingestion changes (superseded by D-036)

- **Date:** 2026-11-23 · **Status:** Superseded by D-036 (serve writes no text logs); was Accepted (provisional) · **Decided by:** Claude
- **Decision:** `loghorn.log` and `loghorn.traces.jsonl` keep being
  written. Records enter DuckDB where they enter the in-memory store today
  (`store.Add`), not in the OTLP receiver. DuckDB can be rebuilt from the
  text files.
- **Why:** Someone else is working on ingestion (anti-goal in
  `docs/superpowers/specs/2026-11-20-span-streams-design.md`). It also gives
  a safe fallback.
- **Consequences:** Disk holds both forms for now (notes open question 6).

## D-008 Batched background writes

- **Date:** 2026-11-23 · **Status:** Accepted (provisional) · **Decided by:** Claude
- **Decision:** Rows are appended in batches in the background, never one
  per request.
- **Why:** Spike 2 saw DuckDB flushes stall for up to 0.5 s.
- **Consequences:** Newly arrived records appear in queries after a short
  delay. The exact batch size and delay are left to the design.

## D-009 Single spans table (2026-11-19 proposal)

- **Date:** 2026-11-19 · **Status:** Superseded by D-002 and D-003 · **Decided by:** Claude
- **Decision:** One `spans` table per service, shared columns with logs,
  an `all_records` view.
- **Why superseded:** The web view now sorts spans into streams by span
  type (commits `808cd5b`, `1dd0d54`), so spans follow the per-stream
  layout.
- **Note:** The proposal was a demo SQL file shared in chat and was never
  added to the repo.

## D-010 One design covers storage and moving the web view's queries to SQL

- **Date:** 2026-11-23 · **Status:** Accepted (provisional) · **Decided by:** user (resolves O-1)
- **Decision:** A single design and plan covers writing to DuckDB (D-001
  to D-008) and running the web view's queries as SQL against the views
  (D-004).
- **Why:** The speed gain arrives in one step.
- **Alternatives:** Split into two designs, storage first (Claude's
  recommendation): each half testable sooner, but no speed gain until the
  second.
- **Consequences:** A larger design and plan. Nothing can be checked end
  to end until both halves are built.

## D-011 Design approved, with its known differences accepted

- **Date:** 2026-11-23 · **Status:** Accepted · **Decided by:** user approved Claude's calls; Claude chose the known-differences option under the user's "take aggressive decisions"
- **Decision:** `docs/superpowers/specs/2026-11-23-duckdb-storage-design.md`
  is approved, including its "Claude's calls" list. The four "Known
  differences" from today's answers are accepted. No text copy of each
  field is stored.
- **Why:** The differences are rare (type overrides needing original
  text; present-but-null fields in per-interval default columns), already
  happen today (rebuilt days), or are invisible (last digit of sums). A text
  copy would roughly double storage and slow writes.
- **Alternatives:** Store a text copy of every field (exact parity).
- **Consequences:** D-001 to D-008 and D-010 move from provisional to
  accepted, as refined by the design doc. In particular, D-003's displayed
  kind lives in a `_stream` column, not `stream`.

## D-012 Native execution, one final review

- **Date:** 2026-11-23 · **Status:** Accepted · **Decided by:** user ("complete the whole thing by your own")
- **Decision:** Claude implements every plan task in this session, tests
  first, then one fresh reviewer checks the whole branch.
- **Alternatives:** A fresh agent per task, plus a reviewer per task (more
  thorough, slower).

## D-013 Local build setup for this session (not committed)

- **Date:** 2026-11-23 · **Status:** Accepted · **Decided by:** Claude
- **Decision:** The cloud session can't reach the Go module proxy, Go
  downloads, or GitHub releases. So it builds Go 1.26.1 from its GitHub
  source, points Go at module copies cloned from GitHub mirrors through a
  `go.work` outside the repo, and links DuckDB 2.0.1's shared library
  (from npm `@duckdb/node-bindings-linux-x64@2.0.1-r.1`) with the driver's
  `duckdb_use_lib` build tag.
- **Consequences:** The committed `go.mod` requires the DuckDB driver, but
  `go.sum` can't be completed here. **Before merging, run `go mod tidy` on a
  normal machine** and run the tests without the build tag.

## D-014 Durations stored as DOUBLE seconds (superseded by D-025)

- **Date:** 2026-11-23 · **Status:** Superseded by D-025 (durations are converted from JSON at query time); accepted before that · **Decided by:** Claude (refines the design's duration row)
- **Decision:** A duration column is `DOUBLE` holding
  `schema.Convert(v, duration).Num`, in seconds.
- **Why:** The design kept durations as text because "the saved unit can
  change". Reading `schema.Convert` showed the unit is display-only for
  durations: a number is taken as is and a string is parsed by
  `ParseDuration`, whatever the unit. So the converted number never changes,
  and filters and percentiles avoid parsing text on every query.
- **Alternatives:** VARCHAR as received, parsed at query time (slower, same
  answers).
- **Consequences:** The text as received stays in `_raw`.

## D-015 Requests wait briefly for queued writes

- **Date:** 2026-11-23 · **Status:** Accepted · **Decided by:** Claude
- **Decision:** A read request waits up to 250 ms for records added before
  it to be committed, then answers with what is committed.
- **Why:** Today a record is visible the moment it is added. Without the
  wait, a page refresh or a test could miss records still in the queue.
  Writers never wait on readers, so the child and the receiver are not
  slowed.
- **Alternatives:** Answer from committed data only (stale by one batch).

## D-016 `query.Run` and `schema.Infer` stay as the test oracle (superseded by D-033)

- **Date:** 2026-11-23 · **Status:** Superseded by D-033 (both removed; behaviour tests state expected answers); accepted before that · **Decided by:** Claude (defers part of the design's "delete after parity")
- **Decision:** The web no longer calls `query.Run` or `schema.Infer`, but
  both stay in the code, used by the parity tests.
- **Why:** The parity tests are the proof that SQL answers match. Deleting
  the oracle would leave future SQL changes unchecked. Deleting it is a
  one-commit follow-up once the author agrees.

## D-017 Trace columns shared; JSON stored as text (superseded by D-025)

- **Date:** 2026-11-23 · **Status:** Superseded by D-025 (columns `trace_id`, `span_id`, `parent_span_id`; a span's name is `message`; `attributes` is DuckDB `JSON`); accepted before that · **Decided by:** Claude (refines `all_records`)
- **Decision:** Every table gets shared columns `_trace_id`, `_span_id`,
  `_parent_span_id` (normalized with `record.TraceRef` and
  `NormalizeSpanID`) and `_name` (a span's name). `all_records` carries them
  instead of raw `trace_id`/`span_id`/`parent_span_id`/`severity`/`message`.
  JSON fields are `VARCHAR`, not DuckDB `JSON`.
- **Why:** Logs carry trace references under `trace`/`spanId` too, and
  `trace.Build` matches normalized ids. Shared normalized columns make
  trace and aggregate lookups one indexed-style WHERE. `VARCHAR` keeps the
  JSON text exactly as today's cells show it.

## D-018 Days in doubt are rebuilt at startup, synchronously (superseded by D-027)

- **Date:** 2026-11-23 · **Status:** Superseded by D-027 (the file is filled from text once, not rebuilt per day); accepted before that, and narrowed by D-024 (runs without `-web`) · **Decided by:** Claude (simplifies the design's background rebuild)
- **Decision:** At startup the lock holder rebuilds each retained day whose
  pair is missing or in doubt, before records flow, into a temporary file
  then renamed. Other processes load such days from text into memory.
  "In doubt" = not closed cleanly, marked dirty, or the day's text files
  have a different total size from the one recorded at the last clean
  close.
- **Why:** One code path, no switching a day from memory to file
  mid-session. The cost is paid once per day in doubt and is no more than
  today's preload, which every `-web` run pays. Sizes are a sturdier
  fingerprint than modification times.
- **Consequences:** A first run after upgrading pauses while it builds up to
  four days; loghorn prints a line while it does.

## D-019 Where the code lives

- **Date:** 2026-11-23 · **Status:** Accepted · **Decided by:** Claude (builder's choice in the design)
- **Decision:** New package `internal/duckstore` owns DuckDB. `internal/store`
  stays the façade its callers use. SQL execution lives in
  `internal/query/sqlrun.go`, next to the helpers whose answers it must
  match.

## D-020 Untimed leading records appear at end of input

- **Date:** 2026-11-23 · **Status:** Superseded by D-023 · **Decided by:** Claude
- **Decision:** A record with no time and no earlier record waits until a
  timed record arrives (and takes its time, as today) or the input ends.
- **Why:** A stored `_time` never changes after it is written. Today such
  records show with no time until backfilled; live runs never have them.

## D-021 A per-day record index backs `all_records` (superseded by D-025, D-030)

- **Date:** 2026-11-23 · **Status:** Superseded by D-025 and D-030 (one `records` table, no tables per stream or day to index); accepted before that · **Decided by:** Claude (found while building)
- **Decision:** Each day database keeps `_loghorn._records`: every record's
  shared columns (not `_bad` or `_raw`) and its table's position.
  `all_records` reads these indexes, not every stream table. Lookups that
  need the line (`/api/record`, traces) find the table there, then read
  `_raw` from it.
- **Why:** DuckDB pays about 0.3 ms per table in a `UNION ALL`, measured
  here (50 tables 14 ms, 400 tables 120 ms). With a table per stream,
  service and day, a union over every table would miss the ~50 ms target
  for kinds, streams and traces.
- **Consequences:** A second, narrow append per record. "All kinds" queries
  still read every stream table of the source, so they slow down as tables
  multiply.

## D-022 Queries read day tables directly (superseded by D-025, D-030)

- **Date:** 2026-11-23 · **Status:** Superseded by D-025 and D-030 (queries read `records` and the Parquet archives); accepted before that · **Decided by:** Claude (found while building)
- **Decision:** The relation a query reads is built from the same model as
  the views, but selects from each day table directly, converting each
  column straight to the effective type. The views stay for people and
  tools reading the databases.
- **Why:** Binding a wide view cost more than the query itself in tests,
  and converting once (table type → effective type) is closer to
  `schema.Convert` than converting twice through the view's widest type.

## D-023 Untimed leading records are written at once and backfilled (supersedes D-020)

- **Date:** 2026-11-23 · **Status:** Accepted · **Decided by:** Claude
- **Decision:** A record with no time and no earlier record is written
  right away with no time. When the first timed record arrives, the writer
  sets those records' `_time` to its time, in queue order.
- **Why:** D-020 hid such records until a timed one arrived. Tests showed
  what that costs: a replay of untimed lines showed nothing in the web
  view. This keeps today's behaviour exactly; the update touches only the
  leading records of a session.
- **Supersedes:** D-020.

## D-024 A writer without `-web` defers rebuilds (narrows D-018) (superseded by D-027, D-030)

- **Date:** 2026-11-24 · **Status:** Superseded by D-027 and D-030 (no `-web` flag; `loghorn serve` always imports); accepted before that · **Decided by:** Claude (review minor 10; correct if wrong)
- **Decision:** A lock holder running without `-web` rebuilds no day at
  startup. It still writes today's records to today's pair, and marks
  today dirty, so the next writer with `-web` rebuilds it from text.
  Earlier days in doubt are left for that writer too. With `-web`, D-018
  is unchanged. The `-web` port is bound before the store opens, so a busy
  port fails before any rebuild.
- **Why:** Nothing reads the day files in a run without `-web`, yet D-018
  made every such run wait for rebuilds (about 44 s for 600k lines)
  before the child started. The text files stay the source of truth
  (D-007), so deferring loses nothing. This is simpler than the design's
  background rebuild: a day still never switches from memory to file
  mid-session.
- **Consequences:** The first `-web` run after plain runs on a day in doubt
  pays the rebuild. A run without `-web` writes today to a pair that is
  rebuilt later anyway.

## D-025 v2: one fixed table per signal, every field in JSON (superseded by D-030)

- **Date:** 2026-11-24 · **Status:** Superseded in part by D-030: its two tables became one, `records`; its columns, JSON attributes and conversion at query time were adopted with D-030. Was Proposed (v2) · **Decided by:** user (v2 spec); details Claude
- **Decision:** `logs` and `spans` tables with fixed columns: `_id`,
  `_time`, `_time_inherited`, `_source`, `_service`, `_stream`,
  `trace_id`, `span_id`, `parent_span_id`, `severity`, `message`,
  `duration_ms`, `attributes` (JSON) and `_raw`. `attributes` holds every
  normalized field, including the ones copied to columns. A field is read
  from JSON and converted at query time, per record, by the kind of JSON
  value it is, as `schema.Convert` converts it. Tallies per day, service,
  stream and path feed `schema.FromTallies`. `all_records` is a plain
  `UNION ALL` of the tables and archives.
- **Why:** The v2 spec asks for no tables per stream, no columns added at
  run time and no type-widening rewrites. Converting at query time makes a
  new field or a changed type setting work with no table change, and keeps
  every value as received, so D-011's first known difference (overrides
  needing the original text) mostly goes away.
- **Would supersede:** D-002, D-003, D-004, D-014 (durations are converted
  at query time), D-017 (columns are `trace_id`, `span_id`,
  `parent_span_id`; a span's name is `message`; JSON is DuckDB `JSON`),
  D-021, D-022.
- **Consequences:** Each query parses `attributes` once per record
  (`json_extract` with every path at once). Known differences, tested by
  `TestRelationConvertsLikeConvert`: a number read as text gives DuckDB's
  canonical spelling (`1.50` reads `1.5`, `1e3` reads `1000.0`), an
  array read as text keeps `<`, `>` and `&` where Go escapes them, and a
  string that isn't valid UTF-8 reads with U+FFFD in place of the bad
  bytes (`_raw` keeps them). All 8055 parity queries match.

## D-026 v2: `logs.duckdb` and `traces.duckdb`, owned by the lock holder (superseded by D-030)

- **Date:** 2026-11-24 · **Status:** Superseded by D-030. Was Proposed (v2) · **Decided by:** user (v2 spec); details Claude
- **Decision:** Two files, in `.loghorn/` by default or in `-db-dir`. The
  process holding `loghorn.lock` owns them. A live run without the lock
  reads the retained days' text into memory. A historical run copies the
  files' and archives' rows into memory and holds nothing open, so it
  never keeps the owner out and outlives archives the owner later
  replaces or deletes; the owner's open retries for two seconds meanwhile.
  It reads the text instead when the files aren't marked imported. `_id`
  keeps the `day<<32 | seq` encoding, so a record's archive day needs no
  column.
- **Why:** The v2 spec's single owning process. DuckDB locks a file per
  process, so a reader that kept the files open would lock a later writer
  out of DuckDB for a whole run.
- **Would supersede:** D-006. The default stays in `.loghorn/` until the
  user-local location is decided (spec open question).

## D-027 v2: the files hold the records after a one-time import (adopted under D-030; superseded by D-036)

- **Date:** 2026-11-24, mark updated 2026-11-27 · **Status:** Superseded by D-036 (no text to import; the mark is retired by a one-time upgrade). Was Accepted: adopted with D-030 on this branch (2026-11-25), for Jim's review. Was Proposed (v2) · **Decided by:** Claude
- **Decision:** When `loghorn serve` opens files that lack the `imported`
  mark, it clears them (and the archive), imports the retained days'
  text, and marks them. After that the files are read, never rebuilt.
  Text files are still written and kept (D-007). The mark is a file
  beside the database, `loghorn.duckdb.imported`: serve removes it when it
  opens the files and writes it again only at a clean Close of files that
  hold every record.
- **Why:** The v2 spec wants startup to reuse persisted records rather
  than reparse text. Clearing before an import is safe because, until the
  mark is set, everything in the files came from text that still has it.
  A mark cleared at open and set only at a clean close means anything
  short of that (a crash, a failed write, a session kept in memory) makes
  the next start import the text again.
- **Supersedes:** D-018, D-024 (adapted).
- **Consequences / known gaps:** The mark is written only when every text
  file was read and no record was skipped (a full queue) or failed to
  write; skipped records are also warned about at Close. Records DuckDB
  refuses for their own data are skipped with a warning and don't stop the
  mark: importing the same text again can't store them either. A start
  after a crash imports the text again (about 20 s for 770k records).
  Whether to keep permanent text files is the spec's open question.
- **History:** As first proposed, the mark was a row in a `_meta` table in
  the database, set at import and cleared only by a clean Close that saw
  skips or failures; a writer without `-web` skipped the import (as
  D-024), leaving it to the next writer with `-web`. So a crash lost the
  queued batch from DuckDB and left the mark set, and a run that couldn't
  open the files left its records in text only. The sidecar file replaced
  the row on 2026-11-27 (review §1.3); `-web` went with D-030, and serve
  always imports. The `_meta` table is no longer created or read.

## D-028 v2: closed days archived to Parquet (adopted under D-030)

- **Date:** 2026-11-24 · **Status:** Accepted: adopted with D-030 on this branch (2026-11-25), for Jim's review; D-030 made it one file per day. Was Proposed (v2) · **Decided by:** Claude
- **Decision:** At open, and at the first record of a new day, each day
  before today moves to `duckdb-archive/<logs|traces>-YYYY-MM-DD.parquet`
  (ZSTD). *(Since D-030: one file per day for all records,
  `duckdb-archive/records-YYYY-MM-DD.parquet`.)* The export is written
  to `.tmp`, checked against its rows (count, min/max/sum of `_id`, XOR
  of hashes of `_raw` and `attributes`), synced, renamed (and the
  directory synced), and only then deleted from the file.
  Archives and tallies older than 3 days before today (the text's
  retention) are deleted.
- **Why:** The v2 spec's basic archival. One file per signal per day
  (one per day since D-030) avoids many small files. Days match the text
  files' retention.
- **Consequences:** A failure keeps the rows hot, warns once and retries
  at the next open or midnight. Rows left hot for an archived day are
  merged into it, and the view leaves out rows an archive shares with the
  tables.

## D-029 v2: `_raw` is BLOB; search reads it decoded (adopted under D-030)

- **Date:** 2026-11-24 · **Status:** Accepted: adopted with D-030 on this branch (2026-11-25), for Jim's review. Was Proposed (v2) · **Decided by:** Claude
- **Decision:** `_raw` stores the captured bytes. `Relation` adds `_text`
  (the bytes decoded as UTF-8, escaped where invalid) for search.
- **Why:** The spec asks for lossless raw records; DuckDB `VARCHAR`
  rejects invalid UTF-8.

## D-030 One `records` table in `loghorn.duckdb`, owned by `loghorn serve`

- **Date:** 2026-11-25 · **Status:** Decided by the author (review of the
  v2 spec) · **Decided by:** Jim Beveridge (review comment), confirmed on this branch
- **Decision:** Logs and spans share one table, `records`, in one file,
  `loghorn.duckdb`, with D-025's columns; `_source` tells them apart. One
  Parquet archive per closed day, `records-YYYY-MM-DD.parquet`, holds both.
  The file lives in serve's data folder, and `loghorn serve` is its only
  writer: other processes send it OpenTelemetry.
- **Why:** The author's review: one table with the common attributes as
  columns and the rest together, never a table per attribute or stream
  (no JOINs); DuckDB has no independent writers, and serve already accepts
  OTLP from several processes at once.
- **Supersedes:** D-025's two tables and D-026's two files and lock-holder
  ownership. D-028 and D-029 are unchanged. D-027 was revised on 2026-11-27: its
  imported mark is now the sidecar file `loghorn.duckdb.imported`, not
  the `_meta` table.
- **Consequences:** Each batch is one transaction in one table. Files from
  the two-table builds (`logs.duckdb`, `traces.duckdb`, `logs-` and
  `traces-` archives) are ignored; the new file is filled from text once.
- **Open:** the CLI query spec's SQL table model (schemas `logs` and
  `spans`, one table per stream with typed columns) is still to be
  provided, as views over `records`. *Provided by D-031.*

---

## D-031 `loghorn query -sql`: read-only SQL over the table model, through serve

- **Date:** 2026-11-25 · **Status:** Decided on this branch, for Jim's
  review · **Decided by:** the author asked for it; details are Claude's
  calls, listed in `docs/superpowers/specs/2026-11-25-cli-sql-design.md`
- **Decision:** The CLI query spec's table model exists as views in serve's
  session database: `logs."<stream>"`, `spans."<stream>"` and `"*"` of
  each, with `seq`, `time`, `service`, `raw` and one typed column per field
  of the stream's schema over every service, converted as the web view
  converts values (bad values NULL, durations in ms rounded to 15 digits).
  The views are rebuilt from the schema inferred at query time; the DDL only
  runs when its text changes. `loghorn query -sql` sends one query to
  serve's new `POST /api/sql`, on serve's socket only. Three layers keep it
  read-only: DuckDB's parser must read it as one query made only of
  SELECT, set-operation and CTE nodes (a data-modifying CTE parses as a
  SELECT), whose CTEs have plain names and whose tables are the model's or
  DuckDB's catalog views; it runs in a `READ ONLY` transaction on a
  connection of its own; and the engine, once its files are open, has
  external access off except for the data folder, and extension
  autoinstall and autoload off. The row cap is part of the query
  (`SELECT * FROM (…) LIMIT n+1`), since DuckDB builds the whole answer
  before the first row is read. At most 1,000 rows unless `-limit`, which
  may not exceed 100,000; 10 s timeout.
- **Why:** Only serve may open the database (D-030), and agents run many
  small queries in a row, so each must be bounded and fail with DuckDB's
  own message. Views over `records` store nothing twice (D-030).
- **Consequences:** `loghorn query -to-sql` output now runs unchanged:
  Jim's equivalence cases pass over these views (`TestToSQLOverModel`).
  `loghorn.this_run_id()` is the newest record's `loghorn.run.id` and
  `this_run_start()` that run's first record time.
- **Open:** under serve, the web view's `this-run` means "since serve
  started", while the macros mean the latest wrapped run; the two should
  agree.

## D-032 Search folds case by Unicode rules

- **Date:** 2026-11-27 · **Status:** Decided on this branch, for Jim's
  review · **Decided by:** Jim's review (§2.3) asked for a decision and
  suggested Unicode; Claude made the call
- **Decision:** A search matches case-insensitively by Unicode rules, as
  DuckDB's `lower()` folds: `istanbul` finds `İSTANBUL`, and `ÜNÏCODE` finds
  `ünïcode`. This is what the web view and `loghorn query` already do,
  since both search through SQL.
- **Why:** People search logs in their own language. Folding only ASCII
  for an ASCII term (Go's `query.Run`) misses text a reader sees as the
  same word.
- **Consequences:** `query.Run`, then kept only as a test reference
  (D-016), differed here, so `TestSearchFoldsUnicodeCase` held written
  expected values instead of comparing with it. D-033 has since removed
  `query.Run`; every behaviour test now states its expected values.

## D-033 Behaviour tests state expected answers; the Go engine is removed

- **Date:** 2026-11-27 · **Status:** Accepted · **Decided by:** the
  2026-11-27 follow-up review's plan (supersedes D-016)
- **Decision:** `query.Run`, the Go query engine, and `schema.Infer`, its
  in-memory schema inference, are deleted, with every helper only they
  used. The behaviour tests in `internal/query` run on DuckDB through
  `RunSQL` and state the answer they expect, instead of comparing with
  `query.Run`. Schema tests build tallies with `schema.Classify`, as the
  writer does, and check `schema.FromTallies`.
- **Why:** Once the web view and the CLI answer only through SQL, a
  second engine is a reference with behaviour of its own (D-032
  found one), costs upkeep on every query change, and answers tests about
  code no user runs. Written expected values check what users see.
- **Consequences:** `ToSQL` is checked against `RunSQL`: the exported SQL,
  run on the same records, must give the rows `RunSQL` gives
  (`TestToSQLDuckDB`, `TestToSQLOverModel`). `TestSpeedAtScale` times only
  the store. A change to `RunSQL` that also changes an answer must now
  change a written expected value, which a reviewer sees.

## D-034 Schema v2: versioned migrations, no stored stream, promoted OTel columns

- **Date:** 2026-12-03 · **Status:** Accepted; the migrations were removed with
  D-078 (another version is refused) · **Decided by:** Jim, in
  the schema v2 design (`docs/superpowers/specs/2026-12-03-schema-v2-favorites-design.md`)
- **Decision:** The stored records carry a schema version (the DuckDB
  file's `_meta` row, each archive's Parquet key-value metadata), and
  `duckstore.Migrate` brings every file to `SchemaVersion` one file at a
  time before the store opens; `OpenFiles` refuses any file at another
  version. Version 2 drops `_stream` (and the code that computed it:
  stream labels, `span.type`, the span classifier) and renames `_service`
  to `_app_key`; `_fields` is keyed by `(day, app_key, source, path)`. Seven
  OTel attributes are columns of their own, named exactly as the attribute:
  `"service.name"`, `"service.namespace"`, `"service.instance.id"`,
  `"deployment.environment.name"`, `"process.pid"`, `"otel.scope.name"`
  and `"span.kind"` (resource value first; NULL when absent). The v1→v2
  step normalizes each row's `_raw` again and keeps its `_id`, `_time`,
  `_time_inherited`, `_source` and app key; a row that no longer
  normalizes is kept with empty attributes. The waterfall's colour group
  is worked out when a trace is read (`trace.spanGroup`).
- **Why:** A stored classification that loghorn invents hides how records
  are grouped and can't be changed without rewriting the data; filters the
  user can see replace it (favorites, plan 2). Typed columns for the
  common attributes filter and group without parsing JSON per row.
  Versioned files give every later layout change a safe path.
- **Consequences:** Plain-text lines and JSON lines with no stream label
  become records: `record.Normalize` rejects only blank lines. An older
  loghorn can't read a v2 folder (it sees unknown columns); a newer
  folder stops this one with `NewerSchemaError`. `BenchmarkPresenceFilters`
  (3 days × 300,000 spans, two days in Parquet) measured a p50 of 37 ms
  for `"span.kind" = 'server' AND attributes->>'http.request.method' IS
  NOT NULL` and 38 ms for the client/`db.system.name` filter (count plus
  the first 100 rows by `_time`, Apple M5 Pro), well under the 500 ms
  target, so `"http.request.method"` and `"db.system.name"` stay in
  `attributes`.

## D-035 Favorites replace streams and pins

- **Date:** 2026-12-04 · **Status:** Accepted · **Decided by:** Jim, in
  the schema v2 design (`docs/superpowers/specs/2026-12-03-schema-v2-favorites-design.md`)
- **Decision:** The page's sidebar lists favorites, each with its count
  in the range, instead of streams and pins. The built-in favorites (span
  kinds, Server · HTTP, Client · DB, Errors, Stack dumps and others) live
  in code (`favorites.Builtins`); a global favorite with a built-in's id
  overrides it until Reset, which keeps its pin and hidden flag. Each
  favorite holds one source (Spans or Logs) and is listed only in that
  mode. A favorite is global or belongs to one app; under All the list
  shows every app's favorites, and writes to app favorites are refused. A
  v1 app folder (`queries.toml` with streams, `pins.toml`) is converted
  once, on first read: streams become filters, pins become pinned
  favorites, and `pins.toml` is kept as `pins.toml.v1`.
- **Why:** With no stored stream (D-034) the stream list had nothing to
  list; filters the user can read, edit and save say what a stream only
  named.
- **Consequences:** All the list's counts come from one scan
  (`query.Counts`): `BenchmarkFavoriteCounts` measured a p50 of 88 ms for
  13 built-ins over 900,000 spans, under the 500 ms target. The page opens
  on every record of the mode with nothing selected; the URL names the open
  favorite as `fav=<scope>:<id>`. An old link's `stream` is ignored.

## D-036 serve writes no text logs; DuckDB and Parquet hold the records

- **Date:** 2026-12-05 · **Status:** Accepted · **Decided by:** Jim, in
  the archive retention design (`docs/superpowers/specs/2026-12-05-archive-retention-design.md`)
- **Decision:** serve stops writing `loghorn.log` and
  `loghorn.traces.jsonl`: every record goes to the store only. serve still
  takes the data folder's lock, refuses a folder in loghorn's source tree
  and writes its `.gitignore` (`logfile.LockDir`). Every `store.Open` runs
  `duckstore.Migrate` (`duckstore.CheckVersions` since D-078), then opens, archives and
  indexes; there is no text import and no import mark. A folder an earlier
  serve left text logs in is upgraded once (`store.upgradeText`): marked
  imported, the text is deleted; unmarked, it is imported one last time
  into a fresh store, then deleted. Records skipped past the writer's
  queue, or kept in memory after a failed write, are lost, and the
  warnings say so. When DuckDB can't open, serve keeps records in an empty
  memory store for the session.
- **Why:** The text logs doubled the disk use and their 3-day retention
  capped how long the archive could matter; since D-027 the files, not the
  text, are what serve reads. Archive retention (keep-days, a size cap)
  needs one copy of the records to manage.
- **Supersedes:** D-007, D-027.
- **Consequences:** A crash loses the records still in the writer's queue
  (not yet in DuckDB), where before the next start re-imported them from
  text. The upgrade code lives in one file and can go one release later.
  `loghorn run`'s incoming spool (serve down) still writes text, which
  serve adopts into the store.

## D-037 The archive keeps `keep-days` and fits `archive-cap` by evicting the heaviest producer

- **Date:** 2026-12-05 · **Status:** Accepted · **Decided by:** Jim, in
  the archive retention design (`docs/superpowers/specs/2026-12-05-archive-retention-design.md`)
- **Decision:** `[serve] keep-days` (default 60) and `archive-cap`
  (default 10 GiB, "0" for none) bound the Parquet archive. Each change to
  it is one commit (`duckstore.commit`: files published, journaled, then
  the replaced ones deleted). A producer (app key and service) with at
  least a million records in a day gets that day in a file of its own;
  small shared days merge into weekly files. Past the cap, serve evicts
  whole files, one commit each: the oldest file of the producer with the
  most bytes in producer files, never a producer's newest; with no such
  file, the oldest shared file, never the newest shared one. An evicted
  producer file also deletes that producer's `_instances` rows that lie
  within its days (a row reaching an earlier day stays: its earlier
  records may be in a shared file). When nothing may go, serve warns once. `GET /api/storage` and
  `loghorn status` report the archive's size, the cap, keep days and the
  producers the cap cut short.
- **Why:** On a dev machine one chatty service fills the disk; evicting
  its oldest days keeps every other producer's history whole. Evicting by
  file needs no row rewrite, so the cap costs a delete, not a scan.
- **Consequences:** A capped producer's history starts later than
  keep-days; status names it. `_fields` tallies stay (they are per app
  and source), so a field may stay listed with no rows left. The newest
  files are never evicted, so a cap below them is exceeded, with a warning.

## D-038 `loghorn open` reads a whole GitHub Actions run: `-gh-all-jobs`, `-gh-trace`

- **Date:** 2026-12-14 · **Status:** Proposed · **Decided by:** user
  (Vedansh), for the author's review in this pull request
- **Decision:** With a run (`-gh-run` or a run URL), `-gh-all-jobs` reads
  every job's log, each record tagged with `gh.job` and `gh.job_id`, and
  `-gh-trace` shows the run as a trace (D-039). Both may be given; neither
  applies to `-gh-job`. Like the rest of `open`, nothing is recorded.
  Everything goes through the `gh` CLI, as `-gh-job` and `-gh-run` already do.
- **Why:** A failed run is several jobs, and the first failed job's log is
  often not where the cause is. A whole run in one view, under one app
  (D-042), answers "what failed, where, and why" without opening each job.
- **Alternatives:** Only the existing one-job view, naming each other job
  with `-gh-job` (one view per job, nothing tying them together).
- **Consequences:** A large run means many downloads: logs are fetched one
  job at a time, the first before the view opens, so a login or permission
  error shows early and memory holds about one log. A job whose log can't
  be fetched (a job still running gives HTTP 404) is skipped with a
  warning. The jobs list is paged up to 1,000 jobs, with a warning past
  that. Only a run's latest attempt is read. A matrix of hundreds of jobs
  can still download gigabytes, so a run's import stops downloading job
  logs once 1 GB is downloaded (`-gh-max-mb` changes that, 0 for no
  limit), and stderr gives each job's log size and the total. The limit
  counts every download, `-gh-trace`'s and a log fetched again included
  (#29); it is checked before each one, so the last can take it past. A
  log the trace kept for reading is still read past the limit, since it
  costs no download.

## D-039 A run as a trace: run, job and step spans in the `-otel` span format

- **Date:** 2026-12-14 · **Status:** Proposed · **Decided by:** user
- **Decision:** `-gh-trace` makes a span for the run, each job that ran and
  each step that ran, timed by GitHub's jobs API, written as the span lines
  the OTLP receiver writes (`internal/otlp` `spanLine`). Trace and span IDs
  are hashes of repository, run, attempt, job and step, so the same run
  gives the same trace, and a re-run (a new attempt) a new one. Attributes
  use OpenTelemetry's `cicd.pipeline.*` and `vcs.*` names where they exist,
  and `gh.*` names where they don't. A failed job or step has status error.
  Only the failed jobs' logs are downloaded; their error and warning lines
  (D-040) become events on the step whose time window holds them, at most
  20 errors and 20 warnings a span, the rest counted in
  `gh.events_dropped`. Each log's error and warning lines are extracted as
  soon as it is fetched, and the log itself let go (or, with
  `-gh-all-jobs`, kept for reading while the kept logs stay under 64 MB),
  so a run of many failed jobs never holds their logs at once. The trace
  is the same with or without `-gh-all-jobs`: a passing job's warnings stay
  off it, and are in its log records. With `-filter`, each failed job or
  step is printed with its error lines; for a job that failed outside any
  failed step, the error lines of the steps that didn't pass (a
  continue-on-error step that printed `##[error]` passed).
- **Why:** The waterfall, Spans and heatmap views already show spans, so a
  CI run needs no new view. Timing needs no log, and only failed jobs'
  logs explain a failure: on prometheus/prometheus run 49301398523 that was
  one 8.2 MB log of 24, and 232 spans (96 KB).
- **Consequences:** `internal/ghtrace` mirrors `spanLine` by hand, to stay
  standard-library only, so a key added to `spanLine` must be added there
  (`CLAUDE.md`). GitHub times steps to the second, so a line on a second
  two steps share goes to the later one, unless it is an error and only
  the earlier step failed.

## D-040 GitHub's markers and Go's own failure lines are the errors

- **Date:** 2026-12-14 · **Status:** Proposed · **Decided by:** user
- **Decision:** A log line is an error or warning when GitHub marked it
  (`##[error]`, `##[warning]`), or, in a failed job, when it is one of the
  Go toolchain's failure lines at the start of the line: `--- FAIL: `,
  `FAIL` and a tab (a package), a bare `FAIL`, `panic: `, `fatal error: `.
  In a trace, Go's lines count only on a failed step (or anywhere in a
  failed job none of whose steps failed, as after a timeout). In the view,
  GitHub log lines become `github-actions` records with those severities,
  plus NOTICE and DEBUG from `##[notice]` and `##[debug]`, and `gh.group`
  naming the step's `##[group]`. `-filter` on a GitHub log prints its
  `##[error]` lines and, in a failed job, Go's lines, along with what its
  general rule finds (`ghjob.FailureLines`, #25).
- **Why:** On a failed `go test` step GitHub marks only its own `Process
  completed with exit code 1.`, which says that the step failed, not why.
- **Alternatives:** loghorn's general rule (`panic` or `fatal` anywhere):
  on a real prometheus Windows test log it matched about 30 `FAILED:` lines
  from passing tests, a `parser panic:` line and a subtest named
  `panic_on_invalid_regex`; the anchored rule matched the 3 lines that
  explained the failure. Indented `--- FAIL:` subtest lines (their parent
  fails on its own line). Other languages' runners, and Go compiler errors
  (`file.go:line:col:`), set aside until checked against real logs: on
  prometheus run 49259611240 a build failure filled the 20-error cap with
  `FAIL <pkg> [build failed]` lines.
- **Consequences:** `FAIL` must be followed by a tab, read before cleaning
  turns it into a space, so Jest's `FAIL src/app.test.js` doesn't match.

## D-041 Workflow text is untrusted

- **Date:** 2026-12-14 · **Status:** Proposed · **Decided by:** user
- **Decision:** Job names, step names and log lines are cleaned of escape
  sequences (CSI, OSC, DCS, APC and the other control strings and ESC
  sequences, in their ESC and one-byte C1 forms), control characters and
  bidi marks (`ghjob.CleanText`, `ghjob.CleanLog`) before they reach the
  terminal or the view, for every GitHub source, `-gh-job` included. A log
  line that is already a JSON object has its keys and string values
  cleaned after decoding, so `\u001b` written as an escape is caught too.
- **Why:** On a public repository whoever opens a pull request writes the
  workflow and its output.
- **Consequences:** `gh` 2.106 and later refuse to print a log that holds
  escape sequences; loghorn retries once with `--allow-escape-sequences`
  (which older `gh` doesn't know) and then passes it for the rest of the
  run, and removes the sequences itself.

## D-042 A GitHub run's records and spans belong to the repository's app (superseded by D-046)

- **Date:** 2026-12-14 · **Status:** Superseded by D-046 (the repository's name, not `owner/name`) · **Decided by:** user
- **Decision:** A GitHub import's records name no app, so `open` sets the
  view's fallback app to the repository (`owner/name`, as GitHub spells
  it), and the run's spans carry it as their service.
- **Why:** Logs and trace of one run sit together, and the app says which
  repository a view shows.

## D-043 `import` replaces `open`, and stores by default

- **Date:** 2026-12-16 · **Status:** Accepted (provisional, until the design doc is approved) · **Decided by:** user
- **Decision:** `loghorn import` takes `open`'s sources (a file, stdin, a
  GitHub Actions URL, `-gh-job`, `-gh-run`) and stores the records in the
  running serve. `open` is removed with no migration message.
- **Why:** A command's verb must name the whole operation, so a person or
  an LLM knows before running it what happens to the data. `open` says
  nothing about where the data goes or what can read it; it stored nothing,
  so `query -sql`, `ui` and favorites could not reach it (issue #26).
- **Alternatives:** keep `open`; `preview` or `view` as a second verb over
  the same sources and flags; a `removedCommands` message for `open`
  (no users yet). Spec: `2026-12-16-import-command-design.md`, "Rejected
  alternatives".

## D-044 `-temp` is a private store every client can reach

- **Date:** 2026-12-16 · **Status:** Accepted (provisional) · **Decided by:** user
- **Decision:** `import -temp` loads into an in-memory store that listens on
  its own socket, `/tmp/loghorn-<random>.sock`. `import -temp <src> --
  <cmd>` runs the command with `LOGHORN_SOCKET` set to it, then exits and
  discards the store. `import -temp -serve <src>` serves until Ctrl-C,
  with the socket path as the one line on stdout (all else on stderr).
  `-temp` with neither is refused. An AI agent may run all of them.
- **Why:** Clients find serve only through its socket, so a socket makes
  `query`, `query -sql`, `ui`, `here` and `status` work with no change.
  Staying up after loading is surprising unless asked for, and `-serve`
  already means "keep a server up until Ctrl-C". The agent rule protects
  the user's serve and data folder, which a temporary store doesn't have.
- **Alternatives:** a URL-only view (today's `open`); an interactive mode
  that keeps running by default; `-preview` as the name; a private 0700
  directory for the socket (single-user machines only).

## D-045 `-filter` is dropped from `import`

- **Date:** 2026-12-16 · **Status:** Accepted (provisional) · **Decided by:** user
- **Decision:** `import` has no `-filter` and no `-view`. Issue #25 is
  superseded, and #30's `-filter`-only code for it (`ghjob.FailureLines`,
  `wrap.Options.Important`) goes with the flag: `LogEntries` already marks
  those lines ERROR (D-040), so `log_errors` finds them once stored.
  #30's `-gh-max-mb` budget stays, made once per import.
- **Why:** Its criterion is ambiguous (`engine.IsImportant`: severity,
  HTTP status and a fixed regex, with a different meaning under
  `-gh-trace`); printing records to stdout is unexpected from a command that
  loads data; loghorn is no longer a TUI command. Failures are found by a
  query over the loaded data, with a criterion the user writes.
- **Alternatives:** keep it as a mode of `import` that implies `-temp`.

## D-046 GitHub imports: test mode, the repository's name, dedup by job

- **Date:** 2026-12-16 · **Status:** Accepted (provisional) · **Decided by:** user
- **Decision:** Every record from GitHub is test data. Unstructured lines
  take `-app`, which defaults to the repository's name (`loghorn` for
  `jimbeveridge/loghorn`), the file's base name for a file, and `default`
  for stdin; structured records keep the app they name. A stored GitHub
  import skips jobs already stored, by job ID; a file imported twice is
  stored twice. A file or stdin takes `-tests` to store its records as
  test data. Supersedes D-042's `owner/name` app.
- **Why:** CI output is test output. The repository's name is almost always
  the app a user means. Repeated windows (`-gh-since 3d` each day) must cost
  only the new jobs.
- **Alternatives:** require `-app` for unstructured input; a fixed `gh` app;
  dedup files by content hash.

## D-047 `-gh-since` imports a time window into the store

- **Date:** 2026-12-16 · **Status:** Accepted (provisional) · **Decided by:** user
- **Decision:** `-gh-since <3d | RFC 3339>`, narrowed by `-gh-workflow` and
  `-gh-branch`, imports every run's jobs in the window, stored or with `-temp`,
  bounded by one `-gh-max-mb` budget for the whole window.
- **Why:** Hundreds of runs held in memory cost gigabytes and a large share
  of GitHub's rate limit on every look; a stored, deduplicated window costs
  only what is new.
- **Alternatives:** replace `-gh-all-jobs` (it covers one run, not many)
  with `-gh-jobs-since` in an in-memory view.

## D-048 Output is the same for people and AI agents

- **Date:** 2026-12-16 · **Status:** Proposed · **Decided by:** user
- **Decision:** loghorn does not change its output format when it detects
  an AI agent. Machine-readable output is an opt-in `-json` per command
  (issue #31). Agent detection only guards serve and the data folder.
- **Why:** The same command must print the same thing for the user and the
  agent, so transcripts, bug reports and examples match; the tests run
  under an agent.
- **Alternatives:** JSON by default under an agent; a top-level `loghorn
  -json`.

## D-050 CI capture is one GitHub action step that wraps the command

- **Date:** 2026-12-21 · **Status:** Accepted · **Decided by:** user
- **Decision:** A composite action, `jimbeveridge/loghorn/loghorn-ci`: a
  workflow author swaps a test step for it, gives `run`, and gets the
  telemetry as an artifact. It installs `loghorn-ci`, runs the command under
  `collect`, uploads whether or not the command passed, and passes or fails as
  the command did.
- **Why:** The receiver lives exactly as long as the tests, with no readiness
  check, stop step or fixed port. Bash scripts need no JavaScript build.
- **Path (user, 2026-12-23):** a folder named for the binary it installs, not
  the repository root, so the short name stays free for another action. `ci`
  would not tell it apart from one, and `collect` is wrong without `run`. The
  cost: GitHub Marketplace lists only an action at the root.
- **Version (user):** the action installs the release whose tag it is used at.
  Pinned to a commit it requires `version`, because installing the latest
  release would change what a pinned job runs.
- **Alternatives:** a background receiver across steps with a `post:` upload
  (needs start, readiness, stop and flush; can be added later over the same
  binary and files); the OTel Collector's file exporter (a config file and the
  same lifecycle); an action that only installs the binary (leaves the prefix
  and the `if: always()` upload to the author).

## D-051 `collect` is its own command that wraps another

- **Date:** 2026-12-21 · **Status:** Accepted · **Decided by:** Claude
- **Decision:** `collect -output-dir DIR -- <command>` receives the command's
  OTLP and writes files. It has no `-app`, `-tests` or `-serve`, needs no
  serve, and telemetry never changes its exit status.
- **Why:** `run` records to serve, and a flag must not turn it into another
  command. Storing and reading flags don't apply to writing files.
- **Alternatives:** `run -collect`; `collect` without a command, to capture
  across several steps.

## D-052 The artifact format is OTLP/JSON Lines

- **Date:** 2026-12-21 · **Status:** Accepted · **Decided by:** user
- **Decision:** One export request per line, one file per signal, plus a small
  `.collect.json` summary that readers must not require.
- **Why:** A standard, versioned by OTel, that keeps metrics and that other
  tools read, so the `loghorn-ci` a workflow pins and the loghorn that imports
  can be upgraded apart.
- **Alternatives:** Parquet (it would carry loghorn's versioned archive schema,
  so both sides would have to match); loghorn's own record lines (drop
  metrics, and only loghorn reads them).

## D-053 CI gets a slim build, `loghorn-ci`

- **Date:** 2026-12-21 · **Status:** Accepted · **Decided by:** Claude (the
  build); user (its name)
- **Decision:** A second main package, `cmd/loghorn-ci`, holds only `collect`,
  built without cgo or DuckDB for Linux and macOS (x64, ARM64) and Windows x64.
- **Why:** About 14 MB against about 100 MB for the full binary, which also
  needs glibc 2.35 on Linux and has no ARM or macOS release.
- **Alternatives:** ship the full binary; names `loghorn-collector` (reads as a
  log collector or OTel's service) or `-lite` / `-slim` (suggest it stores and
  shows logs).

## D-054 `collect` listens on OpenTelemetry's default ports

- **Date:** 2026-12-23 · **Status:** Accepted · **Decided by:** user
- **Decision:** `collect` binds 4318 and 4317 on loopback, each taking HTTP and
  gRPC. When the one its command needs is taken, it uses a free port, puts that
  in `OTEL_EXPORTER_OTLP_ENDPOINT` and says so. `-otlp-http-port` and
  `-otlp-grpc-port`, serve's flags, move it; a port asked for and taken falls
  back the same way.
- **Why:** An app with a fixed `localhost:4318`, or one started by a tool that
  drops the `OTEL_*` variables, is captured with no configuration. Several
  steps sharing one receiver (#47) need a known port too.
- **Cost:** When the port is taken, an app that ignores the variable sends to
  whatever holds it, such as `serve`. A command that opens 4318 or 4317 itself
  (a Collector in Compose, a fake OTLP server) fails until the flag is set. A process left by an earlier step can
  reach the next step's `collect`. While `collect` runs on a dev machine,
  `serve` can't start on its default ports.
- **Alternatives:** a free port every time (before this: no collisions, but
  only apps that read the variable are captured); failing when the port is
  taken (a dev machine's `serve` holds it).

## D-055 `query` exports the Trace and Aggregate views; `-sql` picks traces

- **Date:** 2026-12-21, amended 2026-12-23 · **Status:** Accepted · **Decided by:** user
- **Decision:** `query -view trace|aggregate` prints the page's Trace or
  Aggregate view of a set of traces, given by `-trace`, picked by `-sql` or
  named by a page URL. The output follows the view: `-sql` picks traces (its
  `trace_id` column) and never supplies the view's rows. A trace ID matches by
  unique prefix of at least 6 hex digits; a prefix that matches several traces
  or none is an error. A set is bounded by `AggCap` (1000 traces). A
  `-trace` or `-sql` set over it is refused with its count, never cut; an
  Aggregate URL whose query matches more merges the newest 1000, as the page
  does, and says so on stderr.
- **Why:** An agent or a script wants the tree and the merged operation the
  page shows, for many traces at once, in a form it can read. Cutting a set
  silently would change the answer; short IDs are what logs and tickets
  carry.
- **Amendment:** the aggregate is now one over the query's filters, so an
  Aggregate URL sends its query (its focus's mode, `-focus` applies) and the
  direct form reads its set by trace ID in both modes (`-focus` refused).
- **Alternatives:** a separate `aggregate` verb; rendering `-sql` rows as a
  tree; two fixed sides of one trace each.
- **Would reopen it:** comparing two sets of traces (the spec's "Later").

## D-056 A matrix job's captures are labelled with its matrix values

- **Date:** 2026-12-24
- **Decision:** In a matrix job the action puts the matrix values, joined
  with `-`, in the default artifact name and the file names, and each value on
  every record as `github.matrix.<key>` (#49). The action reads `matrix`
  itself. It hands the values to `loghorn-ci` in `LOGHORN_CI_MATRIX` and
  `LOGHORN_CI_LABEL`, which `collect` keeps from the command.
- **Why:** `GITHUB_JOB` is the same for every entry, and GitHub gives a job no
  variable that names its entry. Variables, not flags: an older `loghorn-ci`,
  which the action's `version` can ask for, ignores them.
- **Alternatives:** `strategy.job-index`, which counts from 0, so shard 2 would
  be 1; an input for a label, which the workflow's author would have to set;
  `cicd.pipeline.task.name`, which a GitHub import fills with the job's
  display name, and an action can't read that.
- **Would reopen it:** a semantic convention for matrix values.

## D-057 collect warns about signs of loss, and doesn't prove completeness

- **Date:** 2026-12-24
- **Decision:** `collect` warns about, and counts in `.collect.json`, requests
  cut off or too late (`cut_off_requests`) and stored spans whose parent is
  not stored (`spans_missing_parent`), and the docs say that no warning isn't
  proof (#50). The exit status doesn't change. Decided by the user.
- **Why:** An SDK that gives up on a push or drops records from a full queue
  left a run that looked normal. These two signs need nothing from the app.
  A span whose flags say its parent is remote is not counted, since that
  parent may be sent elsewhere.
- **Alternatives:** docs only, which leaves a bad run looking normal; also a
  compare command, which would be real proof but is a new command for a
  one-time check that SQL can do once there is an import (#45); timing the
  answers, which can't see the time spent connecting or the SDK's timeout, so
  any threshold would be a guess.
- **Would reopen it:** a loss seen that left neither sign, or the check being
  needed often enough to want a command once import (#45) exists.

---

## D-058 Waiting producers reserve queue room before s.mu

- **Date:** 2026-12-25
- **Decision:** `Store.AddWait` (spool adoption, replays, the text upgrade,
  imports until they build Parquet themselves) reserves a slot in the
  writer's queue (`Engine.Reserve`) before it takes `s.mu`, and reservations
  stop at half the queue. Live `Add` still skips only at the full queue.
- **Why:** Waiting for room under `s.mu` blocked every live `Store.Add`
  behind it, and an SDK whose OTLP request timed out dropped its batch. The
  ordering rule is kept: records reach the writer in id order and in order
  with `SetTime`, because both are still queued under `s.mu`.
- **Alternatives:** relaxing the order, by numbering records outside `s.mu`.
  Rejected: a record for a day the writer has already closed would go to
  memory only.
- **Would reopen it:** live records skipped while a waiting producer runs
  (the half it leaves too small), or a producer that must not wait at all.

---

## D-059 Imports publish from scratch files and number from blocks of the live counter

- **Date:** 2026-12-25
- **Decision:** An import's rows go to a scratch DuckDB file in
  `duckdb-import/` (the import sink, on its own connection and indexer) and
  are published as `.i<gen>` Parquet files in `duckdb-archive/`
  (`publishImport`: after 256 MiB of `_raw`, 30 s idle, or at stop). Its ids
  come from blocks of 4,096 of the live counter (`Store.TakeIDs`), one block
  per request at a time, so ids follow arrival and the last import is
  "latest" until the next live record. A multi-run `-gh-since` import
  downloads newest first and stores oldest first. A single `-gh-run`
  import now goes the same way, every job downloaded to a temporary
  folder before any is stored (the spec had left it unchanged; the plan
  routes both through one fetch-then-send path); the folder is removed
  when the import ends, after a signal too. Chosen by the user
  (option B of the spec, `docs/superpowers/specs/2026-12-20-import-archive-design.md`).
- **Why:** A 212 MB build (~2,000 files of JSON) is about 14 MB once in a
  Parquet archive; through the writer, an import's rows stayed in
  `loghorn.duckdb` until midnight archived their day, and they shared the
  writer with live records. "Latest" means arrival
  (the user). Measured (`TestImportAtScale`, Apple M5 Pro, 48 GB,
  `memory_limit` 4 GiB): a synthetic build of 213 MB of `_raw` (2,117,360
  records in 40 jobs) imported five times on one day stored and published
  in 24 s the first time and 0.16 s each repeat (all 40 jobs found by
  `StoredSpansSQL`, 0 records stored); `loghorn.duckdb` grew by no more
  than the live records' own share (−0.14 MB after it, under the 1 MB
  bound); `duckdb-archive/` grew 42.2 MB, from the first import only (the
  synthetic lines compress worse than a real build's 14 MB);
  `duckdb-import/` was empty after `Close`; peak RSS 2,551 MB, under the
  limit + 512 MiB; a live producer at 1,000 records/s lost none and its
  worst `Add` was 1.05 ms (0.13 ms with no import), under the +50 ms
  bound. Reading a day's import files beside 200,000 hot rows (20 files of
  14 MB, Task 2's `TestImportFilesReadCost`) added under 3 ms to the dedup
  and page queries (6.2 → 8.5 ms, 4.3 → 5.8 ms), far under 50 ms, so the
  per-file id bounds the spec held in reserve were not built.
- **Alternatives:** A, store through the writer, then archive the
  import's rows: every invariant holds untouched, but the rows are
  compressed twice, pass through `loghorn.duckdb` (bloating it to a
  batch's size) and the writer is held 2–3 s for each batch's export. C,
  rewrite one file per day at each import: rejected, quadratic rewriting,
  and a day's files are already merged once.
- **Would reopen it:** a reader that needs a day's ids contiguous (an
  import block's range interleaves with live ids), or a day's import files
  measured adding over 50 ms to a query.

## D-060 `import -replace` stores a GitHub job again and deletes the earlier copy

- **Date:** 2026-12-26 · **Status:** Accepted (provisional) · **Decided by:** user (the flag); Claude (the rest)
- **Decision:** With `-replace`, a GitHub import fetches and stores jobs it
  would skip as already stored, then deletes their earlier copies with one
  request on serve's socket (`/api/import/replace`): the job's log records
  by `gh.job_id`, its spans by their IDs, all below the new copy's first
  `_id`. The archives that hold them are rewritten without them through
  `commit` (`Engine.RemoveReplaced`), and what they added to `_fields` and
  `_instances` is subtracted. A file or stdin has no ID to find an earlier
  copy by, so `-replace` refuses them, as it does `-temp`.
- **Why:** A run imported by a loghorn that stored less (spans without
  their repository) could not be mended: an import skips what is stored, and
  an archive must not be edited by hand. Removing the file by hand left
  the worktree list naming worktrees with no records. New first, old
  second: a failure in between shows a record twice and is mended by
  running it again, where the other order would lose it.
- **Alternatives:** a general delete command (nothing else needs one yet, and
  it can lose data); hiding replaced rows with a list of ids that every
  query must check; rebuilding the whole index afterwards (it reads every
  record).
- **Would reopen it:** a need to delete anything other than a job just
  stored again.

---

## D-061 The worktree leaves the page's header; a Branch row narrows the query

- **Date:** 2026-12-26 · **Status:** Accepted · **Decided by:** user
- **Decision:** The header is `mode › app › environment`. A Branch row in the
  Query pane narrows to one branch or to the records without one, sent as the
  focus's `branch` and applied by Apply. The default is `all`: the page never
  picks a branch, and the server's default focus is the environment alone.
  The page reads and writes no `repo`. `query` in a checkout still narrows to
  that checkout's worktree.
- **Why:** The header's box was a major mode that the page chose by itself,
  so it hid every other branch, and every record without one, unasked. With
  hundreds of worktrees it was also hard to pick from.
- **Alternatives:** an ordinary filter on `vcs.ref.head.name` with a shortcut
  to add it (opening a favorite drops it, and its value box doesn't know which
  branches are recent); keeping the header box, defaulting to All worktrees
  (still looks like a mode, still can't be searched).
- **Would reopen it:** a need to choose a repository as well as a branch, or
  to keep one branch chosen across visits.

## D-062 A page URL names the mode, app and span name in its path

- **Date:** 2026-12-26 · **Status:** Accepted · **Decided by:** user
- **Decision:** A page URL is
  `/<app|tests>/<app>[/logs | /<span name>][?env=&branch=&from=&to=&view=&fav=&span=&focus=&q=]`,
  where `q` holds only the settings that differ from the default favorite's.
  The span name is a way to write the filter row `name = X`, not a state of
  its own. `/`, `/app` and `/tests` name no app and open the last one, and
  each tab keeps its own. Old `/?q=`, `/?app=` and `mode=tests` URLs are not
  read. `internal/pageurl` and `pageurl.js` are the only code that builds or
  takes apart these URLs
  (spec: `docs/superpowers/specs/2026-12-26-page-urls-design.md`).
  `loghorn query <url>` takes the mode from the URL: `-tests` is not needed
  with a `/tests/` one, and is refused with an `/app/` one.
- **Why:** The user works with one tab per service, so the mode and app must
  be visible in the URL and stay with the tab, and the URL must be readable
  and typable, which one JSON blob was not. A span created on purpose, with
  its own attributes, is loghorn's equivalent of a Scuba dataset, so its name
  says what is looked at.
- **Alternatives:** mode and app in the path with `q` unchanged (smallest, but
  `q` stays a long blob); no `q` at all, a parameter for every setting
  (filters would need a syntax for operators, OR and quoting, much work for
  the part least often edited by hand).
- **Would reopen it:** a need to name datasets of logs (the path leaves
  `/logs/<name>` free), to edit filters by hand in the URL, or for old links
  to keep working.

## D-063 A GitHub run's artifacts are stored between a start and a finish record

- **Date:** 2026-12-26 · **Status:** Accepted (provisional) · **Decided by:** user (import artifacts, discard duplicates where possible); Claude (the rest)
- **Decision:** `import` writes a `loghorn.import.started` log record before
  an artifact's records and a `loghorn.import.finished` one after them, in
  one request, and checks them by the resource key `gh.artifact_id`, which
  the importer sets over whatever the file says. A finish record means
  stored, and not downloaded again without `-replace`; a start alone means
  cut off, so the artifact is stored again and the partial copy deleted. A
  folder or file import skips a capture whose `loghorn.run.id` any finish
  record lists (D-068 says of which mode). An artifact skips only one that a folder or file import
  stored (its finish record has no `gh.artifact_id`), and none under
  `-replace`. A record of scope `loghorn.import` inside a source is dropped,
  and the check ignores records that carry `gh.job_id`.
- **Why:** Importing twice must store nothing twice, and an import cut off
  partway must be mended by running it again. Records need no schema, expire
  with the data they describe, and a query can see them. An artifact's run ID
  is the file's word: skipping on one that another artifact stored would lose
  half of a capture uploaded as two artifacts, and would let a pull request's
  artifact hide another run's. So a capture that two artifacts hold is stored
  once for each: a duplicate over a loss, as in D-065.
- **Alternatives:** dedup on `loghorn.run.id` alone (a half-stored capture
  looks finished); comparing stored counts with the file's (needs the
  download each time); a database table of finished imports (a second place
  to expire, invisible to a query); trusting artifact names (the workflow
  chooses them); dropping all identical records (deletes real events).
- **Would reopen it:** a store too large for the one query that reads the
  records (it refuses at 100,000 rows), or an artifact ID that stops being
  unique in a repository.

## D-064 `-replace`, and a cut-off artifact, delete artifact records too

- **Date:** 2026-12-26 · **Status:** Accepted (provisional) · **Decided by:** Claude
- **Decision:** This reopens D-060. `Engine.RemoveReplaced` also takes
  artifact IDs: it deletes the logs and spans whose resource holds that
  `gh.artifact_id`, below the new copy's first `_id`, reading only the `_id`s
  from the earlier copy's start record to its finish record, or, for a copy
  cut off, to the end of the day after its start. It is used for an
  artifact found cut off, and for a run's artifacts under `-replace`. New
  first, old second, as for jobs; an expired artifact's copy stays. Removing
  a job leaves rows that hold an artifact's ID.
- **Why:** Without it a cut-off import could only be mended by storing its
  records a second time.
- **Alternatives:** leaving the partial copy (every mended import shows
  records twice); searching all stored days for the ID (reads every record's
  attributes).
- **Would reopen it:** a need to delete anything other than a job or an
  artifact just stored again.

## D-065 A job-log line is dropped only on time, message and span ID

- **Date:** 2026-12-26 · **Status:** Accepted (provisional) · **Decided by:** user (discard duplicates where possible); Claude (the rule)
- **Decision:** An artifact's log record and a job-log line are one record
  when the line is a JSON object with a time of its own, a message and a span
  ID, and time (to the millisecond), message and span ID all match. Matches
  are one for one, and only artifacts serve has confirmed stored count;
  artifacts are sent before job logs. The artifact's copy is kept.
- **Why:** An app that prints JSON logs and also exports them puts each
  record in both. The artifact's copy has the resource and the scope. A wrong
  match loses a log line for good, so the rule prefers a duplicate.
- **Alternatives:** matching plain text by message (messages repeat in CI
  logs, and GitHub's stamp is when the line was printed, not the record's
  time); dropping all identical records (deletes real events).
- **Would reopen it:** real runs whose duplicates mostly lack a span ID, with
  another field that identifies a record as surely.

## D-066 An artifact over 1 MB is looked into before it is downloaded

- **Date:** 2026-12-26 · **Status:** Accepted (provisional) · **Decided by:** Claude
- **Decision:** For an artifact over 1 MB, `import` reads the zip's list of
  files and the first bytes of up to 32 entries by HTTP range, likely names
  first, and downloads it only if one is telemetry or some were not looked
  at. A range answer of the wrong length means downloading instead. An
  artifact of 1 MB or less is downloaded without looking.
- **Why:** This repository's release build uploads five artifacts of 25 to
  35 MB with no telemetry, while a `loghorn-ci` artifact is about 3 KB:
  downloading everything would spend 150 MB a run on nothing, and a
  `-gh-since` window would reach `-gh-max-mb` before its telemetry.
- **Alternatives:** downloading everything; choosing by name (#45 decided
  against names, and the action lets a workflow choose its own).
- **Would reopen it:** GitHub's artifact storage no longer answering ranges.

## D-068 Where an import's records went is asked of serve, not of the command

- **Date:** 2026-12-26 · **Status:** Accepted (provisional) · **Decided by:** Claude
- **Decision:** This changes D-063's check for folders and files. serve's
  import answer counts what it stored in each mode, after the last record, and
  the messages and links follow those counts. The check reads the import
  records of both modes. With `-tests` a capture is skipped when test data
  holds any record of it: for a finish record in app data, test data is asked
  for the run IDs between that import's start and finish records. An artifact
  skips a folder's capture only when an import with `-tests` stored it, or one
  without left all of it in test data. Without `-tests` it is skipped when either mode has it. A
  test mark in an import relabels rows from its own request's first on, no
  longer an earlier import's rows that still wait to be published.
- **Why:** serve marks records by process, so an import without `-tests` can
  store test data while its import records are app data. The command said "as
  app", and a second import with `-tests` stored it all again. Checking each
  mode apart can't work without `-tests` either: after an import with it, the
  capture's processes are test processes, so a plain import stored a second
  test copy, never an app one. The other way round, the app copy became test
  data or not depending on whether it had been published (about 30 s).
- **Consequences:** Without `-tests`, a capture that is test data can't be
  stored as app data too. Of a mixed capture, the app part can't be made test
  data by importing the folder again; the run's artifact stores all of it, the
  test part a second time (D-063: a duplicate over a loss). After a second import with `-tests` the
  capture's processes are test processes, so the app lists count them there,
  though the app copy is still found by a query.
- **Alternatives:** the marking rule in the client (a second copy of it, and
  it depends on what serve holds); the modes in the finish record (it is sent
  before serve has decided); a capture stored once whatever the mode (a run's
  artifact, or a folder imported without `-tests` by mistake, would be kept
  out of test data); comparing records one by one.
- **Would reopen it:** a wish to move a stored capture from one mode to the
  other, such as `-replace` for a folder.

## D-069 An edited query keeps the columns on show

- **Date:** 2026-12-26 · **Status:** Accepted · **Decided by:** Claude, on the
  user's report that a filter edit "reset" the columns
- **Decision:** The page sends the columns on show with each samples query
  (`keep`, never saved). A pinned column stays even if no match holds it; an
  adaptive one stays while some match does, or while there are more matches
  than the 5,000 tallied, which leaves that unknown. A pin of the user's own always
  shows; only the built-ins' pins (`droppedWhenAbsent`) are left out when
  absent, because they name both the old and the new OTel attribute. Opening a
  favorite, another app, mode, environment or branch, or a reload chooses the
  adaptive columns anew.
- **Why:** The favorite-columns spec (2026-12-08) dropped every absent pin and
  chose the adaptive columns on each query, so a filter swapped columns, and
  adding a field the matches lack did nothing visible.

## D-070 An object that would flatten to too much stays whole

- **Date:** 2026-12-27 · **Status:** Accepted · **Decided by:** Claude, fixing
  a security review's finding at the user's request
- **Decision:** Flattening repeats an object's path before each of its members.
  A line may write 8 KB, plus 16 bytes for each of its own, of what paths over
  64 bytes repeat (`prefixBudget`, `internal/record/record.go`); an object past
  that is stored whole under its own name, as an array is. Shorter paths
  always flatten, so the names that mark a test, an artifact or an import
  record can't be hidden this way. Values that meet at one path are numbered
  from the fourth loser on (`_nested.4.<path>`), not given one more `_nested.`
  each.
  A YAML document whose aliases and exponent floats would write more than 8 KB
  plus 16 bytes for each of its own beyond its text is stored as plain text
  (`DecodeYAML`, `internal/adapter/yamlentry.go`), as is one that needs
  over 32 million key comparisons, or has a key twice (by its
  text) or one that isn't a scalar.
  Every other key is its text, whatever its type: `1` and `0x1` are two
  fields, as they are at the top of a document.
- **Why:** A 73 KB line with one 10 KB name over 5,000 numbers made 50 MB of
  field names, growing with the square of the line. Job logs and artifacts
  are written by whoever opens a pull request. The limit is in the normalizer,
  not in the artifact reader, because every line passes there.
- **Rejected:** skipping such a line (it loses a record that may be honest).

## D-071 Releases link DuckDB without its TPC extensions

- **Decided:** 2026-12-27, by the user. The Linux and macOS builds link the
  Go bindings' prebuilt archives except `tpch` and `tpcds`, through the
  bindings' `duckdb_use_static_lib` tag (`scripts/duckdb-without-tpc.sh`).
  `test.yml` tests that build, and `build.yml` fails when a release binary
  holds either extension.
- **Why:** Their code is the TPC's, not under DuckDB's MIT license: `tpch`
  has the TPC's own license agreement, and `tpcds` source files reserve all
  rights. loghorn uses neither. Turning extension autoloading off doesn't
  matter here: they are linked in, not loaded.
- **Limits:** A plain `go build` or `go install` still links both, on the
  machine of whoever runs it. Windows ships DuckDB's own `duckdb.dll`, which
  holds neither (checked for 2.0.1), so `THIRD_PARTY_NOTICES` leaves the TPC
  license out.
- **Rejected:** compiling DuckDB without them (slow, and the archives are
  separate already).

## D-072 Text formats are detected per line

- **Date:** 2026-12-27 · **Status:** Accepted · **Decided by:** the user
  (the approach and the 12-month rule), Claude (`pid`)
- **Decision:** glog/klog, logfmt and the Java console defaults are read by
  hand-written scanners, chosen for each line by its first bytes
  (`internal/textformat`). A line that fits none stays plain text. A date
  with no year is within the past 12 months: the latest such date no more than
  14 hours after the reference (arrival, or the file's modification time), so
  in January a November line is last year's. The 14 hours (Claude) are the
  largest difference from UTC, which containers print: with a minute, a live
  line read west of UTC was dated a year ago. Of a file that starts with
  glog's "Log file created at:", the lines are within a year of that date when
  the modification time isn't (2026-12-28: an edit had moved a file's lines
  from 2014 to 2026). A file written to for over a year can't be told from an
  edited one, and its later years' lines are dated too early. Spring Boot's process ID is
  `pid`, not `process.pid`. `run -notify` ignores the time a text line prints,
  which may be in whole seconds or another zone.
- **Why:** A record is rebuilt from its line alone, and one stream may mix the
  formats of several programs. A `process.pid` column starts pid sessions,
  which would split a run's instance in two.
- **Rejected:** detecting the format per stream (a rebuild can't repeat it);
  rewriting lines as JSON at capture (loses the original line); reading the
  "Log line format:" line that starts a glog file (a rebuild sees only the
  record's own line, and some builds declare a thread ID that their lines
  leave out, so the thread ID is optional instead).
  Details: `docs/superpowers/specs/2026-12-27-text-formats-design.md`.

## D-074 A plain-text stack trace is `exception.stacktrace`, not message

- **Date:** 2026-12-28 · **Status:** Accepted · **Decided by:** the user
  (OTel's attributes), Claude (the rest)
- **Decision:** This changes what the joiner's records hold, for every
  language it knows. The lines before the trace are `message`; the trace is
  `exception.stacktrace`, with `exception.type` and `exception.message` where
  it names them (`internal/textformat/stack.go`). A trace with no line before
  it has its own telling line as the message. glog's and Abseil's C++ stacks are
  joined too: a failed check's to its fatal line, a signal's to nothing, as the
  line before a signal says nothing of it. The type of a signal is its name.
- **Why:** OTel's body is what the program said; "Stack dumps" and any query on
  `exception.*` now find text traces. The raw line keeps everything, and search
  reads it. Live's search is the exception: it reads the columns on show, so it
  finds text in a trace only while `exception.stacktrace` is one.
- **Rejected:** the trace in both fields (shown twice in a record's detail);
  joining every unprefixed line to the glog line before it: a test runner's
  `test begin:` line, or any other program's output, would be buried in it.

---

## Open questions

- **O-1 Scope split** — *Resolved 2026-11-23 by D-010 (one design).* Asked
  2026-11-23. Option one:
  this design covers storage plus views, and a second design moves the web
  view's queries to SQL. Option two: both in one design. Claude recommends
  the split. The speed gain needs the SQL part (notes #35).
- **O-2 Author review.** *Overtaken 2026-11-25: the author reviewed the
  v2 spec (D-030), and D-001 to D-006 are superseded.* D-001 to D-008
  haven't been reviewed by the loghorn author. They follow his notes
  except D-001's two-files-by-signal split.
- **O-3 v2 open questions** — *Mostly resolved 2026-11-25: the table
  layout, storage directory and owner by D-030 (one `records` table in
  `loghorn.duckdb` in serve's data folder, serve the only writer);
  retention and archive boundaries by D-028 (days, 3 kept). Still open:
  whether text files stay. Latency measured under the target
  (`docs/PROJECT_STATUS.md`).* Asked 2026-11-24, from the v2 spec, for
  the author: the fixed table layout; the storage directory and owner model (here: `.loghorn/`
  or `-db-dir`, the lock holder); whether text files stay after recovery
  testing; retention and archive boundaries (here: days, 3 kept); query
  latency expectations (target about 500 ms). D-025 to D-029 record what
  this branch does meanwhile.
- **O-4 Keeping a GitHub import** — Asked 2026-12-14, for the author.
  `open` records nothing, so a run read with D-038 is gone when the view
  closes. Should a run be importable into `serve`'s store, and if so as a
  run of its own (`loghorn.run.id`)? Not decided.

## D-073 Live is a list of fixed-height lines, held as text, followed by record id

- **Date:** 2026-12-27 · **Status:** Accepted · **Decided by:** the user (its own
  view, search over the visible columns only, no slow layout), Claude for the rest
- **Decision:**
  - *Stateless id cursor.* The page asks `/api/live` for the records after an `_id`,
    and serve keeps nothing per page. An answer says how far it looked, not the last
    match, and never past what the writer has finished with, so a record still queued
    isn't missed. `instance` and the highest id stored at open tell the page when a
    restarted serve may use its ids again; it then loads the lines anew and says so.
  - *Displayed text in the page.* The page holds only the text of the columns on show,
    at most 50,000 lines and 100 MB, and searches that. A column added later is
    fetched for the lines held.
  - *Fixed row height.* Every line is 22 px and column widths are set, so a line's place
    is its index times 22 and nothing is measured. Only the rows near the visible
    part are in the DOM, in a box that stays put while the list scrolls.
- **Why:** A stream per page would hold state in serve for each tab and need its own
  catching up after a sleep or a restart; a cursor needs neither, and time can't be one,
  because records arrive out of time order. Raw records in the page would take many
  times the memory and match text that isn't on screen. Rows of varying height make the
  browser lay out lines to find where any of them is. The cost is that a line shows a
  stack trace cut to one row; a click opens it whole.
- **Evidence:** [the measurements in Chrome](reviews/2026-12-27-live-view-performance.md).

## D-075 Logs in Samples read downward, from the newest

- **Date:** 2026-12-28 · **Status:** Accepted · **Decided by:** the user (the order,
  2,500 rows, the row above the first line, `-to-sql`'s rows), Claude (the rest)
- **Decision:**
  - *The order.* Samples of logs with no sort chosen shows the newest LIMIT matches
    oldest first, and opens at the last. ORDER names it "latest, reading down", beside
    "newest first" and "oldest first". It is the unset sort, so page URLs keep their
    format, and one with an explicit sort keeps its meaning. Spans, the other views and
    `loghorn query` keep their order.
  - *The limits.* LIMIT is 2,500 for logs in Samples and 100 elsewhere. The page sends
    its default, so `loghorn query <url>` still prints 100; `-to-sql` writes
    `LIMIT 2500`, newest first, because a cut of its output must drop the oldest rows.
  - *The cut at the top.* While earlier matches are left out, a row above the first line
    says how many, loads older ones, or goes to the start of the range. Without it the
    text looks as if it began there.
  - *Load older.* It adds rows above, up to 10,000 in all (each is in the DOM), and
    scrolls by how far the first visible row moved: the browser's own scroll anchoring
    does nothing at the very top, where the button is. The request carries the oldest
    row's `seq`, and serve reads its exact time; an offset would shift with every new
    record and repeat a row. A relative From is fixed at the time it first resolved to.
- **Why:** People read a log as a text file, and Live already runs downward.
- **Rejected:** sorting ascending (the newest lines are below the fold, and past LIMIT
  they aren't fetched); newest first with clearer markers (sequences still read
  backwards); newest first with a line's neighbours in reading order (helps with one
  error, not with reading a log; a record's context does it already).
- **Evidence:** Headless Chrome, 8 columns, lines of about 800 bytes. A class set on the
  table with every row in place made a query take 1.1 s for 1,500 rows, 11 s for 5,000
  and 42 s for 10,000 (0.9 s and 40 s of it styles, for the first and the last). With
  the rows out of the table during the switch it took 0.3, 0.9 and 1.8 s; the fix, which
  lets the class restyle no cell, shows 2,500 rows in about 340 ms
  (`internal/web/demo/samplesbench.mjs`).

## D-076 Rows are ANDed, a row's values are ORed

- **Date:** 2026-12-29 · **Status:** Accepted · **Decided by:** the user (the rule,
  `starts-with`, `like`), Claude (the rest)
- **Decision:**
  - *Several values.* `=`, `contains`, `starts-with` and `like` match any of a row's
    values; `!=`, `not-contains` and `not-like` match none of them, and still match an
    empty field. A boolean or timestamp takes one value in `=` and `!=`; `<`, `<=`,
    `>`, `>=` and `regex` take one everywhere.
  - *New operators.* `starts-with` ignores case, as `contains` does. `like` and
    `not-like` are SQL's `LIKE`, case-sensitive over the whole value; a pattern ending
    in a lone `\` is refused on its row.
  - *Old names.* `in` and `not-in` are read as `=` and `!=` in links, saved favorites,
    remembered queries and the API, and never written.
  - *"+ or" is gone.* A filter with alternatives on other fields (four built-in
    favorites, and saved ones) keeps working. Its "or" rows show as text and can be
    removed, not edited.
- **Why:** One sentence covers every filter. Before, several values needed `in`, or a
  second row with the field and operator picked again, which was the only way for
  `contains`.
- **Rejected:** the page expanding several values into alternatives (clumsy URLs, and
  "none of them" can't be said with alternatives); removing alternatives from the
  engine too (the four built-ins would have to be split or match less).
- **Spec:** [several values in a filter row](superpowers/specs/2026-12-29-filter-values-design.md).

## D-077 A log's original line is read from `_raw`, not stored again

- **Date:** 2026-12-29 · **Status:** Accepted · **Decided by:** the user (that it is a
  column and a filter, and that a slow filter is accepted), Claude (the rest)
- **Decision:** `log.record.original`, labelled "raw", is computed when a query names
  it, from the stored line (`_raw`) and the attributes. It is not stored, tallied or
  indexed. It can be a column or a filter; grouping, sorting and metrics refuse it.
- **Why:** logs already stored have it at once, with no migration, and it takes no
  space.
- **Cost:** it relies on `_raw` being kept. A filter on it reads the line of every log
  it looks at, so it is slow on a large store, by choice: it has no speed target.
- **Rejected:** storing it as a field when the line is recorded (each text line kept
  twice, and existing logs need a migration); a column without the filter (Live could
  not find raw text in a large log).
- **Spec:** [a raw column and filter](superpowers/specs/2026-12-29-raw-log-column-design.md).

## D-078 Severity is OpenTelemetry's two fields

- **Date:** 2026-12-29 · **Status:** Accepted · **Decided by:** the user (the two fields,
  spans judged by status, no aliases), Claude (the rest)
- **Decision:**
  - *Two fields.* A log has `severity_text`, the level as the source wrote it, and
    `severity_number`, OpenTelemetry's 1 to 24. They replace `severity`, which rewrote
    the source's level. The text is never normalized, but a glog letter or a gcloud code
    is stored as the name it stands for.
  - *The number.* Taken from the source, else derived from the text by one table for
    every source. A name the table doesn't know keeps its text and has no number. A log
    with no level has neither field, a GitHub log's unmarked lines included. The one
    exception is Go's own failure lines (`--- FAIL:`, `panic:`) in a failed GitHub job:
    they have no level, but get the number 17, and no text.
  - *Spans.* They have no severity. `status = 'error'` is the only test for a failed one;
    `ok` and unset both count as not failed. A span's status is a stored column
    (`status`, NULL on logs, whose own `status` field stays in the attributes): read from
    the JSON, a count of the failed among 10.7 million spans took 12.4 s, past the 10 s
    limit of a query, where `severity`, a stored column, took 1.6 s.
  - *Errors.* On logs an error is `severity_number >= 17`, never a test of the text:
    `error_rate`, the built-in favorites, `loghorn.test_cases` and `run -filter` agree.
  - *Shown.* A log with a number and no text shows the number's short name (`INFO`,
    `WARN2`). It is not stored, so filters and SQL see no text. `severity_number` is a
    column only when asked for: `severity_text` already shows the level.
- **Why:** `severity` isn't an OpenTelemetry field, and filling it lost what the source
  said: `WARN` became `WARNING` from OTLP and `DEFAULT` from JSON, and OTLP's number was
  dropped. The names follow `trace_id` and `span_id`.
- **Cost:** Queries, links and favorites on `severity` must be rewritten: there is no
  alias. A store of an earlier version isn't converted: serve refuses to start on it,
  changes nothing in it, and says to delete the folder and import again.
- **Rejected:** an invented `severity_number` on spans (one error test for logs and
  spans, but a field OpenTelemetry doesn't define for spans); keeping `severity` beside
  the two fields (nothing breaks, but three fields can disagree).
- **Spec:** [severity as OpenTelemetry defines it](superpowers/specs/2026-12-29-otel-severity-design.md).

## D-079 Field settings are per column name, for every app

- **Date:** 2026-12-29 · **Status:** Accepted · **Decided by:** the user
- **Decision:**
  - *One file per source.* A column's type, visualizer, unit, label, wrap and whether it is
    hidden are saved in `~/.config/loghorn/fields-log.toml` and `fields-otel.toml` and
    apply to that column name in every app. They can be changed under All services too.
  - *No app layer.* Per-app `fields-*.toml` files of earlier versions are neither read,
    changed nor deleted; there is no migration.
  - *Width.* A dragged width depends on the screen and window, so it is the tab's, not a
    saved setting.
- **Why:** under All services no app's settings could be saved, so the column panel's
  controls did nothing. An app's own columns generally have names of their own, so a
  global setting rarely reaches a column it wasn't meant for.
- **Cost:** two apps can't format one column name differently.
- **Rejected:** formatting as part of the view, saved only with a favorite (the same
  change would be needed again in every view); temporary formatting (a label or unit
  could not be kept at all); global settings with a layer per app (useful only when two
  apps use one name for different things, and each save would have to ask where it goes).
- **Spec:** [Columns tab and global field settings](superpowers/specs/2026-12-29-columns-tab-design.md).

## D-080 `mcp` shows views on the open page and returns no records

- **Date:** 2026-12-22 · **Status:** Proposed · **Decided by:** user (update the
  open page); Claude (the rest)
- **Decision:** `loghorn mcp` is an MCP server on stdin and stdout with two
  tools, `list_fields` and `show_view` (issue #42). `show_view` posts the page's
  own query to serve (`POST /api/show`, socket only), which validates it,
  counts it and offers it to the last used page over `/api/events`. The page
  takes it as a history step. The client opens a new tab when no page takes
  the offer within 2 s, or the page refuses to keep unapplied edits.
- **Why:** Follow-up questions change one page instead of piling up tabs, and
  what the model chose is in filters the user can read and edit. The model
  gets a count because returning records is a non-goal of #42. The process
  lives as long as its client and opens no port, so nothing keeps running.
- **An offer is taken or withdrawn, never both,** so a slow page can't show a
  view that also opened in a new tab.
- **The last used page keeps its stream while hidden.** The page is usually
  behind the AI client's window, and Chrome reports a covered window as
  hidden. Other hidden tabs still drop theirs: a browser allows six
  connections per host. Each stream says when its page was last used, so the
  order survives serve restarting.
- **The official Go SDK** speaks the protocol, which has had several revisions
  that clients negotiate.
- **Alternatives:** a new tab per question (tabs pile up); serve speaking MCP
  over HTTP (an endpoint web pages can reach, and serve doesn't know the
  client's directory); the raw protocol by hand; a view from arbitrary SQL
  (#42's escape hatch: D-081).
- **Filters (2026-12-29):** a filter's values are alternatives, as in the page's
  rows (D-076), so `show_view` has no "or" of its own: the user could not edit
  one. The URL is the page's (D-062), and carries no repo, so the count reads
  none either.

## D-081 The page runs read-only SQL, and `mcp` can show a query's result

- **Date:** 2026-12-23 · **Status:** Proposed · **Decided by:** user (SQL views
  from the AI client); Claude (the rest)
- **Decision:** The page has a SQL view: a box and the result as a table. It
  runs through its own endpoint, `POST /api/sql/view`, with fixed limits (1000
  rows, 2 KB a value, 4 MB, 10 s). `loghorn mcp` gets a third tool, `show_sql`,
  which offers such a view as `show_view` offers the others (D-080). This
  amends the CLI SQL spec, whose scope was "no SQL from the web page".
- **Why:** Filters can't express a join, a ratio or a comparison of two periods,
  and those are what debugging asks for. The user sees the query itself, so what
  the model asked is as readable and editable as a filter.
- **A link never runs SQL.** A page of another site can open a loghorn link, and
  a query can hold the store's read lock for 10 s. So a page runs SQL by itself
  only when its history entry says that this exact text ran there: Apply, Back,
  reload, or a view it took from serve. Any other `q` waits for Apply.
- **A view for a page that isn't open yet is held.** serve keeps it for 60 s
  under a random one-time id, and the client opens `/?show=<id>`. A plain URL
  would open a box that waits, and Windows drops long URLs.
- **A separate endpoint.** `/api/sql` stays on the socket: its caller sets the
  limits. The page's port answers any local process, so its limits are fixed,
  and the origin guard refuses other sites' pages.
- **The model gets no values by default.** Its answer is the row count and the
  column names, and an error DuckDB may have filled with a record's value is
  replaced by its kind, told by type, never by text. This is a default, not a
  barrier: the row count of a query with a chosen condition can carry a value.
- **Charts are data, not code.** A view names a chart's type and columns, and
  serve works it out of the rows (`sqlchart.go`), so the page and the tool get
  the same verdict. A misfit leaves the page its table and a reason; `show_sql`
  refuses it, so that the model mends it. A line breaks at a missing time
  bucket: `GROUP BY minute` has no row for a silent minute, and a line across it
  would hide the outage. The bucket is inferred, as the smallest step between two
  times, so a note always names it. The rows can't tell that a service
  stopped for good, so a chart over time takes the range that its query read
  (`from`, `to`), and says so when it has none (2026-12-29).
- **Investigating is a method, not a tool.** A model has to read one answer to
  choose the next question, so `loghorn help query incident` leads it through
  `loghorn query -sql`, and says that those rows go to its provider. It is
  written for one person debugging their own system (user, 2026-12-23): the
  report carries its numbers as text, because a link opens on that computer
  only.
- **Alternatives:** a chart drawn by model-written code (it would run beside the
  user's records); rendering what the model computed (the user couldn't check
  it); more filter features (never enough for the next question); returning
  rows (a non-goal of #42; `loghorn query -sql` does it for an agent the user
  gave a shell).
- **In the URL (2026-12-29):** a SQL view is `/app?view=sql&q={"sql":…}`, with no
  app, since it reads every app; `internal/pageurl` and `pageurl.js` read and
  write it like any other view (D-062). `loghorn query <url>` refuses one and
  points to `-sql`: a link never runs SQL there either.
