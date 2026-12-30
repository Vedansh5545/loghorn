# Severity as OpenTelemetry defines it: design

Date: 2026-12-29. Status: approved by the user 2026-12-29,
with a one-time migration of the current store added.

"User" marks what the user decided or agreed to. "Call" marks a choice made in
writing this up, open to correction.

## Intent

loghorn stores one field, `severity`, that OpenTelemetry doesn't have, and
rewrites the source's level to fill it: OTLP `WARN` becomes `WARNING` and its
number is dropped, a JSON log's `"severity":"WARN"` becomes `DEFAULT`, Java's
`TRACE` becomes `DEBUG`. Spans get an invented severity. Records should hold
what the source said, plus OTel's normalized number (user).

## Goals

- Logs hold `severity_text`, the level as the source wrote it, and
  `severity_number`, 1 to 24 as OTel defines it (user). The names follow
  `trace_id` and `span_id`.
- glog's letters are stored as full words (user).
- Spans have no severity. `status = 'error'` is the only test for a failed
  span; `ok` and unset both count as not failed (user).
- Every "is this an error" test on logs reads the number, never the text.

## Non-goals

- Backwards compatibility for queries: no `severity` alias, no rewriting of old
  URLs, filters or remembered page state (user).
- A migration that ships. The one existing store is converted once, by code that
  is then deleted (user).
- An exceptions table, or counting HTTP 4xx as errors. Both stay reachable
  through `events` and `http.response.status_code`.
- Reading a level from a JSON log's `level` key (pino, slog JSON). It isn't
  read today either, and is worth its own change.

## Anti-goals

- Inventing a level. A source that gives none leaves both fields absent.
- Normalizing `severity_text`: `warn`, `WARN` and `WARNING` stay different.

## Approaches

1. **Two OTel fields, spans judged by status** (picked, user). Matches the
   spec and loses nothing. Queries on `severity` must change.
2. **Keep an invented `severity_number` on spans.** One error test for logs and
   spans, but a field OTel doesn't define for spans.
3. **Keep `severity` and add the two fields beside it.** Nothing breaks, but the
   field that prompted this stays, and three fields can disagree.

## The number

| Level name (any case) | `severity_number` |
|---|---|
| TRACE | 1 |
| DEBUG | 5 |
| INFO | 9 |
| NOTICE | 10 |
| WARN, WARNING | 13 |
| ERR, ERROR | 17 |
| CRITICAL | 18 |
| ALERT | 19 |
| FATAL, PANIC, DPANIC, EMERGENCY | 21 |

- A log that has a level but no number gets the number from this table, whatever
  its source (user). A log with no level at all gets neither field.
- One table serves every source (call). A name not in it, `DEFAULT` included,
  keeps its text and has no number.
- slog's offsets add to the number, kept within 1 to 24: `INFO+2` is 11, and its
  text stays `INFO+2` (call).

## By source

| Source | `severity_text` | `severity_number` |
|---|---|---|
| OTLP | as sent; absent if empty | as sent if 1 to 24, else from the text |
| JSON, `severity` a string | as written | from the text |
| JSON or YAML, `severity` a gcloud code (`200`) | Google's name for it (`INFO`) | from the name |
| JSON with `severity_text` or `severity_number` | as written | as written if 1 to 24, else from the text |
| glog, klog | `DEBUG`, `INFO`, `WARNING`, `ERROR`, `CRITICAL`, `FATAL` for D, I, W, E, C, F | from the word |
| logfmt, Java | as written | from the text |
| GitHub job log, `##[error]` and the other markers | the marker's word (`ERROR`) | from the word |
| GitHub job log, a Go failure line loghorn detects | absent | 17 |
| Any other plain text or GitHub line | absent | absent |

- glog lines starting with `D` or `C` are recognized, which they aren't today.
- A gcloud code is an enum value, so its name is stored, as for a glog letter
  (call).
- GitHub lines with no marker lose the `INFO` loghorn gives them now (call).
- `[input] severity` still limits which encoding is read as a level. A value it
  refuses is kept as text, with no number (call).
- An OTLP attribute or body key named `severity`, `severity_text` or
  `severity_number` goes under `otel.*`, as other reserved names do.

## Storage

- `records` has `severity_text VARCHAR` and `severity_number INTEGER` in place
  of `severity`. Both are fixed columns of `logs` and `spans`, NULL on spans, so
  a query across both binds. Both are fast columns, read as stored.
- `records` also has `status VARCHAR`: a span's `status` when it is a string, NULL
  otherwise and on logs. The field stays in `attributes` too. On spans it is a
  fast column, so the test for an error doesn't parse the attributes, as
  `severity` didn't. A log's own `status` is read from its attributes.
- The schema version becomes 6. The released code has no way from an older
  version: serve refuses such a store with a message naming the data folder and
  saying to delete it and import again. It never deletes anything itself.
- The migrations from versions 1 to 5 can't reach version 6, so they and their
  tests are removed (call). The refusal of a newer store stays.

## The one-time migration

The user's store is converted from version 5 to 6, then the code that did it is
deleted before the branch lands (user).

- Every record is normalized again from its stored `_raw`, in the DuckDB file and
  in every Parquet archive, which are written anew. What `_raw` can't give is
  carried over: `_id`, `_time`, `_time_inherited`, `_source`, `_test`, the app
  key and the run id.
- Plain text and JSON logs get their original level back. OTLP logs don't: their
  stored line already holds the rewritten name, so `WARN` stays `WARNING`, with
  number 13.
- The `INFO` that loghorn gave unmarked GitHub lines is dropped (call).
- The field tallies are made again, so `severity` leaves the field list.
- Order: rehearse on a copy of the store; stop serve; keep a full copy of the
  data folder; migrate; check; delete the migration code; land. serve must not
  restart on the new code before the store is converted.
- Checks, before against after: the record count by source, mode and day; the
  same `_id`s; `_raw`, `_time` and `_test` unchanged; no span with a severity; no
  `severity` column or loghorn-made attribute left; the count of each old
  severity against the new number.
- The copy stays until the user says to delete it.

## Error tests

| Where | Logs | Spans |
|---|---|---|
| `error_rate`, in the page and in generated SQL | `severity_number >= 17` | `status = 'error'` |
| "Errors" built-in | same | same |
| "Test failures" built-in | n/a | a `fail` result, or `status = 'error'` |
| `loghorn.test_cases` with no result | same | same |
| `run`'s failures and alerts | same, beside its HTTP 5xx and text tests | n/a |

`error_rate` still divides by all rows. The spans "Errors" built-in also shows
`error.type`, OTel's short failure class. The import records' check for an
empty import reads the number.

## The page and output

- Logs show the `severity_text` column where they show `severity` now. With no
  text, the cell shows the number's short name (`INFO`, `WARN2`), as OTel
  allows. Nothing is stored for it, so filters and SQL still see no text.
- The color comes from the number: trace and debug, info, notice (10 to 12),
  warning, error (17 and up). Rows carry the number whenever the text is shown.
  A grouped value has no number, so its color comes from the name.
- The same holds in Live, a record's context and the trace view.
- The trace export has `severity_text` and `severity_number` columns in place of
  `severity`.
- Help, README, the guide and `docs/DECISIONS.md` (D-076) say the same.

## Testing

- Each row of the tables above, including `WARN` kept from OTLP and JSON, and
  an OTLP number of 18 kept.
- No span from OTLP or a GitHub trace has either field.
- `error_rate` agrees between the page's query and `-to-sql`, for both sources.
- A version 5 store is refused by the final code, and its files are unchanged.
- The migration's checks above, on the rehearsal copy and on the real store.
- In a browser: text, substituted short name and color, in Samples, Live and a
  trace.

## Left to the builder

The Go types that carry the two values, how rows bring the number along, and the
exact wording of help and of the refusal.
