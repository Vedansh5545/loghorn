# Text Formats Implementation Plan

> **For agentic workers:** execute with the `orchestrating-plans` skill. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** glog/klog, logfmt and default Java log lines are stored with time, severity, message and their other fields.

**Architecture:** a new package `internal/textformat` matches one line with hand-written scanners, dispatched on its first bytes. `internal/adapter` calls it before the raw-text fallback with a time reference; `record.plainText` stores its fields; a rebuild passes the stored `_time` as the reference.

**Tech Stack:** Go, standard library only in `internal/textformat` (plus `internal/entry`).

**Spec:** `docs/superpowers/specs/2026-12-27-text-formats-design.md`

**Before Task 1:** `scripts/third-party-notices.sh` must be on `main`. If it isn't, stop. Then rebase this branch on `main`.

## Global Constraints

- No regexp in `internal/textformat`; rejecting an ordinary line does not allocate.
- A record rebuilt from `_raw` and `_time` equals the record first stored.
- `entry.ParseSeverity` and `entry.Entry.Message` (the whole line) keep their behaviour.
- `_raw` keeps the original line.
- loghorn is public: sample lines use invented names (`com.example.App`, `server.go`).
- Tests set `LOGHORN_SOCKET` and `LOGHORN_DATA_DIR` and never reach a real serve; set the location explicitly (`time.LoadLocation`), never rely on the machine's zone.
- Work per line stays linear in its length.

## Review Focus

- Prose that resembles a format (`error=5 while reading`, `Info: x`, `12:30:00 lunch`): stays plain text (Tasks 1–3).
- A leap day with no year (`I0229`) when the reference year has none: the latest year that has it (Task 1).
- A wall time that a DST change skips or repeats: some valid time, and a rebuild equal to the stored record (Tasks 1, 4).
- A pair that names a loghorn field (`loghorn.run.id=x`, `message=…` twice): never replaces it (Tasks 3, 4).
- A line that isn't UTF-8 or ends in CRLF: still stored, with valid UTF-8 in every field (Task 4).

---

### Task 1: The package, time resolution and glog/klog

**Files:** Create `internal/textformat/{textformat,clock,glog,pairs}.go` and tests beside them.

**Interfaces — Produces:**

```go
package textformat

type Reference struct {
	Time  time.Time // zero: none
	Exact bool      // Time is the record's own time: a partial Clock takes it as it is
}
type Clock struct {
	Year, Month, Day     int // 0 = the line doesn't say
	Hour, Min, Sec, Nsec int
	Zone                 *time.Location // nil = the line doesn't say
	Set                  bool           // false: the line has no time
}
func (c Clock) Resolve(ref Reference, loc *time.Location) time.Time // zero when it can't be known
type Record struct {
	Severity entry.Severity
	Message  string
	Fields   map[string]any // all but timestamp, severity and message
	Clock    Clock
}
func Parse(line []byte) (Record, bool) // line has no Actions prefix; may hold "\n"
```

`pairs.go` (used by klog here and logfmt in Task 3):
`func scanPairs(s []byte, add func(key string, value any)) bool`: the whole of `s` is space-separated `key=value`; false otherwise. A key is `[A-Za-z_][A-Za-z0-9_.\-/]*`; a quoted value is a Go string (`strconv.Unquote`); an unquoted value is typed as the spec says.

- [ ] Write `TestResolve`, a table in `America/Los_Angeles` with one-minute slack:

| Clock | Reference | Want |
|---|---|---|
| 11-20 08:00 | 2027-01-05 09:00 | 2026-11-20 08:00 |
| 12-31 23:59:59 | 2027-01-01 00:00:01 | 2026-12-31 23:59:59 |
| 01-01 00:00:30 | 2026-12-31 23:59:50 | 2027-01-01 00:00:30 |
| 02-29 10:00 | 2027-03-01 12:00 | 2024-02-29 10:00 |
| 23:59:59 | 2026-12-27 00:00:01 | 2026-12-26 23:59:59 |
| 08:00 | 2026-12-27 22:00 | 2026-12-27 08:00 |
| 08:00 | none | zero |
| 2026-12-27 08:00, no zone | none | 2026-12-27 08:00 local |
| 08:00 | Exact 2026-03-03 03:03 | 2026-03-03 03:03 |
| full, zone -08:00 | Exact, another time | its own time |

- [ ] Write `TestGlog`: `I1227 15:59:01.123456 1234 server.go:42] msg` gives INFO, `msg`, `thread.id` 1234, `code.file.path` `server.go`, `code.line.number` 42 (both `json.Number`), Clock 12-27 15:59:01.123456; also the `I20261227` form, W/E/F, padded thread column, `"Pod ready" pod="a/b" n=3` (message `Pod ready`, fields `pod`, `n`), a second line appended to the message. Rejected: `I1327 …` (month 13), `I1227 text`, `Info: x`, `E1227`, a missing `]`.
- [ ] Run `go test ./internal/textformat/`; expect a build failure, then implement, then PASS.
- [ ] Commit: `textformat: read glog and klog lines`.

### Task 2: Java layouts

**Files:** Create `internal/textformat/java.go`, `java_test.go`; modify `textformat.go` (dispatch).

**Interfaces — Consumes:** `Record`, `Clock`, `Parse` from Task 1.

- [ ] Write `TestJava` with:
  - `2026-12-27T15:59:01.123-08:00  INFO 1234 --- [main] c.e.App : msg` → INFO, `pid` 1234, `thread.name` `main`, `logger` `c.e.App`, `msg`, zone set. Also Spring Boot 3's extra application-name bracket (`--- [shop] [main] c.e.App`: thread is the last bracket), the padded thread and logger columns, and Boot 2's `2026-12-27 15:59:01.123` with no zone.
  - `15:59:01.123 [main] INFO  com.example.App -- msg` and the older ` - ` separator, which is also Log4j 2's (`15:59:01.123 [main] ERROR com.example.App - msg`).
  - A comma before the milliseconds; a thread name holding spaces and `]` (`[pool-1 [a]]`: the bracket closes at the last `] ` before a level).
  - An empty message; a stack trace after the first line, kept in the message.
  - Rejected: `12:30:00 lunch`, `15:59:01.123 [main] hello`, `15:59:01.123 [main] INFO x` (no separator), `2026-12-27T15:59:01Z INFO started`, hour 25.
- [ ] Run `go test ./internal/textformat/`; expect FAIL, implement, PASS.
- [ ] Commit: `textformat: read Spring Boot, Logback and Log4j 2 lines`.

### Task 3: logfmt

**Files:** Create `internal/textformat/logfmt.go`, `logfmt_test.go`; modify `textformat.go`.

**Interfaces — Consumes:** `scanPairs`. Keys read for the level: `level`, `lvl`, `severity`; message: `msg`, `message`; time: `time`, `ts`, `timestamp`, `t` (case-sensitive, first present wins). Reserved-prefix renaming to `logfmt.<key>` happens in one helper, `addField(fields map[string]any, key string, v any)`, which klog's pairs use too. It also renames a pair named `timestamp`, `severity` or `message` that was not taken as such.

- [ ] Write `TestLogfmt` with:
  - `time=2026-12-27T15:59:01.123-08:00 level=INFO msg="listening on" port=8080 ok=true` → INFO, `listening on`, `port` `json.Number("8080")`, `ok` true.
  - `level=WARN+2` → WARNING; `level=weird msg=x` → no severity and field `level`; `ts=1735000000` → no Clock and field `ts`; no message key → the message is the whole line.
  - `level=info msg=x id=0012 big=12345678901234567890` → both text.
  - `level=info msg=x loghorn.run.id=r a=1 a=2` → `logfmt.loghorn.run.id`, `a` 1.
  - Rejected: `level=info`, `a=1 b=2`, `error=5 while reading`, `level=info msg=x trailing`, `msg="unclosed level=info`.
- [ ] Run `go test ./internal/textformat/`; expect FAIL, implement, PASS.
- [ ] Commit: `textformat: read logfmt lines`.

### Task 4: Store the fields, and rebuild them

`Review: full`

**Files:** Modify `internal/entry/entry.go`, `internal/adapter/adapter.go`, `internal/record/record.go` (`plainText`), `internal/recorder/recorder.go`, `internal/duckstore/{writer,read}.go` (`rebuild`, `Rebuild`). Tests beside each.

**Interfaces — Produces:**

- `entry.Entry` gains `Text map[string]any`: the fields of a recognized text line, `message` included; nil otherwise. `Format` stays `FormatRawText` and `JSON` nil, so run ids and attributes are still added.
- `func (p *Parser) ParseLineAt(line []byte, ref textformat.Reference) entry.Entry`. `ParseLine(line)` is `ParseLineAt(line, textformat.Reference{})`. A GitHub Actions prefix replaces `ref` with `{prefix time, true}`. The location is `time.Local`, read through an unexported `Parser` field that tests set.
- `recorder.Options` gains `Ref time.Time`: the reference for every line; zero means the arrival time when `Live`, else none.
- `(*Engine).rebuild(source string, raw []byte, ref textformat.Reference)`; `Rebuild` passes `{t, true}`, or no reference when `inherited` or `t` is zero.

- [ ] Write `TestParseLineAtTextFormats` (adapter): each format's severity and time; `Message` is the whole line; a prefixed glog line takes the prefix's time; JSON and `--` YAML records unchanged; a malformed JSON line is still raw text.
- [ ] Write `TestPlainTextFields` (record): the fields are merged, `message` is the short one, invalid UTF-8 becomes U+FFFD in every text field, CRLF is trimmed.
- [ ] Write `TestRebuildTextFormats` (duckstore): store one line per format, live, in `America/Los_Angeles`, including 01:30 on the day DST ends; read it back with the parser's location set to UTC; `Fields` and `Time` equal the first record's. Add an odd line per format to `TestOddLinesAreStored`.
- [ ] Write `BenchmarkParseLineOrdinary` (adapter) over `Compiling foo v1.2`, `error: something failed` and `12:30:00 lunch`, and `TestParseRejectAllocs` (textformat): `testing.AllocsPerRun` is 0 for the same lines.
- [ ] Run the four packages' tests; expect FAIL, implement, PASS. Record the benchmark before and after in the task report.
- [ ] Commit: `Store glog, logfmt and Java lines with their fields`.

### Task 5: A file's modification time as the reference

**Files:** Modify `internal/sock/sock.go`, `internal/serve/{import,adopt}.go`, `internal/incoming/incoming.go`, `internal/store/{store,upgrade_text}.go`, `cmd_import_store.go`, `cmd_import_temp.go`. Tests beside each.

**Interfaces — Consumes:** `recorder.Options.Ref`, `ParseLineAt`. **Produces:**

- `sock.ImportHeader` gains `RefTime time.Time` with tag `json:"ref_time,omitzero"`; `handleImport` passes it as `Ref`. An older client sends none: arrival time.
- `storeLog` sets it from `os.Stat` for kind `file` only; stdin sends none. `cmd_import_temp.go` sets `Ref` the same way.
- `incoming.Adopt(p Pending, line func(rec []byte, mod time.Time), span func([]byte)) error`, `mod` being the modification time of the file the line came from. `adopt` needs the reference per line, so `recorder` gains `LineAt(rec []byte, ref time.Time) entry.Entry`.
- `Preload` and `upgradeText` pass the file's modification time to `ParseLineAt`.

- [ ] Write `TestImportRefTime` (serve): a glog `I1120` line with `RefTime` 2026-01-05 is stored as 2025-11-20; with none and serve's clock at 2027-01-05, as 2026-11-20.
- [ ] Write `TestImportFileModTime` (root package, with `newServeEnv`): a file of Logback lines whose mtime is set with `os.Chtimes` to a past day is stored on that day.
- [ ] Write `TestAdoptModTime` (incoming): each line comes with its file's mtime.
- [ ] Run `go test . ./internal/serve ./internal/incoming ./internal/store`; expect FAIL, implement, PASS.
- [ ] Commit: `import: date time-only lines from the file's modification time`.

### Task 6: glog's fatal stacks, lnav's license and docs

**Files:** Modify `internal/ingest/join.go`, `join_test.go`, `docs/ROADMAP.md`, `docs/DECISIONS.md`, `docs/features.md`, `README.md`, `scripts/third-party-notices.sh`, `licenses/README.md`, `THIRD_PARTY_NOTICES`; create `licenses/lnav.txt`.

- [ ] Write `TestJoinGlogFatal`: an `F1227 … main.go:9] boom` line, `goroutine 1 [running]:`, frames, a blank line and a second goroutine join into one record; an `I` line before `goroutine 1 [running]:` does not start a trace, and neither does an `F` line followed by an ordinary line. Same with an Actions prefix.
- [ ] Implement in `idleLine`: `reGoroutine` matches and the newest held line is a glog `F` line, as reported by a new `textformat.GlogFatal(line []byte) bool`. Run `go test ./internal/ingest ./internal/textformat`; PASS.
- [ ] Name lnav in `internal/textformat`'s package comment, add its LICENSE (from github.com/tstack/lnav) as `licenses/lnav.txt`, add the `section` line and the README row, run `scripts/third-party-notices.sh`, and check the diff of `THIRD_PARTY_NOTICES` holds only lnav.
- [ ] ROADMAP item 1: mark these formats done, "detected per line", and list what is left. DECISIONS: one entry under the next free D number (per-line detection, the 12-month rule, `pid` not `process.pid`). `features.md` and README: name the formats in a line.
- [ ] Commit: `Keep glog's fatal stacks with their line; docs and lnav's license`.
