# Signs that a CI capture is incomplete (#50)

**Status:** approved by the user on 2026-12-24.

## Why

`collect` reports only what reached it. When an app's SDK gives up on a push or
drops records from a full queue, the run still ends with a normal `collected …`
line. No loss has been seen; the gap is that one would go unnoticed.

## Goals

A run that shows signs of loss says so on stderr and in `.collect.json`, and the
docs say what those signs can't show and how to check.

Not goals: proving a capture complete; a compare command; timing the answers.
The command's exit status never changes.

## Approaches

1. Docs only: honest, but a bad run still looks normal.
2. **Warning signs plus docs (chosen by the user).**
3. Also a compare command: real proof, but a new command for a one-time check.
   SQL can do it once import (#45) exists.

Timing the answers was dropped: `collect` can't see the time spent connecting or
the SDK's timeout, so any threshold would be a guess.

## Design

**Requests cut off or too late** (`cut_off_requests`). An OTLP push counts, over
HTTP or gRPC, when

- its connection failed or its client gave up before the whole body arrived
  (over HTTP it is in `refused_requests` today, as "too large or malformed"; it
  moves out of there), or
- it arrived whole after `collect` stopped taking requests (answered 503 or
  `Unavailable`), or
- it was still arriving when `collect` stopped waiting for it.

Each push counts once, in `refused_requests` or `cut_off_requests`, never both.
A push that was stored doesn't count, even if its client left before the answer.
A truncated gzip stream in a whole body is malformed, so refused.

**Spans whose parent never arrived** (`spans_missing_parent`). At the end of the
run, the stored spans whose parent span ID, in the same trace, is not a stored
span. Not counted: a root, a span with an ID of the wrong length, and a span
whose `flags` say its parent is remote (bits 0x100 and 0x200 both set). An SDK
that doesn't set the 0x100 bit doesn't say, so its span counts. A span sent twice
counts once.

Messages, in this order, after the existing warnings and before `collected …`:

```
loghorn: warning: 2 requests were cut off or came too late; their records may be missing
loghorn: warning: 37 spans have a parent that never arrived; the capture may be incomplete
```

For 1: `1 request was cut off or came too late; its records may be missing` and
`1 span has a parent that never arrived; the capture may be incomplete`.

`no telemetry arrived` is not printed when a request was cut off. The summary
stays at version 1: both keys are additions, always present.

**Docs.** No warning isn't proof: lost log records, lost spans without children,
and pushes that never connected leave no trace. The check is one run with the old
exporter and OTLP together, comparing span IDs and log records. A missing parent
can be harmless: sampling, a span never ended, or a remote caller under an SDK
that doesn't mark it.
