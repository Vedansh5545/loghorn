# OTel severity implementation plan

> **For agentic workers:** run with the `orchestrating-plans` skill, one task runner per task.

**Goal:** Logs hold `severity_text` (as the source wrote it) and `severity_number` (OTel 1 to 24) in place of `severity`; spans hold neither and are judged by `status`; the one existing store is converted, and the converting code is then deleted.

**Architecture:** One table of level names in a new package, `internal/severity`, serves every parser. Tasks 2 and 3 add the two fields beside `severity`; tasks 4 to 6 move storage, queries and the page to them; task 7 removes `severity`. Task 8 adds the version 5 to 6 migration, which is run by hand, and task 9 deletes it.

**Tech Stack:** Go with cgo (DuckDB), plain JavaScript modules, Parquet.

**Spec:** `docs/superpowers/specs/2026-12-29-otel-severity-design.md`

## Global Constraints

- Field and column names are exactly `severity_text` (VARCHAR) and `severity_number` (INTEGER).
- Level numbers, any case: TRACE 1, DEBUG 5, INFO 9, NOTICE 10, WARN and WARNING 13, ERR and ERROR 17, CRITICAL 18, ALERT 19, FATAL, PANIC, DPANIC and EMERGENCY 21. A slog offset (`INFO+2`) adds to the number, kept within 1 to 24.
- `severity_text` is never normalized, except that glog letters and gcloud codes are stored as their names. A missing `severity_number` is derived from the text. An unknown name has text and no number. A log with no level has neither field.
- An error is `severity_number >= 17` on logs and `status = 'error'` on spans. Never test the text.
- No `severity` alias, and no rewriting of old URLs, filters or page state.
- loghorn is a public repository: no name, path or data of any private app in code, tests, fixtures, docs or commits.
- Tests never touch the real data folder, the real serve or `~/.config/loghorn`: set `LOGHORN_DATA_DIR`, `LOGHORN_SOCKET` and `HOME`. Never stop a process you did not start.
- Follow the repo's `CLAUDE.md`. Every task ends with `go build ./...`, `go vet ./...` and its named tests passing.

## Review Focus

- Logs with a number and no text (loghorn's own import records are such): the default columns and the log built-ins must still show the `severity_text` column, with the short name in it.
- A JSON log whose `severity`, `severity_text` or `severity_number` is an object, a fraction or `1e19`: stored without a crash, no value lost, no number outside 1 to 24.
- An OTLP attribute named `severity`, `severity_text` or `severity_number`: kept under `otel.attributes.`, never taking the record's own level.
- A migrated record's `_test`: version 5 also marks records by their test process, which `_raw` can't give back, so it is carried over, never computed again.
- A store at version 5 opened by the final code: refused, every file byte for byte as it was, and serve does not fall back to an empty in-memory store.

---

### Task 1: Remove the migrations from versions 1 to 4

Review: full

**Files:**
- Delete: `internal/duckstore/migrate_v2.go`, `migrate_v3.go`, `migrate_v4.go`, `migrate_v5.go`, their tests, `split_test.go`, `duckstoretest/v1.go`, `duckstoretest/v4.go`
- Modify: `internal/duckstore/migrate.go`, `split.go`, `files.go`, `migrate_test.go`; the tests that use `duckstoretest.WriteV1` (`cmd_run_serve_test.go`, `internal/serve/serve_test.go`, `internal/store/open_test.go`)

**Interfaces:**
- Produces: `step{from int; apply func(e *Engine, oldRows string, put func(recs []record.Record, test []bool) error) error}`, the record form only; `steps` empty; `SchemaVersion` still 5. `recordBatches` passes each row's stored `_test` along: `func (e *Engine) recordBatches(oldRows string, f func(recs []record.Record, test []bool) error) error`.

- [ ] Keep what still has a caller outside migration (such as `envSQL`, `markSQL`, `tsExpr`, `addTs…` if used elsewhere). Remove the column form (`rows`, `add`, `set`, `columnOnly`, `copyArchive`, `stepFile`, `alterFile`), the v5 finish (`finishSplit`, `splitPending`, `testSplitKey`) and `chain`'s handling of several steps. Reading and merging untagged archives stays as it is.
- [ ] Point the kept framework tests (failure leaves old files, progress, newer file refused) at a test-only identity step from `SchemaVersion` to `SchemaVersion+1` that writes every row back through `put`.
- [ ] Add `TestMigrateCarriesTestFlag`: a row whose stored `_test` is true but whose record has no test mark keeps `_test` true through that step.
- [ ] Remove the store, serve and run tests that only prove an upgrade from version 1; keep any part that proves something else, on a current store.
- [ ] Run `go test ./internal/duckstore/... ./internal/store/... ./internal/serve/...` and `go test . -run 'Serve|Status|Migrat'`. Commit.

### Task 2: Level table, and plain text and JSON logs

Review: full

**Files:**
- Create: `internal/severity/severity.go`, `internal/severity/severity_test.go`
- Modify: `internal/entry/entry.go`, `internal/textformat/{textformat,glog,java,logfmt}.go`, `internal/adapter/{adapter,logentry}.go`, `internal/record/record.go`, `internal/engine/engine.go`, `internal/alert/coalescer.go`, and their tests

**Interfaces:**
- Produces, in package `severity`: `const Error = 17`; `func Number(text string) int` (0 when unknown; trims white space, any case, reads a slog offset); `func ShortName(n int) string` (`TRACE`, `TRACE2` … `FATAL4`; `""` outside 1 to 24).
- Produces: `entry.Entry.SeverityText string` and `SeverityNumber int`; the same two on `textformat.Record`. `Entry.Severity` stays for now.
- Produces: record fields `severity_text` (string) and `severity_number` (`json.Number`), beside today's `severity`.

- [ ] Write `TestNumber` with every name in Global Constraints, plus `"warn"`→13, `" Error "`→17, `"INFO+2"`→11, `"DEBUG-4"`→1, `"ERROR+99"`→24, `"TRACE-9"`→1, `"DEFAULT"`, `"BOGUS"`, `""` and `"INFO+x"`→0; and `TestShortName` with 1→`TRACE`, 9→`INFO`, 14→`WARN2`, 24→`FATAL4`, 0 and 25→`""`. Implement.
- [ ] glog: `D I W E C F` give `DEBUG INFO WARNING ERROR CRITICAL FATAL`. `parseLines` lets `D` and `C` through to `parseGlog`, also as a joined record's first line (`ingest.Joiner`).
- [ ] Java and logfmt keep the level as written (`warn`, `TRACE`, `INFO+2`). A Java line counts as one only when its level has a number, as only a known level does today.
- [ ] JSON and YAML, in `record.promote`: `severity_text` and `severity_number` at the root are taken as they are when valid (a string; a whole number 1 to 24). Otherwise `severity`: a string is the text as written; a gcloud code gives Google's name (`200`→`INFO`, by today's `severityLadder`); a value that `[input] severity` refuses is kept as text (`"200"`) with no number. A `severity` that is neither string nor number stays an ordinary field. If `severity_text` was taken, `severity` stays an ordinary field. An invalid `severity_text` or `severity_number` goes under `jsonPayload.`, as other names that meet a promoted one do; both names are always reserved there.
- [ ] `engine.IsImportant` tests `SeverityNumber >= severity.Error`. An alert prints the text, else the short name, else `DEFAULT`.
- [ ] Tests in `internal/record`: JSON `"severity":"WARN"` gives `WARN` and 13; `"DEFAULT"` gives text and no number; `200` gives `INFO` and 9; `{"severity_text":"warn"}` gives 13; `{"severity_text":"x","severity_number":18}` gives 18; the object, fraction and `1e19` cases of Review Focus; a glog `F` line gives `FATAL` and 21; an unknown plain line has neither field.
- [ ] Run `go test ./internal/severity ./internal/entry ./internal/textformat ./internal/adapter ./internal/record ./internal/engine ./internal/alert ./internal/ingest ./internal/recorder`. Commit.

### Task 3: OTLP and GitHub logs

**Files:**
- Modify: `internal/otlp/mapping.go`, `internal/ghjob/entries.go`, and their tests

**Interfaces:**
- Consumes: `severity.Number`, and `record.promote`'s reading of root `severity_text` and `severity_number` (task 2).
- Produces: stored OTLP lines with `severity_text` and `severity_number` keys. `severity` is still written, from today's rule, until task 7.

- [ ] OTLP: text as sent, absent when empty; number as sent when 1 to 24, else `severity.Number(text)`, absent when 0. Add both names to `reserved`.
- [ ] `TestSeverityFields`: (`WARN`, 0)→`WARN`,13; (`WARN`, 14)→`WARN`,14; (``, 18)→no text, 18; (`custom`, 0)→`custom`, no number; (``, 0)→neither; (`x`, 99)→`x`, no number. Also an attribute and a body key of each of the three names, stored under `otel.attributes.` and `otel.body.`.
- [ ] GitHub entries: the markers write `severity_text` `ERROR`, `WARNING`, `NOTICE`, `DEBUG` with 17, 13, 10, 5; a `GoFailure` line writes only `severity_number` 17; any other line writes neither new field. `appendAttrs` skips both names.
- [ ] Run `go test ./internal/otlp ./internal/ghjob ./internal/record ./internal/capture ./internal/collect` and `go test . -run 'Import|GH|Collect'`. Commit.

### Task 4: Storage and the SQL model at version 6

Review: full
Model: opus

**Files:**
- Modify: `internal/duckstore/{version,tables,writer,read,model}.go`, `internal/store/sql.go`, and tests

**Interfaces:**
- Consumes: record fields `severity_text`, `severity_number`.
- Produces: `SchemaVersion = 6`; in `columns`, `{"severity_text","VARCHAR"}, {"severity_number","INTEGER"}` at `severity`'s place; both in `FixedFields` (`TString`, `TInt`) for logs and spans.

- [ ] `row()` fills the columns for logs only; spans get NULL.
- [ ] `storedRead`: `severity_text` is read from its column for a text type, `severity_number` for `TInt`; other types read JSON. Add both to `TestStoredReadParity`, for logs and spans. `loghorn.columns` marks both `fast`.
- [ ] `testCaseSelect` and `test_cases`: a result with no status fails when `severity_number >= 17` (logs) or `status = 'error'` (spans). Read the span's status with `attr("status")`.
- [ ] `StoredImportsSQL`: "empty" is `severity_number < 9`.
- [ ] Tests: `SELECT severity_text, severity_number FROM logs` and from `spans` on an empty store; a span with status `error` and no result is a failed test case, and one with status unset passes; an import that found nothing is still `empty`.
- [ ] Run `go test ./internal/duckstore/... ./internal/store/... ./internal/query/...` and `go test . -run 'Import|Query'`. Commit.

### Task 5: Error rate, built-ins and default columns

**Files:**
- Modify: `internal/query/{tosql,sqlrun}.go`, `internal/favorites/builtins.go`, `internal/schema/{infer,saved,types}.go`, `internal/pageurl/pageurl.go`, `internal/pageurl/testdata/cases.json`, `internal/web/static/pageurl.js`, `internal/web/static/columns.js` if its defaults name `severity`, and tests

**Interfaces:**
- Consumes: the columns of task 4.
- Produces: log default columns `timestamp, severity_text, message`. `schema.VSeverity` keeps its value `"severity"` and is the default visualizer of `severity_text`; `severity_number` is `number`.

- [ ] `error_rate`: `severity_number >= 17` for logs, `status = 'error'` for spans, over all rows as today, the same in `metricSQL` and `aggSQL`. Remove `errorSeverityRE`; rewrite `errorRateNote` per source.
- [ ] Built-ins: `log_errors` filters `severity_number >= 17`; `span_errors` filters `status = error` and pins `timestamp, name, service.name, error.type, exception.type, status_message`; `test_failures` is a `fail` result or `status = error`. Descriptions say so.
- [ ] Default columns, fill and pinned columns treat `severity_text` as held when either field is held.
- [ ] Tests: parity of `error_rate` between `RunSQL` and `-to-sql` for logs with 13, 17, 21 and no number, and for spans with status error, ok and unset; `TestNumberOnlyLogsShowSeverityText` for the first Review Focus line.
- [ ] Run `go test ./internal/query ./internal/favorites ./internal/schema ./internal/pageurl ./internal/store ./internal/web`. Commit.

### Task 6: The page, the trace and the export

Model: opus

**Files:**
- Modify: `internal/query/{run,live}.go`, `internal/web/server.go`, `internal/trace/trace.go`, `internal/export/trace.go`, `internal/web/static/{app,celltext,live,livefeed,livebuf,livelayout,trace}.js`, `internal/web/demo/{synth.go,livebench.mjs,samplesbench.mjs}`, and tests

**Interfaces:**
- Produces: `query.Row.Sev int` and `query.LiveRow.Sev int` (`json:"sev,omitempty"`), the record's `severity_number`, set only when `severity_text` is one of the columns sent; `contextItem` and `trace.Node` with `severity_text` and `severity_number` in place of `severity`; `TraceColumns` with the same two in its place.
- Produces, in `celltext.js`: `severityName(n)` (as `severity.ShortName`) and `severityClass(text, n)`.

- [ ] `severityClass`: with a number, 1–8 `debug`, 9 `info`, 10–12 `notice`, 13–16 `warning`, 17–24 `error`; with none, today's name table; an unknown name is `debug`. Remove the pino and LogEntry number scales.
- [ ] A `severity_text` cell with no text shows `severityName(sev)`. The same in Live, a record's context, a trace's log rows and their tooltips. In Live the substituted name is what is held and searched, as search runs on the text on show; a line's color comes from its `sev`.
- [ ] Table and graph groups pass no number.
- [ ] Tests in `internal/web/jstest` for both functions and a Live line with a number only; Go tests for the four JSON shapes and the export's columns.
- [ ] Check in a browser with the demo binary and a temp `HOME`: a log with text, one with a number only and one with neither, in Samples, Live, a record's context and a trace. Run `internal/web/demo/livebench.mjs` once.
- [ ] Run `go test ./internal/query ./internal/web/... ./internal/trace ./internal/export`. Commit.

### Task 7: Remove `severity`, and the documentation

Review: full

**Files:**
- Modify: `internal/record/{record,span}.go`, `internal/otlp/mapping.go`, `internal/ghjob/entries.go`, `internal/entry/entry.go`, `internal/adapter`, `internal/textformat`, `help_topics.go`, `README.md`, `CLAUDE.md`, `docs/DECISIONS.md`, `docs/guide/*.md`, `testdata`, and tests

- [ ] Stop writing `severity` everywhere, spans' invented one included. Delete `entry.Severity`, `ParseSeverity`, `SevereNames` and what only they used. `severity` stays reserved in `otlp`, because `record.promote` reads it.
- [ ] `TestSpansHaveNoSeverity`: a span line with status error has none of the three fields, from OTLP and from `ghtrace`.
- [ ] Use the `cli-design` skill for help. The `-sql` topic names both columns, says they are NULL on spans, and its error examples use `severity_number >= 17` and, for spans, `status = 'error'`.
- [ ] `docs/DECISIONS.md` D-076, "Severity is OTel's two fields", in the file's own form: the decision, why, the rejected approaches from the spec.
- [ ] `git grep -nwi severity -- '*.go' '*.js'` shows only the source's own key, `[input] severity`, the visualizer, CSS names and prose.
- [ ] Run `go test ./...`. Commit.

### Task 8: The one-time migration from version 5

Review: full
Model: opus

**Files:**
- Create: `internal/duckstore/migrate_v6.go`, `migrate_v6_test.go`, `internal/duckstore/duckstoretest/v5.go`, `cmd/loghorn-migrate-v6/main.go`

**Interfaces:**
- Consumes: `step`, `recordBatches` (task 1).
- Produces: `steps = {{from: 5, apply: renormalizeV5}}`; `duckstoretest.WriteV5(dir string, hot []V5Row, archives map[string][]V5Row) error`, with the version 5 table written out, never derived from `columns`, and archives under their tagged names; the program `loghorn-migrate-v6 -dir DIR` (takes the folder's lock, then migrates, printing progress) and `loghorn-migrate-v6 -check -before DIR -after DIR` (reads both, prints a report, exits 1 on a failed check).

- [ ] `renormalizeV5` rebuilds each record from `_raw` (`Engine.Rebuild`), carrying `_id`, `_time`, `_time_inherited`, `_source`, `_test`, the app key and the run id. A GitHub entry (`labels.schema` is `ghjob.EntriesStream`) whose stored line says `INFO` gets neither field.
- [ ] Rebuild the field tallies and `_instances`. Archives keep their names and their commit key. Any part in `duckdb-import/` stops the migration before it changes anything.
- [ ] Memory: `rebuildArchive` holds one archive in memory and `fillFile` fills the new table in one transaction. If a test of 20,000 rows of 3 KB under the 256 MB limit fails, write in bounded `_id` ranges through a scratch DuckDB file.
- [ ] `-check` fails on: a different count by source, `_test` and day; an `_id` on one side only; a changed `_raw`, `_time`, `_time_inherited`, `_app_key` or `_test`; a span with either column; an attribute `severity` on a span, or on a log whose raw line has no such key; a superseded or missing archive. It prints, without failing, a table of old `severity` against new text and number, and how many records differ in any other attribute, with five of their `_id`s.
- [ ] Tests: hot and archived rows of each kind (glog `F`, Java `TRACE`, JSON `WARN`, old OTLP `WARNING`, a GitHub `INFO` line, a span, a record marked test only by its stored `_test`); a failure partway leaves a store the next run finishes; `-check` passes on the result and fails after one row is changed.
- [ ] Run `go test ./internal/duckstore/... ./cmd/loghorn-migrate-v6`. Commit.

### Task 9: Delete the migration code

Review: full

Runs only after the orchestrator records `Rehearsal: passed` in the ledger.

**Files:**
- Delete: `cmd/loghorn-migrate-v6`, `internal/duckstore/{migrate,migrate_v6,progress}.go`, their tests, what is left of `split.go`, `duckstoretest/v5.go`
- Modify: `internal/duckstore/{version,files}.go`, `internal/store/{open,upgrade_text}.go`, `internal/serve/serve.go`, `cmd_run.go`, `cmd_status.go`, `CLAUDE.md`, and tests

**Interfaces:**
- Produces: `duckstore.OlderSchemaError{Dir string; Found, Current int}`, returned by `CheckVersions(in config.Input, warn func(string), dir string) error`, which `store` calls where it called `Migrate`, before `upgradeText` changes anything. `store.SchemaFailure` covers it and `NewerSchemaError`.

- [ ] Its message: `<dir> holds records in an older format (schema 5; this loghorn reads schema 6). Delete the folder, then import your logs again.`
- [ ] Remove `MigrationError`, `MigrateOptions`, `MigratingFile`, `ReadMigrating` and the clients' "is upgrading" message. Keep any helper that archiving, merging or import still calls. `EnsureInstances` keeps its progress line.
- [ ] `TestOlderStoreIsRefused`: a store stamped version 5; serve's start fails with the message, does not fall back to memory, and every file's bytes are unchanged.
- [ ] `CLAUDE.md`: rewrite the startup order, the `loghorn.migrating` rule and the version 5 notes to match.
- [ ] Run `go test ./...`, and the dead-code check in `CLAUDE.md`. Commit.

---

## Orchestrator steps on the real store

These touch the user's data and serve, so no runner does them.

**Rehearsal, after task 8.** Clone the data folder into the scratchpad (`cp -Rc`), build `loghorn-migrate-v6` from the branch, migrate a second clone and run `-check` against the first. Look at the severity table and the changed-attribute sample. Append `Rehearsal: passed` to the ledger. Keep the binary's commit.

**Real run, after the final review and fixes, just before landing.** If a fix changed how a record is normalized since the rehearsal, rebuild the program on a scratch branch with task 9 reverted, and rehearse again. Then: stop serve and its `air`; confirm the lock is free; copy the data folder to a dated folder beside it; migrate; `-check` against the copy; land; have serve started again; confirm it opens the store. On any failure, put the copy back and leave main alone. The copy stays until the user says to delete it.
