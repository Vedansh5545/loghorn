# Logs Read Downward in Samples: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use agent-orchestration:orchestrating-plans to implement this plan task by task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Samples of logs shows the newest 2,500 records oldest to newest, opens at the newest, and loads older ones above without moving the text.

**Architecture:** serve gains three fields on the samples query and result: `reading` (return the page's rows in reading order), `cursor` (page from a record instead of an offset) and `remaining`. The page decides when to use them in a new pure module, `reading.js`, and handles the scroll position in `app.js`. The column sizing that makes many rows slow is fixed first.

**Tech Stack:** Go, DuckDB, plain JavaScript modules, `node --test`, headless Chrome through Playwright.

**Spec:** `docs/superpowers/specs/2026-12-28-logs-reading-order-design.md`

## Global Constraints

- Only Samples of logs (`view` samples, `source` log) with no sort chosen changes. Spans, Table, Graph, Heatmap, Live and `loghorn query` keep their order and their default limit of 100. The one exception is `-to-sql` (Task 2): `LIMIT 2500`, still newest first.
- The page URL format, `internal/pageurl` and `cases.json`'s existing cases don't change: the new default is the unset sort (`{field: "", desc: true}`) and the unset limit (0).
- The default LIMIT for logs in Samples is 2,500. The most rows loaded, and the largest LIMIT, is 10,000.
- `query.DefaultLimit` stays 100. The page sends its own default.
- ORDER's wording: "latest, reading down", "newest first", "oldest first".
- Times never pass through the page to page the rows: a cursor is a record's `seq`.
- Loaders keep the sequence-number rule of CLAUDE.md: an answer for a superseded query is dropped.
- loghorn is public: no name, path or data of a private app in code, tests, docs or commit messages.
- Tests and demos use a temporary `HOME` and never reach a real serve or the real data folder. Never pipe into `loghorn` from a project folder.
- Rebuild the binary after editing `internal/web/static/` before a browser check.
- A browser script finishes in about a minute. Split a longer one and run the parts side by side, except timing runs, which run alone.

## Review Focus

- Records with equal times, or no time, at a batch edge: none repeated, none missed.
- A relative range ("last 15 minutes") that moves on between the first query and Load older or Copy: rows on show must not make the request come back empty.
- A slow Load older answer arriving after a new query, app or order was chosen: dropped, and the button usable again.
- Load older pressed at the very top, with wrapped rows and an open detail: the line being read stays put, in the wide layout (`#results` scrolls) and the narrow one (the page scrolls).
- An explicit `timestamp` sort in a URL or favorite, and Spans: exactly as before.

---

### Task 1: Column sizing that carries many rows, and 2,500 logs by default

Two commits: the sizing fix alone first, then the limit.

**Files:**
- Create: `internal/web/static/reading.js`, `internal/web/jstest/reading.test.mjs`, `internal/web/demo/samplesbench.mjs`
- Modify: `internal/web/static/app.js` (`applyWidths`, `request`, `listQuery`, `wireLimit`, `renderSamplesFooter`, `DEFAULT_LIMIT` uses), `internal/web/static/index.html` (the `#limit` title)

**Interfaces:**
- Produces, in `reading.js`:
  - `export const LOG_LIMIT = 2500`, `export const DEFAULT_LIMIT = 100`, `export const MAX_ROWS = 10000`
  - `export function defaultLimit(view, source): number`
- Produces, in `samplesbench.mjs`: `PLAYWRIGHT=DIR node internal/web/demo/samplesbench.mjs DEMO [N...]`, one JSON line per N: `{rows, totalMs, styleMs, layoutMs}`.

- [ ] **Step 1: Write `samplesbench.mjs`.** Model it on `livebench.mjs` (own demo, temporary `HOME`, own port, headless). For each N (default 1500 2500 10000) it sets `#limit`, clicks `#run-query`, waits for N `tr.row` and one frame, and reads `RecalcStyleDuration` and `LayoutDuration` from CDP `Performance.getMetrics`. The records need a column over 40 characters wide, or `applyWidths` never adds `fixed` and the fault doesn't show.
- [ ] **Step 2: Run it before the fix**, with N = 1500 only. Expected: `styleMs` over 500. Keep the line for the commit message.
- [ ] **Step 3: Fix `applyWidths`.** The cost is the style pass after `table.classList.add("fixed")` with every row in place. Tried and working: take `#body` out of the table, add the class, put it back. Do that only if the scroll position, an open detail's scroll and a text selection survive a column drag and a Refresh; otherwise avoid the class change on a table with rows (for example, by a class that is present before the rows are added). In the tooltip loop, measure every cell first and set the titles after, so reads and writes don't alternate.
- [ ] **Step 4: Run it after**, N = 2500 and 10000. Expected: 2500 rows within 500 ms, 10000 in at most five times that. Check by hand script that dragging a column edge, double-clicking it, and Refresh give the same column widths as before the change.
- [ ] **Step 5: Commit** `web: column sizing no longer costs the square of the row count`, with both measurements.
- [ ] **Step 6: Write the failing test** in `reading.test.mjs`:

```js
test("the default limit is 2500 for logs in Samples only", () => {
  assert.equal(defaultLimit("samples", "log"), 2500);
  assert.equal(defaultLimit("samples", "otel"), 100);
  for (const v of ["table", "graph", "heatmap", "live"]) assert.equal(defaultLimit(v, "log"), 100);
});
```

- [ ] **Step 7: Run** `node --test internal/web/jstest/reading.test.mjs`. Expected: FAIL, no such module.
- [ ] **Step 8: Implement `defaultLimit`** and use it wherever `app.js` reads `state.limit || DEFAULT_LIMIT` or compares with `DEFAULT_LIMIT`. `state.limit` stays 0 for the default, so typing 100 for logs is an explicit limit and shows in the URL. `request()` puts the default into the body (`limit`) for Samples of logs only when `limit` is 0. The grouped Heatmap list's `top` keeps 100. The LIMIT box shows the new default when the view or source changes.
- [ ] **Step 9: Run** `go test ./internal/web/ ./internal/pageurl/`. Expected: PASS.
- [ ] **Step 10: Commit** `web: Samples shows 2,500 logs by default`.

### Task 2: serve pages from a record and can answer in reading order

**Review: full**

**Files:**
- Modify: `internal/query/query.go` (`Query`, `Validate`, `MatchOnly`), `internal/query/run.go` (`Result`), `internal/query/sqlrun.go` (`samples`, `timeBound`), `internal/query/tosql.go` (`samplesSQL`), `help_topics.go` (the notes on SQL from a page URL)
- Test: `internal/query/run_test.go`, `internal/query/tosql_test.go`, `internal/store/pushdown_test.go`

**Interfaces:**
- Produces, on `query.Query` (neither is saved with a favorite: `toml:"-"`):

```go
// Cursor pages a samples query in newest-first time order from a record
// instead of an offset: the records older than it, or, with Include, it too.
type Cursor struct {
	Seq     int64 `json:"seq"`
	Include bool  `json:"include,omitempty"`
}
Cursor *Cursor `json:"cursor,omitempty" toml:"-"`
// Reading returns a samples page's rows oldest first. Which records the
// page holds doesn't change.
Reading bool `json:"reading,omitempty" toml:"-"`
```

- Produces, on `query.Result`: `Remaining int` with `json:"remaining,omitempty"`: the samples matches past this page in the query's order. `Truncated` is `Remaining > 0`. `Matched` always counts the whole query.

- [ ] **Step 1: Write the failing tests** next to `TestOffsetPages`, with its helpers and the tie fixture of the time-order test (records 1 to 7: 3, 4 and 5 share a time, 7 is untimed; newest first they are 6 5 4 3 2 1 7):

```go
func TestCursorPages(t *testing.T) // Limit 2
// {nil}: 6 5, remaining 5      {5}: 4 3, remaining 3
// {4}: 3 2, remaining 2        {1}: 7, remaining 0      {7}: none, remaining 0
// {5, Include}: 5 4, remaining 3
// {99}, a record the query doesn't match: no rows, remaining 0, no error
// Matched is 7 in every case.

func TestCursorSkipsLaterArrivals(t *testing.T)
// page one of 1..6, then add record 8 newer than all: cursor {5} still gives 4 3

func TestReadingOrder(t *testing.T)
// Reading, Limit 3: 4 5 6; Reading with cursor {4}, Limit 2: 2 3
// Reading, Limit 7: 7 1 2 3 4 5 6 (an untimed record comes first)

func TestCursorRefused(t *testing.T)
// Validate fails for a cursor with an Offset, with Sort{Field: "timestamp"}
// (oldest first), and with Sort{Field: "x"}; it passes with Sort{} and with
// Sort{Field: "timestamp", Desc: true}. Reading fails with any sort that
// Cursor refuses.
```

- [ ] **Step 2: Run** `go test ./internal/query/ -run 'Cursor|Reading'`. Expected: FAIL to compile.
- [ ] **Step 3: Implement.** Read the cursor record's `_time` from `m` by `_id`. The rows after it, matching `newestFirst` (`_time DESC NULLS LAST, _id DESC`), are `_time < t OR (_time = t AND _id < i) OR _time IS NULL` when it has a time, and `_time IS NULL AND _id < i` when it has none; `Include` makes the `_id` comparison `<=`. The condition goes into `timeBound`'s inner query as well as the page's, so the two steps agree and archives newer than the cursor are skipped. `Remaining` for a cursor is a count over `_time` and `_id` alone. Reverse the rows in Go after `samplesRows`. The column tally doesn't change with a cursor. `MatchOnly` clears both fields. `ToSQL` reads neither.
- [ ] **Step 4: Run** the tests of step 2, then `go test ./internal/query/ ./internal/export/ ./internal/web/`. Expected: PASS.
- [ ] **Step 5: Add `{"samples cursor", …}`** to `TestPageQueriesPushTimeDown`, with `rng`, `Limit: 20` and a cursor on a record the fixture stores. Run `go test ./internal/store/ -run TestPageQueriesPushTimeDown`. Expected: PASS.
- [ ] **Step 6: Commit** `query: samples can page from a record, in reading order`.
- [ ] **Step 7: Write the failing `ToSQL` tests** in the table of `tosql_test.go`, for the samples view:
  - source log, no sort, `Limit` 0: ends `ORDER BY time DESC NULLS LAST, seq DESC` and `LIMIT 2500;`, and holds the comment line `-- The page shows these rows oldest first.`
  - source log, no sort, `Limit` 40: `LIMIT 40;`, with the comment.
  - source log, `Sort{Field: "timestamp", Desc: true}`, `Limit` 0: `LIMIT 2500;`, no comment.
  - source otel, `Limit` 0: `LIMIT 100;`, no comment.
- [ ] **Step 8: Implement** with `const LogPageLimit = 2500` in `internal/query`, its comment naming `LOG_LIMIT` in `reading.js` as its twin, and a test that reads `internal/web/static/reading.js` and compares the two (CRLF turned into LF first). `RunSQL` keeps `DefaultLimit`. In `help_topics.go`, beside "Every sort breaks ties on seq", add a note: with no LIMIT in the link, SQL of a log link takes the page's 2500 rows where 'loghorn query <url>' prints 100, and it is newest first where the page shows the rows oldest first. Check it with `loghorn docs`.
- [ ] **Step 9: Run** `go test ./internal/query/` and the help tests of the root package (`go test . -run 'Help|Readme|Usage|Topic|Docs'`). Expected: PASS.
- [ ] **Step 10: Commit** `query: -to-sql takes as many logs as the page`.

### Task 3: Samples of logs reads downward and opens at the newest line

**Model: opus**

**Files:**
- Modify: `internal/web/static/reading.js`, `internal/web/static/app.js` (`listSort`, `drawSort`, `sortArrows`, `request`, `render`, `renderSamplesFooter`, `runQuery`), `internal/web/static/index.html`, `internal/web/static/app.css`
- Test: `internal/web/jstest/reading.test.mjs`, `internal/pageurl/testdata/cases.json`

**Interfaces:**
- Consumes: `reading: true` on the request and `remaining` on the result (Task 2); `defaultLimit` (Task 1).
- Produces, in `reading.js`:
  - `isReading(view, source, sort): boolean`: true for samples, log and an empty `sort.field`.
  - `orderChoices(view, source): {value, label, sort}[]`: ORDER's choices for `timestamp`. For Samples of logs: `latest` "latest, reading down" `{field: "", desc: true}`, `newest` "newest first" `{field: "timestamp", desc: true}`, `oldest` "oldest first" `{field: "timestamp", desc: false}`. Elsewhere `[]`, and ORDER keeps its direction button.
- Produces, in `app.js`: `keepPlace(anchor, change)`: runs `change()` and scrolls so that `anchor`, an element in the table, stays at the same height on screen; and `scrollBox()`: `#results` when it scrolls, else `document.scrollingElement`.

- [ ] **Step 1: Write the failing tests:** `isReading` is true only for `("samples", "log", {field: "", desc: true})`, and false for the `otel` source, for every other view, and for `{field: "timestamp", desc: true}`; `orderChoices("samples", "log")` has the three labels in that order, and `orderChoices("samples", "otel")` is empty. Add a `cases.json` case: a logs URL whose `q` holds `"sort":{"desc":true,"field":"timestamp"}` keeps it in its canonical form.
- [ ] **Step 2: Run** `go test ./internal/web/ ./internal/pageurl/`. Expected: the reading tests FAIL; the URL case passes as it is (it pins today's behaviour).
- [ ] **Step 3: Order.** `request()` sends `reading: true` when `isReading`. ORDER shows the three choices as a select in place of the direction button when its field is `timestamp`, and picking one calls `markPending()`. In the reading order the timestamp header lights ▲ with the title "latest, reading down"; clicking it gives oldest first, and clicking ▼ gives newest first. Any other field keeps today's arrows, and clicking a lit one returns to the default.
- [ ] **Step 4: Place.** A new query opens with the last row in view. A run whose `resultKey()` and order equal the last one's (Refresh, a column change) opens at the bottom if the bottom was on show, else keeps the first visible row in place, found again by `data-seq`, else opens at the bottom. The scroll is set after `applyWidths`, which changes row heights. Opening a detail keeps the clicked row in place. Other orders open at the top, as now.
- [ ] **Step 5: End line.** Under the last row in the reading order: "newest as of 11:44:10" (local time the answer arrived), then Refresh and ▶ Live, which is left out when `noLive()`. With a To other than `now`: "end of the range", without ▶ Live. `#more` and `#cut-note` stay hidden in this order until Task 4 adds the top button.
- [ ] **Step 6: Run** `go test ./internal/web/ ./internal/pageurl/`. Expected: PASS.
- [ ] **Step 7: Browser check**, headless, at 1500×950 and 700×900, over a demo with at least 6,000 logs: opens with the last row in view; Refresh from the middle keeps the first visible row within 1 px; hiding a column does too; Spans opens at the top, newest first; a URL with the explicit descending sort opens at the top, newest first; ORDER's three choices give the right first and last rows.
- [ ] **Step 8: Commit** `web: logs in Samples read downward, from the newest`.

### Task 4: Load older, Copy, and the docs

**Files:**
- Modify: `internal/web/static/reading.js`, `internal/web/static/app.js` (`loadBatch`, `batchPart`, `appendRows`), `internal/web/static/index.html`, `internal/web/static/app.css`
- Modify: `README.md` ("the records themselves, newest first"), `docs/guide/web-view.md`, `docs/DECISIONS.md` (a new D-075), `CLAUDE.md` (Web view section)
- Test: `internal/web/jstest/reading.test.mjs`

**Interfaces:**
- Consumes: `cursor`, `reading`, `remaining` (Task 2); `keepPlace`, `isReading` (Task 3); `MAX_ROWS` (Task 1).
- Produces, in `reading.js`:
  - `olderRequest(base, rows, limit): {cursor, limit} | null`: the oldest row's `seq`, and `min(limit, MAX_ROWS - rows.length)`; null when nothing remains or the rows are at `MAX_ROWS`.
  - `shownRequest(rows): {cursor, limit}`: the newest row's `seq` with `include: true`, and the number of rows.

- [ ] **Step 1: Write the failing tests:**

```js
const rows = [{ seq: 3 }, { seq: 4 }, { seq: 9 }]; // oldest first
assert.deepEqual(olderRequest({ remaining: 50 }, rows, 2500), { cursor: { seq: 3 }, limit: 2500 });
assert.equal(olderRequest({ remaining: 0 }, rows, 2500), null);
const many = Array.from({ length: 9000 }, (_, i) => ({ seq: i + 1 }));
assert.deepEqual(olderRequest({ remaining: 50 }, many, 2500), { cursor: { seq: 1 }, limit: 1000 });
assert.equal(olderRequest({ remaining: 50 }, many.concat(many).slice(0, 10000), 2500), null);
assert.deepEqual(shownRequest(rows), { cursor: { seq: 9, include: true }, limit: 3 });
```

- [ ] **Step 2: Run** `node --test internal/web/jstest/reading.test.mjs`. Expected: FAIL.
- [ ] **Step 3: Load older.** A row above the first line, shown while `remaining` is over 0: "▲ 3,501 earlier lines not shown", the button "Load 2,500 older" (the smaller of the limit, what remains, and the room to 10,000), and the button "Go to the start of the range" ("Go to the oldest line" when From is `all`), which sets the sort to `orderChoices`'s `oldest` and calls `runQuery()`. Load older works like this. It asks for `olderRequest` with the columns on show, `fill: false`, and the range fixed by `exactRange` to the first answer's times. The answer's rows go in above through `keepPlace`, anchored on the first visible row, and into `lastResult.rows`, with `remaining` updated, so that column values, percentages and Copy see every loaded row. It follows `loadBatch`'s guards (`querySeq`, `listSeq`, `moreSeq`, `lastResult`) and frees the button in `finally`. At 10,000 rows Load older gives way to "10,000 rows shown; narrow the time range to see older ones", and "Go to the start of the range" stays. Other orders keep Load next and First.
- [ ] **Step 4: Copy.** In the reading order `batchPart` returns the columns on show, `shownRequest`, `reading: true` and the same fixed range, so an export holds the loaded rows, in the order shown.
- [ ] **Step 5: Run** `go test ./internal/web/`. Expected: PASS.
- [ ] **Step 6: Browser check**, headless, at 1500×950 and 700×900, over a demo with at least 12,000 logs, some wrapped: scrolled to the very top, Load older moves the first visible row by at most 1 px, also with a detail open; three loads reach 10,000 rows and the note; the count of earlier lines is right after each; "Go to the start of the range" shows the first rows of the range, oldest first, from the top, and Back returns; no `data-seq` repeats and the rows are in order; Copy as CSV has as many rows as the table, in its order; choosing "newest first" while a delayed Load older is out leaves the newest-first rows alone. Then run `samplesbench.mjs` alone with 2500: within 500 ms.
- [ ] **Step 7: Docs.** README and the guide say that logs read downward from the newest and spans newest first, and describe ORDER's choices, the row above the first line, Load older and the 2,500 and 10,000 limits. D-075 records the decision, the options turned down and the measurements, all from the spec. CLAUDE.md gains two rules: the reading order is the unset sort and is decided only by `isReading`; and never change the table's class, or alternate measuring and writing, with every row in place (with the measured cost).
- [ ] **Step 8: Commit** `web: older logs load above, without moving the text`.
