# GitHub Actions import: decisions

Decisions behind `-gh-all-jobs`, `-gh-trace` and the GitHub handling in `-web`
(branch `feat/gh-run-trace`). Each entry says what was decided, why, and what
was turned down. Newest first within each group.

## Open

### Where saved imports live

An import vanishes when loghorn stops. Two ways to keep it:

- **On `main`:** spans to `.loghorn/loghorn.traces.jsonl`, logs through the
  normal log file, behind an opt-in flag such as `-gh-save`. Small and soon.
- **On `post-merge-review-fixes` (the DuckDB branch):** 128 commits ahead of
  `main`, with a registry of runs (`loghorn.runs.json`). A better long-term
  store, but it waits on that branch.

Not decided. It needs Vedansh's call.

## Reading from GitHub

### Go through the `gh` CLI, not the REST API directly

`gh` already holds the user's login, picks the repository from the current
directory's git remotes, and handles GitHub Enterprise hosts, so loghorn
stores no token of its own.

### Retry a refused log once with `--allow-escape-sequences`, then keep the flag (2026-12-14)

`gh` 2.106 refuses to print a response that holds terminal escape sequences,
and nearly every CI log has colour codes, so every log download failed. Older
`gh` doesn't know the flag and would fail with "unknown flag", so it is sent
only after `gh` has asked for it. A refusal costs a whole download (about 3 s
for an 8 MB log), so once `gh` refuses, later logs of the run pass the flag at
once. The escape sequences are still removed (`CleanLog`, `CleanText`) before
anything is shown. Turned down: always passing the flag, which breaks older
`gh`.

### Fetch logs one job at a time, the first before serving

Memory stays at one log at a time, and a login or permission error shows
before the web view opens. A job whose log can't be fetched (a job still
running gives HTTP 404) is skipped with a warning, once; the run fails only
when no log can be fetched. With `-gh-trace -gh-all-jobs`, the failed jobs'
logs read for the trace are kept for the replay up to 64 MB in all
(`maxHeldLogBytes`); past that they are fetched again at their turn.

### Page the job list, stop at 1,000 jobs

The jobs API returns 100 per page. Paging runs until `total_count`, drops
duplicate job IDs, and stops at 1,000 jobs with `ErrJobListCut`; callers warn
and go on with what they have.

### Read the latest attempt only

`-gh-run` reads a run's latest attempt, which is what GitHub shows by default.
Known cost: after a re-run, the failed first attempt can't be imported.
Accepting `/attempts/<n>` URLs is a possible follow-up.

## Building the trace

### Write span lines by hand, in the `-otel` receiver's format

`ghtrace`'s `span` struct mirrors `internal/otlp` `spanLine`, so GitHub traces
and OTLP traces are stored and shown the same way. `accept_test.go` feeds every
line through `record.NormalizeSpan`. Writing them by hand keeps `ghtrace` free
of module dependencies (next entry).

### Standard library only in `ghjob` and `ghtrace`

Both build without module downloads. Only `ghtrace/accept_test.go` imports
`internal/record`.

### Derive IDs from run, attempt, job and step

Trace and span IDs are hashes of those keys, so importing a run twice gives the
same trace, and a re-run (a new attempt) gives a new one.

### Download only the failed jobs' logs for `-gh-trace`

Timing comes from the jobs API, which needs no log. Logs are only needed for
error lines, and only failed jobs have the ones that matter. On prometheus run
49301398523 that meant one 8.2 MB log instead of 24.

### OpenTelemetry `cicd.pipeline.*` attribute names

Standard names where they exist (`cicd.pipeline.name`,
`cicd.pipeline.task.run.result`, `vcs.ref.head.name`), plus `gh.job`,
`gh.job_id`, `gh.step.number` and `gh.run_attempt` where they don't.

### Keep step spans small (2026-12-13)

A run has an order of magnitude more steps than jobs. A step span carries only
`gh.job` and `gh.step.number`, plus its result when it didn't pass; the job ID
and log link live on the job span, and a step's link is the job's plus
`#step:<n>:1`. Average span size fell from about 600 to 428 bytes.

### Place each error line by time, preferring a failed step

GitHub times steps to the second, so a step's window runs to the end of its
last second, and neighbouring windows overlap by a second. A line in the
overlap goes to the later step, but an error line prefers a failed step that
holds it. A line outside every step goes on the job span.

### Cap events at 20 errors and 20 warnings per span

Counted separately, so a flood of warnings can't push out the error that
failed the step. The rest are counted in `gh.events_dropped`.

### Keep Go's failure lines as errors, on failed steps only (2026-12-14)

GitHub marks only its own `Process completed with exit code 1.` as an error on
a failed `go test` step, so the trace showed that a step failed but not why.
`ghjob.GoFailure` matches the Go toolchain's own lines at the start of a line:
`--- FAIL: `, `FAIL<tab><pkg>`, a bare `FAIL`, `panic: ` and `fatal error: `.
They become error events with `gh.source: "go"`, but only on a failed step (or
anywhere in a failed job none of whose steps failed, as after a timeout); in
`-web` they get ERROR severity in a failed job only, since a log line there
has no step status to check. The tab after `FAIL` is matched on the raw line,
before cleaning turns it into a space: it sets Go's package line apart from
Jest's `FAIL src/app.test.js` (code review, 2026-12-14).

Turned down:
- **loghorn's general rule** (`engine.IsImportant`, "panic", "fatal" anywhere):
  on a real prometheus Windows test log it matched about 30 `FAILED:` lines
  from passing tests, a `parser panic:` line and a subtest named
  `panic_on_invalid_regex`. The anchored rule matched exactly the 3 lines that
  explained the failure.
- **Indented `    --- FAIL:` subtest lines:** their parent test fails on its own
  line.
- **Other languages (pytest, cargo, npm):** each needs checking against a real
  log first.
- **Compiler errors (`file.go:line:col: `), for now:** on prometheus run
  49259611240 a build failure filled the 20-error cap with
  `FAIL <pkg> [build failed]` lines while the compiler errors that explain it
  were left out. Matching them is proposed and set aside.

## Showing it

### Plain CI lines become LogEntry records in `-web`

The web view keeps only JSON records with a stream, so `ghjob.LogEntries`
rewrites each plain line as one, in the stream `github-actions`, with severity
from `##[error]`, `##[warning]`, `##[notice]`, `##[debug]` and Go's failure
lines, and `gh.group` naming the step's `##[group]`.

### One service per repository

A GitHub import's records name no service, so `runReplay` sets the store's
fallback service to the repository before adding anything. Spans carry the
same name, so logs and trace sit under one service.

### Clean everything the workflow wrote

Job names, step names and log lines are written by whoever edits the workflow,
on a public repository anyone opening a pull request. Escape sequences, control
characters and bidi marks are stripped (`CleanText`, `CleanLog`) before they
reach the terminal or the web view.

### Read logs with `EachLine`, not `bufio.Scanner`

A scanner stops at its buffer size and drops the rest of the log without an
error. `EachLine` has no line-length limit.

## Process

### Pull request into the fork's `main`, not upstream (2026-12-14)

PR #1 goes to `Vedansh5545/loghorn` `main`. Offering it to
`jimbeveridge/loghorn` is a separate decision.

### Test against a public failed run, not one of our own (2026-12-14)

Any logged-in user can download job logs from public repositories, so
prometheus/prometheus runs 49301398523, 49256123850 and 49259611240 served as
real failures. No failing workflow had to be made on purpose.

### Don't block on macOS CI (2026-12-14)

GitHub's macOS runners were short on capacity; a job waited 15 minutes and was
cancelled without running. The check isn't required, Ubuntu passes, and the
code passed on macOS on an earlier commit.
