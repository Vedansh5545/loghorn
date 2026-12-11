# Test mode: app and test data as two modes

Status: design, 2026-12-10. Decisions marked **User** were made by the user;
those marked **Proposed** are the author's calls and may be changed.

## Why

loghorn records test telemetry beside app telemetry. Today a record with a
`test.*` or `otel.resource.test.*` key is stored with `_env = 'dev/test'`,
and every other record with `dev/app`. On a real store, 7.7M of 8.0M records
(97%) are test records. The user:

> I really like the ability to include tests, but the large volume of data
> confuses LLM searches and causes all searches to run slower.

The problems:

1. **Wrong answers.** `query -sql` applies no environment filter, and favorite
   views have none, so an agent asking "what errored?" gets test failures
   mixed with app errors. All apps in the page has no focus, so it mixes them
   too.
2. **Slow answers.** Every app query also scans test rows: they share the
   Parquet files and the hot table.
3. **Eviction logic.** Per-producer files (a producer with at least 1M rows in
   a day gets its own file) and the cap's fairness rule in `capVictim` exist
   mostly to keep one noisy producer from pushing out the others' history. In
   practice, that producer is the test suite.
4. **Misclassified spans.** A record counts as a test only on its own
   attributes, so a test's child spans (DB calls, HTTP clients) land in app
   data. Measured: of 308,483 `dev/app` spans, 230,213 (75%) come from a
   process that also has test spans. Matching by trace would add only about
   1% more.
5. **A fake environment.** `dev/app` and `dev/test` mix two things into one
   value: where the code runs, and whether it is a test. Tests that run in
   staging can't be told apart from staging's app data.

Tests answer different questions from app telemetry: what failed and why,
which tests are flaky or slow, and what regressed against main. A test
usually pinpoints the problem, so it needs less multistep investigation and
different favorites.

## Goals

- **User:** The CLI has an explicit, major mode switch between app data and
  test data. Plain commands see app data only. `-tests` sees test data only.
- **User:** A record's environment is
  `<cloud.provider>/<deployment.environment.name>`. An empty provider becomes
  `local`, and an empty environment name becomes `dev`, so the all-defaults
  environment is `local/dev`. Values loghorn receives are never rewritten.
- **User:** Test mode has its own favorites, which answer test questions.
- **User:** App and test records are stored in separate Parquet files. A store
  that never receives test telemetry never has a test file.
- **User:** Eviction under the archive cap becomes simple: test files go
  first, then app files. This replaces per-producer files and their fairness
  rule.
- App-mode queries get faster on stores dominated by test data. This is
  measured, not assumed (see Measurement).

## Non-goals

- **User:** Querying app and test data at once from the CLI. There is no
  `-tests=all`.
- **User:** Classifying by trace. The process is the unit.
- Rewriting received values. A sender that sends environment name `local`
  gets env `local/local`.
- Per-producer fairness within app data (see Accepted costs).

## Anti-goals

- **User:** A separate test database. Rejected because a trace that spans both
  (an end-to-end test calling a running server) would become awkward.
- **User:** A `loghorn test …` command family, or a `querytests` command. The
  first breaks verb-first commands, and the second would duplicate flags and
  help.
- Silently mixing modes. An agent must never get test rows from a plain
  command, or app rows from `-tests`. This holds as far as the
  classification below reaches. Its known gap is rows archived before their
  process was marked as a test.
- Tying the mode to the environment. **User:** "an LLM would handle the
  environment through its own filters, whereas enabling tests needs to be a
  clear mode change."

## Constraints (from CLAUDE.md and the code)

- Focus conditions read columns only (`_env`, the vcs columns, and the new
  `_test`), never `attributes` or `_raw`. They go in the record query's
  innermost `WHERE` (`Focus.Bound`, `Relation`). `TestFocusCondParity` keeps
  `Focus.ModelCond` equal to `Focus.Bound`.
- Every archive file change goes through `commit` (journal, view swap,
  recovery). A merge must consume every current file its range overlaps
  (`mergeGroups`), or `markSuperseded` can't tell from names alone what was
  replaced.
- `Store.SQL` applies the model's core DDL, then favorite views one by one.
  The help's examples run in `TestQueryUsageExamplesRun`. `query`'s help is
  capped at 30 lines, so details go in help topics.
- Clients find serve only through its socket and `/api/session`. They place a
  focus only through `repoFocus` and `/api/focus/locate`.
- Exports go through `exportParquet` (bounded memory). Full scans over
  `attributes` must walk bounded `_id` ranges.
- `cloud.provider` has no column today. `record.Identity` reads it resource
  first, and `attrIdentitySQL` is the SQL form of that read.
  `deployment.environment.name` is a promoted column
  (`record.PromotedOf`, resource first).

## Approaches considered

| | Approach | Speed / eviction win | Cost | Verdict |
|---|---|---|---|---|
| A | CLI defaults and test favorites only | None | Small | **User:** rejected: no speed or eviction win |
| B | Mode switch, then test favorites, then split storage, built in that order | Yes, after part 3 | Medium; each part ships alone | **User:** picked |
| C | A separate test database | Yes | Traces across both become awkward; two of everything | **User:** rejected |

B is built in order so its first part helps right away. The mode switch
alone fixes wrong answers, before storage changes speed anything up.

For storing test-ness, two options were considered:
- Keep it inside `_env`, as today.
- Store it separately (**Proposed**, already told to the user, who may strike
  it at review).

Storing it separately lets a test in staging be env `gcp/staging` in test
mode, and keeps the environment a real place.

## Design

### Part 0: environment and test-ness as two columns (Proposed)

- **`_env`** (**User** for the format) is
  `coalesce(nullif(cloud.provider, ''), 'local') || '/' ||
  coalesce(nullif(deployment.environment.name, ''), 'dev')`. Both values are
  read resource first and used as received. `envOf` (Go) and `envSQL`
  (SQL) implement it. `_env` is still never NULL. A provider or name that
  contains `/` is kept as it is: the env is an opaque key, never split.
- **`_test BOOLEAN`** is a new last column in the records table, set by the
  process rule (part 1b). `env_key` stays in the model. Generated SQL and the
  model views gain `test` beside `env_key`. `checkStored` checks that `_test`
  is not NULL.
- **`_instances`** keeps its key `(kind, key, env_key)`. Its `test` column
  changes meaning from "this row's own records mark a test" to "this row's
  process is a test". Bump `instancesConfig` so existing indexes rebuild.
- **The focus gains the mode.** `query.Focus` gets `Tests bool`. `Bound` and
  `ModelCond` always emit `_test = ?`, so the mode reaches every record query
  in its innermost `WHERE`. Env stays an ordinary facet that works in both
  modes. Trace by ID (`TraceRecords`) applies no focus, so it shows both
  modes (**User**).
- **The default environment** replaces "prefer `dev/app`" (`locEnv` in
  `facets.go`, `defaultEnv` in `envs.js`). Among the current mode's rows for
  the matched worktree, it picks the newest env whose provider is `local`;
  if there is none, it picks the newest env. All environments is still a
  choice in both modes.
- **Old values** of `dev/app` and `dev/test` are read for one release:
  - **Page URL or remembered focus** (`env=`, `loghorn.focus.<app>`):
    `dev/app` means app mode and `dev/test` means test mode. In both cases
    the env is dropped, so the default applies. This goes in
    `dropLegacyFocus` / `envFromParams`.
  - **`/api/query` focus JSON** with `env` set to either value: serve maps it
    the same way, so old links still work.
  - **The old `tests=only` URL key** (already read as `dev/test`): it now
    means test mode.
  - **The CLI:** `-focus env=dev/test` and `env=dev/app` are refused with a
    message that names `-tests`. A URL handed to `query` with `env=dev/test`
    and no `-tests` is refused with exit 2, and so is `env=dev/app` with
    `-tests`.

### Part 1: the mode switch (CLI, SQL, page)

**User decisions:**
- The flag is `loghorn query -tests`. `ui` and `here` also take `-tests`.
- `-tests` replaces `-focus env=dev/test`.
- Plain `query` (including `-sql`) sees only app data, and `-tests` sees
  only test data. Under `-sql`, the `spans` and `logs` tables and the
  favorite views change meaning with the mode.
- `loghorn help tests` is a new help topic.
- When a plain query finds nothing, a hint says that `-tests` exists.
- Opening a trace by ID shows spans from both modes.

**Proposed:**
- **CLI env filter.** `-focus env=<provider>/<name>` remains a valid env
  filter in either mode (for example, `env=gcp/staging` with `-tests`).
- **`/api/query`.** The CLI sends `Focus.Tests`.
- **`/api/sql`.** It gains `"tests": bool`, and `Store.SQL` gains a mode
  argument. `modelSelect` adds `_test = <mode>` to the relation's
  condition, and `loghorn.instances` is filtered on `test`. The favorite
  views read `memory.main.spans` and `logs`, so they follow the mode.
  `loghorn.fields` should also follow the mode if that is cheap; otherwise,
  document that it covers both.
- **`/api/focus/locate`.** It takes the mode. `Store.Locate` keeps only that
  mode's `locRows` before any step runs. This matters because `run` names
  apps `<dir>-<cmd>`, so tests may sit under a different app from the
  server.
  - With no match, the step is still `none`. `noneApp` is picked among the
    mode's rows, and the focus is `r`'s own worktree in that mode, with no
    env. If the mode has no rows at all, the app is the checkout's
    directory name, as today.
  - `repoFocus` passes the mode through. `here -tests` prints the resulting
    focus. `ui -tests` opens the page in test mode.
- **The no-results hint.** When an app-mode `/api/query` or `/api/sql` returns
  zero rows and the store holds any test instance (a cheap `_instances`
  lookup), serve sets `X-Loghorn-Note`, for example `no app records matched;
  test records are separate: add -tests`. `post` already prints that header.
  Test mode gets the mirror-image hint.
- **`query`'s usage** gains one line for `-tests` and a pointer to
  `help tests`. The `focus` topic describes the new env values.
- **The page** gets an App / Tests switch beside the environment box.
  - The URL holds it as `mode=tests` (absent means app). `mode` is a new key,
    because `tests` is a legacy key.
  - The switch sits first in the header's ordered group:
    mode › app › environment › worktree (`nextFocus`).
  - `focus.js` sends the mode with every record request. Switching mode
    re-picks the env with the default above.
  - All environments now means every environment in the current mode. No
    page view mixes app and test data, except a trace.

### Part 1b: classify tests by process

**User decisions:**
- A record **marks** a test if it has a `test.*` or `otel.resource.test.*`
  key (as today), or if its `deployment.environment.name` is `test`.
- The **process** is the unit. Once any record marks a process, all of that
  process's records are test, including those that arrived before the
  marker. Spans are exported when they end, so a test's child spans usually
  arrive before the test span itself.
- The mark survives a serve restart.

**Proposed: environment and test status.** Each record keeps its own env.
Test status belongs to the process. A process's records can span several
envs (several `_instances` rows). Marking a process sets `_test` on all of
its records, whatever their env.

**Proposed: what a process is.** It is the `_instances` `(kind, key)` the
record is assigned to (`indexer.row`):
- **instance:** keyed by `service.instance.id`.
- **pid session:** used when there is no instance id. Keyed by app, host,
  service and `process.pid`, and split by `PidGap` (30 min), so a reused
  pid starts a new process. A missing host is NULL in the key, as today.
- **launch:** `loghorn.run.id` with no pid.

Records in a per-day **group** (no identity) are not a process. Each keeps
the per-record rule.

**Proposed: where the mark lives.** The mark is `test = true` on the
process's `_instances` rows, which are already persistent.

**Proposed: the writer (`writeTx`, under `wmu`).**
1. `indexer.assign` resolves each record's process.
2. A process is test if any record in the batch marks it, or if it is
   already marked. The indexer keeps a set of marked processes as writer
   state. On a cache miss, it loads the mark from `_instances`, as
   `loadSession` loads a pid session. Like the session cache, the mark
   cache changes only after `COMMIT`.
3. Records of a test process are written with `_test = true`. `row()` takes
   the flag from the indexer.
4. A **newly marked** process (one with stored rows that aren't marked) is
   relabelled once, in the same transaction:
   - In each writable part's hot `records`, `UPDATE … SET _test = true`
     where `_test = false`, `_id` lies within the process's
     `first_id..last_id`, and the identity columns match:
     - instance: `"service.instance.id"`;
     - pid session: `_app_key`, `"service.name"`, `"process.pid"`;
     - launch: `_app_key`, `"service.name"` and the run id.

     Host has no column, so the `_id` bounds stand in for it. On a
     single-user machine, the same pid on two hosts within one window is
     accepted as an edge case.
   - `UPDATE _instances SET test = true` for every row of that
     `(kind, key)`. No counts move, because env is unchanged.
5. A rollback leaves the mark cache untouched, and the next batch retries.

**Proposed: archived rows stay app.** Rows already in Parquet when their
process is first marked keep `_test = false`. This mainly affects a test
process running across midnight. Rewriting archives from the write path
would need a commit per mark under `wmu`, too high a cost for a rare case.

**Ordering.** Parts 0, 1 and 1b ship together or back to back: part 1's
promise that plain commands see no test data depends on 1b. The v5
migration (part 3) is where existing data gets the new columns. Before
part 3 ships, parts 0 to 1b need their own column step: v5 then becomes
that step, and part 3 adds v6 for the file split. Whether they land as one
version or two is left to the builder.

### Part 2: test favorites

**User decision (shown, not objected to):** favorites switch with the mode.

**Proposed: tying a favorite to a mode.**
- `Favorite` gets `Modes []string` (`toml:"modes,omitempty"`,
  `json:"modes,omitempty"`), with values `app` and `test`. Empty means
  `["app"]`, so existing `queries.toml` files keep their meaning.
  `Book.List` and `/api/favorites` take the mode and return the favorites
  whose `Modes` include it.
- A built-in that applies in both modes is one entry with
  `Modes = ["app","test"]` and keeps a single ID. These are All spans, All
  logs, both Errors and both Stack dumps. A global override is keyed by
  built-in ID, as today, so pin, `hidden` and Reset apply in both modes.
  Test-only built-ins have `["test"]` and IDs prefixed `test_`. The
  protocol built-ins (span kinds, HTTP, DB, RPC, messaging, Gen AI) stay
  app-only.
- `DEFAULT_FAV` (`columns.js`) stays `all_spans` / `all_logs`, because both
  modes have them.
- A favorite saved from the page gets the page's current mode.
- Remembered page state is kept per mode:
  `loghorn.state.<app>.<mode>.<source>`. An old key is read as `app`.
  Switching to Tests then restores test state, or opens the default
  built-in, but never an app favorite.
- The mode does not change the scope (app or global) or the rule that app
  favorites belong to `state.app`. `/api/sql` passes only the mode's
  favorites to `Store.SQL`.

**Test attributes.** Nothing in loghorn reads `test.case.*` or
`test.suite.*` today; only the `test.` prefix check and the test-run IDs
(`testRunAttrs`) use test attributes. OTel's test semantic conventions
(development status) define:
- `test.case.name`;
- `test.case.result.status`: `pass` or `fail`;
- `test.suite.name`;
- `test.suite.run.status`: `success`, `failure`, `skipped`, `aborted`,
  `timed_out` or `in_progress`.

Instrumentations vary, so each test favorite falls back when these
attributes are absent:

| Need | Preferred | Fallback when absent |
|---|---|---|
| Test name | `test.case.name` | span `name` |
| Failed | `test.case.result.status = fail` | `severity` of ERROR or worse (span status ERROR maps to it, as `span_errors` relies on) |
| Error text | `status_message`, `exception.message` | `exception.type`, or a stack from `exception.stacktrace` or events |
| Commit, branch | `vcs.ref.head.revision`, `vcs.ref.head.name` | none: the comparison views are empty without them |

A filter expresses "preferred or fallback" with `Filter.Or`. A pinned column
that no matched record holds is dropped, so pinning both is safe.

**Proposed: the test built-ins.**
1. **Test failures** (spans, samples). Failed, by the rule above. Pins:
   time, test name, suite, `status_message`, `exception.message`,
   `duration_ms`. `ShowEmpty`.
2. **Slowest tests** (spans, table). Grouped by test name, with `max` and
   `p95` of `duration_ms`, ordered by `p95`. `ShowEmpty`.
3. **Flaky tests.** Tests that both passed and failed on the same commit.
   This is an SQL view, because a table favorite has no HAVING, and
   `error_rate` reads only `severity`.
4. **Failing here, passing on the default branch.** The test's latest result
   on the current branch is a failure, and its latest result on the
   baseline is a pass. The baseline is the repo's default branch, falling
   back to `main`. The client knows the default branch from git
   (`origin/HEAD`) and passes it in. This is also an SQL view.

**Proposed: the test-mode SQL views.**
- `loghorn.test_cases`: one row per test-case span, with name, suite,
  status (using the fallbacks), error text, `duration_ms`, commit, branch,
  env, time and `trace_id`.
- `loghorn.flaky_tests` and `loghorn.test_regressions`, both built over
  `loghorn.test_cases`.

These views answer the cross-run questions in one step. `help tests` shows
each with an example that `TestQueryUsageExamplesRun` runs. Showing 3 and 4
in the page is left to the builder.

### Part 3: split storage and simpler eviction

**User decisions:**
- App and test records go to separate archive files. Test files appear only
  if there are test records.
- Per-producer files and the fairness rule are removed. Eviction takes test
  files first, then app files.
- Accepted: a noisy app can push out a quiet app's history.

**Proposed: file names.**
- New files are named `records-<first>[_<last>].<tag>.g<gen>.parquet`, where
  `<tag>` is `app` or `test`.
- `parseArchiveName` reads the third dotted part as a tag. It still accepts
  a 12-hex producer key and the untagged shared form; both are **legacy
  mixed** files.
- `archiveFile.producer` becomes `tag` (`""` for a mixed file).

**Proposed: export (`archiveDay`).**
- One commit per day writes up to two files, split on `_test`.
- `heavyProducers`, `HeavyRows`, `producerKey`, `kvProducerKey`,
  `loadProducerNames` and `arch.names` are deleted.
- The commit still replaces every current single-day file of the day,
  whatever its tag. This keeps `markSuperseded` rule 1 unchanged.

**Proposed: merge.**
- `mergeArchives` buckets files by `(tag, week)`. Mixed files are never merge
  candidates.
- A bucket that still holds a current mixed file merges nothing.
- `mergeGroups` works unchanged within a tag.
- `markSuperseded` rules 2 and 3 apply only between files of the same tag.

**Proposed: cap.** `capVictim` uses strict priority, as shown to the user:
1. superseded files, oldest first;
2. every test file except the newest, oldest first;
3. app (and mixed) files, oldest first, except the newest app file.

The newest file of each tag is never evicted. If only those are left and the
archive is still over the cap, it warns as today.

`dropInstances` deletes the evicted days' rows by `test` instead of by app
and service.

`Usage` reports bytes, oldest day and a "capped" flag per tag, replacing
`Producers`. Two places read it and must change with it:
`cmd_status_storage.go` directly, and `/api/storage` through
`internal/web/storage.go`, which serves `Usage` as JSON. `cmd_open.go` does
not read it.

**Proposed: the v5 `duckstore.Migrate` step (`SchemaVersion` 4 → 5).**

Why Migrate:
- It already has the `loghorn.migrating` marker, progress on serve's log,
  resume on the next start, and a failure that stops serve from starting.
- The version bump makes an older binary refuse the store. An older binary
  ignores `.app.` / `.test.` names, so it could later publish a file whose
  gen supersedes those rows.

What it does to existing rows, in the DuckDB file and the archives:
1. **New `_env`.** `_env` is recomputed with the new formula. The provider
   comes from `attributes` (`attrIdentitySQL('cloud.provider')`), scanned
   in bounded `_id` ranges.
2. **New `_test`.** `_test` is set by the process rule. The processes come
   from the DuckDB file's old `_instances`: every `(kind, key)` with a
   `dev/test` row is a test process, together with any process that has a
   record whose `deployment.environment.name` is `test`. Its rows are
   found by the `_id` bounds and identity columns, as in part 1b step 4.
   Unlike the write path, the migration does relabel archived rows,
   because most of the measured 75% lies there.
3. **The run index.** `_instances` is unstamped, so `EnsureInstances`
   rebuilds it. The rebuild must read `env_key` from `_env` (as it does
   now) and `test` as `bool_or(_test)`.
4. **The archive split.** Each mixed archive is split into `.app.` and
   `.test.` files, one commit per **split group**:
   - **A day:** every current single-day file of day D, both shared and
     producer files, because `archiveDay` wrote them at one gen. Splitting
     only one of them would let rule 1 supersede the rest, losing data.
   - **A merged mixed file:** it goes together with every current mixed file
     whose days overlap it, chaining overlaps as `mergeGroups` does. The
     group's rows, deduplicated by `_id`, become an app and a test file for
     each original range (the merged range and each late day), all at the
     commit's gen.
   - **Already superseded files** are never split.
   - A split is validated like an export (`compareRows`).
   - A mixed file left by a lost journal counts as superseded only when a
     later-gen tagged file's range **contains** its whole range.
   - If the step stops between groups, the mixed files that are left are
     read with a `_test` filter, and the next start resumes.

Letting mixed files expire instead (up to 60 days) was rejected. Recent
mixed files, which are queried most, would stay slow for weeks. The rewrite
is bounded by the archive's size: under 1 GB on the measured store.

**Proposed: views by mode.** `rebuildViews` builds three views:
- `all_app_records`: the hot tables filtered on `_test = false`, the app
  files, and the mixed files with the same filter;
- `all_test_records`: the same, for test;
- `all_records`: the union of both.

`relation()` reads the view for the focus's mode. These keep `all_records`:
- `TraceRecords`;
- index rebuilds;
- validation.

These views avoid relying on Parquet statistics to skip files. If
measurement shows statistics prune as fast, the builder may keep only the
`_test` condition.

**The hot table.** Split files don't speed up today's data. It lives in the
DuckDB `records` table, where rows arrive interleaved, so zone maps on
`_test` prune nothing.

**Proposed:** measure first, then split the hot table only if the
measurement calls for it. A split would mean:
- a `test_records` table in each part;
- the writer routing rows on `_test`, and moving a newly marked process's
  hot rows between the tables instead of updating them;
- `hotIDs`, `hotDays`, `closedDays` and `archiveDay` covering both tables.

### Measurement (Proposed)

Work on a copy of a real store, with a scratch serve (`LOGHORN_DATA_DIR`,
`LOGHORN_SOCKET` and `LOGHORN_ALLOW_AGENT` set), never the user's serve.
Time these queries warm, taking the median of 5 runs:
1. The CLI default: an app samples query, the newest 100 spans of the last
   24 h.
2. `span_errors` over the last 24 h and over 7 days.
3. A table grouped by `service.name` over 7 days.
4. `-sql 'SELECT count(*) FROM spans WHERE "time" > now() - INTERVAL 7 DAY'`.
5. Queries 1 and 2, limited to today (the hot table only).

Measure at three points:
- the baseline: today's code with `-focus env=dev/app`;
- after part 1: the `_test` condition alone;
- after part 3: the split files and the views by mode.

**Split the hot table** if query 5 on the mixed hot table is more than 1.5×
slower than on a scratch copy that holds only today's app rows, *and* more
than 50 ms slower (10% of the 500 ms target). Record the numbers in the
plan's ledger.

Size the hot table by its row count and its test share, not by its file. On
the measured store, the DuckDB file is 6.2 GB beside an 853 MB archive,
because DuckDB doesn't shrink a file after `DELETE`.

## Accepted costs

- **User:** A noisy app can push out a quiet app's archived history.
- Proposed: the first start after the upgrade rewrites stored rows and the
  archive once. After that, an older binary refuses the store.
- Proposed: if a test process is marked after midnight, its records archived
  before then stay app.
- Proposed: `dev/app` and `dev/test` are read for one release only. Old
  page links and remembered focus are mapped to a mode. In the CLI,
  `-focus env=dev/test` is refused with a message that names `-tests`.

## Left to the builder

- The exact wording of help, hints and errors.
- Whether `loghorn.fields` follows the mode.
- How the page shows the flaky and regression views.
- The exact SQL of `loghorn.test_cases` and the views over it.
- Whether parts 0 to 1b and part 3 share one schema version or use two.
- Tests that must exist:
  - the env formula, including its defaults, the resource-first read and
    values kept as received;
  - old `dev/*` URLs and remembered focus;
  - `markSuperseded` with mixed and tagged files;
  - the eviction order;
  - split groups: a day with both shared and producer files, a merged file
    with late days, a superseded file left alone;
  - a crash between split groups;
  - process marking: a marker that arrives after its children, a restart in
    between, pid reuse past `PidGap`, a rolled-back batch, a marked process
    with archived rows, and a process spanning two envs;
  - merges blocked by a mixed file;
  - the views by mode with a hot day;
  - `TestFocusCondParity` with `_test`;
  - `TestPageQueriesPushTimeDown` cases if `relation` changes.
- Task boundaries. Each part ships green on its own, in the order 0+1+1b,
  then 2, then 3.
