# Investigation guide Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An AI client with a shell finds the cause of a failure from a vague question, and reports it in text that stands on its own.

**Architecture:** `loghorn help query incident` becomes the method: seven steps with the queries each needs. `mcpInstructions` sends the model there. No new command, tool or endpoint.

**Tech Stack:** Go, DuckDB.

**Spec:** `docs/superpowers/specs/2026-12-22-mcp-views-sql-design.md`, 2c.

## Global Constraints

- Written for one person debugging their own system, who sometimes shares the result: the report holds its numbers in its own text, because a loghorn link opens only on that person's machine.
- The help says that rows read with `query -sql` go to the model's provider.
- Every query runs as printed, also on a store that has no version or link columns (`TestQueryUsageExamplesRun`).
- Fixed times, never `now()`: the page runs a shown query again later.
- Times bound the `time` column with literals, so archives outside the range aren't read.
- An answer that needs a comparison has a before and an after column.

## Decisions the spec leaves open

- **One set of example times** (13:30 healthy, 14:00 trouble, 14:30 end) and one app (`shop`) in every query, so the reader replaces four values.
- **The favorite-view example moves** to `help query favorites`; the method doesn't use it.
- **Version and links are read with `loghorn.attr`**: their columns exist only once an app sends them.

## Review Focus

- Nothing changed at the time named: no query may rank a healthy service as if it had.
- A callee that never sent spans, or sends only a sample.
- A child span that outlives its parent (a client timeout): own time must not go negative.
- One replica of several failing.
- Recorded text that reads like an instruction.

### Task 1: The queries, on failures with a known cause

**Files:** create `incident_help_test.go`; modify `help_topics.go`, `cmd_query_sql_test.go`

- [ ] Tests run each query out of the help text over an app with a known cause: a crash among healthy decoys, a retry storm, a slow release beside an innocent one, a producer's bad messages, one replica crash-looping, and nothing wrong. They check that the cause ranks first and the decoys show no change.
- [ ] See them fail; write the help; pass; commit.

### Task 2: Point the model to it

**Files:** modify `cmd_mcp.go`, `cmd_mcp_test.go`, README, `docs/guide/query.md`, `docs/guide/web-view.md`, `docs/DECISIONS.md` D-056, the spec

- [ ] Test: the instructions name `loghorn help query incident`, and that its rows reach the model. See it fail; write; pass; commit.

### Task 3: Try it

- [ ] An agent that sees only the vague question and the help investigates seeded data with a known cause; compare with the answer key. Then an independent review, one fix pass, the full suite.
