# A raw column and filter for unstructured logs

- **Date:** 2026-12-29
- **Status:** Draft, for review
- **Builds on:** the `filter-values` branch (several values in a filter row).
  Start once it is on `main`.

## Why

loghorn splits a plain-text line (glog, logfmt, Java) into fields, and
Samples and Live show only those fields. To see the line as the program wrote
it, you open its row. And there is no way in Live to find text in the raw line
beyond the lines the page holds: its Search covers the visible columns of at
most 50,000 lines.

## What you get

A log field named `log.record.original`, labelled **raw**. The name is
OpenTelemetry's for the original line.

```
severity  message         raw
ERROR     dial timed out  E1229 10:02:11.123456 4121 conn.go:88] dial timed out
```

- **Column:** you can add it in Samples and in Live, like any field. It is
  never added for you.
- **Filter:** `raw contains conn.go:88` runs in serve over every stored log in
  the app, environment and (in Samples) the range. It works in both views.
- **Existing logs** have it at once: nothing is imported again or migrated.

## Goals

- See and filter the original line of an unstructured log in both views.
- The column, the filter and the SQL that `-to-sql` writes agree on every row.
- A raw filter costs about what Samples' Search costs for the same text, since
  both read every matching record's line.

## Non-goals

- The original of a JSON or OTLP log. Raw is empty there.
- Spans. The field is not offered for them.
- Grouping, sorting or metrics on raw: nearly every value is unique.
- Changing what Search matches, in either view.
- An index for text search.

**It fails if** raw appears in a table nobody added it to, or if queries that
don't use raw get slower.

## Approaches

- **A. Read it from the stored line (`_raw`) when asked for, and make it a
  filter. Chosen.** It works on logs already stored and takes no space. It
  needs a special case wherever fields are read, and it depends on keeping
  `_raw`.
- **A without the filter.** Less work, but Live still couldn't find raw text
  in a large log, which is half the reason for this.
- **B. Store it as an ordinary field when the line is recorded.** Filters,
  views and SQL would need little special handling, and it would survive
  removing `_raw`. But each text line is stored once more, and existing logs
  need a migration.

## Behaviour

### Which logs have a value

In this order:

1. A log with its own `log.record.original` field shows that value.
2. A log whose stored line is a JSON object has none. This covers OTLP logs,
   which loghorn stores as JSON.
3. Any other log shows its stored line. A YAML document counts as text here.

`empty` and `not-empty` follow the same rule, so `raw not-empty` selects the
unstructured logs.

### How exact it is

The value is what loghorn stored: outer whitespace, a GitHub Actions time
prefix and, under `loghorn run`, colour codes are already gone. A joined stack
trace is one value with several lines. Bytes that aren't UTF-8 show escaped,
as Search reads them.

### Samples

- The cell shows the line as a message cell does. The row's detail is
  unchanged.
- The header offers no sort.
- The Search box's hint says what it does: "search the full text of every log
  in range; Enter to run" ("span" for spans).

### Live

- A stack trace shows on one line, since rows have a fixed height; opening the
  line shows it whole. The cell is cut at 2,048 characters, like any other.
- The filter reads the whole stored line, not the cut cell.
- Live's Search covers raw once the column is showing, because it searches the
  visible columns. Its hint stays as it is.

### Filters

Raw takes the operators of a text field, with several values where those
operators do. It can be saved in a favorite and kept in a page URL as any
filter can.

### Where it is refused

A query that groups by raw, sorts by it or uses it in a metric gets a 400 that
says raw can only be a column or a filter. The page doesn't offer it there.

## How it fits the code

- `duckstore.relation` gives the field its value from `_text`, by the rule
  above. A query that doesn't name the field gets the same SQL as today.
- Samples builds its cells in Go from the rebuilt record, while the filter and
  Live read SQL. A parity test holds the two equal, over: plain, glog, logfmt
  and Java lines, a stack trace, JSON, OTLP, YAML, a line that starts with `{`
  but isn't JSON, invalid UTF-8, and a log with its own `log.record.original`.
- The page's field pickers list it for logs. It has no tally, so it must stay
  out of the automatic columns and the per-field percentages.
- `ToSQL` and `WhereSQL` write the same rule over the model's `raw` column,
  which already holds this text for every record. That column doesn't change.
  The expression depends on the row alone, so `FindTopN` still splits it.
- The comment in `internal/duckstore/export.go` that expects `_raw` to be
  removed gets a line saying this field depends on it. `docs/DECISIONS.md`
  gets an entry.

## Checks

- Tests for the parity list above, the refusals, `-to-sql` against the page's
  answer, and raw never being picked automatically.
- On a store of at least a million plain-text logs, time a raw `contains`
  filter and Search for the same text, in Samples, and the filter in Live. The
  project's target is 500 ms. If the filter is clearly slower than Search, or
  misses the target where Search meets it, stop and report before going on.
- In a browser: add the column in both views, filter for text that is only in
  the raw line and older than what Live holds, and open a stack trace.

## Left to the builder

The SQL that tells JSON from text, provided it is evaluated only when raw is
asked for; where the field joins the schema; the exact wording of the refusal.
