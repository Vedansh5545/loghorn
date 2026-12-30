package duckstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

const archDay = 20415 // 2025-11-23

// archivePath is the app single-day archive of day in dir: the one
// published, else the legacy name.
func archivePath(dir string, day int) string {
	if m, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, archivePrefix+dayName(day)+".app.g*.parquet")); len(m) == 1 {
		return m[0]
	}
	return filepath.Join(dir, ArchiveDir, archiveName(day, day, "", 0))
}

func hotCount(t *testing.T, e *Engine) int {
	t.Helper()
	var n int
	q := "SELECT count(*) FROM loghorn_db.main.records"
	if err := e.DB().QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func twoDays(t *testing.T, e *Engine) []record.Record {
	recs := []record.Record{
		withSeq(logRec(t, "s", "api", `,"n":1`), (archDay-1)<<32+1),
		withSeq(spanRec(t, `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000001","name":"chat","kind":"client","start":"2026-11-17T17:01:01.000Z","end":"2026-11-17T17:01:02.500Z","duration_ms":1500,"service.name":"svc"}`), (archDay-1)<<32+2),
		withSeq(logRec(t, "s", "api", `,"n":3`), archDay<<32+1),
	}
	addSync(t, e, recs...)
	return recs
}

func TestArchiveMovesClosedDays(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	in := twoDays(t, e)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	// One archive per day holds both signals.
	if files, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "*")); len(files) != 1 || files[0] != archivePath(dir, archDay-1) {
		t.Errorf("archives %v, want only %s", files, archivePath(dir, archDay-1))
	}
	if n := hotCount(t, e); n != 1 {
		t.Errorf("hot rows = %d, want today's 1", n)
	}
	got, err := e.Records(context.Background(), "true")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("records = %d, want 3", len(got))
	}
	for i := range in {
		if got[i].Seq != in[i].Seq || !reflect.DeepEqual(got[i].Raw, in[i].Raw) || !reflect.DeepEqual(got[i].Fields, in[i].Fields) {
			t.Errorf("record %d: got %+v, want %+v", i, got[i], in[i])
		}
	}
	if maxSeq(t, e, archDay-1) != 2 {
		t.Errorf("MaxSeq of the archived day = %d", maxSeq(t, e, archDay-1))
	}
	// Reopening reads the archives again.
	e.Close()
	e = openFiles(t, dir, nil)
	if n := count(t, e); n != 3 {
		t.Errorf("after reopen: %d records", n)
	}
}

func TestFailedArchiveKeepsHotRows(t *testing.T) {
	dir := t.TempDir()
	var warns []string
	e := openFiles(t, dir, func(m string) { warns = append(warns, m) })
	defer e.Close()
	twoDays(t, e)
	e.wmu.Lock()
	e.failArchive = true
	e.wmu.Unlock()
	e.Archive(archDay)
	matches, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "*"))
	if len(matches) != 0 {
		t.Errorf("files left after a failed archive: %v", matches)
	}
	if n := hotCount(t, e); n != 3 {
		t.Errorf("hot rows = %d, want 3", n)
	}
	if len(warns) == 0 || !strings.Contains(warns[0], "archive") {
		t.Errorf("warnings %q", warns)
	}
	e.wmu.Lock()
	e.failArchive = false
	e.wmu.Unlock()
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if n := hotCount(t, e); n != 1 || count(t, e) != 3 {
		t.Errorf("retry: hot %d, total %d", n, count(t, e))
	}
}

func TestArchiveExpiresOldDays(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	twoDays(t, e)
	e.Archive(archDay)
	if err := e.Archive(archDay + 3); err != nil { // keeps archDay..archDay+3: archDay−1 goes
		t.Fatal(err)
	}
	if _, err := os.Stat(archivePath(dir, archDay-1)); !os.IsNotExist(err) {
		t.Errorf("old archive still there: %v", err)
	}
	if _, err := os.Stat(archivePath(dir, archDay)); err != nil {
		t.Errorf("kept day's archive: %v", err)
	}
	if n := count(t, e); n != 1 {
		t.Errorf("records = %d, want 1", n)
	}
	var n int
	e.DB().QueryRow("SELECT count(*) FROM all_fields WHERE day < ?", archDay).Scan(&n)
	if n != 0 {
		t.Errorf("%d tallies of expired days", n)
	}
}

func TestRelationReadsArchives(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	twoDays(t, e)
	e.Archive(archDay)
	q, args := e.Relation(record.SourceLog, "s", false, []schema.Field{{Path: "n", Type: schema.TInt}}, "", nil)
	var sum int64
	if err := e.DB().QueryRow("SELECT sum(v0) FROM ("+q+")", args...).Scan(&sum); err != nil {
		t.Fatal(err)
	}
	if sum != 4 {
		t.Errorf("sum over both days = %d, want 4", sum)
	}
	tl, _ := e.Tallies(record.SourceLog, "s")
	if tl["n"].Count != 2 {
		t.Errorf("tally of n = %d, want 2", tl["n"].Count)
	}
}

func TestUntimedRecordArchived(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	r := logRec(t, "s", "api", ``)
	r.Time, r.Seq = time.Time{}, (archDay-1)<<32+1
	addSync(t, e, r)
	e.Archive(archDay)
	recs, err := e.Records(context.Background(), "true")
	if err != nil || len(recs) != 1 || !recs[0].Time.IsZero() || hotCount(t, e) != 0 {
		t.Errorf("records %+v, %v; hot %d", recs, err, hotCount(t, e))
	}
}

// TestArchiveAtMidnight: the first batch of a new day archives the day
// before.
func TestArchiveAtMidnight(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	e.Archive(archDay)
	addSync(t, e, withSeq(logRec(t, "s", "api", ``), archDay<<32+1))
	addSync(t, e, withSeq(logRec(t, "s", "api", ``), (archDay+1)<<32+1))
	if _, err := os.Stat(archivePath(dir, archDay)); err != nil {
		t.Errorf("no archive after midnight: %v", err)
	}
	if n := hotCount(t, e); n != 1 || count(t, e) != 2 {
		t.Errorf("hot %d, total %d", n, count(t, e))
	}
}

// TestArchiveMergesRowsLeftHot: rows still hot for an archived day (a crash
// between publishing and deleting, or a late row) are merged into the
// archive, each once.
func TestArchiveMergesRowsLeftHot(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	twoDays(t, e)
	e.Archive(archDay)
	addSync(t, e, withSeq(logRec(t, "s", "api", ``), (archDay-1)<<32+3)) // late
	// Before archiving again, the view must not double count anything.
	if n := count(t, e); n != 4 {
		t.Errorf("before: %d records, want 4", n)
	}
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if n := count(t, e); n != 4 || hotCount(t, e) != 1 {
		t.Errorf("after: %d records (want 4), hot %d", n, hotCount(t, e))
	}
}

// TestArchiveBumpsVersion: archiving deletes rows and expires tallies, so
// it counts as a change: a schema cached between a write and the midnight
// archive is not kept past it (review §4).
func TestArchiveBumpsVersion(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	twoDays(t, e)
	v := e.Version()
	if err := e.Archive(archDay + 3); err != nil {
		t.Fatal(err)
	}
	if e.Version() == v {
		t.Error("archiving left the version unchanged")
	}
}

// TestUnknownHotDaysCountNothingTwice: if the hot days can't be read,
// every archive is read as possibly overlapping the hot rows, so a row
// left hot after a crash is not counted twice (review §4).
func TestUnknownHotDaysCountNothingTwice(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	twoDays(t, e)
	e.Archive(archDay)
	addSync(t, e, withSeq(logRec(t, "s", "api", ``), (archDay-1)<<32+1)) // a row the archive also has
	e.wmu.Lock()
	e.failHotDays = true
	e.schemaMu.Lock()
	err := e.rebuildViews()
	e.schemaMu.Unlock()
	e.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, e); n != 3 {
		t.Errorf("%d records, want 3", n)
	}
}

// appRows are n records of day for app and service ("" for none), with
// ids from first.
func appRows(t *testing.T, day, first, n int, app, service string) []record.Record {
	t.Helper()
	var out []record.Record
	for i := 0; i < n; i++ {
		r := withSeq(logRec(t, service, "api", `,"n":`+strconv.Itoa(first+i)), day<<32+first+i)
		r.AppKey = app
		out = append(out, r)
	}
	return out
}

// tagRows are n records of day with ids from first; test ones carry a
// test.name key, so each is a test record (no process ties them to the
// app rows).
func tagRows(t *testing.T, day, first, n int, test bool) []record.Record {
	t.Helper()
	var out []record.Record
	for i := 0; i < n; i++ {
		extra := `,"n":` + strconv.Itoa(first+i)
		if test {
			extra += `,"test.name":"TestX"`
		}
		out = append(out, withSeq(logRec(t, "s", "api", extra), day<<32+first+i))
	}
	return out
}

// splitDay adds 3 app and 2 test rows to the day before archDay and a row
// of archDay, then archives.
func splitDay(t *testing.T, e *Engine) {
	t.Helper()
	day := archDay - 1
	addSync(t, e, tagRows(t, day, 1, 3, false)...)
	addSync(t, e, tagRows(t, day, 4, 2, true)...)
	addSync(t, e, withSeq(logRec(t, "x", "api", `,"n":99`), archDay<<32+1))
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
}

// fileRows is the rows of one Parquet file, and how many have _test.
func fileRows(t *testing.T, e *Engine, path string) (n, tests int) {
	t.Helper()
	if err := e.DB().QueryRow("SELECT count(*), count(*) FILTER (WHERE _test) FROM read_parquet("+lit(path)+")").Scan(&n, &tests); err != nil {
		t.Fatal(err)
	}
	return n, tests
}

func TestExportSplitsByTest(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	splitDay(t, e)
	day := archDay - 1
	if len(e.arch.files) != 2 {
		t.Fatalf("archive files %v, want an app and a test file", dayFiles(t, dir, day))
	}
	gen := e.arch.files[0].gen
	for _, f := range e.arch.files {
		n, tests := fileRows(t, e, f.path)
		switch filepath.Base(f.path) {
		case archiveName(day, day, tagApp, gen):
			if n != 3 || tests != 0 {
				t.Errorf("app file: %d rows, %d test", n, tests)
			}
		case archiveName(day, day, tagTest, gen):
			if n != 2 || tests != 2 {
				t.Errorf("test file: %d rows, %d test", n, tests)
			}
		default:
			t.Errorf("unexpected file %s", f.path)
		}
	}
	if n := count(t, e); n != 6 { // 5 archived + today's
		t.Errorf("records = %d, want 6", n)
	}
	if n := hotCount(t, e); n != 1 {
		t.Errorf("hot rows = %d, want 1", n)
	}
}

func TestExportNoTestFile(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	day := archDay - 1
	addSync(t, e, tagRows(t, day, 1, 3, false)...)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if len(e.arch.files) != 1 || filepath.Base(e.arch.files[0].path) != archiveName(day, day, tagApp, e.arch.files[0].gen) {
		t.Errorf("files %v, want only the app file", dayFiles(t, dir, day))
	}
}

func TestReExportReplacesBothTags(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	splitDay(t, e)
	old := dayFiles(t, dir, archDay-1)
	addSync(t, e, tagRows(t, archDay-1, 10, 4, false)...)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	gens := map[int]bool{}
	tags := map[string]bool{}
	for _, f := range e.arch.files {
		gens[f.gen] = true
		tags[f.tag] = true
	}
	if len(gens) != 1 || len(e.arch.files) != 2 || !tags[tagApp] || !tags[tagTest] {
		t.Errorf("files %v, want one generation of an app and a test file", dayFiles(t, dir, archDay-1))
	}
	for _, f := range e.arch.files {
		if slices.Contains(old, filepath.Base(f.path)) {
			t.Errorf("%s not replaced", f.path)
		}
	}
	if n := count(t, e); n != 10 { // 9 archived + today's
		t.Errorf("records = %d, want 10", n)
	}
	var n, distinct int
	if err := e.DB().QueryRow("SELECT count(*), count(DISTINCT _id) FROM all_records").Scan(&n, &distinct); err != nil || n != distinct {
		t.Errorf("rows %d, distinct ids %d (%v)", n, distinct, err)
	}
}

// TestExportCrashKeepsOneCopy: an export of two files stopped after the
// first rename is undone at the next open; the earlier files are whole.
func TestExportCrashKeepsOneCopy(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	splitDay(t, e)
	addSync(t, e, tagRows(t, archDay-1, 10, 4, true)...)
	want := rowSums(t, e)
	e.wmu.Lock()
	e.stopCommitAfter = 1
	err := e.archiveDay(e.dest, archDay-1)
	e.stopCommitAfter = 0
	e.wmu.Unlock()
	if !errors.Is(err, errStopped) {
		t.Fatalf("export: %v, want errStopped", err)
	}
	e.Close()
	e = openFiles(t, dir, nil)
	defer e.Close()
	if got := rowSums(t, e); got != want {
		t.Errorf("after reopen: %s, want %s", got, want)
	}
	if n := count(t, e); n != 10 {
		t.Errorf("records = %d, want 10", n)
	}
	gens := map[int]bool{}
	for _, f := range e.arch.files {
		gens[f.gen] = true
	}
	if len(gens) != 1 {
		t.Errorf("files %v, want one generation", dayFiles(t, dir, archDay-1))
	}
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if got := rowSums(t, e); got != want {
		t.Errorf("after re-export: %s, want %s", got, want)
	}
}

// TestExportKeepsNullTest: a hot row with _test NULL (none should be) goes
// to the app file rather than leaving the hot table unarchived.
func TestExportKeepsNullTest(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, func(string) {})
	defer e.Close()
	day := archDay - 1
	addSync(t, e, tagRows(t, day, 1, 3, false)...)
	addSync(t, e, tagRows(t, day, 4, 2, true)...)
	e.wmu.Lock()
	err := e.exec(fmt.Sprintf("UPDATE loghorn_db.main.records SET _test = NULL WHERE _id = %d", day<<32+1))
	if err == nil {
		err = e.archiveDay(e.dest, day)
	}
	e.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if n := hotCount(t, e); n != 0 {
		t.Errorf("hot rows = %d, want 0", n)
	}
	for _, f := range e.arch.files {
		n, tests := fileRows(t, e, f.path)
		if f.tag == tagApp && n != 3 || f.tag == tagTest && (n != 2 || tests != 2) {
			t.Errorf("%s: %d rows, %d test", filepath.Base(f.path), n, tests)
		}
	}
	if n := count(t, e); n != 5 {
		t.Errorf("records = %d, want 5", n)
	}
}

// TestViewsByMode: all_app_records and all_test_records each read their own
// files, their rows of a mixed file and of the tables; all_records is both.
// An id both in a table and in an archive is read once.
func TestViewsByMode(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	day, mixedDay, today := archDay-1, archDay-2, archDay
	mixed := append(tagRows(t, mixedDay, 1, 1, false), tagRows(t, mixedDay, 2, 1, true)...)
	addSync(t, e, mixed...)
	if err := os.MkdirAll(e.archiveDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	e.wmu.Lock()
	err := e.exportParquet(e.wc, "SELECT "+columnList()+" FROM "+e.dest.ref(), filepath.Join(e.archiveDir(), archiveName(mixedDay, mixedDay, "", 1)), kvMetadata(SchemaVersion))
	if err == nil {
		err = e.exec("DELETE FROM " + e.dest.ref())
	}
	e.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	e.Close()
	e = openFiles(t, dir, nil)
	defer e.Close()
	app, test := tagRows(t, day, 1, 2, false), tagRows(t, day, 3, 1, true)
	addSync(t, e, app...)
	addSync(t, e, test...)
	addSync(t, e, tagRows(t, today, 1, 1, false)...)
	addSync(t, e, tagRows(t, today, 2, 1, true)...)
	if err := e.Archive(today); err != nil {
		t.Fatal(err)
	}
	tags := map[string]int{}
	for _, f := range e.arch.files {
		tags[f.tag]++
	}
	if len(e.arch.files) != 3 || tags[tagApp] != 1 || tags[tagTest] != 1 || tags[""] != 1 {
		t.Fatalf("archive files %+v, want an app, a test and a mixed file", e.arch.files)
	}
	check := func(when string) {
		t.Helper()
		for _, c := range []struct {
			view        string
			rows, tests int
		}{
			{recordsView(false), 4, 0},
			{recordsView(true), 3, 3},
			{sessionSchema + "all_records", 7, 3},
		} {
			var n, distinct, tests int
			q := "SELECT count(*), count(DISTINCT _id), count(*) FILTER (WHERE _test) FROM " + c.view
			if err := e.DB().QueryRow(q).Scan(&n, &distinct, &tests); err != nil {
				t.Fatal(err)
			}
			if n != c.rows || distinct != c.rows || tests != c.tests {
				t.Errorf("%s: %s: %d rows, %d ids, %d test; want %d rows, %d test", when, c.view, n, distinct, tests, c.rows, c.tests)
			}
		}
		for mode, want := range map[bool]int{false: 4, true: 3} {
			q, args := e.Relation(record.SourceLog, "*", mode, nil, "", nil)
			var n int
			if err := e.DB().QueryRow("SELECT count(*) FROM ("+q+")", args...).Scan(&n); err != nil || n != want {
				t.Errorf("%s: Relation(tests=%v): %d rows (%v), want %d", when, mode, n, err, want)
			}
		}
	}
	check("archived")
	// Rows of the tagged and the mixed files back in a table, as a crash
	// between publishing a file and deleting its rows leaves them.
	addSync(t, e, app[0], test[0], mixed[0], mixed[1])
	e.schemaMu.Lock()
	err = e.rebuildViews()
	e.schemaMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	check("overlapping")
}

// writeImport puts an import file of rows (of one day and tag) into dir's
// archive folder, as a publish would have left it.
func writeImport(t *testing.T, dir string, day int, tag string, gen int, rows []record.Record) {
	t.Helper()
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	addSync(t, e, rows...)
	archives := filepath.Join(dir, ArchiveDir)
	for _, d := range []string{archives, e.archiveDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The engine writes only under its own folder: move the file over.
	name := importArchiveName(day, tag, gen)
	path := filepath.Join(e.archiveDir(), name)
	e.wmu.Lock()
	defer e.wmu.Unlock()
	if err := e.exportParquet(e.wc, "SELECT "+columnList()+" FROM loghorn_db.main.records", path, kvMetadata(SchemaVersion)); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, filepath.Join(archives, name)); err != nil {
		t.Fatal(err)
	}
}

// importDay writes three test import files and one app one of archDay into
// dir, and returns their records' count.
func importDay(t *testing.T, dir string) int {
	t.Helper()
	for gen := 1; gen <= 3; gen++ {
		writeImport(t, dir, archDay, tagTest, gen, tagRows(t, archDay, gen*10, 3, true))
	}
	writeImport(t, dir, archDay, tagApp, 4, tagRows(t, archDay, 100, 2, false))
	return 11
}

func TestDayOfOnlyImportsCollapses(t *testing.T) {
	dir := t.TempDir()
	total := importDay(t, dir)
	var r warnRig
	o := FileOptions{Dir: dir, KeepDays: 3}
	e := r.open(t, o)
	defer func() { e.Close() }()
	if err := e.Archive(archDay + 1); err != nil {
		t.Fatal(err)
	}
	names := fileNames(e)
	slices.Sort(names)
	if len(names) != 2 || !strings.Contains(names[0], ".app.g") || !strings.Contains(names[1], ".test.g") {
		t.Errorf("archives %v, want one .app. and one .test. export", names)
	}
	var n, distinct int
	if err := e.DB().QueryRow("SELECT count(*), count(DISTINCT _id) FROM all_records").Scan(&n, &distinct); err != nil || n != total || distinct != total {
		t.Errorf("rows %d, distinct %d, want %d (%v)", n, distinct, total, err)
	}
	e.Close()
	e = r.open(t, o)
	if w := r.superseded(); len(w) != 0 {
		t.Errorf("warnings at the next open: %q", w)
	}
}

// A day of import files past the expiry cutoff is not collapsed (it would be
// rewritten only to be deleted): the archive deletes its files as they are.
func TestExpiredDayOfImportsIsNotCollapsed(t *testing.T) {
	dir := t.TempDir()
	importDay(t, dir)
	var r warnRig
	e := r.open(t, FileOptions{Dir: dir, KeepDays: 3})
	defer e.Close()
	if got := e.collapseDays(archDay, archDay+1, nil); !slices.Equal(got, []int{archDay}) {
		t.Errorf("collapse days from the day itself: %v, want [%d]", got, archDay)
	}
	if got := e.collapseDays(archDay+1, archDay+2, nil); len(got) != 0 {
		t.Errorf("collapse days past the cutoff: %v, want none", got)
	}
	if err := e.Archive(archDay + 10); err != nil {
		t.Fatal(err)
	}
	if names := fileNames(e); len(names) != 0 {
		t.Errorf("archives %v, want none", names)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "*.parquet")); len(m) != 0 {
		t.Errorf("files left: %v", m)
	}
}

func TestRestartKeepsImportFilesCurrent(t *testing.T) {
	dir := t.TempDir()
	total := importDay(t, dir)
	var r warnRig
	e := r.open(t, FileOptions{Dir: dir, KeepDays: 3})
	if err := e.EnsureInstances(nil); err != nil {
		t.Fatal(err)
	}
	stamp := func(e *Engine) string {
		t.Helper()
		e.wmu.Lock()
		defer e.wmu.Unlock()
		s, err := e.instancesStamp(e.dest.alias)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := stamp(e)
	if before == "" {
		t.Fatal("no _instances stamp")
	}
	e.Close()
	e = r.open(t, FileOptions{Dir: dir, KeepDays: 3, ArchiveCap: 1})
	defer e.Close()
	if got := stamp(e); got != before {
		t.Errorf("stamp %q, want %q (no rebuild)", got, before)
	}
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if len(e.arch.files) != 4 {
		t.Errorf("archives %v, want the four import files", fileNames(e))
	}
	for _, f := range e.arch.files {
		if f.superseded || !f.imported {
			t.Errorf("%s: superseded %v, imported %v", filepath.Base(f.path), f.superseded, f.imported)
		}
	}
	if w := r.superseded(); len(w) != 0 {
		t.Errorf("warnings %q", w)
	}
	var n int
	if err := e.DB().QueryRow("SELECT count(*) FROM all_records").Scan(&n); err != nil || n != total {
		t.Errorf("rows %d, want %d (%v)", n, total, err)
	}
}

// A day the collapse failed on (its import files left as they are) must not
// be merged by itself: the merged file would supersede the other tag's.
func TestMergeLeavesOneDayOfImports(t *testing.T) {
	dir := t.TempDir()
	total := importDay(t, dir)
	var r warnRig
	o := FileOptions{Dir: dir, KeepDays: 60}
	e := r.open(t, o)
	defer func() { e.Close() }()
	e.wmu.Lock()
	err := e.mergeArchives(archDay + 3)
	e.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	e.Close()
	e = r.open(t, o)
	var n int
	if err := e.DB().QueryRow("SELECT count(*) FROM all_records").Scan(&n); err != nil || n != total {
		t.Errorf("rows %d, want %d (%v)", n, total, err)
	}
	if w := r.superseded(); len(w) != 0 {
		t.Errorf("warnings %q", w)
	}
}
