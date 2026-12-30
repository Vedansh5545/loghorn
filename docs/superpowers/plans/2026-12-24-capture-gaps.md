# Capture gaps Implementation Plan

> **For agentic workers:** execute with the `orchestrating-plans` skill. Steps use checkbox (`- [ ]`) syntax.

**Goal:** `collect` warns about, and counts in `.collect.json`, pushes cut off or too late and spans whose parent never arrived.

**Architecture:** The capturing OTLP receiver gets a second callback, `cutOff`, beside `refused`. The files writer tracks span IDs as it stores them. `collect.Run` prints and records both counts.

**Tech Stack:** Go, net/http, grpc-go v1.84.0 (served through `ServeHTTP`).

**Spec:** docs/superpowers/specs/2026-12-24-capture-gaps-design.md

## Global Constraints

- Nothing here changes the command's exit status.
- `internal/collect` and `internal/otlp` stay free of DuckDB, `wrap` and `recorder`; `cmd/loghorn-ci` builds without cgo.
- No new flags. Summary `version` stays 1. Messages are copied exactly from the spec.
- The repository is public: name no private project in code, tests, docs or commits.
- Never `GracefulStop` the gRPC server of `ServeBoth`.
- Tests that start a collect use the existing helpers (`cleanEnv`, `run`), which use free ports.
- Work only in this worktree. Run git as single plain commands. End commit messages with `Co-Authored-By: Claude Opus 5.6 <noreply@anthropic.com>`. Do not push.

## Review Focus

- A push is counted twice: by its handler and by Drain, or as refused and cut off. Expect exactly one count.
- A push stored just before Drain ends, or whose client left before the answer. Expect no count.
- A truncated gzip stream in a whole body gives `io.ErrUnexpectedEOF` as a cut connection does. Expect refused.
- A child span arrives in an earlier request than its parent (the usual order). Expect no count.
- An exporter retries a request that was stored, so spans arrive twice. Expect each span counted at most once.

---

### Task 1: Count pushes cut off or too late

Review: full

**Files:**
- Modify: `internal/otlp/receiver.go`, `internal/otlp/capture.go`, `internal/collect/collect.go`, `internal/collect/summary.go`
- Test: `internal/otlp/capture_test.go`, `internal/collect/collect_test.go`, `internal/collect/summary_test.go`

**Interfaces:**
- Produces: `func NewCaptureReceiver(capture Capture, refused, cutOff func()) *Receiver`; either callback may be nil. `summary.CutOffRequests int` with `json:"cut_off_requests"`, placed after `RefusedRequests`.

- [ ] **Step 1: Write the failing receiver tests** in `capture_test.go`. Give `recorder` a `cutOffs atomic.Int32` and a `cutOff()` method, and update every `NewCaptureReceiver` call. Each test polls up to 2 s for the count, then waits 20 ms and checks it didn't pass the target.
  - `TestCaptureCutOff`, subtests: HTTP/1 with `Content-Length: 100`, 10 body bytes, then the connection closed; the same with `Content-Encoding: gzip`; gRPC (an HTTP/2 POST with an `io.Pipe` body, as in `TestCaptureDrainStalledClients`) after half a message header, and after a whole header and part of the message, each then cancelled through its context. Each gives cutOffs 1, refusals 0, nothing captured.
  - `TestCaptureCutOffNotStored`: capture blocks; the client cancels while it runs; capture is released. One captured, cutOffs 0.
  - Extend `TestCaptureRefused` with a truncated gzip stream sent whole (400) and check cutOffs stays 0 throughout.
  - Extend `TestCaptureDrainStalledClients`: when Drain returns, cutOffs is 1, and it is still 1 after 200 ms more.
  - `TestCaptureTooLate`: with the receiver's `closed` set under `dmu`, one HTTP push (503) and one gRPC push (`Unavailable`) give cutOffs 2.
- [ ] **Step 2: Run** `go test ./internal/otlp/ -run TestCapture -count=1`. Expected: it doesn't compile (`NewCaptureReceiver` takes 2 arguments).
- [ ] **Step 3: Implement in `internal/otlp`.**
  - A reader around `req.Body` remembers the first error other than `io.EOF` that the body itself returned (safe to read from another goroutine). It goes inside `http.MaxBytesReader`, so the size limit and gzip errors are not its errors.
  - HTTP: `readFailed` counts cut off when that reader has an error, else refused. The 503 in `serveCapture` counts cut off.
  - gRPC: `ServeBoth`'s handler wraps the body and puts the reader in the request's context, from which `TagRPC`'s context derives. `refusals.HandleRPC`, for a call no handler ran for, takes the first that matches: `ResourceExhausted` is refused; a body error, or `Canceled`, `DeadlineExceeded` or `Unavailable`, is cut off; `Internal` is refused; anything else is not counted. `grpcCapture` counts cut off when not open. Install the stats handler when either callback is set.
  - Drain: as its last step, under `r.mu`, count every push still in flight as cut off and mark counting finished; the `cutOff` helper checks that mark under `r.mu`, so a handler that ends later adds nothing. Don't call the callback with `r.mu` held if it could deadlock. Only pushes that reached no delivery may count here.
- [ ] **Step 4: Run** `go test ./internal/otlp/ -race -count=3`. Expected: PASS.
- [ ] **Step 5: Write the failing collect tests.** Helper child `cut-off` in `runHelper`: opens a TCP connection to the endpoint's address, writes a POST to `/v1/logs` with a correct Host, `Content-Type: application/json`, `Content-Length: 100` and 10 body bytes, and closes. `TestRunCutOffRequest`: status 0; stderr contains `loghorn: warning: 1 request was cut off or came too late; its records may be missing\n` and not `no telemetry arrived` or `refused`; the summary has `CutOffRequests` 1 and `RefusedRequests` 0. Add `cut_off_requests` to `startedJSON` (0) and `TestSummaryEnded` (4).
- [ ] **Step 6: Implement in `internal/collect`**: the count, the field, the message (plural as in the spec), and the `no telemetry arrived` condition.
- [ ] **Step 7: Run** `go test ./internal/otlp/ ./internal/collect/ ./cmd/loghorn-ci/ -race -count=1`, `go vet ./internal/otlp/ ./internal/collect/` and `CGO_ENABLED=0 go build -o /dev/null ./cmd/loghorn-ci`. Expected: all pass.
- [ ] **Step 8: Commit** as `feat(collect): count pushes cut off or too late (#50)`.

### Task 2: Count spans whose parent never arrived, and document both signs

**Files:**
- Create: `internal/collect/parents.go`, `internal/collect/parents_test.go`
- Modify: `internal/collect/files.go`, `internal/collect/collect.go`, `internal/collect/summary.go`, `docs/guide/ci.md`, `loghorn-ci/README.md`, `docs/DECISIONS.md`
- Test: `internal/collect/collect_test.go`, `internal/collect/files_test.go`, `internal/collect/summary_test.go`

**Interfaces:**
- Consumes: `summary.CutOffRequests` and its message from Task 1.
- Produces: `type parents struct`, `func (p *parents) add(req *coltracepb.ExportTraceServiceRequest)`, `func (p *parents) missing() int`; the zero value is ready to use, and the caller locks. `counts.MissingParent int`. `summary.SpansMissingParent int` with `json:"spans_missing_parent"`, placed after `CutOffRequests`.

- [ ] **Step 1: Write the failing tests.** `TestParentsMissing`, a table over requests added in order, with the wanted `missing()`: a root 0; a child before its parent 0; a child after its parent 0; two children of one absent parent 2; the same request twice with an absent parent 1; a parent ID found only in another trace 1; an absent parent with flags 0x300 0; with flags 0x100 1; with flags 0 1; a 4-byte parent ID 0.
- [ ] **Step 2: Run** `go test ./internal/collect/ -run TestParents -count=1`. Expected: it doesn't compile.
- [ ] **Step 3: Implement `parents.go`** as it goes, not by rereading the file: a set of stored spans keyed by a 24-byte array (trace ID, span ID), and for each absent parent the number of spans waiting for it, dropped when it arrives. A span already in the set is skipped.
- [ ] **Step 4: Call it from `files.capture`** after a traces request is written, under that file's lock; `files.counts` returns it. In `files_test.go`, `TestCaptureFailedWriteParent`: a parent in a failed write and its child in a stored one give `MissingParent` 1.
- [ ] **Step 5: Print and record it.** Helper child `orphan` posts one span with an absent local parent. `TestRunMissingParent`: status 0, stderr contains `loghorn: warning: 1 span has a parent that never arrived; the capture may be incomplete\n` before `loghorn: collected`, and the summary has 1. `TestRunCapturesSDK` must print no such warning. Add the key to the summary tests as in Task 1. The `n == counts{}` test for no telemetry must still hold.
- [ ] **Step 6: Document.**
  - `ci.md`: the two counts in the `.collect.json` item, and a **Limits** item saying what the spec's Docs paragraph says: the two warnings, what leaves no trace, when a missing parent is harmless, and the check.
  - `loghorn-ci/README.md`: a short Limits item linking to the one in `ci.md`, and an **Afterwards** checklist item: if either warning appears, look at the exporter's timeout and at whether every test process flushes before it exits.
  - `docs/DECISIONS.md`: `D-057 collect warns about signs of loss, and doesn't prove completeness`, in the shape of D-056, decided by the user, with the spec's rejected alternatives and what would reopen them.
- [ ] **Step 7: Run** `go test ./internal/collect/ ./internal/otlp/ ./cmd/loghorn-ci/ ./loghorn-ci/ -race -count=1`, `go vet ./internal/collect/` and `CGO_ENABLED=0 go build -o /dev/null ./cmd/loghorn-ci`. Expected: all pass.
- [ ] **Step 8: Commit** as `feat(collect): warn when a span's parent never arrived` with `Closes #50` in the body.
