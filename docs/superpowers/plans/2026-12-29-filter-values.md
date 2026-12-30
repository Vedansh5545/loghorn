# Several Values in a Filter Row: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use agent-orchestration:orchestrating-plans to implement this plan task by task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Filter rows are ANDed and several values in one row are ORed, for `=`, `!=`, `contains`, `not-contains` and the new `starts-with`, `like`, `not-like`.

**Architecture:** `query.Filter` keeps its shape; more operators accept several `Values`. `in`/`not-in` become read-only spellings of `=`/`!=`, rewritten where a query enters. The page draws tags for every such operator and loses "+ or".

**Tech Stack:** Go, DuckDB, plain JavaScript modules, `node --test`, headless Chrome through Playwright.

**Spec:** `docs/superpowers/specs/2026-12-29-filter-values-design.md`

## Global Constraints

- Stored operator names: `=`, `!=`, `contains`, `not-contains`, `starts-with`, `like`, `not-like`, `regex`, `empty`, `not-empty`, `<`, `<=`, `>`, `>=`. Shown names replace the hyphen with a space.
- `query.Filter.Or` and its validation stay: built-ins and saved favorites use it.
- A filter with one value generates the same SQL as before (`= x`, `<> x`), so existing one-value expectations in tests don't change.
- An empty (NULL) field matches `!=`, `not-contains` and `not-like`; a value that is bad for its type does not.
- `RunSQL` (`sqlrun.go`) and `ToSQL`/`WhereSQL` (`tosql.go`) must select the same records.
- A filter is validated only by the query that carries it (`query.FilterError`); add no separate validation request.
- loghorn is public: no name, path or data of a private app in code, tests, docs or commit messages.
- Tests and demos use a temporary `HOME` and never reach a real serve or the real data folder. Never pipe into `loghorn` from a project folder.
- Rebuild the binary after editing `internal/web/static/` before a browser check.
- In a worktree session: git as single plain commands, no heredocs in Bash.

## Review Focus

- A `like` value ending in a lone `\`: a message on its row, never a failed query from DuckDB.
- Text typed but not entered when the user presses Apply, changes the operator, or removes another tag: it is not lost.
- A value with a comma, or leading or trailing spaces, in `contains`: matched as typed.
- An old URL, favorite or remembered query with `in`/`not-in`, also inside an `or`: opens as `=`/`!=`, runs, and the favorite doesn't show as modified.
- `!=`, `not-contains` and `not-like` with several values on records that lack the field: they match.

---

### Task 1: The engine takes several values, and the new operators

**Review: full** (generated SQL decides which records match).

**Files:**
- Modify: `internal/query/query.go` (`OpsFor`, `validateFilter`), `internal/query/run.go` (`compileFilters`), `internal/query/sqlrun.go` (`filterOne`), `internal/query/tosql.go` (`filterCondOne`, `likePattern`), `internal/favorites/builtins.go` (`severe`)
- Test: `internal/query/{query,run,tosql,tosql_duckdb}_test.go`, `internal/favorites/builtins_test.go`

**Interfaces:**
- Produces: `func CanonOp(op string) string` in `query.go`: `"in"` gives `"="`, `"not-in"` gives `"!="`, anything else itself.
- Produces: `func MultiValue(t schema.Type, op string) bool` in `query.go`: whether op takes several values on t.
- Produces: `OpsFor(schema.TString)` = `=, !=, contains, not-contains, starts-with, like, not-like, regex, empty, not-empty`. The other types' lists don't change.

- [ ] **Step 1: Write failing tests.**
  - `TestValidateSeveralValues`: accepted: string `=`/`!=`/`contains`/`not-contains`/`starts-with`/`like`/`not-like` with `a, b`; int, float and duration `=`/`!=` with two values; JSON `contains` with two; string and int `in`/`not-in` with one or two (an int `in` was refused before). Refused: any of them with no value; two values for `<`, `regex`, bool `=`, timestamp `=`; int `=` with `5, abc`; int or JSON `like`; `like` with `abc\` and with `a, b\\\` (three). Accepted: `like` with `abc\\` (two).
  - `TestCanonOp`, `TestMultiValue`: the table in the spec.
  - In `tosql_test.go`'s condition table (the existing `in`/`not-in` cases keep their expected SQL):
    - `=` a, b: `"message" IN ('a', 'b')`; `!=` a, b: `("message" IS NULL OR "message" NOT IN ('a', 'b'))`
    - int `=` 200, 204: `"code" IN (200, 204)`; a duration and a float pair likewise
    - `contains` a, b: `("message" ILIKE '%a%' ESCAPE '\' OR "message" ILIKE '%b%' ESCAPE '\')`
    - `not-contains` a, b: `("message" IS NULL OR NOT ("message" ILIKE '%a%' ESCAPE '\' OR "message" ILIKE '%b%' ESCAPE '\'))`
    - `starts-with` `50%`: `"message" ILIKE '50\%%' ESCAPE '\'`
    - `like` `/api/%`: `"message" LIKE '/api/%' ESCAPE '\'`; `not-like` one value: `("message" IS NULL OR "message" NOT LIKE '/api/%' ESCAPE '\')`
  - In `run_test.go`: over records with values `Alpha`, `alps`, `beta`, `50%`, and one with no such field: `starts-with` `AL` gives the first two; `starts-with` `50%` only `50%`; `like` `al%` only `alps`; `like` `50\%` only `50%`; `not-like` `al%, Al%` gives `beta`, `50%` and the record without the field; `contains` `lph, et` gives `Alpha`, `beta`; `not-contains` and `!=` with two values include the record without the field.
  - In `tosql_duckdb_test.go`: one parity case per operator with two values, and one for `starts-with` with a value holding `_` and `%`.
- [ ] **Step 2: Run them; they fail.** `go test ./internal/query/ -run 'Validate|CanonOp|MultiValue|ToSQL|Filter' -timeout 120s`
- [ ] **Step 3: Implement.** Take `CanonOp(f.Op)` first in `validateFilter`, `compileFilters` and `filterCondOne`, so nothing below sees `in`. `RunSQL`: `starts-with` is `starts_with(lower(val), ?)` with the operand lowercased in `compileFilters`; `like` is `val LIKE ? ESCAPE '\'` with the operand as typed; the negative ones keep the `NOT bad AND (val IS NULL OR NOT …)` shape. A lone trailing `\` is an odd number of them; the message is `field "x": the pattern ends in a single \ (write \\ for a backslash)`. `severe()` uses `=`.
- [ ] **Step 4: Run `go test ./internal/query/ ./internal/favorites/ ./internal/store/ -timeout 300s` and `go vet ./internal/query/`; they pass.**
- [ ] **Step 5: Commit.** `query: a filter takes several values; starts-with, like and not-like`

### Task 2: `in` and `not-in` are read as `=` and `!=`

**Files:**
- Modify: `internal/pageurl/pageurl.go` (`readFilter`, `normalFilters`), `internal/pageurl/testdata/cases.json`, `internal/web/static/pageurl.js` (`filter`), `internal/web/static/columns.js` (`canonFilter`, `canonFilters`, `nameRow`'s callers), `internal/web/static/app.js` (`applyQuery` only, line 545), `internal/favorites/favorites.go` (`load`)
- Test: `internal/pageurl/pageurl_test.go`, `internal/web/jstest/{pageurl,columns}.test.mjs`, `internal/favorites/favorites_test.go`

**Interfaces:**
- Consumes: `query.CanonOp(op string) string`.
- Produces, in `columns.js`: `export function canonOp(op)` and `export function normFilters(filters)`: a new array, each filter and alternative with its operator through `canonOp`; anything not an array gives `[]`; `values` and unknown operators untouched.

- [ ] **Step 1: Write failing tests.**
  - `cases.json`: the existing cases with `"op": "in"` now read to `"="` and have a `canonical` that writes `=`. Add: `name in ["a"]` in `q` reads to `name = a` and its canonical puts `a` in the path; `not-in` reads to `!=`; an `in` inside an `or` reads to `=`; `starts-with` and `like` with two values round-trip.
  - `columns.test.mjs`: `normFilters` as above; a favorite saved with `in` is not modified against the same query with `=`.
  - `favorites_test.go`: a `queries.toml` with `op = "in"`, and one inside `or`, lists as `=`; the file isn't rewritten by listing.
- [ ] **Step 2: Run them; they fail.** `go test ./internal/pageurl/ ./internal/favorites/ -timeout 120s` and `go test ./internal/web/ -run TestColumnsJS -count=1`
- [ ] **Step 3: Implement.** Rewrite the operator before `nameRow`/`pathRow` looks at the rows, in both languages. `applyQuery` sets `state.filters = normFilters(q.filters)`, which covers favorites, URLs and the remembered query.
- [ ] **Step 4: Run the same tests, plus the JS tests on CI's Node:** `PATH="/opt/homebrew/opt/node@24/bin:$PATH" go test ./internal/web/ -run TestColumnsJS -count=1`; they pass.
- [ ] **Step 5: Commit.** `Read a filter's in and not-in as = and !=`

### Task 3: The page's rows take several values, and "+ or" goes

**Model: opus** (row state, focus and redraw interact).

**Files:**
- Create: `internal/web/static/filterrow.js`, `internal/web/jstest/filterrow.test.mjs`
- Modify: `internal/web/static/app.js` (`tagInput`, `newTriple`, `candidate`, `submitQuery`, `syncAggDraft`, `removeTriple`, `pickTripleField`, `tripleRow`, `drawTripleControls`, `drawValue`; delete `addAlternative`), `internal/web/static/app.css` (`.t-or`, `.t-alt`, `.t-or-label`), `internal/web/static/agg.js` (`filterText`), `docs/features.md` (the "Filter rows" line), `docs/DECISIONS.md` (new D-076), `CLAUDE.md` ("Web view")

**Interfaces:**
- Consumes: `canonOp` and `normFilters` from `columns.js`; `schemaData.ops` (`OpsFor`).
- Produces, in `filterrow.js` (pure, no DOM):
  - `export function takesMany(type, op): boolean`, equal to `query.MultiValue`
  - `export const opLabel = (op) => string`: hyphens to spaces
  - `export function withPending(tags, text): string[]`: tags plus text exactly as typed, unless text is `""` or already there; never changes its argument
  - `export function carryValues(tags, value, many): {tags, value}`: the values after an operator change: to several, a non-empty single value becomes the only tag; to one, the first tag becomes the value

- [ ] **Step 1: Write failing tests** in `filterrow.test.mjs` for the four functions: `takesMany` for every type and operator in the spec's table (bool and timestamp `=` false; int `=` true; `regex` and `<` false); `withPending(["a"], " b, c ")` is `["a", " b, c "]`; `withPending(["a"], "a")` and `withPending(["a"], "")` are `["a"]`; `carryValues` both ways and from empty.
- [ ] **Step 2: Run them; they fail.** `go test ./internal/web/ -run TestColumnsJS -count=1`
- [ ] **Step 3: Implement the module and the rows.**
  - `tagInput(box, tags, path, onChange, opts)`: `opts.exact` keeps text as typed and treats a comma as text; `opts.suggest` (default true) shows suggestions, and with `exact` only while the input has focus. The trace_id row in `drawFixedValue` keeps today's behaviour by passing no opts. Placeholder "value, Enter to add"; "e.g. 50ms, Enter to add" for a duration; "pattern: % any text, _ one character" for `like` and `not-like`.
  - Rows use `takesMany(field.type, t.op)` where they used `isMulti(t.op)`; a field the schema doesn't know counts as string.
  - `submitQuery` and the operator's `change` handler first take the box's text through `withPending`, so typed text survives both. `syncAggDraft`'s untouched check also requires no tags and no typed text.
  - Suggestions only for `=` and `!=`.
  - Operators show `opLabel(o)`; the option's value stays the stored name. `.t-op`'s width comes from the longest label.
  - No "+ or" button. An alternative's row is text: "or", then `field operator values` (as `agg.js`'s `filterText` writes it), and its × button. It keeps `t.filter`, so `syncFilters` and `filterRefused` work as before. When the main row is removed, the first alternative still takes its place, as an ordinary editable row.
  - `filterText` uses `opLabel`.
- [ ] **Step 4: Run `go test ./internal/web/ -timeout 300s`; it passes.**
- [ ] **Step 5: Check in a browser.** Build the demo outside the checkout, run it with a temporary `HOME` and socket, and drive it with a standalone headless Playwright script. Check: two `contains` values narrow to either; text typed without Enter is taken by Apply; Enter adds and runs; a comma stays in the value; switching `contains` to `regex` and back keeps the text; `status` (a number) takes two values with `=`; `like` ending in `\` shows its message on the row; Server · HTTP shows its "or" row as text, returns spans, and removing that row turns Apply green; an old URL with `in` opens as `=` with its tags; the Aggregate view's draft `trace_id` row still leaves on a view switch; the Trace view's trace_id row still splits on commas. Take a screenshot of a row with three values at the default sidebar width: nothing overflows.
- [ ] **Step 6: Document.** `docs/features.md`: the operators, and "several values are ORed, rows are ANDed". D-076 "Rows are ANDed, a row's values are ORed": decided by the user (the rule, `starts-with`, `like`), Claude (the rest), with the spec's three approaches. `CLAUDE.md`, Web view: which operators take several values is decided by `query.MultiValue` and `takesMany` (keep equal), and `in`/`not-in` are only read (`CanonOp`, `canonOp`).
- [ ] **Step 7: Commit.** `web: a filter row takes several values; "+ or" is gone`
