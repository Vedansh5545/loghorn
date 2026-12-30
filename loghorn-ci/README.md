# loghorn-ci

Runs a command, such as your tests, and saves the OpenTelemetry logs, spans and metrics it
sends as files. It is made for CI, where a test run's telemetry is otherwise lost when the
job ends.

- **It stands alone.** You don't need loghorn, a server, an account or an OpenTelemetry
  Collector. The files are standard OTLP/JSON Lines, which other tools can read.
- **It is small:** a download of about 5 MB, against about 30 MB for the full `loghorn`.
- **Losing telemetry never changes the result.** Once your command starts, the step passes or
  fails as the command does.

This folder is the GitHub action. The program's source is in
[`cmd/loghorn-ci`](../cmd/loghorn-ci) and [`internal/collect`](../internal/collect).

## Use it in your repository's workflow

Swap the step that runs your tests for the action:

```yaml
- uses: jimbeveridge/loghorn/loghorn-ci@latest
  with:
    run: npm test
```

It downloads `loghorn-ci`, runs the command under it, and uploads the files as an artifact,
whether or not the command passed. It needs no token, secret or extra permission. Runners
can be Linux or macOS (x64 or ARM64) or Windows (x64).

`@latest` is the newest stable [release](https://github.com/jimbeveridge/loghorn/releases).
Use a release's own tag (`@v0.1.0`) to stay on one version, or `@nightly` for the latest
build of `main`, which changes often.

Use the action on each step and job whose telemetry you want. `loghorn-ci` runs only as
long as the one command it wraps. Starting it once at the beginning of a job and stopping it
at the end, to cover several steps, isn't supported yet
([#47](https://github.com/jimbeveridge/loghorn/issues/47)). Neither is telemetry from
containers that the command starts ([#46](https://github.com/jimbeveridge/loghorn/issues/46)).

[Capture telemetry in CI](../docs/guide/ci.md) has all of its inputs, matrix jobs, adding
your own files to the artifact, and pinning to a commit.

### What the action does

1. **Install.** Downloads `loghorn-ci` for the runner's system from the release, checks its
   SHA-256 and puts it on the `PATH`.
2. **Prepare.** Makes the output folder and settles the artifact's name.
3. **Run.** Runs your command under `loghorn-ci collect`, which writes the files to the
   output folder as telemetry arrives, uncompressed.
4. **Upload.** Hands the whole output folder to GitHub's
   [`actions/upload-artifact`](https://github.com/actions/upload-artifact), which compresses
   it into one zip and stores it with the workflow run. This happens even when your command
   failed. The files also stay in the output folder for later steps of the job. If the upload
   fails, the step's result doesn't change. `upload: false` skips it.

## What your app needs

The app under test must start an OpenTelemetry SDK that exports over OTLP and, best, takes
its settings from the standard `OTEL_*` variables. One that always sends to OpenTelemetry's
default address, `localhost:4318` or `localhost:4317`, works too. No code or config needs to
name `loghorn-ci`. If nothing arrives, `loghorn-ci` prints a warning.

It must also shut the SDK down, or flush it, before it exits. SDKs send in batches, so a
process that is killed loses its last one.

## Where the results are

**On GitHub**, in an artifact named `loghorn-<job>-<8 hex digits>`, or the `artifact-name`
you set. In a matrix job, the matrix values follow the job, as in
`loghorn-integration-2-<8 hex digits>`. Download it from the bottom of the run's summary page, or with
`gh run download <run ID>`. During the job the files are in a new folder under
`RUNNER_TEMP`, or the `output-dir` you set; the action's `output-dir` output holds the path.

**On the command line**, in the folder you give as `-output-dir`.

Each run adds up to four files, so runs can share a folder:

| File | Holds |
|---|---|
| `<run ID>.<job>.logs.jsonl` | log records |
| `<run ID>.<job>.traces.jsonl` | spans |
| `<run ID>.<job>.metrics.jsonl` | metrics |
| `<run ID>.<job>.collect.json` | a summary: start, end, exit status, counts, and anything refused, cut off, not written or missing a parent span |

In a matrix job, `<job>` is the job's ID and the matrix values, such as `integration-2`.
Outside GitHub Actions there is no `<job>` part. A signal that sent nothing has no file.

## Read the files

Each line of a `.jsonl` file is one OTLP export request as JSON (`resourceLogs`,
`resourceSpans` or `resourceMetrics`). For example, to print the text of every log record:

```sh
jq -r '.resourceLogs[].scopeLogs[].logRecords[].body.stringValue' *.logs.jsonl
```

The OpenTelemetry Collector reads them with its
[OTLP JSON File receiver](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/main/receiver/otlpjsonfilereceiver),
which can pass them on to any backend it supports.

`loghorn import` stores their logs and spans in a running `loghorn serve`, from a
GitHub run's artifacts or from a folder on disk
([details](../docs/guide/running.md#import-a-finished-log)):

```sh
loghorn import -gh-run ID
loghorn import DIR
```

`loghorn-ci` saves metrics even though loghorn itself has no metrics support:
`loghorn import` counts and skips them, and `loghorn serve` discards them.

## The variables it sets

`loghorn-ci collect -output-dir DIR -- <command>` starts a receiver, then runs the command
with these variables:

| Variable | Value |
|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `http://127.0.0.1:4318`, or port 4317 with `-grpc`, unless you set the ports |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/protobuf`, or `grpc` with `-grpc` |
| `OTEL_EXPORTER_OTLP_INSECURE` | `true` |
| `OTEL_LOGS_EXPORTER`, `OTEL_TRACES_EXPORTER`, `OTEL_METRICS_EXPORTER` | `otlp` |
| `OTEL_RESOURCE_ATTRIBUTES` | yours, then the run ID, host, repository, branch, commit, GitHub Actions run and matrix values ([exact names](../docs/guide/ci.md#tag-every-row)) |

- **It listens on OpenTelemetry's default ports**, 4318 and 4317, so it also captures an app
  that has `localhost:4318` in its code, or that a tool started without these variables.
- **If the port it needs is taken**, by a Collector, `loghorn serve` or another `loghorn-ci`,
  it uses a free one, puts that in `OTEL_EXPORTER_OTLP_ENDPOINT` and prints a message. An app
  that reads the variable is still captured. One that ignores it sends to whatever holds the
  default port. If only the other port is taken, it just says so.
- **If your command opens one of those ports itself**, as tests with their own Collector or
  fake OTLP server do, it would fail, because `loghorn-ci` already holds the port. Move
  `loghorn-ci` with `-otlp-http-port` or `-otlp-grpc-port` (inputs of the same names in the
  action). `0` picks a free port, if the command is pointed at that one. An app must then read `OTEL_EXPORTER_OTLP_ENDPOINT` to be
  captured.
- **Either port takes both HTTP and gRPC.** `-grpc` (the action's `grpc: true`) changes what
  the SDK is told to use.
- **These replace your own values.** The per-signal endpoint and protocol variables, such as
  `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, are removed, because they would send telemetry
  elsewhere. So are the TLS certificate ones, which an SDK may refuse with an `http` address.
  Other variables pass through unchanged.
- **`OTEL_RESOURCE_ATTRIBUTES` and `OTEL_SERVICE_NAME` are kept.** Use them to
  [tag every record](../docs/guide/ci.md#tag-every-row).

## Checklist for LLMs: add loghorn-ci to a workflow

Work through this in order. Report what you can't confirm instead of guessing.

**Before editing**

- [ ] Find every step in `.github/workflows/` that runs tests, including those in reusable
      workflows and composite actions. Change only the steps whose telemetry is wanted.
- [ ] Check that the app under test starts an OpenTelemetry SDK when the tests run. If it
      has none, stop and say so: `loghorn-ci` adds no instrumentation.
- [ ] Search the code and config for a fixed endpoint (such as `OTLPTraceExporter({ url`). It
      is captured only if it is `localhost` or `127.0.0.1` on port 4318 or 4317. Otherwise,
      let it come from `OTEL_EXPORTER_OTLP_ENDPOINT`.
- [ ] Search for settings that turn the SDK off in tests or CI (`OTEL_SDK_DISABLED`,
      `OTEL_TRACES_EXPORTER=none`).
- [ ] Find what turns telemetry on. Some apps have a rule of their own, such as "off unless
      `MYAPP_TELEMETRY` is set". Check that `OTEL_EXPORTER_OTLP_ENDPOINT` alone turns it on.
      If it doesn't, also set the app's own variable in the step's `env:`.
- [ ] Find the exporter's timeout and the shutdown or flush timeout, and check whether a failed
      export is reported in tests. An app made to run without a collector may give up after a
      few hundred milliseconds and say nothing, which loses records on a slow runner. For CI,
      allow several seconds and let failures show.
- [ ] Check whether the job already runs something on port 4318 or 4317, such as a Collector
      service. Then the endpoint must come from the variable.
- [ ] Check whether the test command itself opens port 4318 or 4317: Docker Compose with a
      Collector, or a fake OTLP server in the tests. It would fail, since `loghorn-ci` holds
      both. Set `otlp-http-port: 0` (for 4318) or `otlp-grpc-port: 0` (for 4317) to move
      `loghorn-ci` off that port. Then the app's endpoint must come from the variable.
- [ ] Check that the SDK is shut down or flushed before each test process exits.
- [ ] Check that `OTEL_*` variables reach the test process. Some tools drop variables they
      weren't told about, such as Turborepo (`passThroughEnv`) and tox (`pass_env`). Without
      them the default address may still work, but not the exporter and attribute settings.
      Containers don't inherit them, and can't be captured yet
      ([#46](https://github.com/jimbeveridge/loghorn/issues/46)).
- [ ] Check whether a later step reads outputs that the test step writes to `GITHUB_OUTPUT`.
      Those are lost inside the action, so leave such a step alone or move that part out.

**The edit**

- [ ] Replace the step's `run:` with `uses: jimbeveridge/loghorn/loghorn-ci@latest`, and move
      the command to `with: run:`. If the repository pins its other actions to exact versions
      (`@v4.2.1`), use the newest release's tag (such as `@v0.1.0`) instead. If it pins them to
      commits, use that tag's commit, and set `version:` to the tag under `with:`. A major tag
      such as `actions/checkout@v7` moves with each release, so it doesn't count as pinning:
      use `@latest`. There is no `v0` tag.
- [ ] Move `working-directory:` under `with:`. If the step has none, copy the one from the
      job's or workflow's `defaults.run`, which doesn't apply to a `uses:` step.
- [ ] Remove `shell:`, which isn't allowed beside `uses:`. The command runs in
      `bash -eo pipefail` on every system, so check that it is valid bash, above all if
      `shell:` or `defaults.run.shell` named another one, or on Windows, where the default is
      PowerShell.
- [ ] Keep the step's `name`, `id`, `if`, `env`, `timeout-minutes` and `continue-on-error`.
- [ ] Set `grpc: true` only if the app has just the gRPC exporter.
- [ ] Leave `artifact-name` unset, which makes a unique one that names the matrix entry. If you set it, make it differ
      between jobs, matrix entries and uses.
- [ ] If this replaces an `actions/upload-artifact` step, copy that step's `retention-days` to
      `with:`. Leave its `name` for the last step below: two artifacts in a run can't share a
      name.
- [ ] If you set `output-dir`, give it a folder of its own, never the workspace. All of it is
      uploaded.
- [ ] Add no upload step, secret or permission for this.
- [ ] Check that telemetry holds no secrets or personal data: anyone who can read the
      repository can download the artifact.

**Afterwards**

- [ ] Run the workflow. After the command's output, the step's log should have a line such as
      `loghorn: collected 120 log records, 48 spans and 6 metric points`.
- [ ] If it says `no telemetry arrived`, go back to the checks before the edit.
- [ ] If it warns that requests were `cut off or came too late`, or that spans have `a parent
      that never arrived`, look at the exporter's timeout and at whether every test process
      flushes before it exits.
- [ ] Download the artifact (`gh run download <run ID>`) and check that the `.jsonl` files
      hold records from the app.
- [ ] If this replaces another exporter, records from the app don't prove that all of them
      arrived. If the old exporter can run beside OTLP, do one run with both, and compare the
      span IDs and the log records. Explain any that are missing before you go on.
- [ ] Only then remove any exporter or upload step that this replaces. If something downloads
      the old artifact by name, set `artifact-name` to that name in the same edit.

## Use it without the action

This works on your machine or in any other CI system:

```sh
loghorn-ci collect -output-dir otel-out -- npm test
```

Download `loghorn-ci_<os>_<arch>.tar.gz` from the
[releases page](https://github.com/jimbeveridge/loghorn/releases), or build it with Go (no C
compiler needed):

```sh
go install github.com/jimbeveridge/loghorn/cmd/loghorn-ci@main
```

In a GitHub workflow, the action without `run:` only puts `loghorn-ci` on the `PATH`. If you
have the full program, `loghorn collect` is the same command.

It exits with the command's status, 127 if the command doesn't exist, 2 for a usage error,
or 1 if the folder or the port can't be set up.

## Limits

- **Artifacts aren't masked.** GitHub hides secrets in logs, not in artifacts. Anyone who can
  read the repository can download them, so keep secrets out of telemetry.
- **No warning isn't proof that nothing was lost.** See
  [Limits in the CI guide](../docs/guide/ci.md#limits) for what `collect` can't see and how
  to check.
- **Containers can't reach the receiver**, which listens on loopback only
  ([#46](https://github.com/jimbeveridge/loghorn/issues/46)).
- **The command's own output isn't saved.** It stays in the job log.
