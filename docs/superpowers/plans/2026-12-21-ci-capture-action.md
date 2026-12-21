# CI Capture Action Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: execute this plan with
> agent-orchestration:orchestrating-plans. Steps use checkbox (`- [ ]`)
> syntax for tracking.

**Goal:** A GitHub action that runs a workflow's tests, captures the
OpenTelemetry data they send, and uploads it as an artifact.

**Architecture:** `internal/collect` wraps a command: it receives OTLP on one
loopback port (HTTP and gRPC), writes each export request as a line of
OTLP/JSON before answering it, and exits with the command's status. Two
mains use it: `loghorn collect` and the DuckDB-free `loghorn-ci collect`. A
composite action at the repository root installs `loghorn-ci`, runs the tests
under it and uploads the directory.

**Tech Stack:** Go 1.26, google.golang.org/grpc, protojson, bash, GitHub
composite actions.

**Spec:** `docs/superpowers/specs/2026-12-21-collect-command-design.md`

**Not in this plan:** the release job that publishes the `loghorn-ci`
archives. Branch `release-ci` rewrites the release workflow and lands first;
the job is then a small change that calls Task 7's
`scripts/build-loghorn-ci.sh`. Pushing, landing and publishing each need the
user's explicit go-ahead; no task does them.

## Global Constraints

- `internal/collect` and `cmd/loghorn-ci` must build with `CGO_ENABLED=0` and
  must not depend on DuckDB, `internal/wrap` or `internal/recorder`.
- `run`, `serve` and `import` behave exactly as before: `otlp.ChildEnv`,
  `NewReceiver`, `Serve`, `ServeGRPC` and `Drain` keep their behaviour.
- Telemetry never changes the command's exit status, and never makes the
  command hang: a failed write answers HTTP 500 or gRPC `Internal`, never 503
  or `Unavailable`.
- A line is written whole before its request is answered.
- `collect` prints to stderr only, each line starting `loghorn: `; stdout is the command's.
- The receiver listens on 127.0.0.1 only, on a free port, never 4317 or 4318.
- `collect` never opens the data folder or serve's socket.
- The command line is never recorded in a file.
- loghorn is a public repository: never name a private project, its paths or
  its services in code, tests, docs or commit messages. Use `app`, `example`.
- Tests that start a loghorn binary set `LOGHORN_SOCKET` and
  `LOGHORN_DATA_DIR` to temporary places (`loghornCmd` in `e2e_test.go` does).
- Commit with an explicit pathspec, and end commit messages with
  `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`. Do not push.

## Review Focus

- The command exits while a process it left behind keeps sending: `collect`
  still exits, within about 3 s (Task 5).
- The job already sets `OTEL_*` variables, such as a per-signal endpoint or
  `OTEL_TRACES_EXPORTER=console`: the telemetry still reaches the files (Task 3).
- Attribute keys that look like IDs (`traceId`) and `bytesValue` attributes
  are written unchanged; only real ID fields become hex (Task 1).
- `output-dir` is relative and holds a space, and `working-directory` is set:
  files land relative to the workspace, not the working directory (Task 7).
- A `run` of several lines with quotes, `$` and a failing middle line runs as
  written and fails the step (Task 7).

## File map

| File | Responsibility |
|---|---|
| `internal/otlp/json.go` | OTLP/JSON encoding and decoding of export requests; record counts |
| `internal/otlp/capture.go` | A receiver that hands over whole requests, and one port for both protocols |
| `internal/otlp/env.go` | adds `CollectEnv` |
| `internal/identity/` | git and GitHub Actions identity, shared by both mains |
| `internal/runner/child.go` | adds `Options.Inherit` |
| `internal/collect/` | `files.go`, `summary.go`, `collect.go` |
| `cmd_collect.go`, `cmd/loghorn-ci/main.go` | the two entry points |
| `scripts/build-loghorn-ci.sh` | cross-compiles the archives and checksums |
| `action.yml`, `action/*.sh` | the action |
| `.github/workflows/action.yml` | tests the action on GitHub's runners |

---

### Task 1: OTLP/JSON encoding

**Files:**
- Create: `internal/otlp/json.go`, `internal/otlp/json_test.go`
- Modify: `internal/otlp/receiver.go` (move `unmarshal`, `eachObject`,
  `hexToBase64`, `fixHexIDs`, `fixSpanHexIDs` into `json.go`)

**Interfaces:**
- Produces, in package `otlp`:
  - `func MarshalJSON(req proto.Message) ([]byte, error)`: one line of
    OTLP/JSON, no newline, for an `ExportLogsServiceRequest`,
    `ExportTraceServiceRequest` or `ExportMetricsServiceRequest`; an error
    for any other type.
  - `func UnmarshalJSON(body []byte, req proto.Message) error`: the inverse,
    unknown fields dropped, choosing the ID fix by `req`'s type.
  - `func CountRecords(req proto.Message) int`: log records, spans, or metric
    data points over all five metric kinds.

- [ ] **Step 1: Write failing tests** in `json_test.go`:
  - `TestMarshalJSONRoundTrip`: for each signal, build a request with every ID
    field set (log record; span with parent and a link; an exemplar in each of
    gauge, sum, histogram and exponential histogram), an int64 attribute, a
    `bytesValue` attribute and `<` in a string.
    `proto.Equal(got, want)` after `MarshalJSON` then `UnmarshalJSON`.
  - `TestMarshalJSONShape`: output has no `\n`; contains
    `"traceId":"0102030405060708090a0b0c0d0e0f10"` and
    `"spanId":"0102030405060708"`; enums are numbers (`"kind":2`,
    `"severityNumber":9`); an int64 attribute is `"intValue":"42"`; `<` is not escaped.
  - `TestMarshalJSONLeavesAttributes`: attributes with keys `traceId` and
    `spanId`, a kvlist value holding key `traceId`, and `bytesValue` bytes
    `{1,2,3}` come out unchanged (`"bytesValue":"AQID"`).
  - `TestCountRecords`: 2 log records; 3 spans over two scopes; a gauge with 2
    points plus a histogram with 1 → 3; an empty request → 0.
- [ ] **Step 2:** Run `go test ./internal/otlp -run 'JSON|CountRecords'`. Expected: build failure, undefined names.
- [ ] **Step 3: Implement.** `MarshalJSON` runs protojson with
  `UseEnumNumbers: true`, decodes with `UseNumber`, rewrites IDs from base64
  to lowercase hex by walking the known structure (never by key name alone),
  and encodes with `SetEscapeHTML(false)`, newline trimmed. Exemplars live at
  `resourceMetrics[].scopeMetrics[].metrics[].{gauge,sum,histogram,exponentialHistogram}.dataPoints[].exemplars[]`.
  The receiver's logs and traces handlers keep their behaviour through the moved functions.
- [ ] **Step 4:** Run `go test ./internal/otlp && go vet ./internal/otlp`. Expected: PASS.
- [ ] **Step 5: Commit** `otlp: encode export requests as OTLP/JSON`.

### Task 2: A capturing receiver on one port

Review: full

**Files:**
- Create: `internal/otlp/capture.go`, `internal/otlp/capture_test.go`
- Modify: `internal/otlp/receiver.go`, `internal/otlp/grpc.go`

**Interfaces:**
- Consumes: `UnmarshalJSON` (Task 1).
- Produces, in package `otlp`:
  - `type Signal int` with `Logs`, `Traces`, `Metrics`, and
    `func (s Signal) String() string` giving `logs`, `traces`, `metrics`.
  - `type Capture func(sig Signal, req proto.Message) error`, called
    concurrently, before the request is answered.
  - `func NewCaptureReceiver(capture Capture, refused func()) *Receiver`:
    `refused` runs once per request turned away as too large or malformed.
  - `func (r *Receiver) ServeBoth(ln net.Listener)`: HTTP and gRPC on `ln`.
  - `func FillResource(req proto.Message, attrs []ResourceAttr)`: adds each
    attribute, as a string value, to every resource of the request that lacks
    its key; a missing `Resource` is created; all three signals. A key that is
    present is kept, even when its value is empty, except a string
    `service.name` equal to `unknown_service` or starting `unknown_service:`
    (the SDK's placeholder), which is replaced when `attrs` has `service.name`.
  - `Drain` works on it with its documented contract: no `Capture` call
    starts or is running once it returns.

- [ ] **Step 1: Write failing tests:**
  - `TestCaptureBothProtocolsOnePort`: with one `ServeBoth` listener, the Go
    SDK's `otlptracegrpc` and `otlploghttp` exporters, both given only
    `OTEL_EXPORTER_OTLP_ENDPOINT=http://<addr>`, produce one `Traces` and one
    `Logs` capture. Bound every exporter context at 5 s, with retry off.
  - `TestCaptureWholeRequest`: for all three signals, over HTTP protobuf, HTTP
    JSON and raw gRPC clients, the captured message is `proto.Equal` to the one sent.
  - `TestCaptureErrorIsNotRetryable`: `Capture` returning an error gives HTTP
    500, and gRPC `codes.Internal`.
  - `TestCaptureRefused`: a body over `MaxBody` and a malformed body, on each
    protocol, each call `refused` once and `Capture` never.
  - `TestCaptureDrain`: `Drain(0, 200ms)` with a `Capture` blocked in flight
    on gRPC returns, does not panic, and no `Capture` starts after it returns.
  - `TestFillResource`, for each signal: a resource without the keys, one that
    has `team` set to another value (kept), and a nil resource; two resources
    in one request are both filled; `team` set to `""` stays empty.
  - `TestFillResourceServiceName`: `unknown_service` and
    `unknown_service:node` become `api` when attrs has `service.name=api` (one
    `service.name` in the result), and stay when attrs has none; `web` and
    `unknown_services` stay.
  - `TestCaptureHostGuard`: an HTTP request with `Host: example.com` gets 403.
- [ ] **Step 2:** Run `go test ./internal/otlp -run Capture`. Expected: build failure.
- [ ] **Step 3: Implement.** `ServeBoth` uses one `http.Server` with
  `ReadHeaderTimeout: 10 * time.Second` and `Protocols` set to HTTP/1 and
  unencrypted HTTP/2. A request with `ProtoMajor == 2` and a content type
  starting `application/grpc` goes to `grpc.Server.ServeHTTP`; the rest to
  `Receiver.ServeHTTP`. grpc-go's `GracefulStop` panics for connections served
  through `ServeHTTP`, so do not store this server in `r.gsrv`: shut down the
  HTTP server, then call `Stop`. gRPC refuses oversized and malformed messages
  before a handler runs: count those with a `stats.Handler` on RPCs that end
  in an error no handler returned. Drain's closed check answers 503 or
  `Unavailable`, as today; that is at shutdown, not a failed write.
- [ ] **Step 4:** Run `go test -race ./internal/otlp && go vet ./internal/otlp`. Expected: PASS.
- [ ] **Step 5: Commit** `otlp: a receiver that captures whole requests on one port`.

### Task 3: The command's environment and identity

**Files:**
- Create: `internal/identity/identity.go`, `internal/identity/identity_test.go`
- Modify: `internal/otlp/env.go`, `internal/otlp/env_test.go`, `workspace.go`,
  `workspace_test.go`, and the callers of `readGit`, `runIdentity`, `gitInfo`

**Interfaces:**
- Produces:
  - `identity.Git{Root, Repo, Branch, Commit string}`,
    `identity.ReadGit(dir string) (Git, bool)`,
    `identity.Run(environ []string, host string, g Git, inGit bool) []otlp.ResourceAttr`:
    `readGit`, `gitInfo` and `runIdentity` moved, behaviour and comments kept.
  - `identity.Collect(environ []string, host string, g Git, inGit bool) []otlp.ResourceAttr`:
    `Run`, with the GitHub values below when `GITHUB_ACTIONS=true`.
  - `otlp.CollectEnv(environ []string, endpoint, runID string, attrs []ResourceAttr, grpc bool) []string`.

- [ ] **Step 1: Write failing tests:**
  - `TestCollectEnv`: from an environment holding
    `OTEL_EXPORTER_OTLP_ENDPOINT=https://backend`,
    `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=https://other`,
    `OTEL_EXPORTER_OTLP_LOGS_PROTOCOL=grpc`, `OTEL_EXPORTER_OTLP_METRICS_INSECURE=false`,
    `OTEL_TRACES_EXPORTER=console`, `OTEL_SDK_DISABLED=true` and `PATH=/bin`, the
    result has `OTEL_EXPORTER_OTLP_ENDPOINT=<endpoint>`,
    `OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf`,
    `OTEL_EXPORTER_OTLP_INSECURE=true`, `OTEL_LOGS_EXPORTER`,
    `OTEL_TRACES_EXPORTER` and `OTEL_METRICS_EXPORTER` = `otlp`; no
    `OTEL_EXPORTER_OTLP_{LOGS,TRACES,METRICS}_{ENDPOINT,PROTOCOL,INSECURE}`;
    `OTEL_SDK_DISABLED` and `PATH` unchanged; no key twice. With grpc the
    protocol is `grpc` and the rest is the same.
  - `TestCollectEnvResourceAttributes`: gains `loghorn.run.id=<runID>` and the
    attrs, the user's values winning, encoded as `ChildEnv` encodes them.
  - `TestCollectGitHub`, table: a push to a branch (branch from
    `GITHUB_REF_NAME`, `GITHUB_REF_TYPE=branch`, commit from git); a pull
    request (`GITHUB_HEAD_REF` set: branch from it, no commit); a tag
    (`GITHUB_REF_TYPE=tag`: no branch); not on GitHub (same as `Run`). On
    GitHub also `cicd.pipeline.name` = `GITHUB_WORKFLOW`,
    `cicd.pipeline.run.id` = `GITHUB_RUN_ID`, `cicd.pipeline.run.url.full` =
    `$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/attempts/$GITHUB_RUN_ATTEMPT`,
    and the repository from `$GITHUB_SERVER_URL/$GITHUB_REPOSITORY` when git
    gives none. A key in the user's `OTEL_RESOURCE_ATTRIBUTES` keeps the user's value.
- [ ] **Step 2:** Run `go test ./internal/otlp ./internal/identity -run 'Collect'`. Expected: build failure.
- [ ] **Step 3: Implement.** Take `ChildEnv`'s building of
  `OTEL_RESOURCE_ATTRIBUTES` out into an unexported helper both use.
- [ ] **Step 4:** Run `go test ./internal/otlp ./internal/identity && go vet . ./internal/identity && go test . -run 'Git|Identity|Workspace|ChildEnv'`. Expected: PASS.
- [ ] **Step 5: Commit** `identity: share the git identity, and add a CI run's`.

### Task 4: The capture files

Review: full

**Files:**
- Create: `internal/collect/files.go`, `internal/collect/summary.go`, `internal/collect/files_test.go`, `internal/collect/summary_test.go`

**Interfaces:**
- Consumes: `otlp.Signal`, `otlp.MarshalJSON`, `otlp.CountRecords`.
- Produces, in package `collect`:
  - `func newID(now time.Time) string`: `20261221T194500Z-4821a9f3`, eight random hex characters.
  - `func stem(id, job string) string`: `id`, or `id + "." + job` with every
    character outside `[A-Za-z0-9_-]` in `job` made `-`.
  - `type files struct`, `func newFiles(dir, stem string) *files`,
    `func (f *files) capture(sig otlp.Signal, req proto.Message) error`
    (an `otlp.Capture`), `func (f *files) counts() counts`, `func (f *files) close() error`.
  - `type counts struct { Logs, Spans, Metrics, FailedWrites int }`, stored records only.
  - `type summary struct` with JSON keys `version` (1), `run_id`, `started`,
    `ended` (omitted when unset), `exit_status` (omitted until ended, present
    when 0), `log_records`, `spans`, `metrics`, `refused_requests`,
    `failed_writes`, `resource`; `func (s summary) write(path string) error`,
    through a temporary file in the same directory and a rename.

- [ ] **Step 1: Write failing tests:**
  - `TestCaptureWritesOneLinePerRequest`: two log requests and one trace
    request give `<stem>.logs.jsonl` with 2 lines and `<stem>.traces.jsonl`
    with 1, each decoding with `otlp.UnmarshalJSON` to its request, and no metrics file.
  - `TestCaptureSkipsEmpty`: a request with no records returns nil and makes no file.
  - `TestCaptureConcurrent`: 50 goroutines each capturing 20 requests give 1,000 whole lines (run with `-race`).
  - `TestCaptureFailedWrite`: with a file whose `Write` stores half the bytes
    and fails once, `capture` returns the error, the next one succeeds, the
    file holds only whole lines, and `FailedWrites` is 1.
  - `TestSummaryWithoutEnd` and `TestSummaryEnded`: no `ended` or
    `exit_status` key before the end; both after, with `"exit_status":0`; no temporary file left.
  - `TestStem`: job `build (a/b)` gives `<id>.build--a-b-`; an empty job gives `<id>`.
- [ ] **Step 2:** Run `go test ./internal/collect`. Expected: build failure.
- [ ] **Step 3: Implement.** Each signal has its own mutex and file, opened at
  its first record with `O_CREATE|O_EXCL|O_WRONLY`, mode 0600. Encode outside
  the lock. A line and its `\n` go in one `Write`. After an error or short
  write, `Truncate` and seek to the offset before it. If that fails too, close
  the file for good and return an error for every later request of that
  signal. The file sits behind a small unexported interface so the test can fail it.
- [ ] **Step 4:** Run `go test -race ./internal/collect && go vet ./internal/collect`. Expected: PASS.
- [ ] **Step 5: Commit** `collect: write export requests to files before answering`.

### Task 5: Running the command

Model: opus
Review: full

**Files:**
- Create: `internal/collect/collect.go`, `internal/collect/collect_test.go`
- Modify: `internal/runner/child.go`, `internal/runner/child_test.go`

**Interfaces:**
- Consumes: Tasks 2 to 4.
- Produces:
  - `runner.Options.Inherit bool`: the child's stdout and stderr are
    loghorn's own (`os.Stdout`, `os.Stderr`); `Stdout()` and `Stderr()` are nil.
  - `collect.Options{Dir string; GRPC bool; Args []string; Stderr io.Writer}` and
    `func Run(o Options) int`, the exit status.
  - `func Flags(fs *flag.FlagSet, o *Options)` registering `-output-dir` and
    `-grpc`; `func Usage(prog string) string`; and `func (o Options) Check() error`,
    whose errors are the usage errors: `-output-dir is required: the directory to write the files to`,
    and `collect needs a command: <prog> collect -output-dir DIR -- <command>`
    (`prog` from an `Options.Prog string` field).

- [ ] **Step 1: Write failing tests.** Use the test binary as the child through
  `TestMain` and an environment variable, as `otel_e2e_test.go` does.
  - `TestInheritPassesStreams` in `runner`.
  - `TestRunStatus`, table: exit 0; exit 3; killed by SIGTERM → 143 (Unix
    only); a command that doesn't exist → 127, with a finished summary;
    `Dir` naming a regular file → 1, and the child never started.
  - `TestRunCapturesSDK`: a child using the Go SDK sends a span over gRPC and a
    log record over HTTP. Both files hold them with `loghorn.run.id` equal to
    the summary's `run_id`, and stderr ends `loghorn: collected 1 log record, 1 span and 0 metric points`.
  - `TestRunFillsAttributes`: with
    `OTEL_RESOURCE_ATTRIBUTES=team=payments,note=a%20b` in `collect`'s
    environment, a child that posts OTLP/JSON by hand for all three signals,
    ignoring the variable, gets `team=payments`, `note=a b` and
    `loghorn.run.id` on every resource; a resource that sets `team` itself
    keeps its value; the summary's `resource` has the same pairs. With
    `OTEL_SERVICE_NAME=api` and `service.name=other` in the variable, a
    resource naming `unknown_service:node` is written as `api`.
  - `TestRunNothingReceived`: stderr has a warning naming the OpenTelemetry SDK and `OTEL_SDK_DISABLED`.
  - `TestRunForwardsSIGTERM` (Unix): signalling `collect` ends the child, and the summary has `ended`.
  - `TestRunKilled` (Unix): SIGKILL `collect` after 20 acknowledged requests:
    20 whole lines, and a summary without `ended`.
  - `TestRunChildKilled` (Unix): a child killed by SIGKILL after one flushed
    batch keeps that batch, and `collect` returns 137.
  - `TestRunLeftoverSender` (Unix): the child exits leaving a grandchild that
    sends every 50 ms: `Run` returns within 5 s.
  - `TestRunFailedWrites`: with the directory made unwritable after the start
    (skip as root and on Windows), the status is the child's, stderr warns
    once, and an SDK child that flushes at exit ends within 5 s.
- [ ] **Step 2:** Run `go test ./internal/collect ./internal/runner`. Expected: FAIL.
- [ ] **Step 3: Implement `Run`** in this order: absolute directory and
  `MkdirAll` (0700); summary; `otlp.Listen`; `ServeBoth`; signals; child;
  wait; `Drain(500*time.Millisecond, 3*time.Second)`; close files; final
  summary; closing message. `signal.Notify` takes SIGINT, SIGTERM and SIGHUP
  before the child starts. The capture passed to the receiver calls
  `otlp.FillResource` and then `files.capture`; the attributes are the
  `otlp.ParseResourceAttrs` pairs of the user's `OTEL_RESOURCE_ATTRIBUTES`
  (with `service.name` from a non-empty `OTEL_SERVICE_NAME` in place of
  theirs), then `identity.Collect`'s, then `loghorn.run.id`, in a fixed order. SIGTERM
  and SIGHUP are forwarded; SIGINT only when
  stdin is not a terminal (`term.IsTerminal`), and is otherwise ignored, as
  the terminal sends it to the child. Do not import `internal/wrap`. The job
  in the stem is `GITHUB_JOB`. Opening line:
  `loghorn: collecting OTLP to <dir as given> (run <id>)`. Counts have
  thousands separators and singular forms. Refused requests and failed writes
  each add a line `loghorn: warning: …` with their number.
- [ ] **Step 4:** Run `go test -race ./internal/collect ./internal/runner && go vet ./internal/collect ./internal/runner && GOOS=windows CGO_ENABLED=0 go vet ./internal/collect`. Expected: PASS.
- [ ] **Step 5: Commit** `collect: run a command and capture its telemetry`.

### Task 6: Both commands

**Files:**
- Create: `cmd_collect.go`, `cmd_collect_test.go`, `cmd/loghorn-ci/main.go`, `cmd/loghorn-ci/main_test.go`
- Modify: `dispatch.go` (`topHelp`, `commands`), `help_topics.go` (`helpOrder`,
  after `run`), `README.md` (the help between its markers)

**Interfaces:**
- Consumes: `collect.Options`, `Flags`, `Usage`, `Check`, `Run`.
- Produces: `loghorn collect` and `loghorn-ci collect`, same flags and
  behaviour. `loghorn-ci` with no arguments prints its usage to stderr and
  returns 2; `loghorn-ci help` and `-h` print it to stdout and return 0; an
  unknown command returns 2.

- [ ] **Step 1: Write failing tests:**
  - `TestCollectUsageErrors`: no `-output-dir`, and no command, each return 2 with Task 5's text.
  - `TestCollectLeavesServeAlone`: with a scratch serve up (`newServeEnv`),
    `loghorn collect` runs, serve still answers, and its record count is unchanged.
  - `TestCollectStdout`: the command's stdout is byte for byte the child's.
  - `TestCollectUnderAgent`: with `CLAUDECODE=1` it runs the same.
  - `TestLoghornCIUsage` in `cmd/loghorn-ci`, for the cases above.
  - `TestNoDuckDB` in `cmd/loghorn-ci`: `go list -deps .` names no package
    containing `duckdb`, `internal/wrap` or `internal/recorder`.
- [ ] **Step 2:** Run `go test . ./cmd/loghorn-ci -run 'Collect|LoghornCI|NoDuckDB'`. Expected: FAIL.
- [ ] **Step 3: Implement.** Load the `cli-design` skill first. `cmdCollect`
  uses `newFlagSet` and `parseCmd(fs, args, false)`. The `topHelp` line, under
  Capture after `run`:
  `  collect -- <cmd> run a command and save its OpenTelemetry data to files, for CI`
  The help says first that it receives OTLP and does not record the command's
  output, then the files, then `-grpc`, with one example. Copy `topHelp` to README.md.
- [ ] **Step 4:** Run `go test . -run 'Collect|Readme|Help|Docs' && go test ./cmd/loghorn-ci && CGO_ENABLED=0 go build -o /dev/null ./cmd/loghorn-ci && go vet . ./cmd/loghorn-ci`. Expected: PASS.
- [ ] **Step 5: Commit** `collect: add the command, and loghorn-ci`.

### Task 7: The action

Model: opus
Review: full

**Files:**
- Create: `action.yml`, `action/install.sh`, `action/prepare.sh`,
  `action/run.sh`, `action/action_test.go`, `scripts/build-loghorn-ci.sh`

**Interfaces:**
- Consumes: `loghorn-ci collect` (Task 6).
- Produces:
  - `scripts/build-loghorn-ci.sh OUTDIR`: builds with `CGO_ENABLED=0 -trimpath
    -ldflags="-s -w"` for linux, darwin (amd64, arm64) and windows (amd64)
    into `loghorn-ci_<os>_<arch>.tar.gz`, each holding `loghorn-ci`
    (`loghorn-ci.exe`) and `LICENSE`, plus `checksums.txt` in `sha256sum` format.
  - `action.yml`: the spec's inputs `run`, `working-directory`, `output-dir`,
    `grpc`, `upload`, `artifact-name`, `retention-days`, `version`; outputs
    `output-dir`, `artifact-name`, `version`.
  - The environment variable `LOGHORN_CI_BASE_URL`, for tests: the address
    that holds the archives and `checksums.txt`, in place of the release's.

- [ ] **Step 1: Write failing tests** in `action/action_test.go` (package
  `action`, skipped on Windows). They run the scripts with `bash`, an
  `httptest` server for the archives (a stub `loghorn-ci` script inside), and
  temporary `RUNNER_TEMP`, `GITHUB_PATH`, `GITHUB_OUTPUT` and `GITHUB_WORKSPACE`:
  - `TestInstall`: the binary is found through the `GITHUB_PATH` entry, for
    `RUNNER_OS`/`RUNNER_ARCH` pairs `Linux/X64`, `Linux/ARM64`, `macOS/ARM64`.
  - `TestInstallVersion`: input `v1.2.3` wins; else action ref `v1.2.3`; else
    (`main`, a SHA, empty) the latest release, named in the log.
  - `TestInstallFails`: a wrong checksum, a 404, and `Windows/ARM64` each exit 1 with an `::error::` line.
  - `TestInstallOutage`: a server answering 503 gives, with a `run`, exit 0,
    `installed=false` and a `::warning::`; without one, exit 1.
  - `TestRunScript`: a `run` of
    `echo "a b"`, `x='$HOME'; echo "$x"`, `false`, `echo never` prints
    `a b` and `$HOME`, not `never`, and exits 1; `collect` got the absolute
    output directory; with `installed=false` the command still runs, bare.
  - `TestPrepare`: `output-dir: my out` with a `working-directory` set becomes
    `$GITHUB_WORKSPACE/my out`; the default is a new folder under
    `RUNNER_TEMP`; the default artifact name matches
    `^loghorn-[A-Za-z0-9_-]+-[0-9a-f]{8}$`, and two calls differ.
- [ ] **Step 2:** Run `go test ./action`. Expected: FAIL.
- [ ] **Step 3: Implement.** Steps of `action.yml`, all `shell: bash`: install;
  prepare; run (`if` `run` is given); upload
  (`if: always() && inputs.run != '' && inputs.upload == 'true'`,
  `continue-on-error: true`, `actions/upload-artifact@v7`,
  `if-no-files-found: warn`). Inputs reach scripts through `env:` only, never
  through `${{ }}` in a script. The action's ref is `${{ github.action_ref }}`,
  passed the same way. `run.sh` writes the command to a file under
  `RUNNER_TEMP`, unsets its own input variables, changes to the working
  directory and `exec`s
  `loghorn-ci collect [-grpc] -output-dir DIR -- bash -eo pipefail FILE`.
  Downloads: `curl` with 3 retries; a 404 is a missing version, any other
  failure an outage. Checksums: `sha256sum`, else `shasum -a 256`. On Windows
  convert `RUNNER_TEMP` with `cygpath` (`-u` for `tar`, `-w` for `GITHUB_PATH`).
  The scripts must run under macOS's bash 3.2.
- [ ] **Step 4:** Run `go test ./action && bash scripts/build-loghorn-ci.sh "$(mktemp -d)" && bash -n action/*.sh scripts/build-loghorn-ci.sh`, and `shellcheck` on them if installed. Expected: PASS, five archives and `checksums.txt`.
- [ ] **Step 5: Commit** `action: run tests under loghorn-ci and upload their telemetry`.

### Task 8: Testing the action on GitHub

**Files:**
- Create: `.github/workflows/action.yml`, `action/testdata/node/package.json`,
  `action/testdata/node/package-lock.json`, `action/testdata/node/emit.mjs`,
  `action/testdata/check.sh`

**Interfaces:**
- Consumes: Task 7's action, build script and `LOGHORN_CI_BASE_URL`.
- Produces: `check.sh DIR SIGNAL...`: exits 0 when DIR holds a non-empty file
  of whole JSON lines for each named signal (`logs`, `traces`, `metrics`) and
  a `.collect.json` with `ended`; else 1, saying what is missing.

- [ ] **Step 1: Write `emit.mjs`**: takes `http` or `grpc`, sends one span, one
  log record and one metric with that exporter package, built with no URL
  option so it reads the environment, and shuts the SDK down. Pin exact
  versions of the OpenTelemetry packages, found with `npm view <pkg> version`.
- [ ] **Step 2: Check it locally**, for both modes:
  `npm ci --prefix action/testdata/node`, then
  `go run ./cmd/loghorn-ci collect -output-dir "$D" -- node action/testdata/node/emit.mjs http`
  (then `grpc`, without `-grpc`), then `bash action/testdata/check.sh "$D" logs traces metrics`.
  Expected: exit 0 both times. Add `node_modules` there to `.gitignore`. If an
  exporter does not work with the shared endpoint, stop and report it as
  BLOCKED: it contradicts the spec's single port.
- [ ] **Step 3: Write the workflow.** Triggers: `workflow_dispatch`, and push
  and pull request on paths `action.yml`, `action/**`, `cmd/loghorn-ci/**`,
  `internal/collect/**`, `internal/otlp/**`, `internal/runner/**`,
  `internal/identity/**`, `scripts/build-loghorn-ci.sh` and itself. A `build`
  job makes the archives and uploads them. A `use` job on `ubuntu-latest`,
  `ubuntu-24.04-arm`, `macos-latest` and `windows-latest` downloads them,
  serves them on localhost and sets `LOGHORN_CI_BASE_URL`, then checks:
  `uses: ./` with `emit.mjs` over HTTP and over gRPC (two uses in one job);
  a failing `run` with `continue-on-error`, whose `outcome` must be `failure`;
  an `output-dir` holding a file the command wrote. A `check` job downloads the
  artifacts, runs `check.sh` on each, and fails unless the file the command wrote is there.
- [ ] **Step 4:** Validate it: `actionlint` if installed, else parse both YAML
  files. Expected: no errors. It first really runs when the user has the branch
  pushed; say so in the ledger.
- [ ] **Step 5: Commit** `ci: test the action on every runner it supports`.

### Task 9: Documentation

**Files:**
- Create: `docs/guide/ci.md`
- Modify: `README.md`, `docs/guide/commands.md`, `docs/DECISIONS.md`, `CLAUDE.md`

- [ ] **Step 1: Write `docs/guide/ci.md`**: the three-line action example; the
  inputs table; tagging every row with `OTEL_RESOURCE_ATTRIBUTES`; several test steps or jobs; `output-dir` with crash reports;
  what the files are; and the limits from the spec: a killed process loses its
  last batch, artifacts aren't masked, containers can't reach the receiver
  (#46). Say that importing the artifacts is not built yet (#45), and that the
  action needs a release that holds `loghorn-ci`.
- [ ] **Step 2: Link it** from README.md and `commands.md`, and describe
  `loghorn collect` in `commands.md`.
- [ ] **Step 3: Add decisions** to `docs/DECISIONS.md` at the next free
  numbers, in its format (Date, Status, Decided by, Decision, Why,
  Alternatives): the one-step action; `collect` as its own wrapping command;
  OTLP/JSON Lines, not Parquet, as the artifact format; the slim build
  `loghorn-ci`. Reasons and alternatives are in the spec.
- [ ] **Step 4: Add to `CLAUDE.md`**, under "Commands and serve", at most six
  lines: `internal/collect` stays free of DuckDB, `wrap` and `recorder`; a
  failed write answers a status SDKs don't retry; `ServeBoth` never uses
  `GracefulStop`; and `CollectEnv` differs from `ChildEnv` on purpose.
- [ ] **Step 5:** Run `go test . -run 'Readme|Docs|Help'`. Expected: PASS.
- [ ] **Step 6: Commit** `docs: capture CI telemetry with the action`.
