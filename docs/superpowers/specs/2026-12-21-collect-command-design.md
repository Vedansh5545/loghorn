# `loghorn collect`: capture a CI run's telemetry — design

**Date:** 2026-12-21 · **Status:** draft, for the user's review ·
**Issue:** #40 · **Related:** `2026-12-20-import-archive-design.md` (branch
`import-parquet`: how imported test data is stored)

## Why

Telemetry from tests in CI is worth reading in loghorn, but a CI job has no
`serve` to send it to. The OTel SDKs have no standard way to write files, so
each app under test needs its own exporter and its own setting, different in
each language. Every SDK can send OTLP over the network, so loghorn can be
the receiver in the job and write the files itself.

The whole path, of which this spec is steps 1 and 2:

1. A workflow step runs the tests: `loghorn collect -output-dir DIR -- npm test`.
2. `collect` writes what it receives to files in `DIR`.
3. A later step uploads `DIR` as an artifact.
4. On the dev machine, `loghorn import` fetches the run's artifacts and job
   logs. **Later work, not this spec.**

## Goals

- A test command's logs, spans and metrics are captured with nothing but the
  standard `OTEL_*` variables, which `collect` sets.
- The job's result is the command's result. Telemetry never fails a job.
- What the SDK was told is stored is in a file, even if `collect` is killed.
- The files are standard OTLP/JSON Lines, readable by other tools.
- A workflow gets `loghorn-ci` with one `uses:` line.
- A small build runs on GitHub's Linux and macOS runners (x64 and ARM64) and
  its Windows x64 ones.

## Non-goals

- Reading the files (`import`), and storing metrics in loghorn.
- `collect` without a command, for capturing across several steps.
- `run -collect`. `run` records to serve; a flag must not turn it into
  another command (cli-design rule 3).
- Recording the command's stdout and stderr: GitHub's job log has them, and
  `import` already reads it.
- An action that runs the tests or uploads the files. The action here only
  installs `loghorn-ci`; the other two are ordinary steps.
- Receiving from containers. The receivers listen on 127.0.0.1 only.

## Anti-goals

- A job that hangs, or fails, because of telemetry.
- Losing telemetry without saying so.
- Touching a `serve`, its socket, its ports or its data folder on a
  self-hosted runner.

## Approaches considered

How the job receives telemetry:

- **A. Wrap the command (chosen).** The receiver lives exactly as long as
  the tests. No readiness check, stop step or fixed port.
- **B. A background receiver across steps**, or a GitHub action that starts
  one and uploads in a `post:` step. It covers several steps, but needs
  start, readiness, stop and flush handled in the workflow. Can be added
  later over the same code.
- **C. The OTel Collector with its file exporter.** Does the capture today,
  but needs a config file and all of B's lifecycle.

What the files hold:

- **A. OTLP/JSON Lines (chosen by the user).** Standard, versioned by OTel,
  keeps metrics.
- **B. loghorn's own record lines.** Simpler to import, but drops metrics
  and only loghorn reads them.
- **C. Parquet.** Rejected by the user because it is versioned: the files
  would carry loghorn's archive schema, which has migrations, so the
  `loghorn-ci` a workflow pins and the loghorn on the dev machine would have
  to match. OTLP/JSON is far more stable, so the two can be upgraded apart.

## The command

```
Usage: loghorn collect -output-dir DIR [-grpc] [--] <command> [args...]
```

- Flags go before the command, as for `run`.
- `-output-dir` is required. The directory is made if missing. Files already
  in it are left alone, so several `collect`s can share one.
- `-grpc` means what it means for `run`: point the command's SDK at the
  OTLP/gRPC port, for apps whose code builds a gRPC exporter. Both receivers
  always run; the flag only chooses what the environment names.
- No `-app`, `-tests` or `-serve`: they belong to storing and reading.
- It works the same under an AI agent; it starts no serve.

In a workflow:

```yaml
- uses: jimbeveridge/loghorn/setup-ci@v0.4.0
- name: Tests
  run: loghorn-ci collect -output-dir otel-out -- npm test
- name: Upload telemetry
  if: always()
  continue-on-error: true
  uses: actions/upload-artifact@v7
  with:
    name: otel-${{ github.job }}-${{ strategy.job-index }}
    path: otel-out
```

### Exit status and messages

| Case | Status |
|---|---|
| The command ran | its own status; 128+N when signal N killed it |
| Command not found | 127 |
| No `-output-dir`, or no command | 2, naming what is missing |
| Directory or ports can't be set up | 1, before the command starts |
| Telemetry was lost during the run | the command's status, with a warning |

`collect` prints only to stderr; stdout is the command's.

```
loghorn: collecting OTLP to otel-out (run 20261221T194500Z-4821a9f3)
loghorn: collected 1,204 log records, 8,310 spans and 96 metric points
```

When nothing arrived, the last line is a warning that says what to check:
that the app starts an OpenTelemetry SDK, that `OTEL_SDK_DISABLED` isn't
`true`, and `-grpc`. The existing hint for gRPC sent to the HTTP port is
printed too.

## Running the command

Order, by the rule in `CLAUDE.md` that everything that can fail comes before
the child: parse flags, make the directory, write the summary file (below),
bind both ports, start the receivers, start the command.

- **Streams.** The command inherits stdin, stdout and stderr directly; there
  is no pipe or pty, so its output, colours and buffering are as without
  `collect`. `runner.StartChild` always pipes, so it needs an option for this.
- **Ports.** Two free ports on 127.0.0.1 (`otlp.Listen`), never 4317/4318.
- **Environment.** `otlp.ChildEnv` as for `run`, plus the metrics variables
  (`OTEL_METRICS_EXPORTER=otlp`, and the metrics endpoint, protocol and, with
  gRPC, insecure). `run` must keep not setting those: serve discards metrics.
  As with `run`, a generic `OTEL_EXPORTER_OTLP_ENDPOINT` the user set is kept.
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

An app may ignore the variable, so the summary's `resource` holds the same
keys and a reader can fill them in.

## What later work can rely on

For whoever builds the artifact import:

- `loghorn.run.id` identifies one `collect`: the key for skipping what is
  already stored. It is on the records of an app that honours the variable,
  and always in the summary.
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

## The setup action

`uses: jimbeveridge/loghorn/setup-ci@<tag>` puts `loghorn-ci` on the PATH of
the job's later steps. It is a composite action in this repository
(`setup-ci/action.yml` and one bash script), so there is no JavaScript to
build and nothing else to publish.

- **Version.** Input `version`, a release tag. Its default is the tag the
  action itself is used at, so pinning the action pins the binary. Used at a
  branch or a commit SHA it takes the latest stable release, and says which.
- **Install.** It picks the archive from the runner's OS and architecture,
  downloads it and `checksums.txt` from that release, checks the SHA-256,
  unpacks into a new folder under `RUNNER_TEMP` and adds that to
  `GITHUB_PATH`. It needs no root and leaves nothing on a self-hosted runner.
- **Output.** `version`, the version installed.
- **Failure.** An unsupported platform, a missing release or a wrong checksum
  fails the step with a message that says what to do. This is setup, not
  telemetry: a silent pass would only move the error to the test step, where
  `loghorn-ci` is not found.
- **Archive names carry no version** (`loghorn-ci_linux_amd64.tar.gz`, and so
  on), so the latest release's URL is fixed.
- **Tests.** The script's download address can be overridden, so this
  repository's CI installs from archives it has just built, on Linux, macOS
  and Windows, before any release has them.

Uploading stays an ordinary `actions/upload-artifact` step: a composite
action can't have a step that runs after the tests, and the workflow already
chooses the artifact's name and retention.

**It needs a release.** The repository has none yet, so the action works for
other repositories only once the first tag that includes `loghorn-ci` is
published. Branch `release-ci` (not merged) rewrites the release workflow for
five targets and adds nightly builds; the release job here is written against
whichever version is on `main` by then.

## Limits to document

- **A killed process loses its last batch.** An SDK sends in batches, so a
  worker that crashes or exits without shutting its SDK down never sends
  what it held. A synchronous file exporter doesn't have this gap; an app
  moving off one should check its crash cases first.
- **Artifacts aren't masked.** GitHub hides secrets in logs, not in
  artifacts, and anyone who can read a repository can download them. An app
  that puts secrets in telemetry would expose them.
- **Containers can't reach the receiver**, since it listens on 127.0.0.1.

## Documentation

`topHelp` (and its README copy) gets a `collect` line under Capture;
`collect` gets its help text; a guide page covers the workflow above, the
setup action and the limits. `docs/DECISIONS.md` gets entries, at the
next free numbers, for: `collect` as its own wrapping command, OTLP/JSON
Lines as the artifact format, and the slim build.

## Done when

- Logs, spans and metrics land in the three files with correct IDs, and
  decode back to the request that was sent: from the Go SDK over
  HTTP/protobuf and gRPC, and from posted OTLP/JSON fixtures (no Node
  project is added for this).
- The status table above holds, each row with a test.
- `collect` killed with SIGKILL mid-run leaves every acknowledged request as
  a whole, valid line (at most one unterminated line follows, at the end of a
  file), and a summary without `ended`.
- SIGTERM ends the command, and the summary is complete.
- A write failure is reported, leaves whole lines, keeps the command's status
  and doesn't stall an SDK that flushes at exit.
- A test shows what survives when a process under the command is killed.
- It runs beside a live `serve` without touching its socket, ports or data.
- The setup action installs a working `loghorn-ci` on Linux, macOS and
  Windows runners, and refuses a wrong checksum.
- `internal/collect` has no DuckDB dependency, and the slim build
  cross-compiles without cgo.
- On GitHub Actions, a workflow in this repository uses the action, runs
  `collect`, uploads
  the artifact, and a later job checks the files.

## Claude's calls (for the user to check)

1. The slim build is part of this work (its name, `loghorn-ci`, is the user's
   choice).
2. A fourth, small summary file per `collect`.
3. A failure to write telemetry never changes the exit status.
4. GitHub's run, branch and repository are added to records automatically.
5. The job name is in the file name.
6. The command's own stdout and stderr are not recorded.
7. A failed write is not retried, so a full disk can't stall a job.
8. The action only installs; it is `setup-ci` in this repository, and its tag
   picks the binary's version.

## Left to the builder

- Whether IDs are rewritten on the decoded document or while encoding.
- How `ChildEnv` takes the metrics choice.
- Package names, other than `internal/collect` and `cmd/loghorn-ci`.
