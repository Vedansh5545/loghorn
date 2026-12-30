# Logs read downward in Samples: design

Date: 2026-12-28. Status: approved by the user 2026-12-28.

"User" marks what the user decided. "Call" marks a choice made in writing
this up, open to correction.

## Intent

Samples shows logs newest first. People read a log as a text file, top to
bottom, so newest first is confusing (user). Sorting ascending is no answer:
the newest lines are then below the fold, and with more matches than LIMIT
they aren't fetched at all.

## Goals

- Logs in Samples read oldest to newest and open at the newest line (user).
- Older lines load above, without moving the line being read.
- Samples and Live read the same way for logs, yet can't be mistaken for each
  other.

## Non-goals

- Spans: they stay newest first (user). Live shows spans newest at the bottom,
  so switching between the two views still turns spans over.
- Any change to Live, or following new lines in Samples.
- `loghorn query <url>`, `-to-sql` and favorites' SQL keep their order, newest
  first.

## Anti-goals

- The text moving under someone who is reading it.
- A saved URL or favorite with an explicit sort changing its meaning.

## Approaches

1. **Fetch the newest, show them reading down, open at the bottom** (picked by
   the user). Natural to read and the same as Live. Cost: the page must keep
   its place when lines are added above.
2. **Newest first, with clearer markers.** Cheap, but sequences still read
   backwards.
3. **Newest first, with a line's neighbours in reading order.** Helps with one
   error, not with reading a log. A record's context section does it already.

## The screen

```text
 ▲ 3,501 earlier lines not shown · Load 2,500 older · Go to the start of the range
 timestamp     severity  message
 11:42:07.113  INFO      request started
 11:42:07.342  WARN      retrying connection
 11:42:08.007  ERROR     connection refused
 11:42:08.019  INFO      request finished
 ── newest as of 11:44:10 · Refresh · ▶ Live ──
```

### Order

- One default changes: Samples of logs with no sort chosen. The rows are the
  same as today's, the newest LIMIT matches; the page shows them reversed. The
  order is timestamp, then `seq` for equal times.
- With timestamp chosen, ORDER offers three choices (call, for the wording):
  - "latest, reading down": the default for logs.
  - "newest first": today's order.
  - "oldest first": the oldest LIMIT matches, from the start.
- The URL format doesn't change. The first choice is the unset sort, which `q`
  already leaves out; the other two are the explicit `timestamp` sorts it can
  hold now. So a URL or favorite with no sort gets the new order for logs, and
  one with an explicit sort keeps its own.
- The timestamp header lights ▲ in the default order. Its title names the
  order, because a click on ▲ in another order means "oldest first".
- Any other sort field, and "newest first" and "oldest first", work as now:
  they open at the top, with Load next and First below.
- With a fixed From and To, the default opens at the end of the range, and when
  the range holds more than LIMIT it shows the last ones, not the first (user:
  this must not be a surprise; see "The cut at the top").

### LIMIT

- With no LIMIT chosen, Samples of logs shows 2,500 rows (user). Load older
  adds as many at a time. The most that can be typed stays 10,000.
- Spans, Table, Graph and the Heatmap's list keep 100: LIMIT is also how many
  groups Table and Graph show.
- Call: the page sends its default with the query. `loghorn query <url>` still
  prints 100 rows for a link that sets no LIMIT, so a terminal or an LLM isn't
  handed 2,500. It says how many matched.
- `-to-sql` of such a link writes `LIMIT 2500`, since its help promises the rows
  that the page shows (user). It stays newest first: `-sql` cuts its output by
  size and by rows, and the cut must drop the oldest rows, not the newest. A
  comment in the SQL says that the page shows the rows oldest first.
- First, as a commit of its own: `applyWidths` (`app.js`) must stop costing the
  square of the row count. It adds the `fixed` class to the table with every
  row in place, and Chrome then spends 0.9 s on styles for 1,500 rows and 40 s
  for 10,000. With the rows out of the table during that switch, the whole
  query took 0.3 s for 1,500 rows, 0.9 s for 5,000 and 1.8 s for 10,000,
  against 1.1 s, 11 s and 42 s (headless Chrome, 2026-12-28, 8 columns, lines
  of about 800 bytes). Taking the rows out must not lose the scroll position,
  an open detail or a text selection; if it does, find another way.

### Place

- A new query opens at the bottom.
- Call: Refresh, or a column change, opens at the bottom if the bottom was on
  show. Otherwise it keeps the first visible line in place, if the new result
  still holds it, and opens at the bottom if not.
- Opening a line's detail keeps the clicked line in place.
- Rows differ in height, so Live's arithmetic doesn't apply. The page notes
  where the first visible row is, adds the rows, and scrolls by how far that
  row moved. It must not rely on the browser's own scroll anchoring, which
  does nothing at the very top, where the Load button is.
- In a narrow window the whole page scrolls, not `#results`. Both must work.

### The cut at the top

Text that reads downward looks as if it begins at the start of the range. So
while older matches are left out, the row above the first line says so (user):
"3,501 earlier lines not shown", then "Load 2,500 older", then "Go to the start
of the range", which chooses "oldest first" and runs at once. With From at "all"
the last one reads "Go to the oldest line".

### Load older

- It adds rows above; today's Load next replaces them. The columns stay those
  on show.
- It continues from the oldest row shown, not from an offset: a record that
  arrived since would shift every offset and repeat a row. Call: the request
  carries that row's `seq`, and serve reads the row's exact time itself, so no
  time is rounded on the way. The match count still covers the whole query.
- Call: the page stops at 10,000 rows (LIMIT's own maximum), as every row is
  in the DOM, and then says to narrow the time range. "Go to the start
  of the range" stays.
- The button is hidden once the first match is shown.

### End line

- "newest as of <time>", with Refresh and ▶ Live, so a still list isn't taken
  for a quiet app. ▶ Live is left out where Live is (`session.temp`).
- With a To other than now it reads "end of the range".

### Copy

Copying the table gives the rows as shown: every loaded row, in reading order.
An export format fetched from serve (`fetchExport`) must match that too.

## Checks

- Page logic, in `internal/web/jstest/`: the default sort per source and view,
  the three choices, and which way rows are added.
- Page URLs: a shared case showing that an explicit `timestamp` descending sort
  on logs is kept.
- Server: loading older repeats and misses nothing across equal times, untimed
  records, and records arriving between two loads; it still reads only the
  archives it needs (`TestPageQueriesPushTimeDown`).
- Speed, in headless Chrome: 2,500 rows of 8 columns show within 500 ms of
  Apply, and four times the rows take no more than about five times as long.
- Browser, wide and narrow: opens at the bottom; Load older doesn't move the
  text, with wrapped rows and an open detail; Refresh keeps the place.

## Left to the builder

Exact wording, the request field's name, and how the page keeps its place.
