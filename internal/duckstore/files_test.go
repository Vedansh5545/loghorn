package duckstore

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

func openFiles(t *testing.T, dir string, warn func(string)) *Engine {
	t.Helper()
	e, err := OpenFiles(config.Input{}, warn, FileOptions{Dir: dir, KeepDays: 3})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// addSync uses Add, which skips records past the queue bound (200,000): a
// test adding that many must use Reserve and AddReserved.
func addSync(t *testing.T, e *Engine, rs ...record.Record) {
	t.Helper()
	for _, r := range rs {
		e.Add(r)
	}
	// Sync returns once the writer catches up; the long bound is for
	// TestArchiveWideDayUnderLowMemory's 300 MB under -race on CI.
	if !e.Sync(2 * time.Minute) {
		t.Fatal("sync timed out")
	}
}

func withSeq(r record.Record, seq int) record.Record { r.Seq = seq; return r }

func TestFilesPersistAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	day := 20000
	e := openFiles(t, dir, nil)
	addSync(t, e,
		withSeq(logRec(t, "s", "api", `,"n":1`), day<<32+1),
		withSeq(spanRec(t, `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000001","name":"chat","kind":"client","start":"2026-11-17T17:01:01.000Z","end":"2026-11-17T17:01:02.500Z","duration_ms":1500,"service.name":"svc"}`), day<<32+2),
	)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "loghorn.duckdb")); err != nil {
		t.Fatal(err)
	}
	e = openFiles(t, dir, nil)
	defer e.Close()
	// One file, one records table for logs and spans (spec: Layout D).
	var tables []string
	rows, err := e.DB().Query("SELECT table_name FROM duckdb_tables() WHERE database_name = 'loghorn_db' ORDER BY 1")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	if strings.Join(tables, ",") != "_fields,_instances,_meta,records" {
		t.Errorf("tables %v, want _fields, _instances, _meta, records", tables)
	}
	var sources int
	if err := e.DB().QueryRow("SELECT count(DISTINCT _source) FROM loghorn_db.main.records").Scan(&sources); err != nil || sources != 2 {
		t.Errorf("records table holds %d sources (%v), want logs and spans", sources, err)
	}
	recs, err := e.Records(context.Background(), "true")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].Seq != day<<32+1 || recs[1].Seq != day<<32+2 || recs[1].Source != record.SourceOtel {
		t.Fatalf("records after reopen: %+v", recs)
	}
	if got := maxSeq(t, e, day); got != 2 {
		t.Errorf("MaxSeq = %d, want 2", got)
	}
	tl, err := e.Tallies(record.SourceLog, "s")
	if err != nil || tl["n"].Count != 1 {
		t.Errorf("tallies after reopen: %v, %v", tl, err)
	}
}

func TestWriteFailureFallsBackToMemory(t *testing.T) {
	var warnings []string
	e := openFiles(t, t.TempDir(), func(m string) { warnings = append(warnings, m) })
	defer e.Close()
	addSync(t, e, withSeq(logRec(t, "s", "api", ``), 1))
	e.wmu.Lock()
	e.failWrites = true
	e.wmu.Unlock()
	addSync(t, e, withSeq(logRec(t, "s", "api", ``), 2))
	addSync(t, e, withSeq(logRec(t, "s", "api", ``), 3))
	recs, err := e.Records(context.Background(), "true")
	if err != nil || len(recs) != 3 {
		t.Fatalf("records: %d, %v", len(recs), err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "DuckDB write failed") {
		t.Errorf("warnings %q", warnings)
	}
	tl, _ := e.Tallies(record.SourceLog, "s")
	if tl["labels.schema"].Count != 3 {
		t.Errorf("tallies count %d, want 3", tl["labels.schema"].Count)
	}
}

func TestFilesAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix permission bits")
	}
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	addSync(t, e, withSeq(logRec(t, "s", "api", ``), 1))
	defer e.Close()
	matches, _ := filepath.Glob(filepath.Join(dir, "*.duckdb*"))
	if len(matches) < 2 {
		t.Fatalf("files %v", matches)
	}
	for _, m := range matches {
		fi, err := os.Stat(m)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", filepath.Base(m), fi.Mode().Perm())
		}
	}
}

// TestOutOfRangeTimeKeepsTheBatch: a time _time can't take (it
// covers 1678 to 2262) is stored as NULL, so neither the record nor the rest
// of its batch is lost and the files stay in use (review §1.1).
func TestOutOfRangeTimeKeepsTheBatch(t *testing.T) {
	var warns []string
	e := openFiles(t, t.TempDir(), func(m string) { warns = append(warns, m) })
	defer e.Close()
	far := logRec(t, "api", "s", ``)
	far.Time = time.Date(3000, 1, 1, 0, 0, 0, 0, time.UTC)
	old := logRec(t, "api", "s", ``)
	old.Time = time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC)
	addSync(t, e, withSeq(logRec(t, "api", "s", ``), 1), withSeq(far, 2), withSeq(old, 3))
	if e.failed || len(warns) != 0 {
		t.Fatalf("files failed %v, warnings %q", e.failed, warns)
	}
	var n, nulls int
	if err := e.DB().QueryRow("SELECT count(*), count(*) FILTER (WHERE _time IS NULL) FROM loghorn_db.main.records").Scan(&n, &nulls); err != nil || n != 3 || nulls != 2 {
		t.Fatalf("file holds %d records, %d without a time (%v); want 3 and 2", n, nulls, err)
	}
}

// TestTimeBoundsAreTheWriters: the bounds are what the writer can store, found
// by probing it: 1678-01-01 is the first time the Go driver takes (it refuses
// an earlier one, which would skip the record; DuckDB itself holds it), and
// DuckDB reads MaxInt64 ns as infinity. Outside them the record is kept with
// a NULL time.
func TestTimeBoundsAreTheWriters(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	times := []time.Time{
		time.Date(1677, 12, 31, 23, 59, 59, 999999999, time.UTC), // NULL
		time.Date(1678, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Unix(0, math.MaxInt64-1).UTC(),
		time.Unix(0, math.MaxInt64).UTC(), // NULL
	}
	var recs []record.Record
	for i, tm := range times {
		r := logRec(t, "api", "s", ``)
		r.Time = tm
		recs = append(recs, withSeq(r, i+1))
	}
	addSync(t, e, recs...)
	var n, nulls int
	var kept string
	err := e.DB().QueryRow(`SELECT count(*), count(*) FILTER (WHERE _time IS NULL),
		coalesce(string_agg(epoch_ns(_time)::VARCHAR, ' ' ORDER BY _time), '') FROM loghorn_db.main.records`).Scan(&n, &nulls, &kept)
	want := fmt.Sprint(times[1].UnixNano(), " ", times[2].UnixNano())
	if err != nil || n != 4 || nulls != 2 || kept != want {
		t.Fatalf("%d records, %d without a time, times %q (%v); want 4, 2, %q", n, nulls, kept, err, want)
	}
}

// TestBadRowsSkipOnlyThemselves: rows DuckDB refuses for their data, in
// memory as well as in the file, are skipped with a warning; the rest of the
// batch is stored, the files stay in use (review §1.1), and the rows aren't
// counted as skipped. That holds when bad rows head the batch too, where the
// batch and each of them fail with one error text (#5), and for a batch of
// one. The batch is written directly: through Add, the writer could split it.
func TestBadRowsSkipOnlyThemselves(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    int // records, Seq 1 to n
		bad  []int
	}{
		{"first", 3, []int{1}},
		{"second", 3, []int{2}},
		{"first two", 5, []int{1, 2}},
		{"first three", 5, []int{1, 2, 3}},
		{"lone", 1, []int{1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var warns []string
			e := openFiles(t, t.TempDir(), func(m string) { warns = append(warns, m) })
			defer e.Close()
			var recs []record.Record
			for i := 1; i <= tc.n; i++ {
				recs = append(recs, withSeq(logRec(t, "api", "s", ``), i))
			}
			e.wmu.Lock()
			e.rejectRow = func(r record.Record) bool { return slices.Contains(tc.bad, r.Seq) }
			e.write(recs)
			e.rejectRow = nil
			e.wmu.Unlock()
			if e.failed {
				t.Fatal("a bad row sent the session to memory")
			}
			if n := count(t, e); n != tc.n-len(tc.bad) {
				t.Errorf("%d records in all, want %d (the probe's must not stay)", n, tc.n-len(tc.bad))
			}
			var n int
			if err := e.DB().QueryRow("SELECT count(*) FROM loghorn_db.main.records").Scan(&n); err != nil || n != tc.n-len(tc.bad) {
				t.Errorf("file holds %d records (%v), want %d", n, err, tc.n-len(tc.bad))
			}
			if want := fmt.Sprintf("skipped %d record(s)", len(tc.bad)); len(warns) != 1 || !strings.Contains(warns[0], want) {
				t.Errorf("warnings %q, want one with %q", warns, want)
			}
			e.mu.Lock()
			skipped := e.skipped
			e.mu.Unlock()
			if skipped != 0 {
				t.Errorf("skipped %d, want 0 (the fault is in the data)", skipped)
			}
		})
	}
}

// TestFileFailsAroundABadRow: when the file fails, a bad record in the batch
// must not keep the good ones from moving to memory, whether the file failed
// before the batch, part way through its row-by-row retry, or for one of its
// tables only.
func TestFileFailsAroundABadRow(t *testing.T) {
	for _, tc := range []struct {
		name   string
		after  int  // the file fails once this record was tried alone
		fields bool // the file only loses its _fields table
	}{
		{name: "before"}, {name: "part way", after: 4}, {name: "one table", fields: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var warns []string
			e := openFiles(t, t.TempDir(), func(m string) { warns = append(warns, m) })
			defer e.Close()
			var recs []record.Record
			for i := 1; i <= 10; i++ {
				recs = append(recs, withSeq(logRec(t, "api", "s", ``), i))
			}
			const bad = 2
			e.wmu.Lock()
			if tc.fields {
				if err := e.exec("DROP TABLE " + e.dest.fieldsRef()); err != nil {
					t.Fatal(err)
				}
			}
			e.failWrites = tc.after == 0 && !tc.fields
			seen := 0 // times record tc.after was looked at: alone, as the batch stops at bad
			e.rejectRow = func(r record.Record) bool {
				if r.Seq == tc.after {
					seen++
					e.failWrites = seen == 1
				}
				return r.Seq == bad
			}
			e.write(recs)
			e.failWrites, e.rejectRow = false, nil
			failed := e.failed
			e.wmu.Unlock()
			if !failed {
				t.Error("the session did not move to memory")
			}
			if n := count(t, e); n != 9 {
				t.Errorf("%d records stored, want the 9 good ones", n)
			}
			all := strings.Join(warns, "\n")
			if len(warns) != 2 || !strings.Contains(all, "write failed (") || !strings.Contains(all, "skipped 1 record(s)") {
				t.Errorf("warnings %q, want the failed file and 1 skipped record", warns)
			}
		})
	}
}

// TestMemoryFailsAroundABadRow: a bad record's batch still goes to the file
// when only memory is failing.
func TestMemoryFailsAroundABadRow(t *testing.T) {
	e := openFiles(t, t.TempDir(), func(string) {})
	defer e.Close()
	var recs []record.Record
	for i := 1; i <= 10; i++ {
		recs = append(recs, withSeq(logRec(t, "api", "s", ``), i))
	}
	e.wmu.Lock()
	if err := e.exec("DROP TABLE " + e.mem.ref()); err != nil {
		t.Fatal(err)
	}
	e.rejectRow = func(r record.Record) bool { return r.Seq == 3 }
	e.write(recs)
	e.rejectRow = nil
	e.wmu.Unlock()
	var n int
	if err := e.DB().QueryRow("SELECT count(*) FROM loghorn_db.main.records").Scan(&n); err != nil || n != 9 {
		t.Errorf("file holds %d records (%v), want the 9 good ones", n, err)
	}
}

// TestGivingUpPartWayCountsTheRest: when DuckDB fails part way through the
// row-by-row retry, only the records from there on count as skipped.
func TestGivingUpPartWayCountsTheRest(t *testing.T) {
	var warns []string
	e, err := OpenMemory(config.Input{}, func(m string) { warns = append(warns, m) })
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	var recs []record.Record
	for i := 1; i <= 10; i++ {
		recs = append(recs, withSeq(logRec(t, "api", "s", ``), i))
	}
	e.wmu.Lock()
	e.rejectRow = func(r record.Record) bool {
		if r.Seq == 5 { // reached only alone, as the batch stops at 2
			if err := e.exec("DROP TABLE " + e.mem.ref()); err != nil {
				t.Error(err)
			}
		}
		return r.Seq == 2
	}
	e.write(recs)
	e.rejectRow = nil
	e.wmu.Unlock()
	e.mu.Lock()
	skipped := e.skipped
	e.mu.Unlock()
	if skipped != 6 {
		t.Errorf("skipped %d, want 6 (records 5 to 10)", skipped)
	}
	all := strings.Join(warns, "\n")
	if len(warns) != 2 || !strings.Contains(all, "skipped 6 record(s)") || !strings.Contains(all, "skipped 1 record(s)") {
		t.Errorf("warnings %q, want 6 records skipped for DuckDB and 1 for its data", warns)
	}
}

// TestSkippedRecordsAreLost: records kept out of the file this run (a full
// queue, a failed write) are lost, as the warnings say: nothing reads them
// back from text any more.
func TestSkippedRecordsAreLost(t *testing.T) {
	dir := t.TempDir()
	var warns []string
	e := openFiles(t, dir, func(m string) { warns = append(warns, m) })
	e.SetMaxQueue(1)
	e.wmu.Lock() // the writer stalls, as during a long archive
	for i := 1; i <= 3; i++ {
		e.Add(withSeq(logRec(t, "api", "s", ``), i))
	}
	e.wmu.Unlock()
	e.Close()

	e = openFiles(t, dir, func(m string) { warns = append(warns, m) })
	e.wmu.Lock()
	e.failWrites = true
	e.wmu.Unlock()
	addSync(t, e, withSeq(logRec(t, "api", "s", ``), 9))
	e.Close()

	all := strings.Join(warns, "\n")
	for _, want := range []string{"writer is behind", "records this run; they are lost", "write failed"} {
		if !strings.Contains(all, want) {
			t.Errorf("no warning with %q in %q", want, warns)
		}
	}
	for _, w := range warns {
		if strings.Contains(w, "skip") || strings.Contains(w, "failed") {
			if !strings.Contains(w, "lost") || strings.Contains(w, "text") {
				t.Errorf("warning %q: want it to say lost, never text", w)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(dir, FileName+".imported")); err == nil {
		t.Error("Close wrote the old import mark")
	}
}

func count(t *testing.T, e *Engine) int {
	t.Helper()
	n, err := e.Count()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func maxSeq(t *testing.T, e *Engine, day int) int {
	t.Helper()
	n, err := e.MaxSeq(day)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
