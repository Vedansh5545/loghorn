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

Reading the artifacts back into loghorn (`loghorn import`) is not built yet
([#45](https://github.com/jimbeveridge/loghorn/issues/45)).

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
| `artifact-name` | `loghorn-<job>-<8 hex digits>` | The artifact's name, unique in the workflow run |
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
receives, so they are there even for an app that ignores the variable. It also adds
`loghorn.run.id`, the host, the repository, branch and commit, and the GitHub Actions
workflow and run (`cicd.pipeline.*`). Pull requests get no commit, since the checkout is
a temporary merge commit.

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

If two steps share an `output-dir`, the second keeps the first's files and uploads them
again.

## Your own files in the artifact

Everything in `output-dir` is uploaded, hidden files included, so you can send crash
reports to the same place:

```yaml
- uses: jimbeveridge/loghorn/loghorn-ci@latest
  env:
    NODE_OPTIONS: --report-on-fatalerror --report-directory=${{ github.workspace }}/otel-out
  with:
    output-dir: otel-out
    run: npm test
```

Give it a folder of its own. It may not be, or hold, the workspace or `RUNNER_TEMP`, which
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
then the signal. Outside GitHub Actions there is no job part.

- The `.jsonl` files are OTLP/JSON Lines: one export request per line (`resourceLogs`,
  `resourceSpans` or `resourceMetrics`), in the order they arrived, so other tools can
  read them. A signal that sent nothing has no file.
- `.collect.json` is a summary: the run ID, when it started and ended, the command's exit
  status, the number of log records, spans and metric points, refused requests and failed
  writes, and the attributes added. Without `ended`, `collect` was killed and the run may
  be cut short. The command line is not recorded.

Each line is written before the SDK gets its answer, so what the SDK was told is stored is
in the file even if `collect` is killed. A last line with no newline was never
acknowledged.

## Limits

- **A killed process loses its last batch.** An SDK sends in batches, so a worker that
  crashes or exits without shutting its SDK down never sends what it held. A synchronous
  file exporter doesn't have this gap; if you move off one, check your crash cases first.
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
