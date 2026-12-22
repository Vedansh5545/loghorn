# A GitHub action that captures a CI run's telemetry — design

**Date:** 2026-12-21 · **Status:** approved by the user ·
**Issue:** #40 · **Related:** `2026-12-20-import-archive-design.md` (branch
`import-parquet`: how imported test data is stored)

## Why

Telemetry from tests in CI is worth reading in loghorn, but a CI job has no
`serve` to send it to. The OTel SDKs have no standard way to write files, so
each app under test needs its own exporter and its own setting, different in
each language. Every SDK can send OTLP over the network, so loghorn can be
the receiver in the job and write the files itself.

The product is a **GitHub action**: a workflow author swaps a test step for
it and the run's telemetry is an artifact. Inside it is a small binary,
`loghorn-ci`, whose `collect` command wraps the tests. `loghorn collect` in the
full binary is the same command, for trying it on a dev machine.

1. The action runs the tests under `loghorn-ci collect`.
2. `collect` writes what it receives to files in a directory.
3. The action uploads the directory as an artifact.
4. On the dev machine, `loghorn import` fetches the run's artifacts and job
   logs. **Later work, not this spec: #45.**

## Goals

- A test command's logs, spans and metrics are captured with nothing but the
  standard `OTEL_*` variables, which `collect` sets.
- The job's result is the command's result. Telemetry never fails a job.
- What the SDK was told is stored is in a file, even if `collect` is killed.
- The files are standard OTLP/JSON Lines, readable by other tools.
- A workflow author changes only the steps that run tests, and need give
  nothing but the command.
- A small build runs on GitHub's Linux and macOS runners (x64 and ARM64) and
  its Windows x64 ones.

## Non-goals

- Reading the files (`import`), and storing metrics in loghorn.
- `collect` without a command, for capturing across several steps.
- `run -collect`. `run` records to serve; a flag must not turn it into
  another command (cli-design rule 3).
- Recording the command's stdout and stderr: GitHub's job log has them, and
  `import` already reads it.
- Receiving from containers (#46). The receiver listens on 127.0.0.1 only.

## Anti-goals

- A job that hangs, or fails, because of telemetry.
- Losing telemetry without saying so.
- Touching a `serve`, its socket, its ports or its data folder on a
  self-hosted runner.

## Approaches considered

How the job receives telemetry:

- **A. Wrap the command, in one action step (chosen by the user).** The receiver lives exactly as long as
  the tests. No readiness check, stop step or fixed port.
- **B. A background receiver across steps**, from a JavaScript action that
  starts one and uploads in a `post:` step. One line per job and no test step
  changes, but it needs start, readiness, stop and flush across steps, and a
  built JavaScript bundle. It can be added later over the same binary and files.
- **C. The OTel Collector with its file exporter.** Does the capture today,
  but needs a config file and all of B's lifecycle.
- **D. An action that only installs `loghorn-ci`.** Leaves the author to
  prefix the command and add the upload with `if: always()`. Covered by A
  with no `run`.

What the files hold:

- **A. OTLP/JSON Lines (chosen by the user).** Standard, versioned by OTel,
  keeps metrics.
- **B. loghorn's own record lines.** Simpler to import, but drops metrics
  and only loghorn reads them.
- **C. Parquet.** Rejected by the user because it is versioned: the files
  would carry loghorn's archive schema, which has migrations, so the
  `loghorn-ci` a workflow pins and the loghorn on the dev machine would have
  to match. OTLP/JSON is far more stable, so the two can be upgraded apart.

## The action

```yaml
- uses: jimbeveridge/loghorn@v0.4.0
  with:
    run: npm test
```

`action.yml` at the root of this repository: a composite action with bash
scripts, so there is no JavaScript to build. It installs `loghorn-ci`, runs
the command under `collect`, uploads the directory whether or not the command
passed, and passes or fails as the command did.

Only steps that run tests change. Each job needs its own, since jobs run on
separate machines; a matrix job needs one, which every shard gets.

| Input | Default | Meaning |
|---|---|---|
| `run` | none | The command, one or more lines, run by `bash -eo pipefail` on every OS. Without it the action only installs `loghorn-ci` on the PATH, and uploads nothing. |
| `working-directory` | the workspace | Where `run` runs |
| `output-dir` | a new folder under `RUNNER_TEMP` | Where the files go |
| `grpc` | `false` | `collect`'s `-grpc` |
| `upload` | `true` | Upload the directory as an artifact |
| `artifact-name` | `loghorn-<job>-<8 hex>` | |
| `retention-days` | the repository's setting | |
| `version` | the tag the action is used at | The `loghorn-ci` release to install |

Outputs: `output-dir`, `artifact-name`, `version`.

- **`output-dir` is an input, not a loghorn environment variable.** A
  workflow that keeps the path in its own variable passes it:
  `output-dir: ${{ env.OTEL_OUT }}`. A second, built-in way to set it would
  need precedence rules, and a leftover value would redirect files silently.
- **The upload takes everything in the directory**, not only `collect`'s
  files, so a workflow can send crash reports to the same place.
- **The artifact name is unique by default.** GitHub refuses a second
  artifact of the same name in a run, and the action may be used by several
  steps, jobs and shards. The name is not something `import` may rely on.
- **The upload never fails the job**: it runs with `always()` and
  `continue-on-error`, and an empty directory is a warning.
- **`run` reaches the script through the environment**, never pasted into it,
  so its text can't change the action's own script.

### Installing

- **Version.** Pinning the action pins the binary. Used at a branch, it takes
  the latest stable release and says which. Pinned to a commit SHA, it needs
  `version` and fails without it: the latest release would change what a
  pinned job runs.
- It picks the archive from the runner's OS and architecture, downloads it
  and `checksums.txt` from that release, checks the SHA-256, unpacks into a
  new folder under `RUNNER_TEMP` and adds that to `GITHUB_PATH`. It needs no
  root and leaves nothing on a self-hosted runner.
- Archive names carry no version (`loghorn-ci_linux_amd64.tar.gz`, and so on),
  so the latest release's URL is fixed.
- **When it can't install.** An unsupported platform, a version that doesn't
  exist or a wrong checksum fails the step, before the tests, with a message
  that says what to do. A download that fails after retries (GitHub is down)
  does not: the action warns and runs the command without capture. With no
  `run` it fails, as installing was all it had to do.
- The download address can be overridden, so this repository's CI runs the
  action (`uses: ./`) on archives it has just built, before any release.

### It needs a release

The repository has none yet. So this work is done only when a release holds
`loghorn-ci` and another repository has used the action from it. Branch
`release-ci` (not merged), which rewrites the release workflow for five
targets and adds nightly builds, lands first; the `loghorn-ci` job is added
on top of it.

## The command

```
Usage: loghorn collect -output-dir DIR [-grpc] [--] <command> [args...]
```

- Flags go before the command, as for `run`.
- `-output-dir` is required. The directory is made if missing. Files already
  in it are left alone, so several `collect`s can share one.
- `-grpc` tells SDKs that take the protocol from the environment to use gRPC
  (default: HTTP with protobuf). An app whose code builds a gRPC or HTTP
  exporter works either way, since one port takes both (below).
- No `-app`, `-tests` or `-serve`: they belong to storing and reading.
- It works the same under an AI agent; it starts no serve.

### Exit status and messages

| Case | Status |
|---|---|
| The command ran | its own status; 128+N when signal N killed it |
| Command not found | 127 |
| No `-output-dir`, or no command | 2, naming what is missing |
| Directory or port can't be set up | 1, before the command starts |
| Telemetry was lost during the run | the command's status, with a warning |

`collect` prints only to stderr; stdout is the command's.

```
loghorn: collecting OTLP to otel-out (run 20261221T194500Z-4821a9f3)
loghorn: collected 1,204 log records, 8,310 spans and 96 metric points
```

When nothing arrived, the last line is a warning that says what to check:
that the app starts an OpenTelemetry SDK, and that `OTEL_SDK_DISABLED` isn't
`true`.

## Running the command

Order, by the rule in `CLAUDE.md` that everything that can fail comes before
the child: parse flags, make the directory, write the summary file (below),
bind the port, start the receiver, start the command.

- **Streams.** The command inherits stdin, stdout and stderr directly; there
  is no pipe or pty, so its output, colours and buffering are as without
  `collect`. `runner.StartChild` always pipes, so it needs an option for this.
- **One port for both protocols**, free, on 127.0.0.1, never 4317/4318. A
  request over HTTP/2 with an `application/grpc` content type goes to the
  gRPC service, any other to the HTTP handler. Checked with the Go SDK: a
  gRPC trace exporter and an HTTP log exporter given the same
  `OTEL_EXPORTER_OTLP_ENDPOINT` both got through. `run` and `serve` keep
  their two ports.
- **Environment.** `OTEL_EXPORTER_OTLP_ENDPOINT` names the port, overriding a
  value already set: HTTP exporters add `/v1/<signal>` to it, gRPC ones use it
  as it is. The per-signal endpoint, protocol and insecure variables are
  removed, since they would win over it. So are
  `OTEL_EXPORTER_OTLP_CERTIFICATE`, `_CLIENT_CERTIFICATE` and `_CLIENT_KEY`,
  generic and per signal: with an `http://` endpoint Go's HTTP log exporter
  refuses to start when one is set. `OTEL_EXPORTER_OTLP_PROTOCOL` is
  `http/protobuf`, or `grpc` with `-grpc`; `OTEL_EXPORTER_OTLP_INSECURE` is
  `true`; the logs, traces and metrics exporters are `otlp`. This is not
  `otlp.ChildEnv`, whose rules `run` keeps, but shares its handling of
  `OTEL_RESOURCE_ATTRIBUTES`.
- **Normal end.** The command exits by itself. `collect` waits for requests
  in flight (`Receiver.Drain`, 500 ms idle, 3 s at most, as `run` does),
  finishes the summary and exits.
- **Signals.** SIGTERM and SIGHUP are forwarded to the command, then the
  normal end follows. SIGINT is forwarded when stdin is not a terminal; at a
  terminal the command already gets it. A process that ignores the signal is
  not killed by `collect`; GitHub kills it.

## The files

```
otel-out/
  20261221T194500Z-4821a9f3.logs.jsonl
  20261221T194500Z-4821a9f3.traces.jsonl
  20261221T194500Z-4821a9f3.metrics.jsonl
  20261221T194500Z-4821a9f3.collect.json
```

- **Name.** The run ID, then the signal. The ID is the UTC start time and
  eight random hex characters (four more than `NewRunID` gives), because
  matrix jobs start in the same second and their artifacts may be unpacked
  into one directory. On GitHub Actions the job (`GITHUB_JOB`, with anything
  outside `[A-Za-z0-9_-]` made `-`) goes between the two, for a person
  reading the listing: `20261221T194500Z-4821a9f3.unit.logs.jsonl`.
- **The name is for people.** Nothing that reads the files may require it.
- **A signal's file is made with its first request**, so there are at most
  three data files per `collect`: per job, not per workflow run, since jobs
  run on separate machines.
- **One line is one export request** as OTLP/JSON: `resourceLogs`,
  `resourceSpans` or `resourceMetrics`. A request with no records writes no line.

### Encoding

A request arrives as protobuf (HTTP or gRPC) or OTLP/JSON. All are decoded,
then written the same way: protojson with enums as numbers, made compact, and
with trace and span IDs as lowercase hex. Protojson writes IDs as base64,
which OTLP/JSON does not allow, so this needs the inverse of `fixHexIDs` and
`fixSpanHexIDs`, and both directions for metric exemplars, which the receiver
has not had to read. Fields a newer OTLP adds are dropped, as serve does.

### Writing

- A line is written, whole, **before** the request is answered. So whatever
  the SDK was told is stored survives `collect` being killed. There is no
  fsync: a lost machine loses its artifact anyway.
- Writes to one file are serialized. After a failed write the file is cut
  back to its last whole line, so no later line is joined to a torn one.
- A failed write answers with an error OTLP does not retry: 500 (HTTP) or
  `Internal` (gRPC). SDKs retry 503 and `Unavailable` for up to a minute, so
  a full disk would stall every flush and the job with it. The failure is
  warned about once on stderr with the reason; the next request is tried as usual.
- Requests refused for size (`MaxBody`, 16 MB) or as malformed are counted
  and reported at the end.

### The summary file

`….collect.json` is written at the start and replaced, by rename, at the end:

```json
{
  "version": 1,
  "run_id": "20261221T194500Z-4821a9f3",
  "started": "2026-12-21T19:45:00Z",
  "ended": "2026-12-21T19:52:10Z",
  "exit_status": 1,
  "log_records": 1204, "spans": 8310, "metrics": 96,
  "refused_requests": 0, "failed_writes": 0,
  "resource": {"vcs.repository.url.full": "https://github.com/o/r"}
}
```

`metrics` counts data points. Without `ended`, `collect` was killed: the data files are good, but the run
may be cut short. The command line is not recorded, since arguments can hold
secrets.

### Identity on every record

The command's `OTEL_RESOURCE_ATTRIBUTES` gains `loghorn.run.id` (the run ID)
and the identity `run` adds: host, repository, branch, commit. The user's own
values win, as today. On GitHub Actions (`GITHUB_ACTIONS=true`):

- **Branch:** `GITHUB_HEAD_REF`, else `GITHUB_REF_NAME` when
  `GITHUB_REF_TYPE` is `branch`. A CI checkout has a detached HEAD, so git
  can't tell it.
- **Commit:** left out for a pull request, where the checkout is GitHub's
  temporary merge commit, not the branch's.
- **Run:** `cicd.pipeline.name`, `cicd.pipeline.run.id` and
  `cicd.pipeline.run.url.full` (with the attempt), from `GITHUB_WORKFLOW`,
  `GITHUB_RUN_ID` and friends. `import` puts the same run ID on job logs.

**Every row carries them.** An SDK may ignore the variable, or drop all of it
over one bad character, and an app may build its own resource. So `collect`
also adds the whole set, the user's `OTEL_RESOURCE_ATTRIBUTES` pairs included,
to each resource it receives, for logs, spans and metrics alike, before the
line is written. A key the resource already has keeps the app's value, even
an empty one: that is OTel's own order, where the variable is secondary to
what the app sets. The one exception is `service.name`: a value of
`unknown_service`, alone or as `unknown_service:<process>`, is the SDK's
placeholder for "not set", so a known name replaces it. `OTEL_SERVICE_NAME`
counts as `service.name` here and beats one in `OTEL_RESOURCE_ATTRIBUTES`, as
in the OTel specification. A workflow can so tag everything a job emits:

```yaml
env:
  OTEL_RESOURCE_ATTRIBUTES: team=payments,test.tier=unit
```

The summary's `resource` holds the same set.

## What later work can rely on

For whoever builds the artifact import (#45):

- `loghorn.run.id` identifies one `collect`: the key for skipping what is
  already stored. `collect` puts it on every resource, and in the summary.
- A missing `ended` marks a run cut short.
- The summary is the one file in loghorn's own format. It is a help, not a
  requirement: the data files must import without it, or with a `version`
  the reader doesn't know.
- Order within a file is arrival order, not record time.
- A last line with no newline is a request cut off by a kill and never
  acknowledged: ignore it.
- Artifact contents are untrusted: a pull request can write anything there.

## The slim build

`collect` needs no DuckDB, web view or cgo. Its code goes in
`internal/collect`, and a second main package, `cmd/loghorn-ci`, has it as a
subcommand: `loghorn-ci collect -output-dir DIR -- <cmd>`, with the same
arguments, help and behaviour as `loghorn collect`.

The name says where it is used. Not `loghorn-collector`: log collectors
usually read stdout, and OpenTelemetry's Collector is a long-running service.
Not `-lite` or `-slim`: they suggest it can store and show logs.

Measured on a throwaway main with both receivers and the child runner,
`CGO_ENABLED=0`, stripped:

| | Size |
|---|---|
| Linux x64 | 13.7 MB (5.3 MB gzipped) |
| Linux ARM64 | 12.8 MB |
| macOS ARM64 | 13.2 MB |
| Windows x64 | 14.1 MB |

The full binary is about 100 MB on macOS, needs glibc 2.35 on Linux, and has
no ARM or macOS release. The release workflow gains one job that
cross-compiles the slim build for Linux, macOS (both x64 and ARM64) and
Windows x64, and adds the archives to the release and its `checksums.txt`.

- `internal/collect` must not import `wrap` or `recorder`, which reach DuckDB
  through `store`. A test checks its dependencies.
- `readGit` and `runIdentity` are in the main package; they move to an
  internal package both mains can use.

## Limits to document

- **A killed process loses its last batch.** An SDK sends in batches, so a
  worker that crashes or exits without shutting its SDK down never sends
  what it held. A synchronous file exporter doesn't have this gap; an app
  moving off one should check its crash cases first.
- **Artifacts aren't masked.** GitHub hides secrets in logs, not in
  artifacts, and anyone who can read a repository can download them. An app
  that puts secrets in telemetry would expose them.
- **Containers can't reach the receiver**, since it listens on 127.0.0.1 (#46).

## Documentation

`topHelp` (and its README copy) gets a `collect` line under Capture;
`collect` gets its help text; a guide page covers the action, its
inputs and the limits. `docs/DECISIONS.md` gets entries, at the
next free numbers, for: the one-step action, `collect` as its own
wrapping command, OTLP/JSON Lines as the artifact format, and the slim build.

## Done when

- Logs, spans and metrics land in the three files with correct IDs, and
  decode back to the request that was sent: from the Go SDK over
  HTTP/protobuf and gRPC on the one port, and from posted OTLP/JSON fixtures.
- The same from Node's HTTP and gRPC exporters, run by a CI workflow that
  installs them at pinned versions (no Node project is added to the Go tests).
- Every row carries the `OTEL_RESOURCE_ATTRIBUTES` pairs and
  `loghorn.run.id`, also from an app that ignores the variable.
- The status table above holds, each row with a test.
- `collect` killed with SIGKILL mid-run leaves every acknowledged request as
  a whole, valid line (at most one unterminated line follows, at the end of a
  file), and a summary without `ended`.
- SIGTERM ends the command, and the summary is complete.
- A write failure is reported, leaves whole lines, keeps the command's status
  and doesn't stall an SDK that flushes at exit.
- A test shows what survives when a process under the command is killed.
- It runs beside a live `serve` without touching its socket, ports or data.
- The action, on Linux, macOS and Windows runners: a passing and a failing
  command each upload an artifact and give the step the command's result; two
  uses in one job don't collide; `output-dir` and a file the tests put there
  are honoured; a wrong checksum fails; a failed download still runs the tests.
- `internal/collect` has no DuckDB dependency, and the slim build
  cross-compiles without cgo.
- A release holds `loghorn-ci`, and a workflow in another repository has
  captured a real test run with `uses: jimbeveridge/loghorn@<tag>`.

## Claude's calls (for the user to check)

1. The slim build is part of this work (its name, `loghorn-ci`, is the user's
   choice).
2. A fourth, small summary file per `collect`.
3. A failure to write telemetry never changes the exit status.
4. GitHub's run, branch and repository are added to records automatically.
5. The job name is in the file name.
6. The command's own stdout and stderr are not recorded.
7. A failed write is not retried, so a full disk can't stall a job.
8. A GitHub outage during install runs the tests without capture, with a
   warning, rather than failing them.
9. `run` uses bash on every OS, Windows included.

## Left to the builder

- Whether IDs are rewritten on the decoded document or while encoding.
- How requests in flight are drained when gRPC is served over the HTTP server.
- Package names, other than `internal/collect` and `cmd/loghorn-ci`.
