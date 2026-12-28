# Logs read downward in Samples: design

Date: 2026-12-28. Status: draft, waiting for the user's approval.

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
- Someone writing SQL, an LLM above all, can find out how to sort records as
  the input file had them (user).

## Non-goals

- Spans: they stay newest first (user). Live shows spans newest at the bottom,
  so switching between the two views still turns spans over.
- Any change to Live, or following new lines in Samples.
- Call: `loghorn query <url>`, `-to-sql` and favorites' SQL keep their order,
  newest first.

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
        ▲ Load 100 older                                  4,312 of 90,551 match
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
- With a fixed From and To, the default opens at the end of the range.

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

### Load older

- It adds rows above; today's Load next replaces them. The columns stay those
  on show.
- It continues from the oldest row shown, not from an offset: a record that
  arrived since would shift every offset and repeat a row. Call: the request
  carries that row's `seq`, and serve reads the row's exact time itself, so no
  time is rounded on the way. The match count still covers the whole query.
- Call: the page stops at 10,000 rows (LIMIT's own maximum), as every row is
  in the DOM, and then says to narrow the time range.
- The button is hidden once the first match is shown.

### End line

- "newest as of <time>", with Refresh and ▶ Live, so a still list isn't taken
  for a quiet app. ▶ Live is left out where Live is (`session.temp`).
- With a To other than now it reads "end of the range".

### Copy

Copying the table gives the rows as shown: every loaded row, in reading order.
An export format fetched from serve (`fetchExport`) must match that too.

## Sorting as the input file, in SQL

What was found on 2026-12-28:

- `logs` and `spans` already have `seq`: the stored `_id`, numbered as serve
  receives each record. It is a fast column. An import sends its file in
  order, so `ORDER BY seq` gives the file's order.
- Checked with a 20,000-line JSON file, `import -temp`: 1,000 lines shared each
  timestamp, some were out of time order and some had no time. By `seq`, no
  line was out of place. `ORDER BY time, seq` differs from the file only where
  the file itself isn't in time order.
- OpenTelemetry defines no `seq`. Neither its log record (OTLP) nor its
  semantic conventions (v1.43.0) have a sequence field. The nearest is
  `log.file.record_number`, which the Collector's file log receiver can add.
- loghorn sets no such attribute, and needs none: `seq` does the job.

Call: change the help, not the data. `loghorn help query sql` calls `seq`
"store order" and never says it is the file's order. It should say:

- `ORDER BY seq` is the order the records arrived in: for an imported file, the
  file's order. `ORDER BY time` alone leaves equal times in any order.
- `ORDER BY time, seq` is Samples' order.
- `seq` is not a line number: it has gaps, and one record can hold several
  lines. Two files, or an app logging during an import, can interleave, so
  filter to one import by its "loghorn.run.id".
- The newest 100, reading down:

  ```sql
  SELECT time, message FROM (
    SELECT seq, time, message FROM logs ORDER BY time DESC, seq DESC LIMIT 100)
  ORDER BY time, seq
  ```

The examples that sort by `time` alone gain `, seq`.

## Checks

- Page logic, in `internal/web/jstest/`: the default sort per source and view,
  the three choices, and which way rows are added.
- Page URLs: a shared case showing that an explicit `timestamp` descending sort
  on logs is kept.
- Server: loading older repeats and misses nothing across equal times, untimed
  records, and records arriving between two loads; it still reads only the
  archives it needs (`TestPageQueriesPushTimeDown`).
- SQL: a test that an import with equal and out-of-order times comes back in
  file order by `seq`, and that the reading-down example runs without
  `topNFailed` or, if its shape can't be split, within the memory limit.
- Browser, wide and narrow: opens at the bottom; Load older doesn't move the
  text, with wrapped rows and an open detail; Refresh keeps the place.

## Left to the builder

Exact wording, the request field's name, and how the page keeps its place.
