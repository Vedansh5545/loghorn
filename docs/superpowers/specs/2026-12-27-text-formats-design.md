# Text formats: glog/klog, logfmt and Java lines become fields — design

Date: 2026-12-27. Status: approach and design approved by the user 2026-12-27.
Issue: #63.

## Intent

A plain-text line is stored with only a message. The severity, time, thread
and file:line in it can be searched as text, but not filtered or sorted on.
Programs that log in a common text format should get those fields without
configuration.

## Goals

- These lines get time, severity and message, plus the fields they carry:
  - glog/klog: `I1227 15:59:01.123456 1234 server.go:42] msg`, the form with
    a year (`I20261227 …`), and klog's `"msg" key="value"` pairs;
  - logfmt, including Go `slog`'s TextHandler;
  - Java defaults: Spring Boot, unconfigured Logback, Log4j 2.
- A record rebuilt from its `_raw` equals the record first stored.
- An ordinary line costs a few byte comparisons, not a series of regexes.

## Non-goals

- Other formats (Python `logging`, access logs, databases), a generic
  "timestamp + level" fallback, and user-defined patterns.
- Backfill. A row stored earlier can show the new fields when it is opened,
  but filters read what was stored, so they don't match it.
- Text inside a JSON record. A stored GitHub import wraps each job-log line
  in JSON, so its messages are not parsed.

## Anti-goals

- A prose line taken for a log format. When in doubt it stays plain text.
- A line rewritten at capture. `_raw` keeps the original.

## Approaches

1. **Each line alone, dispatched on its first bytes** (chosen). A rebuild has
   only the line, and one stream may mix the formats of several programs.
2. **Detect the format per stream.** Fewer checks, but a rebuild can't repeat
   the result. Remembering the last format as a hint would be safe, since no
   line matches two formats; not built unless the benchmark calls for it.
3. **Rewrite lines as JSON at capture.** Simple downstream, but loses the
   original line.

## Design

### Dispatch

`internal/textformat` holds hand-written scanners, in the style of
`adapter.StripActionsPrefix`. No regexp runs on any line.

| Line starts with | Candidate |
|---|---|
| `I`, `W`, `E` or `F`, then 4 or 8 digits and a space | glog/klog |
| `HH:MM:SS`, or a date, `T` or space, and `HH:MM:SS` | Java |
| a bare key followed directly by `=` | logfmt |
| anything else | none: plain text, as today |

Only the first line of a joined record is matched; the lines after it are
appended to the message (a stack trace is not: D-074). logfmt needs the whole first line to be pairs, at
least two of them, one a level, message or time key. JSON and YAML records are
detected first, as today. A GitHub Actions prefix is removed before matching.

### Fields

| Field | From |
|---|---|
| `timestamp`, `severity`, `message` | all, where present |
| `thread.id` (number) | glog's thread column |
| `thread.name`, `logger` | Java |
| `pid` (number) | Spring Boot. Not `process.pid`: that column starts pid sessions, which would split a run's instance in two |
| `code.file.path`, `code.line.number` | glog |
| the pair's own key | klog and logfmt pairs |

An unquoted pair value that is a plain JSON integer or decimal of at most 15
digits is a number, `true` and `false` are booleans, and anything else is text.
The first of a repeated key wins. A key that is already a field of the record,
or starts with `loghorn.`, `otel.` or `gh.`, is stored under `logfmt.<key>`, so
a printed line can't name a run or an artifact.

The entry's own `Message` stays the whole line, so `IsImportant` and `-filter`
still see `panic` in a pair's value. Only the record's `message` is shortened.

### Severity

`entry.ParseSeverity` is unchanged. The formats map their names,
case-insensitively: TRACE and DEBUG to DEBUG, INFO, NOTICE, WARN and WARNING to
WARNING, ERR and ERROR to ERROR, FATAL, CRITICAL, PANIC and DPANIC to CRITICAL.
glog's I, W, E, F are INFO, WARNING, ERROR, CRITICAL. slog's offsets
(`INFO+2`, `ERROR-1`) take the name before the sign. An unknown logfmt level
sets no severity and keeps its pair.

### Time

A line with a date and a zone has its own time. Any other is partial and is
resolved in local time against a reference:

- **No year** (glog): the user's rule: the date is within the past 12 months. In
  January, a November line is last year's.
- **No date** (Logback, Log4j 2): the same idea within the past day.
- Without a date, the latest matching time is no more than one minute after the
  reference; the minute allows for clocks that differ. Without a year, it is no
  more than 14 hours after it, the largest difference from UTC: a line names no
  zone, and containers print UTC, so on a machine west of UTC a live line is
  ahead of its arrival. With a minute it would be dated a year ago.
- **Date but no zone:** local time, with no reference needed.

| Input | Reference |
|---|---|
| live | arrival time |
| imported file, `-temp` file, preloaded or adopted file | the file's modification time |
| a line with a GitHub Actions prefix | the prefix's time, taken as it is |
| rebuild | the stored `_time`, taken as it is |

With no reference, a line that needs one has no time of its own and inherits
one, as plain text does today. Taking the stored time as it is keeps a rebuild
right after a change of time zone.

Known limits:

- A time-only file that covers several days puts every line within a day of the
  file's modification time.
- A line printed in another zone, and not saying so, is off by the difference
  between the zones; one with only a time of day may be off by up to a day.
- A line without a year that is within 14 hours of a full year old is dated this
  year.

`run -notify` skips errors whose own time is old. It doesn't apply that to a text
line, whose printed time may be in whole seconds or in another zone.

### Traces

The joiner already keeps a Java, Python or Go trace with the line before it.
One rule is added: after a glog `F` line, `goroutine N [` starts a Go trace that
takes that line as its first.

Since D-074 the joiner also keeps glog's C++ stacks, and a trace's lines go to
`exception.stacktrace` rather than the message.

### Cost

A benchmark compares ordinary lines with and without the check. Rejecting an
ordinary line must not allocate.

## lnav

lnav's `glog_log.json` and `java_log.json` are the reference for what each
format accepts. lnav is BSD-2-Clause: the package comment names it, and its
license goes into `licenses/` and `THIRD_PARTY_NOTICES`. This needs
`scripts/third-party-notices.sh` on `main`, so the code starts after that lands.
