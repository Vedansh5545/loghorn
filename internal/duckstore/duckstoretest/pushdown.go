package duckstoretest

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/duckstore/plantest"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// PushdownToday is the arrival day of the fixture's hot rows (2025-11-23).
const PushdownToday = 20415

var (
	// PushdownEarly and PushdownLate are in every part of the fixture.
	PushdownEarly = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	PushdownLate  = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	// PushdownFrom and PushdownTo are a range strictly inside every part's
	// times, so DuckDB's statistics don't drop the bound from a scan.
	PushdownFrom = time.Date(2025, 11, 20, 6, 0, 0, 0, time.UTC)
	PushdownTo   = time.Date(2025, 11, 23, 18, 0, 0, 0, time.UTC)
)

// PushdownScans is what one read of one mode's records view over
// OpenPushdown checks: the DuckDB file's table and two archive groups of
// that mode's files (the memory part is empty, so EMPTY_RESULT). A read of
// all_records covers both modes, so it checks twice as many.
var PushdownScans = plantest.Scans{Tables: 1, Parquet: 2}

// pushdownOptions are the engine options the fixture is written and read
// with.
var pushdownOptions = func(dir string) duckstore.FileOptions {
	return duckstore.FileOptions{Dir: dir, KeepDays: 3650, NoMerge: true}
}

func pushdownLog(seq int, ts time.Time, instance string, extra map[string]any) record.Record {
	f := map[string]any{"message": "m", "service.name": "shop-api", "service.instance.id": instance}
	for k, v := range extra {
		f[k] = v
	}
	raw, _ := json.Marshal(f)
	return record.Record{Seq: seq, Time: ts, Source: record.SourceLog, AppKey: "shop", Fields: f, Raw: raw}
}

func pushdownSpan(seq int, ts time.Time, n int) record.Record {
	f := map[string]any{
		"trace_id": fmt.Sprintf("%032x", seq), "span_id": fmt.Sprintf("%016x", n), "name": "GET /x",
		"duration_ms": json.Number("5"), "service.name": "shop-api", "service.instance.id": "I-mid",
		"vcs.ref.head.name": "main", "host.name": "laptop",
	}
	if n == 5 { // a parent, so a plan of parent_span_id IS NOT NULL is not empty
		f["parent_span_id"] = fmt.Sprintf("%016x", 4)
		f["status"] = "error" // the day's other app span has none
	}
	raw, _ := json.Marshal(f)
	return record.Record{Seq: seq, Time: ts, Source: record.SourceOtel, AppKey: "shop", Fields: f, Raw: raw}
}

func pushdownMid(day int) time.Time {
	// Inside [PushdownFrom, PushdownTo], with a sub-microsecond part.
	d := time.Date(2025, 11, 23, 12, 0, 0, 123456500, time.UTC)
	return d.AddDate(0, 0, day-PushdownToday)
}

// pushdownLateRecord arrives on an archived day after that day was
// archived, so its archive overlaps a hot day.
func pushdownLateRecord() record.Record {
	day := PushdownToday - 2
	return pushdownLog(day<<32+99, pushdownMid(day).Add(time.Second), "I-mid", map[string]any{"vcs.ref.head.name": "main", "host.name": "laptop"})
}

func pushdownDay(day int) []record.Record {
	mid := pushdownMid(day)
	mf := map[string]any{"vcs.ref.head.name": "main", "host.name": "laptop"}
	return []record.Record{
		pushdownLog(day<<32+1, PushdownEarly, "I-edge", nil),
		pushdownLog(day<<32+2, PushdownLate, "I-edge", nil),
		pushdownLog(day<<32+3, mid, "I-mid", mf),
		pushdownSpan(day<<32+4, mid.Add(time.Second), 4),
		pushdownSpan(day<<32+5, mid.Add(2*time.Second), 5),
		pushdownTestSpan(day<<32+7, mid.Add(3*time.Second)),
		pushdownTestSpan(day<<32+8, PushdownEarly),
		pushdownTestSpan(day<<32+9, PushdownLate),
	}
}

// pushdownTestSpan is a span of a test process (I-test, marked by its
// test.* key): every day has them, so every part holds both _test values and
// DuckDB's statistics drop neither mode's scan; at PushdownEarly and
// PushdownLate too, so each day's test archive spans the tests' bounds.
func pushdownTestSpan(seq int, ts time.Time) record.Record {
	r := pushdownSpan(seq, ts, 7)
	r.Fields["service.instance.id"] = "I-test"
	r.Fields["test.case.name"] = "case"
	r.Fields["parent_span_id"] = fmt.Sprintf("%016x", 4) // as pushdownSpan's n == 5
	r.Raw, _ = json.Marshal(r.Fields)
	return r
}

// PushdownRecords are the fixture's records, Seq set (day<<32 + n). The late
// record is last: OpenPushdown writes it after the archive.
func PushdownRecords() []record.Record {
	var out []record.Record
	for day := PushdownToday - 3; day <= PushdownToday; day++ {
		out = append(out, pushdownDay(day)...)
	}
	untimed := pushdownLog(PushdownToday<<32+6, time.Time{}, "I-mid", nil)
	out = append(out, untimed, pushdownLateRecord())
	return out
}

// OpenPushdown writes the fixture into dir and returns an engine open on it:
// four arrival days of records at times from PushdownEarly to PushdownLate,
// the first three archived (the middle one with a hot record of its day, so
// its archive overlaps), and one untimed record.
func OpenPushdown(t testing.TB, dir string) *duckstore.Engine {
	t.Helper()
	open := func() *duckstore.Engine {
		t.Helper()
		e, err := duckstore.OpenFiles(config.Input{}, nil, pushdownOptions(dir))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	sync := func(e *duckstore.Engine) {
		t.Helper()
		if !e.Sync(2 * time.Minute) {
			t.Fatal("sync timed out")
		}
	}
	recs := PushdownRecords()
	late := recs[len(recs)-1]
	e := open()
	for _, r := range recs[:len(recs)-1] {
		e.Add(r)
	}
	sync(e)
	if err := e.Archive(PushdownToday); err != nil {
		e.Close()
		t.Fatal(err)
	}
	e.Add(late)
	sync(e)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	return open()
}
