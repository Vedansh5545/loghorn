# Raw Log Column Implementation Plan

> **For agentic workers:** run this plan with the `orchestrating-plans` skill. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** a log field `log.record.original`, labelled "raw", that shows an unstructured log's stored line as a column in Samples and Live and filters on it in both.

**Architecture:** the value is one SQL expression over the stored line's text and `attributes` (`schema.OriginalSQL`). `duckstore.relation` uses it for the filters and Live, the Samples page read uses it for its rows, and `ToSQL`/`WhereSQL` write it over the model's `raw` column. The web server adds the field to the log schema it sends the page; nothing is stored.

**Tech Stack:** Go, DuckDB (cgo), plain JavaScript modules tested with `node --test`.

**Spec:** `docs/superpowers/specs/2026-12-29-raw-log-column-design.md`

## Global Constraints

- Field path `log.record.original`, label `raw`, type string, logs only. A span's attribute of that name stays an ordinary field.
- Value, in order: the log's own non-empty `log.record.original` field; none when the stored line is a JSON object; else the stored line as Search reads it (`_text`).
- The rule is written once, in `schema.OriginalSQL`. No Go or JavaScript copy of it.
- A query that doesn't name the field produces the same SQL as before.
- Raw is never added as a column automatically, also when logs carry the field themselves, and "show all columns" leaves it out.
- Grouping by raw, sorting by it or using it in a metric is refused with a 400 that says raw can only be a column or a filter.
- No storage, schema-version or migration change. No speed target: do not add a benchmark.
- What Search matches does not change, in either view.
- The repository is public: no private app names, paths or IDs in code, tests or docs.
- Tests never reach a real serve, data folder or `~/.config/loghorn` (see CLAUDE.md).

## Review Focus

- A user types `raw` in a field picker and leaves it without choosing from the menu: they get this field, not a filter on a missing field `raw` that silently matches nothing. (Task 2)
- A text line that only starts with `{`, or a JSON object in a line with invalid UTF-8: the column, the filter and `-to-sql` agree. (Task 1)
- raw is the only column or filter of a query, so `relation` reads no other field: the SQL is still valid. (Task 1)
- The user changes raw's width: its label stays `raw`, and a saved type can't change how it is read. (Task 2)
- Logs that carry their own `log.record.original` in every record: the field still isn't picked as an automatic column. (Task 1)

---

### Task 1: The field in serve: column, filter, SQL and refusals

Review: full

**Files:**
- Create: `internal/schema/original.go`, `internal/store/original_test.go`
- Modify: `internal/duckstore/read.go` (`relation`), `internal/query/sqlrun.go` (the Samples page read), `internal/query/tosql.go` (`fieldSQL`), `internal/query/query.go` (`validateExplore`), `internal/schema/infer.go` (`rankFields`), `internal/duckstore/export.go` (comment)
- Test: also `internal/query/query_test.go`, `internal/query/tosql_test.go`, `internal/schema/infer_test.go` (or where `rankFields`' callers are tested)

**Interfaces:**
- Produces, in package `schema`:
  - `const OriginalPath = "log.record.original"`
  - `const OriginalLabel = "raw"`
  - `func OriginalSQL(text, attributes string) string`: the value as a SQL expression over the two named columns; NULL for none.
  - `func IsOriginal(source, path string) bool`: true for `OriginalPath` when source is a log's (`""` counts as log).

- [ ] **Step 1: Write the failing parity test**, `TestOriginal` in `internal/store/original_test.go`. Store these logs through `Store.Add` as the recorder would build them (`record.Normalize` over a parsed entry; see `TestOddLinesAreStored`), and check each one's value:

| Line | Value |
|---|---|
| `plain words` | the line |
| `E1229 10:02:11.123456    4121 conn.go:88] dial timed out` | the line |
| `level=error msg="dial timed out"` | the line |
| a Java log line with a joined stack trace | all its lines |
| `{"message":"m"}` | none |
| an OTLP-mapped log line (`"loghorn.source":"otlp"`) | none |
| a YAML document | its text |
| `{not json` | the line |
| `bad \xff byte` | what `SELECT raw FROM logs` gives for it |
| `{"message":"\xff"}` | whatever the expression gives; the readers must agree |
| `{"message":"m","log.record.original":"own"}` | `own` |

  For every row assert that four readers agree: the Samples cell (`Store.Query` with `Columns: ["log.record.original"]`, `fill` off), the Live cell (`Store.Live`), the rows found by `raw = <value>` and by `raw empty`, and the same filter's `ToSQL` run through `Store.SQL`. Also run Samples and Live with raw as the only column and no filter, and with raw as the only filter.

- [ ] **Step 2: Run it and see it fail.** `go test ./internal/store/ -run TestOriginal`. Expected: FAIL (undefined `schema.OriginalPath`).

- [ ] **Step 3: Implement `internal/schema/original.go`.** The expression is: the own field (`json_extract_string` at pointer `/log.record.original`, `''` as NULL), else the text unless it starts with `{` and `json_valid` accepts it. Test the first character before `json_valid`, so a plain line is never parsed.

- [ ] **Step 4: Read it in `relation`.** For a field where `schema.IsOriginal(source, f.Path)`, whatever its type: `v` is `OriginalSQL("_text", "attributes")`, `x` is `false`. `inner` may now be empty while `cols` isn't: don't leave a trailing comma.

- [ ] **Step 5: Read it in the Samples page.** When the query's `Columns` or `Keep` name the field and the source is log, the page's final `SELECT` in `sqlrun.go` (the one with `runID`) also reads `OriginalSQL("_text", "attributes")`, and a non-NULL value is set in the rebuilt record's `Fields[schema.OriginalPath]`, so `samplesRows` needs no change. It must be read only for the page's rows, like `runID`.

- [ ] **Step 6: Write it in `fieldSQL`** for a log: `OriginalSQL("raw", "attributes")`. Add a case to `tosql_test.go` for `raw contains "conn.go:88"`, and in `original_test.go` check that a `SELECT … FROM logs WHERE <WhereSQL> ORDER BY time DESC LIMIT 5` still splits: `topNFailed` is not called (see `sql_topn_test.go`).

- [ ] **Step 7: Run the parity test.** `go test ./internal/store/ -run TestOriginal`. Expected: PASS.

- [ ] **Step 8: Refusals, test first.** `TestOriginalRefused` in `query_test.go`: for a log query, `GroupBy`, `Sort.Field` and an aggregate's `Field` set to the path each fail `Validate` with exactly `raw (log.record.original) can only be a column or a filter`; the same three on spans don't fail with that text; a filter and a column pass. Check aggregates before the numeric-type check, so this message wins. Implement in `validateExplore`.

- [ ] **Step 9: Never automatic, test first.** For log fields that include `log.record.original` with the highest `Count`, `DefaultColumns` and `FillRanking` don't return it; for spans they may. Implement in `rankFields`.

- [ ] **Step 10: Update the comment** on `exportRowOverhead` in `export.go`: removing `_raw` would also take away the raw column and filter (`schema.OriginalSQL`) and Search.

- [ ] **Step 11: Verify and commit.** `go vet ./internal/... && go test ./internal/schema/ ./internal/query/ ./internal/duckstore/ ./internal/store/`. Expected: all pass. Commit: `Read an unstructured log's original line as a field`.

### Task 2: The field in the page

**Files:**
- Modify: `internal/web/server.go` (`effective`), `internal/web/static/columns.js`, `internal/web/static/app.js`, `docs/DECISIONS.md`, `CLAUDE.md`
- Test: `internal/web/server_test.go` (or the file that tests `/api/schema`), `internal/web/jstest/columns.test.mjs`

**Interfaces:**
- Consumes: `schema.OriginalPath`, `schema.OriginalLabel`, `schema.IsOriginal(source, path string) bool`, and the 400 from Task 1.
- Produces, in `columns.js`:
  - `export const ORIGINAL = "log.record.original"`
  - `export function isOriginal(source, path)`: true for a log's.
  - `export function pickedPath(text, fields)`: the path a typed field name means: a field with exactly that path, else `ORIGINAL` when the text is `raw` and `fields` holds `ORIGINAL`, else the text.

- [ ] **Step 1: Write the failing schema test**, `TestSchemaOriginal`: `GET /api/schema?source=log` lists the field with label `raw` and type `string`, for one app, for `*` and for a store with no logs; `source=otel` doesn't list it; it is not in `columns`. After a `PUT /api/schema` that saves only a width for it, the label is still `raw`; after one that saves type `int`, the type is still `string`; a saved label `line` is kept.

- [ ] **Step 2: Implement in `effective`.** Add the field to the inferred log schema when it is missing (visualizer: what `message` gets by default), keep `Fields` sorted by path, apply the saved settings, then force the type and fill in an empty label. Don't touch `Store.Schema`: it feeds `loghorn.fields`.

- [ ] **Step 3: Run it.** `go test ./internal/web/ -run TestSchemaOriginal`. Expected: PASS.

- [ ] **Step 4: Test and write the `columns.js` functions**, in `columns.test.mjs`: `pickedPath("raw", …)` gives `ORIGINAL`; it gives `raw` when a field with the path `raw` exists, and for spans, whose fields don't hold `ORIGINAL`. Run `go test ./internal/web/ -run TestColumnsJS`.

- [ ] **Step 5: Use them in `app.js`:**
  - `fieldPicker` commits `pickedPath(...)` and shows the resulting path in its input.
  - Leave raw out of: the group-by pickers, the ORDER select's "other fields", `sortArrows` in the header, the "Sort ascending/descending" rows of the column menu, and `unshownFields` ("show all columns").
  - `sharePercent` returns `""` for it, so the Columns tab lists it with the held fields and not under "Not in these results".
  - In the Columns tab, show the label after the path when a field has one, as the Add submenu does (`flabel`), and let the filter box match the label too, so typing `raw` finds it.
  - The Search box's placeholder in `app.js` and `index.html` outside Live: `search the full text of every log in range; Enter to run`, with `span` for spans. Live's stays `search visible columns`.

- [ ] **Step 6: Check it in a browser.** Build the demo once (`go build -o <scratch>/lhdemo ./internal/web/demo`) and run it with a temp `HOME` on a file of at least 60,000 glog lines plus one early line holding `needle-in-raw.go:7` only in its glog prefix, a few JSON logs and a stack trace. Use a headless Playwright script. Check: raw can be added in Samples and in Live and its header reads `raw`; JSON rows are blank; the header has no sort arrows; `raw contains needle-in-raw.go:7` finds the early line in both views; the stack trace is on one line in Live, and whole when opened; typing `raw` and Tab in a filter row gives `log.record.original`; the browser console has no errors. Save a screenshot of each view in the workspace.

- [ ] **Step 7: Documents.** A `docs/DECISIONS.md` entry with the next free number (D-077 unless taken): the field is read from `_raw`, not stored again; why; that it relies on `_raw`, and is slow on a large store by choice. In `CLAUDE.md`, one bullet under "DuckDB from tests and tools": `log.record.original` is computed (`schema.OriginalSQL`), never stored or tallied; the web server's `effective` adds it to the log schema, `Store.Schema` doesn't have it.

- [ ] **Step 8: Verify and commit.** `go vet ./internal/web/ && go test ./internal/web/`. Expected: PASS. Commit: `web: a raw column and filter for unstructured logs`.
