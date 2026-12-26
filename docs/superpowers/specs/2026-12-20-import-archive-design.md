# Imports go straight to Parquet — design

**Date:** 2026-12-20, revised 2026-12-21 to approach B, 2026-12-25 to id
blocks · **Status:** draft,
for the user's review · **Follows:** `2026-12-16-import-command-design.md`
(`loghorn import`, merged to `main` as `8fcd6c7`). Not in scope here: CI
capture (`loghorn collect`, issue #40, its own spec).

## Why

A stored import is a large, finished batch. One build's CI telemetry is
about 212 MB of JSON across ~2,000 files, and 14 MB once in an archive's
Parquet. Today an import's rows go through the store into the hot table and
stay there until midnight, so 20 builds a day hold ~4 GB of JSON's worth of
rows in `loghorn.duckdb`, and the file keeps that high-water size after the
midnight archive deletes them. Nothing is ever added to an imported job, so
its rows can go to Parquet at once, without passing through
`loghorn.duckdb` at all.

Two problems found along the way are fixed too: an import can **block live
records** (Part 1), and it shares the store's time state with live records
(below).

## Goals

- An import's rows never enter `loghorn.duckdb`; only their small
  `_instances` and tallies rows do. A 212 MB build leaves ~14 MB in
  `duckdb-archive/` and nothing else once published.
- An import's memory stays within DuckDB's memory limit (its rows are on
  disk, in a scratch file, not in RAM).
- An import never holds the writer while it compresses, and no live
  `Store.Add` blocks or is skipped because an import is running.
- What `import` relies on keeps working: a stored job is visible to its
  dedup query as soon as its request is answered, and a crash at any point
  loses no row and counts none twice (except a request cut off partway; see
  Known limitations).

## Non-goals

- Reading OTLP JSON Lines artifacts and downloading them (#45; #40
  covers producing them). Their rows take this design's path once stored.
- Storing metrics (they stay discarded).
- `-temp` imports: an in-memory store with no archive; unchanged.
- Changing what an `_id`'s day means.

## Anti-goals

- Live records delayed or skipped because of an import.
- Rows lost or duplicated, or tallies and `_instances` counted twice, after
  a crash.
- A day ending with dozens of archive files that never merge.

## What the code does today (facts this design rests on)

1. **An `_id` is `day << 32 + n`**, `day` the local arrival date and `n` a
   per-day counter (`internal/store/store.go`, `add`). Code depends on the
   day half (`archiveDay`/`closedDays` select `_id` ranges of a day, expiry
   cuts at `cutoff << 32`, `dropInstances` deletes by day ranges, `dayOf`),
   on uniqueness (export keeps one row per `_id`; the commit check counts
   distinct ids; reads skip archived ids still hot), and on the counter:
   after a restart `MaxSeq(day)` (`duckstore/read.go`) takes the largest
   stored `n` of the day and numbering continues above it. An old run
   imported with `-gh-since` is therefore kept `keep-days` from the day it
   was imported (kept on purpose).
2. **`Store.add` holds `s.mu` while it numbers, times and hands a record to
   the engine**, so records reach the writer in id order and in order with
   `SetTime`. `Engine.Add` skips a record when the queue (`MaxQueue`
   200,000) is full; `Engine.AddWait` waits for room, and so waits holding
   `s.mu`, blocking every live `Store.Add` behind it. A blocked OTLP request
   can time out in the sender's SDK, which then drops the batch.
3. **`writeTx`** (`duckstore/writer.go`) stores a batch's rows, tallies,
   `_instances` rows and test relabel in one transaction, using the
   writer's `indexer` (`instances.go`): writer state under `wmu`, with
   caches of pid sessions and test marks that assume "only this writer
   marks a test, so a cached false stays right".
4. **Tallies and `_instances` are additive upserts** (`insertTallies`,
   `saveInstances`: `ON CONFLICT … n = n + excluded.n`, min/max of times and
   ids). Applying a batch's rows twice counts them twice.
5. **Every query reads every part.** `rebuildViews` (`tables.go`) unions
   each `e.parts` catalog's records, `_fields` and `_instances` with the
   archive's files. Parts are attached DuckDB catalogs (`part{alias,
   writable, file}`).
6. **`commit`** (`commit.go`) writes files as `.tmp`, checks them against
   their sources, journals (`commit-<gen>.json`), renames, then under
   `schemaMu` swaps the listing and rebuilds the views; `recoverCommits`
   finishes or undoes it at the next open. Its export and check run on the
   writer's connection `wc`.
7. **At midnight `archiveDay`** replaces every current single-day file of
   the closed day, of either tag, with one `.app.` and one `.test.` file.
   But it runs only for days with hot rows in the file part (`closedDays`
   reads `e.dest`), so a day that has only import files is never collapsed
   by it.
8. **A day's single-day files can't coexist today.** `markSuperseded`
   (`superseded.go`, rule 1), run at every open, marks every single-day file
   of a day superseded when another single-day file of that day, of any tag,
   has a higher gen, because every `archiveDay` replaces them all. Superseded
   files aren't read, are evicted first, and make `_instances` rebuild.
9. **The cap evicts test files first** (`capVictim`), keeping only the
   single newest test file; it and expiry run from `archive()`, which runs
   at midnight **and at open**. Gens come from `nextGen`, writer state.
10. **`seqUnread` = 2³¹** (`store.go`): when a day's stored ids can't be
    read, live numbering starts there.

## Approaches considered

- **A. Store through the writer, then archive the import's rows.** Every
  invariant of fact 3 holds untouched, but the rows are compressed twice,
  pass through `loghorn.duckdb` (bloating it to a batch's size), and the
  writer is held for the 2–3 s export of each batch.
- **B. Build each batch in a scratch DuckDB file and publish it as Parquet
  (chosen by the user).** The import has its own connection, scratch file
  and indexer; it compresses off the writer; only a short final step takes
  the writer's locks. Costs: an import-owned indexer, id blocks taken from
  the live counter, and a publish step whose side-table upsert must apply
  exactly once.
- **C. Rewrite one file per day at each import.** Rejected: quadratic
  rewriting, and fact 7 already merges a day's files once.

An in-memory scratch table was rejected for B: a large import would hold
gigabytes in RAM. A scratch *file* keeps the rows on disk, gives its space
back when deleted (unlike `loghorn.duckdb`), and, attached to the engine's
DuckDB instance, shares its one memory limit.

## Part 1 — waiting producers never block live records

Still needed under B: spool adoption, replays and the text upgrade use
`Store.AddWait` too. The wait moves before `s.mu`, as a reservation, and
stops at half the queue; fact 2's ordering rule is kept.

- **`Engine.Reserve()`** (new) waits on `e.cond`, holding only `e.mu`, until
  `len(e.queue) + e.reserved < e.maxQueue/2`, then increments `e.reserved`.
- **`Engine.AddReserved(r)`** (new) appends without waiting, decrements
  `e.reserved`, never skips. **`Engine.Unreserve()`** releases an unused
  reservation.
- **`Store.add` with `wait`** calls `s.e.Reserve()` before `s.mu.Lock()`,
  then numbers, times and calls `AddReserved` under `s.mu` as today
  (releasing the reservation if it returns without a put).
- `Engine.Add` (live) is unchanged and skips only at `maxQueue`, so live
  records keep at least `maxQueue/2` slots, less one per concurrent waiting
  producer.
- **Tests:** with a small `SetMaxQueue` and a held writer, producers
  saturating `Store.AddWait` leave live `Store.Add` calls returning without
  blocking and queued, not skipped, until live records alone fill the other
  half; the existing id-order and `SetTime`-order tests pass with a
  saturating producer alongside.

Part 1 is independent of Part 2 and lands first, as its own change.

## Part 2 — imports build Parquet in a scratch file

### Ids: imports take blocks from the live counter

Imports number from the same per-day counter as live records, so ids follow
arrival across both. Readers that take the highest id as "latest" keep
their meaning (the user's choice: an import just run is the newest thing,
and a live run after it is newer again): `store/facets.go` (`laterFirst` at
:129 and :212, `DefaultFocus`'s `max(last_id)` at :228, the latest
environment at :255) and `Engine.Context` (`read.go:280`, a log's
neighbours by `_id`) are unchanged. No cursor-style "ids above the last
seen" read was found in Go or the web UI's JavaScript.

- **`Store.TakeIDs() (day, first, n int)`** (new): under `s.mu`, picks the
  day as `add` does for `liveDay` (`max(DayNumber(now), s.liveDay)`, never
  back, so imports and live records agree on today), seeds that day's
  counter as `add` does (`readSeq` the first time a day is used), advances
  it by **`importIDBlock` = 4,096** and returns the block. That step is all
  an import holds `s.mu` for.
- **A block lives for one import request at most.** Each request numbers
  from blocks of its own (concurrent requests never share one), takes the
  next block when one runs out, and drops what is left when the request
  ends. So every request starts above every id already given out, and a
  live run that began before it can't sit above it; a live run that starts
  during a long request interleaves with it, as arrival order says. A
  block whose day differs from the day `TakeIDs` would now return is dropped
  too (the sink compares on each new block; a request across midnight
  numbers its later records in the new day).
- **Gaps are allowed.** The unused end of a block, and a block whose batch
  was lost in a crash, hold no row. The builder confirms that no reader
  needs a day's ids to be contiguous (none known: the export's dedup, the
  commit check's distinct count and the hot anti-join need only
  uniqueness).
- **Startup order.** At open, recovery re-attaches every scratch file left
  by a crash **before** `open.go` seeds today's counter with `MaxSeq`
  (`all_records` includes attached import parts), so numbering resumes
  above every id in them; a later day's `readSeq` reads the same views.
  Test: crash with a scratch part holding ids, reopen; the next live id and
  the next block are above them.
- **A scratch file that can't be attached fails the open**, naming the
  file, as `ready` fails it when it can't read a day's ids
  (`open.go:116-123`). Going on without it would let new blocks reuse its
  ids, and a later open that did attach it would lose rows to the export's
  one-row-per-`_id` rule.
- `seqUnread` (fact 10) is unchanged: imports and live records share one
  counter, so nothing else can collide with it.
- **A day's import files cover id ranges that live ids fall inside.** That
  only matters to the per-file filter of "Read cost" below, which narrows
  by the hot ids inside a file's range.

### Order of a multi-run import

The last run stored becomes "latest", so an import of several runs must
store them **oldest to newest** (the user's requirement). Within one
request ids follow the order the lines arrive in, which for artifact files
(#45) need not be time order; only the order across runs matters here.

Today `storeSince` (`cmd_import_store_gh.go:118`) goes **newest first**, on
purpose: `-gh-max-mb` and GitHub's rate limit can end a window early, and
newest first keeps the newest runs; importing again goes on with the older
ones. **The user's choice: download newest first, store oldest first.**

- `storeSince` keeps its loop as it is (newest first, the `-gh-max-mb`
  budget, the dedup check that skips jobs serve has, the rate-limit stop),
  but each run's job logs and spans go to a temporary folder
  (`os.MkdirTemp`, removed when the command ends, whatever the outcome)
  instead of to serve.
- When the loop ends, for any reason, the downloaded runs are sent to serve
  **oldest first** (by run creation time), each through `storeJob` as
  today, with its root span. A rate-limit or budget stop therefore stores
  every run downloaded so far, and the message still says how many were
  left.
- Costs, accepted: the window's raw job logs sit on the importing machine's
  disk until the command ends, and nothing of the window is visible in
  loghorn until its downloads finish. A failure while sending leaves the
  runs not yet sent unstored; importing again downloads them again (the
  dedup check skips what was stored).
- Known limit: when an early stop is resumed by a second import, the older
  runs that import stores arrive later and are "latest" until the next live
  run or import. Arrival order can't avoid that.
- A single-run import is unchanged. `-temp` imports (`tempSince`, also
  newest first) are out of scope.

### The scratch part

An **import part** is a scratch DuckDB file,
`<data dir>/duckdb-import/import-<n>.duckdb` (the same disk as
`duckdb-archive/`), attached to the engine's instance under its own alias
and created with the same three tables as the file part (records, `_fields`,
`_instances`, from the existing DDL).

- It is in `e.parts` while open, with a new **`imported`** flag, so every
  view reads its rows at once (fact 5): `import`'s dedup query and the web
  view see a job as soon as its request is answered, as with hot rows
  today. Of the other loops over `e.parts`, these skip imported parts:
  `hotIDs`/`hotDays` (its ids are never in a listed file while it is open,
  so they need no anti-join and don't make a day hot), `applyFill` (it
  must never UPDATE the scratch file over `wc`), and `expireTallies`.
  These include them: `MaxSpanDuration` (`spanbound.go:23`; leaving them
  out could make the aggregate's time bound too narrow) and `closeFiles`
  (`files.go:202`), which checkpoints them too, after the graceful stop's
  publish, so a part left unpublished is whole on disk for the next open.
  `dropInstances` already skips parts that aren't file-and-writable;
  `closedDays` and `relabelHot` use `e.dest` only. The builder lists every
  loop over `e.parts` on the branch's base and places each one.
- Readers see a batch either in its import part or in its published files,
  never both and never neither: the swap happens in one `rebuildViews`
  under `schemaMu`.
- At most one import part is open for appends at a time; concurrent import
  requests append to it under the sink's mutex. A part being published is
  closed to appends; new appends open the next one.

### The import sink

**`Engine.Import() *ImportSink`** (new, `duckstore`) returns the open sink,
creating its part when none is open. It has its **own connection**
(`e.db.Conn`, never `wc`), its **own indexer** and its **own time state**.

- **`ImportSink.Add(r record.Record)`** buffers; a buffer of `maxBatch`
  records is written by **`writeTx` run against the import part, the sink's
  connection and the sink's indexer** (refactor: `writeTx`, `appendRows`,
  `saveTallies`, `saveInstances`, `relabel` take the connection and indexer
  instead of using `e.wc` and `e.ix`). Rows, tallies, `_instances` rows and
  the relabel of the batch land in the import part in one scratch
  transaction.
- The sink's indexer is `newIndexer(load, loadTest)` with the same loaders,
  changed to take a connection (`loadSession` and `loadTest` query on
  `e.wc` today, which from the sink would run inside the writer's open
  transaction). They read `all_instances`: the live tables, the archive and
  open import parts. Its caches cover only the import's processes.
- **`ImportSink.Flush()`** writes the buffer and returns once committed;
  `handleImport` calls it before answering, in place of `Store.Flush`.
- **Write failures stay inside the import.** `writeRows`' fallback (since
  `9c8c4fb`: a refused record is tried in `e.mem`, and `fileFailed` moves
  the whole session to memory; `probe` runs on `wc`) is never used for a
  scratch part. The sink's rule: a batch the scratch part refuses is
  retried one record at a time on the sink's connection; a record refused
  alone is skipped and counted in the request's result, and the request
  fails if a probe of the scratch part fails too (the file, not a record,
  is at fault). Neither case calls `fileFailed` or touches `e.dest`. Each
  buffer is its own transaction, so a request that fails on a later buffer
  keeps the buffers before it (see Known limitations).
- **The sink takes `record.Record`s**, whoever made them: the recorder's
  lines today, and already-normalized records (OTLP logs and spans from
  artifacts, #45) through the same `ImportSink.Add`.
- **Time state.** A record with no time takes `received` (serve passes
  `Now()`), else the sink's previous time, as `Store.add` does, but from the
  sink's own `last`, never the store's: shared, a `-gh-since` import would
  time live untimed records with months-old times and give imported records
  live times (a bug on `main` today). A time that doesn't fit
  (`TimeFits`) is stored untimed, as `Store.add` does.
- **Numbering and app key:** `r.Seq = day<<32 + n`, `day` and `n` from the
  request's current block (`Store.TakeIDs`); `AppKey` falls back as
  `Store.add` does.
  These live in a thin `store`-side wrapper so the store's rules stay in one
  package; `recorder.Options.Store` (`*store.Store` today) becomes an
  interface the wrapper satisfies, or a second field for imports (the
  builder's call).

### Publishing a batch

**When:** as soon as the open part's `_raw` bytes reach
**`importBatchBytes` = 256 MiB**, checked after every buffer the sink
writes, not only at the end of a request: the part closes to appends and
publishes in the background, and the request goes on in the next part (an
artifact can make one request larger than a batch). A part is therefore at
most `importBatchBytes` plus one buffer. Otherwise **30 s** after the
last import request ended with none running; and at a graceful serve stop.
So a 212 MB build makes about one file, and a 20-build day about 20 until
midnight collapses them (fact 7).

**`Engine.PublishImport(part)`** (new). Step 1, the slow one, runs on the
sink's connection, off the writer; steps 2–3 take `wmu` and `schemaMu` and
are short (renames, a sync, a small upsert).

0. **If the file part has failed** (`e.failed`: live records have moved to
   memory), don't publish: warn once, keep the part attached (its rows stay
   readable this run), and leave the scratch file for the next open's
   recovery.
1. Close the part to appends. For each (arrival day, tag) with rows, export
   a gen-less `import-<n>.<day>.<tag>.parquet.tmp` from the part
   (`exportParquet`, refactored to take a connection), and check the files
   against the part's rows (`writeCommit`'s checks, same refactor). The
   commit each file carries under `kvCommitKey` has no gen yet: an import
   file carries `{Import: <scratch name>}` with `Gen` 0 and no `Files`, its
   gen being in its name and its full commit in the journal. The only
   non-test reader, `migrate.go:276`, copies the value through unchanged;
   the builder confirms nothing else needs `Gen` from it.
2. Under `wmu` and `schemaMu`, **take the gen** from `nextGen` (writer
   state, as for every commit), write the journal (`commitMeta` gains
   **`Import string`**, the scratch file's name), rename the files to
   `records-<day>.<tag>.i<gen>.parquet`, sync, and mark the journal
   `Published` (as `commit` does). Nothing is replaced: earlier files of
   the day stay (see "A day's import files" below). Taking the gen here, not
   before the export, is what keeps a publish from being lost at midnight:
   `Archive` holds `wmu` from start to end (`archive.go:243`), so an
   `archiveDay(D)` or a merge either finishes before this step (and the
   import file's higher gen is not superseded by it) or starts after it,
   with the import file already in its listing. Test: `archiveDay` of the
   batch's day commits between steps 1 and 2; after a reopen the import's
   rows are read exactly once.
3. Still under both locks, in **one DuckDB transaction on `wc`**:
   upsert the part's `_fields` into the file part's `_fields` and its
   `_instances` into the file part's `_instances` (the same `ON CONFLICT`
   rules as fact 4, as `INSERT … SELECT` from the attached part), and insert
   a `_meta` row **`import-applied:<gen>`**; commit. Then remove the part
   from `e.parts`, add the files to the listing, `rebuildViews`, and bring
   the writer's indexer up to date: every process the part marked a test
   becomes `tests[k] = true`, and cached pid sessions for pids the part
   touched are dropped (the loaders re-read them), restoring fact 3's
   assumption.
4. Detach and delete the scratch file, delete the journal, then delete the
   `_meta` marker.

**Recovery at open**, extending `recoverCommits`, and run **before**
`noteSuperseded` and `EnsureInstances` (a rebuild of `_instances` from the
listed files before step 3 would count the side rows twice):

- A journal with `Import` whose files aren't all present and that isn't
  marked `Published`: undone as today (its files deleted); the scratch file
  is re-attached as an import part and published at the next trigger.
- **All files present, or marked `Published`:** the batch is published.
  (Today's rule for an ordinary journal, "all files present means complete,
  delete the journal", would here leave a scratch file with no journal,
  published a second time.) Then: no `import-applied:<gen>` marker → step
  3 from the still-present scratch file, then step 4; marker present →
  step 4 only.
- A gen-less `import-*.parquet.tmp` with no journal: a crash in step 1;
  deleted (its scratch file is re-published).
- A scratch file with no journal: an unpublished batch; re-attached as an
  import part and published at the next trigger.

Because the scratch file is deleted only after the marker commits, and the
marker commits in the same transaction as the upsert, the side rows apply
exactly once.

### A day's import files

Several import files of one day must stay current together, which fact 8
forbids today.

- **Names:** an import file is `records-<day>.<tag>.i<gen>.parquet` (`i`
  in place of `g`; same gen sequence). `parseArchiveName` and
  `archiveFile` gain an `imported` flag.
- **`markSuperseded` rule 1 narrows:** a single-day file of day D is
  superseded by a higher-gen single-day file of D **that is not an import
  file** (only `archiveDay` and its collapse, below, replace a day's
  files). An import file never supersedes anything; an import file
  published after `archiveDay(D)` (a part open across midnight) stays
  current beside that day's archive, holding disjoint rows. Rules 2–4
  apply to import files as to others.
- **Closed days collapse even without hot rows.** `archive()` also runs
  `archiveDay` (no hot rows) for each closed day with more than one current
  single-day file of a tag, so a day of only imports still ends as one
  file per tag (fact 7's rewrite, once). Without this a 20-build day keeps
  20 files until the weekly merge, which caps a merge at 128 MiB.
- **The cap spares today's files.** `capVictim` never picks a file whose
  last day is today, nor an open import part, at open or at midnight; if
  nothing else may go, it warns as it does now. Otherwise a restart while
  over the cap would evict today's earlier imports and their `_instances`
  rows, and `import` would store those jobs again.

### What stays as it is

- Tallies key on the arrival day from the id; unchanged.
- Expiry, the cap and the merge still run only from `archive()`, never
  from a publish. The archive can be over its cap until the next midnight
  by a day's imports (~280 MB on a 20-build day). Open scratch files are
  outside the cap; each is bounded by `importBatchBytes` plus one buffer
  (see "When" above).
- `-temp` imports.

### Read cost of today's files (measure, then decide)

`archiveSelects` reads every file whose day has hot rows behind
`_id NOT IN (<all hot ids>)`. Today always has live hot rows, so every
import file of today takes that anti-join on every query (open import
parts' ids are not in it, above). With ~20 files on a 20-build day this is
likely small, but it is new on the common path. The plan's first Part 2
task measures 20 files of ~14 MB beside 200,000 live hot rows, timing `import`'s dedup query and a web-view page query with and
without the filter. Over **50 ms** added to either, a task narrows the
filter per file to the hot ids inside that file's `_id` range (bounds from
its Parquet statistics); under it, the measurement is recorded.

## Known limitations

- **A request cut off partway keeps what it stored.** A request writes in
  buffers of `maxBatch` records, each its own transaction, and a buffer may
  be published before the request ends. A job's span, the dedup marker, is
  sent last (`storeGHRun`), so importing again stores the whole job and the
  rows of the earlier buffers are then there twice. `main` has the same
  limit and says so (`storeFailure`, `cmd_import_store_gh.go:369`). The
  goal "a crash loses no row and counts none twice" holds for every request
  that was answered; a request cut off partway is this exception.

- **A test mark relabels only its own request's rows** (since D-068; before,
  every row in its import part). `relabel` reaches rows in the part being
  written, not rows already published or hot. The
  import tags GitHub records as tests up front, so this matters only for an
  imported process marked a test by a later batch.
- A batch crossing midnight makes files for both arrival days, each
  published together.

## Done when

- Part 1's tests.
- Importing the same 212 MB build five times on one day: `loghorn.duckdb`
  grows only by `_instances` and tallies rows (well under 1 MB);
  `duckdb-archive/` gains ~14 MB per import; `duckdb-import/` is empty once
  the batches are published; peak RSS stays within the memory limit plus
  Go's own; the second to fifth imports skip every job.
- During those imports a live run on the same serve loses no record and its
  `Store.Add` calls never block longer than they do with no import.
- A query issued right after an import request's 200 sees its rows, and
  again after its batch is published.
- A crash at each step of `PublishImport` (the `stopCommitAfter` hooks,
  plus new ones around steps 2, 3 and 4) leaves, after the next open, every
  row exactly once and tallies and `_instances` counted once.
- After the day is archived, that day has one `.test.` file.
- Decisions recorded in `docs/DECISIONS.md` from D-058 (D-057 is the
  last on `main`): waiting producers reserve queue room outside `s.mu`;
  imports publish from scratch files, numbering from blocks of the live
  counter so ids follow arrival.
- After an import, the web view's default focus is the import's newest run,
  including a second import after a live run that followed the first; a
  live run that starts later takes the focus back.
- A `-gh-since` window of several runs stops early on `-gh-max-mb`: the
  newest runs are the ones stored, in oldest-to-newest id order, and the
  temporary folder is gone afterwards.
- A restart mid-day with import files and open parts present keeps them
  all current (no superseded warning, no `_instances` rebuild, no cap
  eviction of today), and a day of only imports ends as one file per tag.

## Claude's calls (for the user to check)

1. Part 1 keeps the ordering rule and adds a reservation step before
   `s.mu`, rather than relaxing the order.
2. Imports take id blocks of 4,096 from the live counter (the user chose
   arrival as "latest"; this replaced an earlier split of each day's range,
   which put every import above the day's live ids). A block lives for one
   import request at most, so a later import is always above earlier live
   runs. `TakeIDs` picks the day as live records do. Gaps are allowed. A
   scratch file that can't be attached fails the open.
3. Open import parts are attached and in the views, so dedup and the web
   view see imported rows before they are published.
4. One open scratch part shared by concurrent import requests; 256 MiB
   batches; 30 s idle; publish at graceful stop.
5. The side-table upsert applies exactly once through a `_meta` marker
   written in the same transaction, with the scratch file kept until then.
6. The cap and expiry run only from `archive()`, and the cap never evicts
   today's files.
7. The per-file read filter is measured first and narrowed only past 50 ms.
8. Import files get their own name (`.i<gen>`), narrowing `markSuperseded`
   rule 1 so they coexist; closed days with several files collapse even
   without hot rows.
9. Recovery re-attaches scratch files before today's counter is seeded.
10. Import parts are flagged and skipped by `hotIDs`/`hotDays`,
    `applyFill` and `expireTallies`; `MaxSpanDuration` and `closeFiles`
    include them.
11. Import recovery treats "all files present" as published and runs
    before `_instances` can be rebuilt.
12. A publish takes its gen under `wmu`, after the export, so a midnight
    archive or merge can't supersede it (found by the #45 session).
13. A scratch-part write failure skips the bad record or fails the
    request, never moves live records to memory; no publish while the file
    part has failed.
14. The batch size is checked after every buffer, not only at the end of a
    request.

## Left to the builder

- Whether the import path's `writeTx` is a refactor of the writer's (one
  function, connection and indexer as parameters) or a sibling; one is
  preferred.
- The recorder's interface change.
- Where the publish trigger lives (serve or engine) and its test clock.
- Whether `importBatchBytes` and the idle time become settings.
