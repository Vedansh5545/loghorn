package duckstore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// testSpans is n test spans of day, ids first.. on.
func testSpans(t *testing.T, day, first, n int) []record.Record {
	t.Helper()
	var out []record.Record
	for i := 0; i < n; i++ {
		line := fmt.Sprintf(`{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a0000000000000%02x","name":"chat","kind":"client","start":"2025-11-23T00:00:00Z","end":"2025-11-23T00:00:01Z","duration_ms":1000,"service.name":"svc","attributes":{"test.name":"TestX"}}`, i+1)
		out = append(out, withSeq(spanRec(t, line), day<<32+first+i))
	}
	return out
}

// importWrite writes recs through e's import sink, as one request.
func importWrite(t *testing.T, e *Engine, recs []record.Record) (refused int, err error) {
	t.Helper()
	k, err := e.Import()
	if err != nil {
		t.Fatal(err)
	}
	defer k.Done()
	return k.Write(recs, 0)
}

func mustImport(t *testing.T, e *Engine, recs []record.Record) {
	t.Helper()
	if refused, err := importWrite(t, e, recs); err != nil || refused != 0 {
		t.Fatalf("import: refused %d, %v", refused, err)
	}
}

func queryInt(t *testing.T, e *Engine, q string) int {
	t.Helper()
	var n int
	if err := e.DB().QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func TestImportNeedsFiles(t *testing.T) {
	e, err := OpenMemory(config.Input{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if _, err := e.Import(); err == nil {
		t.Error("a memory engine took an import")
	}
}

// TestImportRowsVisibleAtOnce: an import's rows are readable when Write
// returns, and none of them is in the database file.
func TestImportRowsVisibleAtOnce(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	recs := append(testSpans(t, archDay, 1, 10), tagRows(t, archDay, 11, 10, true)...)
	mustImport(t, e, recs)
	if n := queryInt(t, e, "SELECT count(*) FROM "+recordsView(true)); n != 20 {
		t.Errorf("all_test_records: %d rows, want 20", n)
	}
	if n := hotCount(t, e); n != 0 {
		t.Errorf("%d rows in loghorn_db", n)
	}
	for _, tbl := range []string{"loghorn_db.main._instances", "loghorn_db.main._fields"} {
		if n := queryInt(t, e, "SELECT count(*) FROM "+tbl); n != 0 {
			t.Errorf("%s: %d rows", tbl, n)
		}
	}
	if n := queryInt(t, e, "SELECT count(*) FROM memory.main.all_instances"); n == 0 {
		t.Error("all_instances has none of the import's rows")
	}
	if n := queryInt(t, e, "SELECT count(*) FROM import_1.main._fields"); n == 0 {
		t.Error("the import part has no tallies")
	}
}

// TestImportPartNotHot: rows in an import part don't make their day hot, so
// the day's archive is read without the hot-id filter.
func TestImportPartNotHot(t *testing.T) {
	dir := t.TempDir()
	writeImport(t, dir, archDay, tagTest, 1, tagRows(t, archDay, 1, 3, true))
	e := openFiles(t, dir, nil)
	defer e.Close()
	mustImport(t, e, tagRows(t, archDay, 100, 3, true))
	e.wmu.Lock()
	sels := e.archiveSelects(tagTest)
	e.wmu.Unlock()
	if len(sels) == 0 {
		t.Fatal("the archive is not listed")
	}
	for _, s := range sels {
		if strings.Contains(s, "NOT IN") {
			t.Errorf("archive read with the hot filter: %s", s)
		}
	}
}

// TestImportLeavesFillsAndExpiryAlone: the writer's fills and tally expiry
// touch only the writable file and memory, never an import part.
func TestImportLeavesFillsAndExpiryAlone(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	recs := tagRows(t, archDay, 1, 2, true)
	mustImport(t, e, recs)
	q := "SELECT count(*) FROM import_1.main.records WHERE _time = TIMESTAMP_NS '2026-11-23 10:00:00.123456789'"
	before := queryInt(t, e, q)
	fields := queryInt(t, e, "SELECT count(*) FROM import_1.main._fields")
	if before != 2 || fields == 0 {
		t.Fatalf("part: %d timed rows, %d tallies", before, fields)
	}
	e.wmu.Lock()
	e.applyFill(&fill{recs: recs[:1], t: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)})
	e.schemaMu.Lock()
	e.expireTallies(archDay + 100)
	e.schemaMu.Unlock()
	e.wmu.Unlock()
	if n := queryInt(t, e, q); n != before {
		t.Errorf("fill changed the part's rows: %d timed, want %d", n, before)
	}
	if n := queryInt(t, e, "SELECT count(*) FROM import_1.main._fields"); n != fields {
		t.Errorf("expiry deleted tallies from the part: %d, want %d", n, fields)
	}
}

// TestImportSpanBound: an imported span counts toward MaxSpanDuration.
func TestImportSpanBound(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	s := withSeq(spanRec(t, `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000001","name":"long","kind":"client","start":"2025-11-23T00:00:00Z","end":"2025-11-23T00:01:30Z","duration_ms":90000,"service.name":"svc"}`), archDay<<32+1)
	mustImport(t, e, []record.Record{s})
	unlock := e.ReadLock()
	d, ok := e.MaxSpanDuration(context.Background())
	unlock()
	if !ok || d < 90*time.Second {
		t.Errorf("MaxSpanDuration = %v, %v; want >= 90s", d, ok)
	}
}

// TestImportRefusedRecordSkipped: a record refused for its own data is
// counted and skipped; the rest is stored and the file keeps working.
func TestImportRefusedRecordSkipped(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	recs := tagRows(t, archDay, 1, 5, false)
	bad := recs[2].Seq
	e.rejectRow = func(r record.Record) bool { return r.Seq == bad }
	refused, err := importWrite(t, e, recs)
	if err != nil || refused != 1 {
		t.Fatalf("refused %d, %v; want 1, nil", refused, err)
	}
	if n := queryInt(t, e, "SELECT count(*) FROM import_1.main.records"); n != 4 {
		t.Errorf("%d stored, want 4", n)
	}
	if e.Failed() {
		t.Error("a refused import record failed the file")
	}
	e.wmu.Lock()
	file := e.dest.file
	e.wmu.Unlock()
	if !file {
		t.Error("new records no longer go to the file")
	}
}

// TestImportFailingPartFailsWrite: when the import part itself fails, Write
// says so, and the live writer goes on writing the file.
func TestImportFailingPartFailsWrite(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	e.failImport = true
	if _, err := importWrite(t, e, tagRows(t, archDay, 1, 3, false)); err == nil {
		t.Fatal("Write took records its part refused")
	}
	addSync(t, e, tagRows(t, archDay, 100, 2, false)...)
	if n := hotCount(t, e); n != 2 {
		t.Errorf("%d live rows in loghorn_db, want 2", n)
	}
	if e.Failed() {
		t.Error("a failing import part failed the file")
	}
}

// TestImportDoesNotBlockWriter: a long import and live records go on at
// once.
func TestImportDoesNotBlockWriter(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	base := logRec(t, "s", "api", `,"n":1`)
	imp := make([]record.Record, 20_000)
	for i := range imp {
		imp[i] = withSeq(base, archDay<<32+1+i)
	}
	done := make(chan error, 1)
	go func() {
		k, err := e.Import()
		if err != nil {
			done <- err
			return
		}
		defer k.Done()
		_, err = k.Write(imp, 0)
		done <- err
	}()
	live := make([]record.Record, 1000)
	for i := range live {
		live[i] = withSeq(base, archDay<<32+100_000+i)
	}
	addSync(t, e, live...)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := hotCount(t, e); n != 1000 {
		t.Errorf("%d live rows in loghorn_db, want 1000", n)
	}
	if n := queryInt(t, e, "SELECT count(*) FROM import_1.main.records"); n != 20_000 {
		t.Errorf("%d imported rows, want 20000", n)
	}
}

// TestImportPartCheckpointedAtClose: Close checkpoints an import part, so
// it leaves no write-ahead log.
func TestImportPartCheckpointedAtClose(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	mustImport(t, e, tagRows(t, archDay, 1, 3, false))
	path := filepath.Join(dir, ImportDir, "import-1.duckdb")
	// Checked before DuckDB closes: its own shutdown checkpoints too.
	walLeft := false
	if err := e.close(func() error {
		err := e.closeFiles()
		_, serr := os.Stat(path + ".wal")
		walLeft = serr == nil
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if walLeft {
		t.Error("closeFiles left the scratch file's write-ahead log")
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("scratch file: %v", err)
	}
	if _, err := os.Stat(path + ".wal"); err == nil {
		t.Error("the scratch file's write-ahead log remains")
	}
}

// TestImportRotatesAtBatchBytes: a part takes about importBatchBytes of
// _raw, then the next write goes to a new one.
func TestImportRotatesAtBatchBytes(t *testing.T) {
	old := importBatchBytes
	importBatchBytes = 1000
	t.Cleanup(func() { importBatchBytes = old })
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	rec := func(seq int) record.Record {
		r := withSeq(logRec(t, "s", "api", `,"n":1`), seq)
		r.Raw = []byte(strings.Repeat("x", 800))
		return r
	}
	mustImport(t, e, []record.Record{rec(archDay<<32 + 1)})
	mustImport(t, e, []record.Record{rec(archDay<<32 + 2)})
	e.wmu.Lock()
	var aliases []string
	for _, p := range e.parts {
		if p.imported {
			aliases = append(aliases, p.alias)
		}
	}
	e.wmu.Unlock()
	if strings.Join(aliases, ",") != "import_1,import_2" {
		t.Errorf("import parts %v, want import_1 and import_2", aliases)
	}
	for _, a := range []string{"import_1", "import_2"} {
		if n := queryInt(t, e, "SELECT count(*) FROM "+a+".main.records"); n != 1 {
			t.Errorf("%s: %d rows, want 1", a, n)
		}
	}
}
