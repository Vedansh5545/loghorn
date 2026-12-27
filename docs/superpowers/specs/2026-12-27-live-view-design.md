# Live view: follow logs and finished spans — design

Date: 2026-12-27. Status: approved by the user 2026-12-27.

"User" marks what the user decided. "Call" marks a choice made in writing
this up, open to correction.

## Intent

To watch a running app's logs today, you run a query that ends at "now" and
press Apply over and over. Live follows the records as they arrive, reads
like a log file (newest at the bottom), and can be stopped so a line can be
read while the app keeps logging.

## Goals

- New lines appear by themselves, at the bottom (user).
- Pause and play controls (user).
- 50,000 lines of scrollback, all of it searchable (user).
- Modest browser memory: about 12 MB is the estimate for 50,000 lines of
  time, severity, message and module. It is not measured yet.
- Columns can be added while in Live (user).
- Logs and spans both work, through one mechanism.

## Non-goals

- Auto-refresh of Table, Graph, Heatmap, Trace or Aggregate.
- Spans still in progress: loghorn receives a span only when it ends.
- A live tail in the CLI.
- Following an import. An imported log is finished; read it in Samples.

## Anti-goals

- The text moving under someone who is reading it.
- Lines missing without the page saying so.
- A search that finds nothing because lines or a column are still loading,
  and doesn't say so.

## Approaches

1. **Live as its own view** (picked by the user). Its rules differ from a
   query's: it runs oldest to newest, has no end, LIMIT or pages, and
   searches locally. As a view it can drop the controls that don't apply.
   Cost: one more view, and a row list of its own.
2. **A switch on Samples.** Less new UI, but Samples is newest first with
   LIMIT and "Load next", and the switch would have to reverse or disable
   each.
3. **Auto-refresh of the current query.** Cheapest, but rows move while
   being read, and a burst larger than LIMIT is cut.

For the search corpus, two ways were dropped: raw text held in the browser
(far more memory than the lines shown) and raw text searched in serve (a
request per search, and matches in text that isn't on screen).

## The screen

```text
 View [Live ▾]   Search [ timeout        ] (Filter|Find) ◀ ▶ 18   [❚❚ Pause]
┌──────────────────────────────────────────────────────────────────────────┐
│ time          severity  module  message                                  │
│ 14:52:07.113  INFO      api     GET /items 200                           │
│ 14:52:07.342  WARN      worker  retry 2 of 5: timeout                    │
│ 14:52:07.518  ERROR     worker  gave up: timeout                         │
├──────────────────────────────────────────────────────────────────────────┤
│ ● LIVE   42 lines/s   50,000 lines held                                  │
└──────────────────────────────────────────────────────────────────────────┘

 paused:
│ ❚❚ PAUSED   ▼ 312 new lines                                   [▶ Resume] │
```

### Entering and leaving

- A **▶ Live** button sits beside Refresh in Samples, Table, Graph and
  Heatmap. "Live" is also in the view list.
- App, mode, environment, branch, source, filters, search text and columns
  carry over. From, To, LIMIT, ORDER and grouping are hidden and have no
  effect in Live. The page state and URL still carry them, for the views
  that use them.
- It enters through `openView`, so Back returns to the previous view and
  query.
- It opens following, with the newest lines already there.
- Call: the lines and the place are kept in memory while the page is open,
  so opening a trace from a line and coming Back returns to the same place,
  paused.
- Call: the button is hidden when serve shows a finished import
  (`session.temp`), where nothing can arrive.

### Following and paused

There are two states, and the bar at the bottom always names the current one.

- **Pauses:** the Pause button, scrolling up, selecting text, opening a line,
  or Space outside a text box.
- **Resumes:** the Resume button, scrolling back to the bottom, End, or
  Space.
- Paused, nothing on screen moves. The page fetches no new lines, only
  their count, which stops at "50,000+". Older lines still loading after
  opening keep loading, above the place being read.
- No held line is dropped while paused, with one exception: adding a column
  that passes the memory limit. Then lines go from the end farther from the
  place being read, never those on screen, and the bar shows the new number.
- Resuming fetches what arrived. If more than 50,000 lines did, the page
  starts again from the newest 50,000 and marks the gap with a row:
  "… lines skipped; open them in Samples".
- Recording never depends on the page. Paused or closed, serve stores every
  line as before.

### Lines

- Order is arrival order (`_id`), so a late record appears at the bottom and
  never slips in above. Its timestamp can be earlier than its neighbour's.
- A span appears when it ends. Its `timestamp` column still shows its start.
- **Every row has the same fixed height** (user: variable heights are the
  enemy of fast layout). One record is one line: line breaks in a cell show
  as a mark, long text is clipped, nothing wraps. A row's position is its
  index times the height, so no row is ever measured. The gap and notice
  rows have the same height.
- Column widths are fixed too, not computed from the rows, so new lines
  never cause the columns to be laid out again. They can be resized.
- Opening a row shows the full record, fetched from serve, in a separate
  pane below the list, with the content Samples' detail has. Samples opens
  it inside the list; Live must not, as that makes one row taller.
- Each cell keeps at most 2 KB (user agreed for messages; call: the same for
  every column). A cut cell shows a mark, and opening the line shows all of
  it. Search doesn't see past the cut.

### Columns

- The Columns tab works as in Samples. An opened line's fields also offer
  "add as column".
- A new column applies to new lines at once. The page then fetches it for
  the lines already held, without moving the place or changing the state.
- While that runs, the match count reads "searching, loading <column>…".
- Removing a column removes it from Search.
- Call: Adaptive is off in Live. Adaptive columns are chosen from the
  results, so they would come and go while reading.
- Call: Live has its own column list, apart from the other views'. It starts
  as the columns on show when Live is entered, pinned and adaptive alike,
  else the source's default built-in favorite's. Editing it doesn't change
  Samples' columns or turn its Adaptive off. A Live URL, favorite and
  remembered query hold this list in full, so a reload or a shared link
  shows the same columns.

### Search

- It covers the held lines and only their visible columns (user), ignoring
  case. It runs in the page as you type. The placeholder reads "search
  visible columns".
- Call: it matches the text as displayed (local time, "1.2 s"), since that
  is what the reader sees. The page holds that text.
- **Filter** (the default, as in the other views) shows only matching lines.
  **Find** keeps every line, highlights matches, and steps through them with
  ◀ ▶ (Enter, Shift+Enter). Switching doesn't refetch.
- In both, new lines are tested as they arrive and the match count updates.
- Stepping to a match pauses.
- The bar says how much was searched: "18 matches in 50,000 lines".
- The browser's own find sees only the rows drawn, which is why Find exists.

### Filters

Sidebar filters, the branch row and the header's focus run in serve, as in
the other views, and can use any field. They wait for Apply (the header's
picks apply at once, as now). Applying reloads the held lines and follows.

## Memory and drawing

- The page holds up to 50,000 lines, visible columns only. Following, the
  oldest are dropped as new ones arrive.
- Call: a total limit of about 100 MB of cell text. With many or wide
  columns Live holds fewer lines, and the bar shows the real number.
- Only the rows near the visible part exist in the DOM.
- The page redraws at most about four times a second, however fast lines
  arrive.

## Getting lines from serve

Call, for the shape; details are the builder's.

- serve keeps no state per page. The page asks for lines after a cursor, the
  highest `_id` it has examined. The same request with an older bound loads
  earlier lines, and with a list of ids loads one column for held lines.
- `/api/events`, which the page already holds open while visible, gains an
  event saying the stored data changed, at most about four a second. It
  carries no records; the page then asks for lines. A second stream per tab
  would use up Chrome's six connections per host.
- The request carries the source, filters, columns and `focusJSON()`, and
  goes through `Engine.Relation`, so mode, app, environment and branch narrow
  it as they do other queries. The search text is not sent.
- One answer is bounded (about 5,000 lines) and says whether more follow, so
  a burst arrives in several.
- The answer returns the cursor it examined up to, not the last match's id.
  Otherwise a filter that rarely matches would rescan the same lines.
- Opening loads the newest lines first (target: under 500 ms), then older
  ones in the background up to 50,000. A filter that matches little may
  search far back; the bar shows that it is still loading, and leaving the
  view stops it.
- Imported records take ids from the same sequence and are published later,
  so they may or may not appear while following. That is acceptable: Samples
  is where an import is read.

## When things go wrong

- **serve restarts** (routine under air): the bar reads "reconnecting", then
  the page continues from its cursor. The event stream now closes once the
  RELOAD link shows; in Live it must stay open.
- **Ids go back after a restart.** Ids continue from the highest one stored,
  so records that only ever reached memory (a failed file write, the memory
  fallback) leave the page's cursor above every new id. Live must detect
  this. Call: it then reloads the held lines from serve and shows a row
  saying that serve restarted and some earlier lines were not kept.
- **Tab hidden:** the stream closes, as now. On return the page catches up
  from its cursor, with the same skipped-lines row if it is too far behind.
- **A refused filter** marks its row, as now, and Live keeps the lines it had.
- **Records skipped by a full writer queue** were never stored, so Live can't
  show them. Today only serve's own log says so. Call: serve gives the page
  the number skipped, and Live adds a row: "serve skipped 1,200 records".

## URLs, favorites and `loghorn query`

- `view=live` in the page URL, for logs and spans. The paused state and the
  place aren't in it. `pageurl.js`, `internal/pageurl` and their shared cases
  change together.
- Call: a favorite can be saved from Live and opens in Live. Used from SQL,
  its search text matches the raw record, as every favorite's does, so it
  can select more there than Live shows.
- Call: `loghorn query <live url>` doesn't follow. It prints what Samples
  would for the same filters and columns: the newest records of any time, up
  to the URL's LIMIT, with the search text matched against the raw record.
  A line on stderr says so.

## Checks

- Unit tests of the page's pure logic: the line buffer (drop, limits, gap),
  the follow and pause rules, search.
- Server tests: the cursor misses and repeats nothing across batches, across
  midnight (ids restart per day but keep rising) and across a restart; focus
  and mode narrow it; the paused count.
- Time-pushdown and plan checks as the other page queries have, where a
  time bound applies.
- **Performance in Chrome, before this is done** (user). With 50,000 held
  lines, some with 2 KB cells and embedded line breaks, and 1,000 new lines
  a second, record a performance trace while following, while scrolling fast
  through the whole list, while typing a search, and while adding a column.
  Call, for the targets: script, style and layout together stay under 16 ms
  a frame while following and scrolling, no task runs over 50 ms, and a
  search over 50,000 lines shows its result within 100 ms. Report the
  measured numbers, including misses. Memory is measured against the 12 MB
  estimate and the 100 MB limit.

## Left to the builder

The row list's implementation, how cell text is stored, the request and
event names, exact wording, and whether logs land before spans.
