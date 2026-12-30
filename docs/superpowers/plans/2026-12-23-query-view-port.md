# Plan: port the Trace and Aggregate exports onto main's filter-based aggregate

Spec: `docs/superpowers/specs/2026-12-21-query-view-export-design.md`,
including its "Amendment, 2026-12-23" section. Issue #8.

Branch `query-view-port`, cut from main `e53c9f4`, in the worktree
`/Users/jim/code/loghorn/.claude/worktrees/query-view-export`. The earlier
branch `query-view-export` (tip `19a2e7b`) built the whole feature against
the old by-name aggregate. It is the **reference**: bring its code over with
`git cherry-pick` or `git checkout query-view-export -- <path>` and adapt it.
Never commit to it, rebase it or delete it.

Old commits, for reference (`git show <sha>`):

| sha | what |
|---|---|
| 4e94283 | store: by-name aggregate bound. **Do not port** (main's `query.TraceSet` replaced it) |
| 1b29489 | trace IDs resolve by unique prefix (`trace/prefix.go`, `Store.MatchTracePrefixes`, `/api/traces/resolve`) |
| ce71150 | export: the Trace view, with a wait column (`export/trace.go`, `trace/wait.go`) |
| 0d03594 | export: the Aggregate view (`export/aggregate.go`) |
| e51f54b | export: empty cells print empty (`export/rows.go`) |
| 2857b25 | serve: `/api/view` (`web/view.go`, `Store.SQLTraceIDs` in `store/sql.go`) |
| 78eda70 | serve: an `-sql` set's empty IDs never hide that it is over the bound |
| 7352881 | query: `-view` and `-trace` (`cmd_query.go`, `cmd_query_view_test.go`) |
| 493d8bf | help: the views topic; D-049 |
| 38ad532 | page: the trace_id row matches by prefix (starts with) |
| 03822a3 | final fixes (by-name aggregate under starts-with: **obsolete**; prefix join key, Cloud Trace path, wait help: keep) |
| 33571c2 | lesson comments in `store/sql.go` and `web/focus.go` |
| 19a2e7b | CLAUDE.md lessons |

## Global Constraints

- Main's aggregate model is authoritative: `query.TraceSet`,
  `Store.AggregateRecords(ctx, sch, q, now, limit)`, `trace.Aggregate` with
  `trace.AggOptions{TraceIDs, Capped, From, To}`, `POST /api/aggregate` and
  the page's Aggregate view (filters grouped by `trace_id`). Do not change
  their behaviour; call them. Where old code used the by-name aggregate
  (`AggregateRecords(name, service, …)`, `aggregatePick`, `aggregateWhere`,
  `q.agg`, `Operation.App`), drop it.
- loghorn is public: never name the private app it is tested with, its
  paths, services, project or CI.
- Tests must never reach a real serve or the real data folder (CLAUDE.md,
  "Commands and serve"): use `loghornCmd` / `newServeEnv`, sockets under
  `os.MkdirTemp("/tmp", …)`, a temp `HOME`.
- Commit with explicit pathspecs (`git commit -- <paths>`), in the repo's
  message style, ending with the attribution line in the runner prompt.
- The help rules in CLAUDE.md: `queryUsage` stays within 30 lines (it was
  at the cap on the old branch); detail goes in a `loghorn help query`
  topic; `topHelp` equals README.md's copy; `TestQueryUsageExamplesRun`
  runs every example.
- The decision entry is **D-055** (D-049 to D-054 are taken on main).

## Review Focus

- The mode rule: with `-trace` or `-sql`, both views read the resolved set
  in both modes; an Aggregate URL reads its focus's mode (main's rule).
  Every resolved ID is merged or listed in `Missing`, never dropped.
- Identity: an Aggregate URL from the page and `-view aggregate -trace`
  for the same traces go through one function and give identical output.
- Bounds: a set over `trace.AggCap` is refused with its count; `-sql` is
  answered on serve's socket only.
- Usage errors exit 2, a bad `-sql` exits 1, as the old branch settled.

### Task 1: Prefixes, the wait column and the view exports

Model: sonnet

Bring over the library layer, which does not depend on how the aggregate
picks its traces:

- 1b29489: `internal/trace/prefix.go` (`trace.ParsePrefixes`,
  `trace.Resolve`), `Store.MatchTracePrefixes(ctx, prefixes []string)
  (map[string][]string, error)` in `internal/store/store.go`,
  `GET /api/traces/resolve` in `internal/web/server.go`, and their tests.
  Apply 03822a3's prefix join-key fix to `MatchTracePrefixes`.
- ce71150 and e51f54b: `internal/export/trace.go`
  (`export.WriteTraces`), `internal/trace/wait.go`, `internal/export/rows.go`.
- 0d03594: `internal/export/aggregate.go` (`export.WriteAggregate`),
  adapted to main's `trace.Operation`: no `App`; the header shows `Name`,
  the range, `Traces` / `Matched`, `Capped`, `IncompleteTraces`,
  `TruncatedTraces`, `OutsideSpans`, `NodesTruncated`, and `Missing` when
  set (spec sections 4 and 5).

Cherry-pick where it applies cleanly; resolve conflicts by keeping main's
code and adding the old branch's new code beside it.

Verify:

    go build ./...
    go test ./internal/trace/ ./internal/export/
    go test ./internal/store/ -run 'Prefix'
    go test ./internal/web/ -run 'Resolve'
    go vet ./internal/trace/ ./internal/export/ ./internal/store/ ./internal/web/

### Task 2: `/api/view` and `query -view` / `-trace` on the filter-based aggregate

Model: opus
Review: full

Port 2857b25, 78eda70, 7352881 and the `03822a3` parts that still apply,
on main's model (spec sections 1 and 2 and the Amendment):

- `POST /api/view` (`internal/web/view.go`). `viewRequest` keeps `View`,
  `Format`, `IDs`, `SQL`, `Tests`, `BaseBranch` and `TimeoutMS`. It drops
  `Name`, `App`, `Range` and `Focus`, and gains `Query *query.Query`
  (aggregate only: the URL's query, as the page posts it to
  `/api/aggregate`). Give exactly one of `IDs`, `SQL` or `Query`.
- `Query`: the same path as `s.aggregate` (share a helper): `MatchOnly`,
  `Store.AggregateRecords(…, trace.AggCap)`, `trace.Aggregate`.
- `IDs` or `SQL`: the resolved full IDs are read by trace ID in **both
  modes**, every app, no range (a store method beside `TraceRecords`, e.g.
  `Store.TracesRecords(ctx, ids []string)`, over the engine's both-mode
  records as `TraceRecords` reads one), then `trace.Aggregate` with
  `AggOptions{TraceIDs: ids}`. `Tests` picks only `-sql`'s tables.
- `Store.SQLTraceIDs` (`internal/store/sql.go`) with the 78eda70 fix and
  the 33571c2 comment.
- `cmd_query.go`: `-view trace|aggregate` and `-trace` (`@file`, `@-`).
  `-trace` alone means `-view trace`. A Trace URL exports its `q.trace`
  IDs; an Aggregate URL sends its query as `Query`, and `-focus` applies
  to it as to the other views' URLs. With the direct form, `-focus` is
  refused (the set is chosen by ID). Keep the old branch's refusals of
  `-limit`, `-to-sql`, `-max-cell` and `-max-bytes` with these views.
- Tests: port `internal/web/view_test.go` and `cmd_query_view_test.go`,
  and add two. A page-shaped Aggregate query with `trace_id in` and
  `-view aggregate -trace` give byte-identical output for app-mode traces.
  `-view aggregate -trace` over one app-mode and one test-mode trace merges
  both without `-tests`.

Verify:

    go build ./...
    go test ./internal/web/ -run 'View|Aggregate|Resolve'
    go test ./internal/store/ -run 'SQLTraceIDs|Aggregate'
    go test . -run 'QueryView|QuerySQL|QueryUsage'
    go vet . ./internal/web/ ./internal/store/

### Task 3: The page's "starts with", help, D-055 and lessons

Model: sonnet

- 38ad532 plus 03822a3's page parts, for the **Trace row only**
  (`internal/web/static/viewstate.js`, `app.js`, `jstest/viewstate.test.mjs`):
  a "starts with" op beside `=` and `in`, resolved through
  `/api/traces/resolve`, and the Cloud Trace path form. Drop the old
  Aggregate ID-row parts: main's Aggregate has filters, not an ID row.
  Check that main's `seedTrace` and `aggToFilters` still work.
- 493d8bf: the `loghorn help query views` topic (with 03822a3's wait text),
  updated for the Amendment: an Aggregate URL's filters and mode, the
  direct form reading both modes, `-focus`. Then `topHelp`, README.md, `dispatch.go`,
  `dispatch_test.go` and `cmd_query_sql_test.go`. D-055 replaces the old
  D-049 text, with the rejected alternatives and a line on the amendment.
- CLAUDE.md: the `query -view` bullet from 493d8bf and the two lessons from
  19a2e7b. 33571c2's `internal/web/focus.go` comment: keep it only if it is
  still true of main's `focusFor`.
- Browser check of the Trace row on the demo (CLAUDE.md, "Web view"): a
  6-digit prefix opens the trace.

Verify:

    go build ./...
    go test ./internal/web/ -run 'ColumnsJS'
    go test . -run 'Help|Readme|Dispatch|QueryUsage|Docs'
    go vet . ./internal/web/
