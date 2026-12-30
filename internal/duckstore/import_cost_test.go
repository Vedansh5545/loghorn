package duckstore

import (
	"database/sql"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
)

const (
	costHotRows   = 200_000
	costHotStride = 20   // hot ids are 1 mod 20, the files' 2 mod 20
	costFileRows  = 4650 // about 14 MB of Parquet
	costFiles     = 20
	costFileStep  = 4096 * 50 // the id offset from one file to the next
)

// TestImportFilesReadCost times what today's import files cost a read while
// the day still has hot rows: every such file is read through
// "_id NOT IN (every hot id)" (archiveSelects). With 200,000 hot rows and 20
// test files of about 14 MB (about 3 KB of _raw a span), it times a stored
// GitHub import's dedup query and the web view's page bound, each with the
// filter and without it, as the median of 5 runs. The threshold is 50 ms
// added. It is slow, so it runs only with LOGHORN_SPEED=1, and reports
// rather than fails.
//
// Measured 2026-12-25 on an Apple M5 Pro with 48 GB, without the filter →
// with it, three runs: dedup 6.2 → 8.5, 6.1 → 8.7 and 6.3 → 8.4 ms; page
// 4.1 → 5.6, 4.3 → 6.0 and 4.5 → 5.7 ms. The filter adds under 3 ms, well
// under the threshold, so the hot filter stays one for all the files of a
// day.
func TestImportFilesReadCost(t *testing.T) {
	if os.Getenv("LOGHORN_SPEED") == "" {
		t.Skip("set LOGHORN_SPEED=1 to time reads of import files")
	}
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	day := time.Unix(archDay*86400, 0).UTC()
	addHotRows(t, e, day)
	files := importCopies(t, e, day)
	var total int64
	for _, f := range files {
		total += f.bytes
	}
	t.Logf("%d files, %.1f MB each", len(files), float64(total)/float64(len(files))/(1<<20))
	e.wmu.Lock()
	e.arch.files = sortArchives(append(e.arch.files, files...))
	e.wmu.Unlock()

	// The spans of one 2 h window of the files' times.
	from, to := day.Add(10*time.Hour), day.Add(12*time.Hour)
	var ids []string
	for i := range 40 {
		ids = append(ids, fmt.Sprintf("'%016x'", costSpanID+costFileRows/2+1+i*11))
	}
	view := recordsView(true)
	dedupQ := "SELECT span_id FROM " + view + " WHERE _source = 'otel' AND span_id IN (" + strings.Join(ids, ", ") + ") AND _ts >= ? AND _ts < ?"
	pageQ := "SELECT _time FROM " + view + " WHERE _source = 'otel' ORDER BY _time DESC LIMIT 1 OFFSET 99"

	var dedupD, pageD [2]time.Duration // with the hot filter, without
	for i, off := range []bool{false, true} {
		e.wmu.Lock()
		e.schemaMu.Lock()
		e.noHotFilter = off
		err := e.rebuildViews()
		filtered := strings.Contains(strings.Join(e.archiveSelects(tagTest), " "), "_id NOT IN")
		e.schemaMu.Unlock()
		e.wmu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if filtered == off {
			t.Fatalf("noHotFilter %v, but the files' hot filter is %v", off, filtered)
		}
		var n int
		if err := e.DB().QueryRow("SELECT count(*) FROM " + view).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if want := costHotRows + costFiles*costFileRows; n != want {
			t.Fatalf("%d rows in the view, want %d", n, want)
		}
		var rows int
		dedupD[i], rows = medianQuery(t, e.DB(), dedupQ, from, to)
		if rows != 40*costFiles { // every copy holds the same span ids
			t.Fatalf("dedup found %d rows, want %d", rows, 40*costFiles)
		}
		pageD[i], rows = medianQuery(t, e.DB(), pageQ)
		if rows != 1 {
			t.Fatalf("page bound: %d rows", rows)
		}
	}
	t.Logf("dedup %v → %v, page %v → %v", dedupD[1], dedupD[0], pageD[1], pageD[0])
}

// medianQuery runs q 5 times and returns the median time and the row count.
func medianQuery(t *testing.T, db *sql.DB, q string, args ...any) (time.Duration, int) {
	t.Helper()
	var ds []time.Duration
	var n int
	for range 5 {
		start := time.Now()
		rows, err := db.Query(q, args...)
		if err != nil {
			t.Fatal(err)
		}
		n = 0
		for rows.Next() {
			n++
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		ds = append(ds, time.Since(start))
	}
	slices.Sort(ds)
	return ds[len(ds)/2], n
}

// addHotRows adds costHotRows test-marked rows, logs and spans in turn, to
// day, spread over 22 h.
func addHotRows(t *testing.T, e *Engine, day time.Time) {
	t.Helper()
	span := spanRec(t, `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000001","name":"chat","kind":"client","start":"2025-11-23T00:00:00Z","end":"2025-11-23T00:00:01Z","duration_ms":1000,"service.name":"svc","attributes":{"test.name":"TestX"}}`)
	log := logRec(t, "s", "api", `,"test.name":"TestX"`)
	for i := range costHotRows {
		r := log
		if i%2 == 0 {
			r = span
			r.Fields = maps.Clone(span.Fields)
			r.Fields["span_id"] = fmt.Sprintf("%016x", i+1)
		}
		r.Seq = archDay<<32 + 1 + i*costHotStride
		r.Time = day.Add(time.Duration(i) * 400 * time.Millisecond)
		e.Reserve()
		e.AddReserved(r)
	}
	if !e.Sync(5 * time.Minute) {
		t.Fatal("sync timed out")
	}
}

// costSpanID is the first of the files' span ids, clear of the hot rows'.
const costSpanID = 10_000_000

// importCopies writes costFiles test files of the same wide spans, the
// k-th's ids k×costFileStep after the first's, so their id ranges
// interleave with the hot ids.
func importCopies(t *testing.T, e *Engine, day time.Time) []archiveFile {
	t.Helper()
	e.wmu.Lock()
	defer e.wmu.Unlock()
	const scratch = "memory.main.cost_scratch"
	gap := (20 * time.Hour / costFileRows).Nanoseconds()
	// 90 md5s: 2880 characters that compress about as real text does.
	insert := fmt.Sprintf(`INSERT INTO %s (_id, _time, _ts, _source, span_id, severity, attributes, _raw, _test)
		SELECT _id, _time, %s, '%s', span_id, 'INFO', json_object('test.name', 'TestX', 'payload', p), encode('{"payload":"' || p || '"}'), true
		FROM (SELECT %d + i * %d AS _id, make_timestamp_ns(%d + i * %d) AS _time, printf('%%016x', %d + i) AS span_id,
			array_to_string(list_transform(range(90), lambda x: md5(i::VARCHAR || '-' || x::VARCHAR)), '') AS p
			FROM range(%d) r(i))`,
		scratch, tsExpr, record.SourceOtel, archDay<<32+2, costHotStride, day.UnixNano(), gap, costSpanID, costFileRows)
	for _, q := range []string{tableDDL(scratch), insert} {
		if err := e.exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(e.archiveDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	var out []archiveFile
	src := "SELECT " + columnList() + " FROM " + scratch
	for k := range costFiles {
		path := filepath.Join(e.archiveDir(), archiveName(archDay, archDay, tagTest, 100+k))
		if err := e.exportParquet(e.wc, src, path, kvMetadata(SchemaVersion)); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, archiveFile{first: archDay, last: archDay, tag: tagTest, gen: 100 + k, path: path, bytes: fi.Size()})
		src = fmt.Sprintf("SELECT * REPLACE (_id + %d AS _id) FROM read_parquet(%s)", (k+1)*costFileStep, lit(out[0].path))
	}
	if err := e.exec("DROP TABLE " + scratch); err != nil {
		t.Fatal(err)
	}
	return out
}
