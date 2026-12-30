# Capture telemetry in CI

[← README](../../README.md) · a GitHub action that saves a test run's OpenTelemetry logs,
spans and metrics as an artifact. For an overview, and use without GitHub or loghorn, see
[loghorn-ci](https://github.com/jimbeveridge/loghorn/blob/main/loghorn-ci/README.md).

Swap a test step for the action:

```yaml
- uses: jimbeveridge/loghorn/loghorn-ci@latest
  with:
    run: npm test
```

The action installs `loghorn-ci`, runs your command under `loghorn-ci collect`, uploads
what arrived whether or not the command passed, and passes or fails as the command did.
The command's output stays in the job log as before. No `serve` is needed.

`@latest` is the newest stable [release](https://github.com/jimbeveridge/loghorn/releases).
Use a release's own tag (`@v0.1.0`) to stay on one version, or `@nightly` for the latest
build of `main`, which changes often. The action installs the `loghorn-ci` of the release
it is used at.

`loghorn import` reads the artifacts back. With a run ID it fetches one job's log (the
first failed job's, or every job's with `-gh-all-jobs`) and the telemetry in the run's
artifacts; with a folder, the files `loghorn collect` wrote:

```sh
loghorn import -gh-run ID
loghorn import DIR
```

See [Import a finished log](running.md#import-a-finished-log) for what is stored.

The app under test must start an OpenTelemetry SDK that takes its exporter settings from
the standard `OTEL_*` variables: `collect` points them at itself, over HTTP, or gRPC with
`grpc: true`. An app whose code picks an HTTP or gRPC exporter works either way. `collect`
listens on OpenTelemetry's default ports, 4318 and 4317, so an app that always sends there
works too; when the port it needs is taken it uses a free one, prints a message, and only
an app that reads `OTEL_EXPORTER_OTLP_ENDPOINT` is captured. A command that opens one of
those ports itself needs `otlp-http-port` or `otlp-grpc-port` set.

The runner can be Linux or macOS (x64 or ARM64) or Windows x64, and needs `curl` and
`tar`. A failure to install that you can fix (an unsupported runner, a version that
doesn't exist, a wrong checksum) fails the step. If GitHub is down and the download
fails, the command runs without capture and the step warns. Losing telemetry never changes
the command's result.

## Inputs

| Input | Default | Meaning |
|---|---|---|
| `run` | none | The command, one or more lines, run by `bash -eo pipefail` on every OS. Without it the action only installs `loghorn-ci` on the PATH, and uploads nothing |
| `working-directory` | the workspace | Where `run` runs |
| `output-dir` | a new folder under `RUNNER_TEMP` | Where the files go; a relative path is in the workspace |
| `grpc` | `false` | Tell the command's SDK to use gRPC |
| `otlp-http-port` | `4318` | Where `loghorn-ci` receives OTLP/HTTP; `0` picks a free port |
| `otlp-grpc-port` | `4317` | Where `loghorn-ci` receives OTLP/gRPC; `0` picks a free port |
| `upload` | `true` | Upload the folder as an artifact |
| `artifact-name` | `loghorn-<job>-<8 hex digits>`; in a matrix job, `loghorn-<job>-<matrix values>-<8 hex digits>` | The artifact's name, unique in the workflow run |
| `retention-days` | the repository's setting | How long GitHub keeps the artifact |
| `version` | the tag the action is used at | The `loghorn-ci` release to install; at a branch, the latest stable release. Required when the action is pinned to a commit |

The outputs are `output-dir`, `artifact-name` and `version` (empty when the command ran
without `loghorn-ci`).

## Tag every row

`OTEL_RESOURCE_ATTRIBUTES` adds key=value pairs to every log record, span and metric:

```yaml
env:
  OTEL_RESOURCE_ATTRIBUTES: team=payments,test.tier=unit
```

Set it on the workflow, the job or the step. `collect` adds the pairs to each resource it
receives, so they are there even for an app that ignores the variable. It also adds these,
when it knows them:

| Attribute | Value |
|---|---|
| `loghorn.run.id` | this `collect`'s run ID |
| `host.name` | the runner's host name |
| `vcs.repository.url.full` | the repository's URL |
| `vcs.ref.head.name` | the branch; for a pull request, its source branch; not set for a tag |
| `vcs.ref.head.revision` | the commit; not set for a pull request, whose checkout is a temporary merge commit |
| `cicd.pipeline.name` | the workflow's name (GitHub Actions only) |
| `cicd.pipeline.run.id` | the workflow run's ID (GitHub Actions only) |
| `cicd.pipeline.run.url.full` | the address of this attempt of the run (GitHub Actions only) |
| `github.matrix.<key>` | in a matrix job, the entry's value for each key, such as `github.matrix.shard`; an object or list is JSON (the action only) |

A project that sets any of these by hand for CI can remove its own, except where the table
says `collect` doesn't set it: keep a commit you set for pull requests, or a tag's name.

The app wins: a key that its resource already has keeps the app's value, even an empty
one, as OpenTelemetry orders them. The one exception is `service.name` when it is the
SDK's placeholder for "not set" (`unknown_service`, or `unknown_service:<process>`), which
a `service.name` from the variable, or `OTEL_SERVICE_NAME`, replaces. Separate pairs with
commas, and percent-encode a comma inside a value (`%2C`). A `loghorn.run.id` you set is
ignored: each `collect` has its own.

## Several test steps or jobs

Use the action on each step that runs tests. Each use is its own `collect`, with its own
files and, by default, its own artifact name, so two uses in one job don't collide. Jobs
run on separate machines, so each job needs its own; a matrix job needs one, which every
shard gets. An `artifact-name` you set must differ between uses and shards, since GitHub
refuses a second artifact of the same name.

In a matrix job, the values of the matrix tell the captures apart. With `shard: [1, 2]` in a
job called `integration`, the second shard has:

- an artifact named `loghorn-integration-2-<8 hex digits>`
- files named `<run ID>.integration-2.logs.jsonl` and so on
- the attribute `github.matrix.shard=2` on every record

Several values are joined with `-`, as in `integration-ubuntu-latest-2`. In names, a
character other than a letter, digit, `_` or `-` becomes `-`, an object shows as `Object`
and a list as `Array`, and the values are cut at 60 characters. The attributes hold them
whole. If you set
`artifact-name`, put a matrix value in it.

A `version` older than this feature labels only the artifact. A matrix entry over about
100 KB, such as a long file list, is too big for Linux to pass to the command, and fails the
step.

If two steps share an `output-dir`, the second keeps the first's files and uploads them
again.

## Your own files in the artifact

Everything in `output-dir` is uploaded, hidden files included, so you can send crash
reports to the same place:

```yaml
- uses: jimbeveridge/loghorn/loghorn-ci@latest
  env:
    NODE_OPTIONS: --report-on-fatalerror --report-exclude-env --report-directory=${{ github.workspace }}/otel-out
  with:
    output-dir: otel-out
    run: npm test
```

**Keep `--report-exclude-env`.** Without it, a Node.js report holds every environment
variable, secrets included, and artifacts aren't masked. It needs Node.js 22.13 or later in
the 22 line, or 23.3 or later. An older Node.js refuses to start with it; there, leave
the reports out of the artifact. A report still holds the command line, so pass no secrets
there.

Give `output-dir` a folder of its own. It may not be, or hold, the workspace or `RUNNER_TEMP`, which
can contain the job's token. For the same reason it may not hold a git checkout or be
inside a `.git` folder. Its path can't hold `[ ] * ?`, and an `artifact-name` can't hold
`" : < > | * ? \ /`, so a branch name such as `feature/x` won't do in one.

## The files

```
otel-out/
  20261221T194500Z-4821a9f3.unit.logs.jsonl
  20261221T194500Z-4821a9f3.unit.traces.jsonl
  20261221T194500Z-4821a9f3.unit.metrics.jsonl
  20261221T194500Z-4821a9f3.unit.collect.json
```

The name is the run ID (start time and a random part), then the job's ID (`unit` here),
with the matrix values after it in a matrix job (`unit-2`), then the signal. Outside GitHub Actions there is no job part.

- The `.jsonl` files are OTLP/JSON Lines: one export request per line (`resourceLogs`,
  `resourceSpans` or `resourceMetrics`), in the order they arrived, so other tools can
  read them. A signal that sent nothing has no file.
- `.collect.json` is a summary: the run ID, when it started and ended, the command's exit
  status, the number of log records, spans and metric points, refused requests, failed
  writes, requests cut off or too late (`cut_off_requests`), spans whose parent never
  arrived (`spans_missing_parent`), and the attributes added. Without `ended`, `collect` was killed and the run may
  be cut short. The command line is not recorded.

Each line is written before the SDK gets its answer, so what the SDK was told is stored is
in the file even if `collect` is killed. A last line with no newline was never
acknowledged.

## Limits

- **A killed process loses its last batch.** An SDK sends in batches, so a worker that
  crashes or exits without shutting its SDK down never sends what it held. A synchronous
  file exporter doesn't have this gap; if you move off one, check your crash cases first.
- **No warning isn't proof that nothing was lost.** `collect` warns, and counts in
  `.collect.json`, when a request was cut off or came too late, and when a span's parent
  never arrived. Lost log records, lost spans without children and pushes that never
  connected leave no trace. A missing parent can also be harmless: sampling, a span never
  ended, or a remote caller under an SDK that doesn't mark it. To check, do one run with
  the old exporter and OTLP together, and compare the span IDs and the log records.
- **Artifacts aren't masked.** GitHub hides secrets in logs, not in artifacts, and anyone
  who can read the repository can download them. An app that puts secrets in telemetry
  exposes them.
- **Containers can't reach the receiver**, which listens on loopback only
  ([#46](https://github.com/jimbeveridge/loghorn/issues/46)).
- **The command's step outputs are lost.** What it writes to `GITHUB_OUTPUT` stays inside
  the action, so if later steps read the step's outputs, don't swap that step for it.

To try the same capture on your machine, use
`loghorn collect -output-dir otel-out -- npm test`
([Commands and flags](commands.md#loghorn-collect)).
