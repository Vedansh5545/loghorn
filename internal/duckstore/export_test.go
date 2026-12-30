package duckstore

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// wideRec is a log record of about 3 KB (_raw and attributes each hold the
// payload) at time at, or untimed when at is zero.
func wideRec(t *testing.T, seq int, at time.Time, width int) record.Record {
	t.Helper()
	ts := ""
	if !at.IsZero() {
		ts = fmt.Sprintf(`"timestamp":%q,`, at.UTC().Format(time.RFC3339Nano))
	}
	line := fmt.Sprintf(`{%s"severity":"INFO","message":"m%d","service":{"name":"svc"},"payload":%q}`, ts, seq, strings.Repeat("x", width))
	r, ok := record.Normalize(adapter.New(config.Input{}).ParseLine([]byte(line)), config.Input{})
	if !ok {
		t.Fatalf("not a record: %s", line)
	}
	r.AppKey = "svc"
	r.Seq = seq
	return r
}

// wideDay is n timed wideRec records, the i-th (from 0) with Seq first+i at
// start + i ms. It parses one and copies it: parsing each takes ~20 s under
// -race for a 90k-row day.
func wideDay(t *testing.T, n, first int, start time.Time, width int) []record.Record {
	t.Helper()
	tmpl := wideRec(t, first, start, width)
	payload := strconv.Quote(strings.Repeat("x", width))
	out := make([]record.Record, n)
	for i := range out {
		seq, at := first+i, start.Add(time.Duration(i)*time.Millisecond).UTC()
		ts, msg := at.Format(time.RFC3339Nano), "m"+strconv.Itoa(seq)
		r := tmpl
		r.Seq, r.Time = seq, at
		r.Fields = maps.Clone(tmpl.Fields)
		r.Fields["timestamp"], r.Fields["message"] = ts, msg
		r.Raw = []byte(`{"timestamp":"` + ts + `","severity":"INFO","message":"` + msg + `","service":{"name":"svc"},"payload":` + payload + `}`)
		out[i] = r
	}
	return out
}

// lowMemory lowers the memory limit and keeps a thread per core, as
// before threads came from the limit: memory that grows with the threads
// still runs out here. On Windows a thread keeps DuckDB's guide minimum
// (125 MB): DuckDB has no jemalloc there, and 4 threads in 256 MB (64 MB
// each, a quarter of what threadsFor ever gives) ran a copy of wide
// rows out of memory on CI, where Linux and macOS fit.
func lowMemory(t *testing.T, limit int64) {
	old, oldThread := memoryLimit, threadMemory
	memoryLimit, threadMemory = limit, 1
	if runtime.GOOS == "windows" {
		threadMemory = 125 << 20
	}
	t.Cleanup(func() { memoryLimit, threadMemory = old, oldThread })
}

// TestArchiveWideDayUnderLowMemory: a day of wide rows several times the
// memory limit is archived. One COPY with ORDER BY over whole rows, and
// DuckDB's default row groups, ran out of memory.
func TestArchiveWideDayUnderLowMemory(t *testing.T) {
	lowMemory(t, 256<<20)
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	base := time.Date(2025, 11, 22, 0, 0, 0, 0, time.UTC)
	const n = 90_000 // ~300 MB
	recs := wideDay(t, n, (archDay-1)<<32+1, base, 1500)
	addSync(t, e, recs...)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if h := hotCount(t, e); h != 0 {
		t.Errorf("hot rows = %d, want 0", h)
	}
	var got int
	if err := e.DB().QueryRow("SELECT count(DISTINCT _id) FROM read_parquet(" + lit(archivePath(dir, archDay-1)) + ")").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != n {
		t.Errorf("archived %d rows, want %d", got, n)
	}
}

// TestArchiveSortsByTime: the archive is in (_time, _id) order, untimed rows
// first, across several sort ranges, whatever the order of _id.
func TestArchiveSortsByTime(t *testing.T) {
	oldRange, oldGroup := exportRangeBytes, exportRowGroupBytes
	exportRangeBytes, exportRowGroupBytes = 1, 1 // 512 rows a range and a row group
	t.Cleanup(func() { exportRangeBytes, exportRowGroupBytes = oldRange, oldGroup })
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	base := time.Date(2025, 11, 22, 0, 0, 0, 0, time.UTC)
	const n = 5000
	var recs []record.Record
	for i := range n {
		// Later _id, earlier _time; every 7th has the same time as the one before.
		at := base.Add(time.Duration(n-i-i%7) * time.Millisecond)
		if i%1000 == 3 {
			at = time.Time{}
		}
		recs = append(recs, wideRec(t, (archDay-1)<<32+i+1, at, 10))
	}
	addSync(t, e, recs...)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	q := `SELECT count(*), count(DISTINCT _id),
		count(*) FILTER (WHERE pt IS NOT NULL AND (t IS NULL OR t < pt OR (t = pt AND _id < pid))),
		count(*) FILTER (WHERE t IS NULL AND r >= 5)
		FROM (SELECT _id, _time AS t, file_row_number AS r,
			lag(_time) OVER (ORDER BY file_row_number) AS pt, lag(_id) OVER (ORDER BY file_row_number) AS pid
			FROM read_parquet(` + lit(archivePath(dir, archDay-1)) + `, file_row_number = true))`
	var rows, ids, outOfOrder, lateUntimed int
	if err := e.DB().QueryRow(q).Scan(&rows, &ids, &outOfOrder, &lateUntimed); err != nil {
		t.Fatal(err)
	}
	if rows != n || ids != n || outOfOrder != 0 || lateUntimed != 0 {
		t.Errorf("rows %d, ids %d, out of order %d, untimed after the first rows %d; want %d, %d, 0, 0", rows, ids, outOfOrder, lateUntimed, n, n)
	}
	var groups int
	if err := e.DB().QueryRow("SELECT count(DISTINCT row_group_id) FROM parquet_metadata(" + lit(archivePath(dir, archDay-1)) + ")").Scan(&groups); err != nil {
		t.Fatal(err)
	}
	if groups < 9 {
		t.Errorf("row groups = %d, want 512 rows each", groups)
	}
}

// TestExportKeepsOneCopyWhenTimesDiffer: copies of one _id with different
// times (or one untimed) still come out once each, though ranges split rows
// by _time.
func TestExportKeepsOneCopyWhenTimesDiffer(t *testing.T) {
	oldRange, oldGroup := exportRangeBytes, exportRowGroupBytes
	exportRangeBytes, exportRowGroupBytes = 1, 1
	t.Cleanup(func() { exportRangeBytes, exportRowGroupBytes = oldRange, oldGroup })
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	base := time.Date(2025, 11, 22, 0, 0, 0, 0, time.UTC)
	const n = 3000
	var recs []record.Record
	for i := range n {
		recs = append(recs, wideRec(t, (archDay-1)<<32+i+1, base.Add(time.Duration(i)*time.Millisecond), 10))
	}
	addSync(t, e, recs...)
	ref := e.dest.ref()
	for _, src := range []string{
		"SELECT " + columnList() + " FROM " + ref + " UNION ALL SELECT * REPLACE (_time + INTERVAL 1 HOUR AS _time) FROM (SELECT " + columnList() + " FROM " + ref + ")",
		"SELECT " + columnList() + " FROM " + ref + " UNION ALL SELECT * REPLACE (CAST(NULL AS TIMESTAMP_NS) AS _time) FROM (SELECT " + columnList() + " FROM " + ref + " WHERE _id % 2 = 0)",
	} {
		path := filepath.Join(dir, "x.parquet")
		os.Remove(path)
		e.wmu.Lock()
		err := e.exportParquet(e.wc, src, path, "")
		e.wmu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		var rows, ids int
		if err := e.DB().QueryRow("SELECT count(*), count(DISTINCT _id) FROM read_parquet("+lit(path)+")").Scan(&rows, &ids); err != nil {
			t.Fatal(err)
		}
		if rows != n || ids != n {
			t.Errorf("rows %d, ids %d, want %d each", rows, ids, n)
		}
	}
}
