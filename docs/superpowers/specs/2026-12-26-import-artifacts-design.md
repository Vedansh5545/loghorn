# Import a GitHub run's telemetry artifacts — design

**Date:** 2026-12-26 · **Status:** built 2026-12-26 ·
**Issue:** #45 · **Follows:** `2026-12-21-collect-command-design.md` (what
the files promise) and `2026-12-20-import-archive-design.md` (where imported
rows go)

## Why

The `loghorn-ci` action leaves a CI run's logs, spans and metrics as
artifacts (#40). Nothing reads them back: `loghorn import -gh-run` stores the
job logs and a trace made from the job list, but not the telemetry the tests
sent. This makes `import` fetch and store it.

## Goals

- `import -gh-run` and `import -gh-since` also store the logs and spans in
  the run's artifacts, as test data.
- `import` reads the same files from a folder on disk.
- Importing twice stores nothing twice, and an import cut off partway is
  mended by running it again.
- A record that reached both the job log and an artifact is stored once,
  where that can be told for certain.
- The default limit holds: no run or artifact, however made, downloads or
  unpacks more than `-gh-max-mb`.

## Non-goals

- Storing metrics. They are counted and skipped, with a message.
- Removing repeats *inside* a capture. Records alike in every field can be
  real events (an app logging in a loop), and the live receiver keeps them.
- Tying an artifact to its job. An action can't read its job's ID or display
  name (D-056), so telemetry is tied to the run.

## Decided by the user

- Everything from GitHub is test data (D-046).
- `-gh-since` fetches artifacts too, and a flag turns artifacts off.
- Duplicates are discarded where possible.
- Artifacts are found by being attached to the run, and telemetry by what is
  in the files, not by names; telemetry of all the run's jobs is taken,
  whichever job logs are imported (#45).

## What was checked

1. `gh api repos/…/actions/runs/<run>/artifacts` lists each artifact's `id`,
   `name`, `size_in_bytes`, `expired` and `created_at`; `total_count` pages it
   as the job list does.
2. `gh api …/actions/artifacts/<id>/zip` writes the zip to stdout unchanged
   (gh 2.108), with no escape-sequence refusal.
3. `-H "Range: bytes=<from>-<to>"` reaches the storage behind it and gets
   just those bytes (206). A suffix range (`bytes=-65536`) is **ignored: the
   whole file comes back**. So the range must be worked out from
   `size_in_bytes`, and the reader must check how much it got.
4. In this repository a release build uploads five artifacts of 25 to 35 MB
   with no telemetry; a `loghorn-ci` artifact is about 3 KB. Downloading
   everything to look inside would spend 150 MB a run on nothing, and a
   `-gh-since` window would reach the limit before its telemetry.

## Commands

```
loghorn import -gh-run ID [-gh-all-jobs] [-gh-no-artifacts]
loghorn import -gh-since TIME [-gh-no-artifacts]
loghorn import DIR
```

- **`-gh-no-artifacts`** (new): don't look for artifacts. A usage error with
  `-gh-job`, a file, a folder or stdin.
- `-gh-job` imports one job's log, as now, with no artifacts: which artifact
  is that job's can't be told.
- **`-gh-max-mb`** is now allowed with any `-gh-run` import. Its help says
  "job logs and artifacts".
- **A positional that is a folder** is searched, subfolders included, for
  telemetry files. **A file** whose first line is OTLP/JSON is read the same
  way; today it is stored as one huge record per export request. Stdin is
  unchanged.
- A folder or file is test data with `-tests`. Without it, serve decides by
  record, as for any record: a process that marks a test is test data (D-068).
  `-replace` refuses it, as today. A folder is for what didn't come through GitHub's
  download: `loghorn collect` on another machine, in a container or under
  another CI system.
- `-temp` reads the same sources into its temporary store.

## Reading telemetry

A new package, `internal/capture`, reads telemetry from a **source**: a zip
on disk or a folder. It imports `internal/otlp`, not DuckDB. It never writes a
file under a name from a zip; entries are read in place, as streams. In a
folder it reads regular files only and follows no links.

- **Is it telemetry?** A file is telemetry when its first line begins a JSON
  object whose first key is `resourceLogs`, `resourceSpans` or
  `resourceMetrics`. That is what `collect` and the OTel Collector's file
  exporter write. Anything else is ignored. A `*.collect.json` file with
  `"version": 1` is a summary. Learning what a zip's entries are reads at
  most 256 MiB of it (or its own size, if larger), since entries can share
  their bytes; past that it counts as unreadable.
- **Each line** is one export request, decoded by `otlp.UnmarshalJSON` and
  mapped by the receiver's own `MapLogs` and `MapSpans`, so an imported
  record equals the one the live receiver would store. Which signal it is
  comes from the line's first key.
- **A last line with no newline** was cut off by a kill: it is ignored.
- **A line that doesn't decode, or is longer than 128 MiB** (the receiver
  takes 16 MiB bodies, and JSON is larger than protobuf), is skipped and
  counted. So is one with over 2 million objects or 8 million lists and values, which
  could zip to a few KB and take gigabytes of memory to decode. The rest of
  the file is read.
- **Metrics** are counted with `otlp.CountRecords` and dropped.

### What the importer adds

On each request's resource, before mapping, so logs and spans get it alike
(`importOne` adds the request's `Attrs` to log lines only):

- **Set, replacing what the file says** (GitHub only): `gh.artifact_id`,
  `gh.artifact_name`, `cicd.pipeline.run.id`. The first is the key every later
  step relies on, and a file can't be trusted to state it.
- **Filled in where absent** (`otlp.FillResource`): the run's
  `vcs.repository.url.full`, `vcs.ref.head.name` and `vcs.ref.head.revision`
  (GitHub only); `loghorn.run.id`, one new ID per source; and
  `service.name` where the resource names no app. The app is `-app`, else the
  repository's name, or the folder's or file's base name. An app that names
  itself keeps its name (D-046).

`gh.artifact_id` joins `testMarkKeys` and `testKeysSQL`, so every record from
an artifact is test data without another mark.

### Untrusted text

On a public repository anyone who opens a pull request can write an
artifact. Keys and string values from GitHub go through the cleaning job
logs get (`ghjob.CleanText`, D-041), line by line, so that a stack trace
keeps its line breaks. So do those of a folder or file, stored or read with
`-temp`: it may be an unpacked artifact. Names of artifacts, folders and
files are cleaned before they are printed or used as an app's name.

## Finding and downloading

For each run, after its jobs are listed and unless `-gh-no-artifacts`:

1. **List** the artifacts. Drop those already imported (see "Import
   records"). Count the expired ones.
2. **Look inside before downloading** an artifact over 1 MB. Read its last
   64 KiB by range, which holds the zip's list of files (read more if the
   list is longer), then the first bytes of up to 32 entries, likely names
   first (`.jsonl`, `.json`). The first telemetry file settles it: download.
   If every entry was looked at and none is telemetry, don't. If more than 32
   remain, download, since names decide nothing. If a range answer isn't
   the length asked for, stop reading at that length and download instead.
3. **Download** the zip to the import's temporary folder, straight to a file
   (`runGH` returns bytes in memory; this needs a variant that streams).

An artifact of 1 MB or less is downloaded without looking.

**Failures.** An artifact that can't be downloaded or isn't a readable zip is
a warning, and the import goes on, as for a job log. Expired ones are named
in one line: "2 artifacts have expired and can't be imported". GitHub's
rate limit stops the fetching, and what was fetched is stored, as today.

### The limit

`ghBudget` counts artifacts and job logs together.

- An artifact costs the larger of its download and its telemetry unzipped.
  Job logs are counted unzipped too, so the limit means one thing. The
  ranges read to look inside a large one are added, telemetry or not.
- Within a run, job logs are fetched first, then artifacts, smallest first.
- An artifact is taken whole or not at all. One whose download is over what
  is left isn't downloaded. After the download, the sizes the zip states
  for its telemetry are added up, and if they don't fit it is left out. While
  reading, no more than the stated size is read from any entry, so a zip
  that lies about its sizes can't pass the limit either.
- The warning names what was left out: "artifact x (212 MB) not read: …
  -gh-max-mb limit; import again to continue".

An artifact larger than the whole limit would be left out every time, so its
warning says to raise `-gh-max-mb` instead.

## Import records: what is stored, and what was finished

`loghorn.run.id` is on every record, so finding it doesn't say that the
capture is complete. Job imports solve this with the job span, sent last.
Artifacts have no such span, so the importer writes two small log records of
its own around each source, in the same request:

| | `event.name` | When |
|---|---|---|
| start | `loghorn.import.started` | first |
| finish | `loghorn.import.finished` | last |

Both have `otel.scope.name` = `loghorn.import`, the source's app, the import's
time, and the attributes above. The finish record's message is for people:
"imported artifact loghorn-test-1a2b3c4d: 1,204 logs, 310 spans; 42 metric
points skipped". Its attributes:

- `loghorn.import.run_ids`: the `loghorn.run.id`s it stored, as a list.
- `loghorn.import.logs`, `.spans`, `.metrics_skipped`, `.lines_skipped`.
- From each summary, if there is one, whether the capture is whole: a capture
  with no `ended`, or a nonzero `refused_requests`, `cut_off_requests`,
  `failed_writes` or `spans_missing_parent`, makes the finish record a WARNING
  that says so, and prints the same line.

**The check.** One query a command reads the start and finish records through
`/api/sql`, by `otel.scope.name`, which is a stored column. It reads the other
keys from `attributes` by JSON path, because a store that never held them has
no such columns. Then:

| Found | An artifact is |
|---|---|
| finish | already stored: not downloaded |
| start only | cut off: imported again, then its partial copy deleted |
| neither | new |

- **An artifact with no telemetry** gets a finish record too, at DEBUG, with
  zero counts. Otherwise every `-gh-since` would look inside it again.
- **The same capture from two places** (a folder made by `gh run download`,
  then `-gh-run`): while an artifact is read, a capture whose run ID is in the
  finish record of a folder or file import, and which test data holds all of,
  is skipped. The artifact's finish record is still written. A run ID that
  only another *artifact* stored skips nothing: a workflow may upload one
  capture as two artifacts.
- **A folder** has no ID of its own. It is checked by run IDs alone, those of
  the finish records of both modes (D-068). A finish record has the mode the
  import was given, not that of the records, so for each one in app data a
  second query asks which of its captures test data holds. With `-tests` a
  capture is stored when test data holds none of it, and an artifact's also
  when app data holds a part: an app-mode copy must not keep the run out of
  test data. Without `-tests` it is stored when neither mode has it. Files
  with no run ID are stored again each time, as a plain file is, and a folder
  import cut off partway leaves its partial copy, as a file import does. The
  error says so.
- **The records go away with the data.** They are in the same request, so the
  same days expire them.
- **They can't be forged.** A record *inside* a source with the scope
  `loghorn.import` is dropped and counted as skipped. A job log can print such a
  line, but records from job logs always carry `gh.job_id`, and the check
  ignores those.

The job check gets the matching guard: a span that carries
`gh.artifact_id` never counts as a job's marker, since job span IDs can be
worked out from the job's number.

### `-replace` and partial copies

`sock.ReplaceRequest` and `duckstore.Replaced` gain **`ArtifactIDs`**.
`findReplaced` selects logs and spans by the resource's `gh.artifact_id`, below
`Before`. It reads only from each start record's `_id` to the finish record
after it, or, for a copy that was cut off, to the end of the day after
(a request can cross midnight), in bounded `_id` ranges as for jobs.

It is used for artifacts found cut off, and for all of a run's artifacts under
`-replace`. The new copy is stored first, as for jobs (D-060). An artifact that
has expired leaves the stored copy alone.

## A record in both the job log and an artifact

An app that prints JSON logs and also exports them puts each record in both.
The artifact's copy is kept, because it has the resource and the scope.

- As an artifact is sent, each log record gives a key: its
  time cut to the millisecond, its message (cleaned), and its span ID.
- A job-log line is dropped when it is a JSON object with a **timestamp of its
  own**, a message **and a span ID**, and its key matches one not yet used up.
  Matches are one for one: three records and four lines leave one line.
- Plain text is never dropped, nor a line without a span ID. GitHub's stamp
  is the time the line was printed, not the record's, and messages repeat, so
  a match there would be a guess that could lose a real line.
- **Artifacts are sent before job logs**, and only the keys of an artifact serve
  has confirmed stored count. So one left out by the limit removes no lines,
  and a failure partway can't leave a line dropped for a record that was
  never stored.
- The summary says how many: "; 1,180 job-log lines also in an artifact, not
  stored twice".

Keys are kept as 64-bit hashes with counts: about 40 MB for a million
records.

## Sending

One import request per source, through the existing `POST /api/import`: log
records as `{"line": …}`, spans as `{"span": …}`. The body format doesn't
change. serve stores them through `store.ImportRequest` (D-059).

`fetchGHRun` gains the artifacts; `sendGHRun` sends a run's artifacts, then
its jobs, then its root span. `-gh-since` keeps its order: newest first to
fetch, oldest first to store.

`-temp` has no import records and no check: its store starts empty. It uses the
same reader, limit and duplicate rule.

## Output

All on stderr, as now:

```
loghorn: artifact loghorn-test-1a2b3c4d: 1,204 logs, 310 spans (8.1 MB); 42 metric points skipped (loghorn stores no metrics)
loghorn: run 51863274813: stored 3 jobs (2.1 MB, 9,310 records, 41 spans) and 1 artifact (1,204 logs, 310 spans); 2 artifacts already stored
```

A run with no telemetry artifacts prints nothing about them. A folder with
none is an error (exit 1): "no telemetry in DIR: import looks for OTLP/JSON
files, one export request per line, as 'loghorn collect' writes them".

## Alternatives rejected

- **Dedup on `loghorn.run.id` alone** (as #45 first said): a half-stored
  capture looks finished.
- **Compare stored counts with the file's:** needs the download each time.
- **A table in the database for finished imports:** a second place to expire,
  and a query can't see it. As records they are visible, and need no schema.
- **Trust artifact names, or `loghorn-` first:** #45 decided against names,
  and the action lets a workflow choose its own.
- **Download everything:** see check 4.
- **Drop all identical records:** deletes real events.
- **Match plain job-log text by message:** repeated lines are common in CI
  logs, so it would drop the wrong ones.

## Known limits

- A job log stored *before* its run's artifacts keeps its duplicate lines.
  `-replace` stores both again and drops them. The same goes for a job log
  stored *after* them by a later command (`-gh-run`, then `-gh-all-jobs`).
- A log line printed without a span ID stays beside its artifact copy.
- Records that `loghorn run` sent to a `collect` are stored with the line as
  the message; the run's input settings are not applied.
- A capture's `loghorn.run.id` is the file's word. A folder or file import is
  skipped when any earlier import lists its run ID; an artifact is skipped
  only when a folder or file import does. So a hostile artifact could name
  another capture's ID and have a *folder* with that one skipped, which says
  "already stored". Fetched by `-gh-run` or `-gh-since`, it can't hide another
  artifact. Imported as a folder or file that is stored as test data, it can, and so can a
  folder that holds only part of a capture: the artifact is then marked
  finished, a partial copy of it is deleted, and only `-replace` stores it,
  while GitHub still has it.
- A capture held by two artifacts is stored once for each.

## Done when

- `import -gh-run` on a run of this repository's `action` workflow stores
  each `telemetry-*` and `loghorn-*` artifact's logs and spans as test data,
  and `query -tests` finds them; the same command again downloads no artifact.
- On a release run, no artifact over 1 MB is downloaded whole, and the
  second import makes no range request.
- An imported record equals the one the live receiver stores for the same
  request, apart from the attributes added here (a parity test over
  `MapLogs`/`MapSpans` output).
- An import stopped after its first committed batch, then run again, leaves
  every record once (test with more than one batch).
- `-replace` leaves one copy of each job and artifact.
- Tests cover: a zip entry named `../x`, an entry larger than it states, a
  nested zip (ignored), a corrupt zip, a cut-off last line, a line that
  doesn't decode, a missing summary and one with `"version": 2`, a forged
  import record, a forged `gh.artifact_id`, escape sequences in values, a
  stack trace's line breaks, a range answer that is the whole file, an
  expired artifact, and the limit reached before, at and inside an artifact.
- A run's JSON job-log lines that match an artifact are stored once, one for
  one, and its plain lines are all kept.
- `TestTsMatchesTime` and the test-mark parity test pass with the new key.
- `docs/guide/ci.md`, `loghorn-ci/README.md`, `import`'s help and the test-mode
  help topic say what is imported, and decisions are recorded from the next
  free number (D-061 is taken on the `branch-row` branch).

## Claude's calls (for the user to check)

1. `-gh-no-artifacts` as the flag's name, to match the other `-gh-` flags.
2. A single OTLP/JSON file is read as telemetry too, not only folders.
3. Looking inside artifacts over 1 MB before downloading them.
4. Start and finish are ordinary log records, visible in the Logs view, one
   pair per artifact, and a DEBUG one for each artifact without telemetry.
5. Artifacts share `-gh-max-mb` with job logs, after them, smallest first.
6. The duplicate rule needs a span ID, so some duplicates stay rather than
   risk dropping a real line.
7. `-temp` reads artifacts too.
