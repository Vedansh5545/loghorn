package duckstore

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// mixFile is a mixed archive fixture: its name and the condition (on the
// DuckDB file's records) selecting its rows.
type mixFile struct {
	name, cond string
}

// mixName is the name of a mixed (untagged) archive of days first..last at
// gen.
func mixName(first, last, gen int) string { return archiveName(first, last, "", gen) }

// idsIn is the condition for rows of day with sequence numbers ns.
func idsIn(day int, ns ...int) string {
	var q []string
	for _, n := range ns {
		q = append(q, fmt.Sprint(int64(day)<<32+int64(n)))
	}
	return "_id IN (" + strings.Join(q, ", ") + ")"
}

// daysIn is the condition for rows of days first..last.
func daysIn(first, last int) string {
	return fmt.Sprintf("_id >= %d AND _id < %d", int64(first)<<32, int64(last+1)<<32)
}

// exportMixed writes each mixFile's rows of from's DuckDB file to to's
// archive folder as a mixed file at SchemaVersion, as exportParquet writes
// an archive; with del, it then deletes those rows from from's file.
func exportMixed(t *testing.T, from, to string, del bool, files ...mixFile) {
	t.Helper()
	e := rawEngine(t)
	if err := os.MkdirAll(filepath.Join(to, ArchiveDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := e.exec("ATTACH " + lit(filepath.Join(from, FileName)) + " AS s"); err != nil {
		t.Fatal(err)
	}
	var conds []string
	for _, f := range files {
		if err := e.exportParquet(e.wc, "SELECT "+columnList()+" FROM s.main.records WHERE "+f.cond, filepath.Join(to, ArchiveDir, f.name), kvMetadata(SchemaVersion)); err != nil {
			t.Fatal(err)
		}
		conds = append(conds, "("+f.cond+")")
	}
	if del && len(conds) > 0 {
		if err := e.exec("DELETE FROM s.main.records WHERE " + strings.Join(conds, " OR ")); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{"CHECKPOINT s", "DETACH s"} {
		if err := e.exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// mixedStore writes recs to a new store in dir, then moves the rows of each
// mixFile from the DuckDB file into a mixed archive; the rest stay hot.
func mixedStore(t *testing.T, dir string, recs []record.Record, files ...mixFile) {
	t.Helper()
	e := openFiles(t, dir, nil)
	addSync(t, e, recs...)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	exportMixed(t, dir, dir, true, files...)
}

// rawed gives each record a _raw, so the row hashes tell rows apart.
func rawed(recs ...record.Record) []record.Record {
	for i := range recs {
		recs[i].Raw = []byte(fmt.Sprintf(`{"seq":%d}`, recs[i].Seq))
	}
	return recs
}

// splitState is what dir holds: every current row's _test by _id (the
// current archives and the DuckDB file), the number of those rows, and the
// archives' names, superseded ones marked " (superseded)".
type splitState struct {
	marks map[int64]bool
	rows  int
	names []string
}

func readSplit(t *testing.T, dir string) splitState {
	t.Helper()
	files, _, err := listArchives(filepath.Join(dir, ArchiveDir))
	if err != nil {
		t.Fatal(err)
	}
	e := rawEngineAttached(t, dir)
	srcs := []string{"SELECT _id, _test FROM f.main.records"}
	st := splitState{marks: map[int64]bool{}}
	for _, f := range files {
		n := filepath.Base(f.path)
		if f.superseded {
			n += " (superseded)"
		} else {
			srcs = append(srcs, "SELECT _id, _test FROM read_parquet("+lit(f.path)+")")
			// A tagged file holds only its tag's rows.
			if f.tag != "" {
				var bad int
				if err := e.wc.QueryRowContext(bg, "SELECT count(*) FROM read_parquet("+lit(f.path)+") WHERE _test IS DISTINCT FROM ?", f.tag == tagTest).Scan(&bad); err != nil {
					t.Fatal(err)
				}
				if bad > 0 {
					t.Errorf("%s: %d rows of the other tag", n, bad)
				}
			}
		}
		st.names = append(st.names, n)
	}
	rows, err := e.wc.QueryContext(bg, strings.Join(srcs, " UNION ALL "))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var test bool
		if err := rows.Scan(&id, &test); err != nil {
			t.Fatal(err)
		}
		st.rows++
		st.marks[id] = test
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	detach(t, e, "f")
	return st
}

// checkWhole fails unless st holds each of want's ids once, with want's
// _test, and nothing else.
func checkWhole(t *testing.T, st splitState, want map[int64]bool) {
	t.Helper()
	if st.rows != len(want) || len(st.marks) != len(want) {
		t.Errorf("%d rows, %d ids, want %d of each", st.rows, len(st.marks), len(want))
	}
	for id, w := range want {
		if g, ok := st.marks[id]; !ok || g != w {
			t.Errorf("_id %d (day %d, n %d): _test %v (stored %v), want %v", id, id>>32, id&0xffffffff, g, ok, w)
		}
	}
}

// noMixed fails if any current archive of st is untagged.
func noMixed(t *testing.T, st splitState) {
	t.Helper()
	for _, n := range st.names {
		if strings.HasSuffix(n, " (superseded)") {
			continue
		}
		if _, _, tag, _, _, _, _ := parseArchiveName(n); tag == "" {
			t.Errorf("mixed file %s left", n)
		}
	}
}

// pendingKey reports whether dir's DuckDB file holds testSplitKey.
func pendingKey(t *testing.T, dir string) bool {
	t.Helper()
	e := rawEngineAttached(t, dir)
	var n int
	if err := e.wc.QueryRowContext(bg, "SELECT count(*) FROM f.main."+MetaTable+" WHERE key = ?", testSplitKey).Scan(&n); err != nil {
		t.Fatal(err)
	}
	detach(t, e, "f")
	return n > 0
}

func migrate(t *testing.T, dir string) {
	t.Helper()
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
}

// marksOf is want for recs: each id with test.
func marksOf(want map[int64]bool, test bool, recs ...record.Record) map[int64]bool {
	for _, r := range recs {
		want[int64(r.Seq)] = test
	}
	return want
}

// TestSplitDayWithProducerFiles: day d as records-d.g3 (shared) +
// records-d.<12hex>.g3 (producer), mixed. After Migrate: only
// records-d.app.gN / records-d.test.gN; rows = union of both inputs; none
// superseded.
func TestSplitDayWithProducerFiles(t *testing.T) {
	dir := t.TempDir()
	d := archDay - 2
	app := rawed(tagRows(t, d, 1, 3, false)...)
	test := rawed(tagRows(t, d, 4, 2, true)...)
	prod := rawed(tagRows(t, d, 10, 2, false)...)
	hot := rawed(tagRows(t, archDay, 1, 2, false)...)
	mixedStore(t, dir, slices.Concat(app, test, prod, hot),
		mixFile{mixName(d, d, 3), idsIn(d, 1, 2, 3, 4, 5)},
		mixFile{archiveName(d, d, "0123456789ab", 3), idsIn(d, 10, 11)})
	downgradeV4(t, dir)
	migrate(t, dir)
	st := readSplit(t, dir)
	want := []string{archiveName(d, d, tagApp, 4), archiveName(d, d, tagTest, 4)}
	if !reflect.DeepEqual(st.names, want) {
		t.Errorf("files %v, want %v", st.names, want)
	}
	checkWhole(t, st, marksOf(marksOf(marksOf(marksOf(map[int64]bool{}, false, app...), true, test...), false, prod...), false, hot...))
	if pendingKey(t, dir) {
		t.Error("the pending key is left")
	}
	noTmp(t, dir)
}

// TestSplitMergedWithLateDays: merged mixed d1..d7 (g5) + late mixed d3
// (g8) -> app/test files for d1..d7 and for d3 at one gen; a row whose _id
// is in both inputs appears once (in d3's file); totals preserved.
func TestSplitMergedWithLateDays(t *testing.T) {
	dir := t.TempDir()
	d1, d7 := archDay-10, archDay-4
	d3 := d1 + 2
	var recs []record.Record
	want := map[int64]bool{}
	for d := d1; d <= d7; d++ {
		a, b := rawed(tagRows(t, d, 1, 1, false)...), rawed(tagRows(t, d, 2, 1, true)...)
		recs = append(recs, append(a, b...)...)
		marksOf(marksOf(want, false, a...), true, b...)
	}
	late := rawed(append(tagRows(t, d3, 3, 1, false), tagRows(t, d3, 4, 1, true)...)...)
	recs = append(recs, late...)
	marksOf(want, false, late[0])
	marksOf(want, true, late[1])
	var merged []string
	for d := d1; d <= d7; d++ {
		merged = append(merged, "("+idsIn(d, 1, 2)+")")
	}
	mixedStore(t, dir, recs,
		mixFile{mixName(d1, d7, 5), strings.Join(merged, " OR ")},
		mixFile{mixName(d3, d3, 8), idsIn(d3, 2, 3, 4)}) // d3's row 2 in both
	downgradeV4(t, dir)
	migrate(t, dir)
	st := readSplit(t, dir)
	wantNames := []string{archiveName(d1, d7, tagApp, 9), archiveName(d1, d7, tagTest, 9), archiveName(d3, d3, tagApp, 9), archiveName(d3, d3, tagTest, 9)}
	if !reflect.DeepEqual(st.names, wantNames) {
		t.Errorf("files %v, want %v", st.names, wantNames)
	}
	checkWhole(t, st, want)
	e := rawEngine(t)
	var inLate int
	if err := e.wc.QueryRowContext(bg, "SELECT count(*) FROM read_parquet("+lit(filepath.Join(dir, ArchiveDir, archiveName(d3, d3, tagTest, 9)))+") WHERE "+idsIn(d3, 2)).Scan(&inLate); err != nil {
		t.Fatal(err)
	}
	if inLate != 1 {
		t.Errorf("the duplicated row is %d times in d3's test file, want once", inLate)
	}
}

// TestSplitSkipsSuperseded: mixed d2 (g2) beside mixed d2 (g4): only g4's
// rows split; g2 stays listed superseded.
func TestSplitSkipsSuperseded(t *testing.T) {
	dir := t.TempDir()
	d := archDay - 3
	old := rawed(tagRows(t, d, 1, 2, false)...)
	cur := rawed(append(tagRows(t, d, 5, 2, false), tagRows(t, d, 7, 1, true)...)...)
	mixedStore(t, dir, slices.Concat(old, cur),
		mixFile{mixName(d, d, 2), idsIn(d, 1, 2)},
		mixFile{mixName(d, d, 4), idsIn(d, 5, 6, 7)})
	downgradeV4(t, dir)
	migrate(t, dir)
	st := readSplit(t, dir)
	want := []string{mixName(d, d, 2) + " (superseded)", archiveName(d, d, tagApp, 5), archiveName(d, d, tagTest, 5)}
	if !reflect.DeepEqual(st.names, want) {
		t.Errorf("files %v, want %v", st.names, want)
	}
	checkWhole(t, st, marksOf(marksOf(map[int64]bool{}, false, cur[:2]...), true, cur[2]))
}

// TestSplitProcessRuleOldRows: instance I1's child spans in the archive of
// d, its test span hot today (v4 store, own mark only on the test span) ->
// after Migrate every I1 row is _test = true (archived ones in the .test.
// file), I2's rows false; a process marked only by
// deployment.environment.name=test likewise; a pid process across midnight
// (rows in d's archive and hot) is test on both sides.
func TestSplitProcessRuleOldRows(t *testing.T) {
	dir := t.TempDir()
	d := archDay - 1
	at := func(day int, m time.Duration) time.Time {
		return time.Unix(int64(day)*86400, 0).UTC().Add(m * time.Minute)
	}
	rec := func(day, n int, ts time.Time, kv ...any) record.Record {
		return withSeq(ixRec("shop", ts, kv...), day<<32+n)
	}
	i1 := []any{"otel.resource.service.instance.id", "I1", "otel.resource.service.name", "shop-api"}
	i2 := []any{"otel.resource.service.instance.id", "I2", "otel.resource.service.name", "shop-api"}
	i3 := []any{"otel.resource.service.instance.id", "I3", "otel.resource.service.name", "shop-api"}
	pid := []any{"process.pid", 42, "service.name", "shop-worker", "host.name", "laptop"}
	archived := rawed(
		rec(d, 1, at(d, 600), i1...), rec(d, 2, at(d, 601), i1...), // I1's children
		rec(d, 3, at(d, 600), i2...), // I2: no mark anywhere
		rec(d, 4, at(d, 600), i3...), // I3's child
		rec(d, 5, at(d, 24*60-10), append(slices.Clone(pid), "test.case.name", "TestCart")...), // the pid's test span, before midnight
	)
	hot := rawed(
		rec(archDay, 1, at(archDay, 60), append(slices.Clone(i1), "test.case.name", "TestCart")...), // I1's test span
		rec(archDay, 2, at(archDay, 60), i2...),
		rec(archDay, 3, at(archDay, 60), append(slices.Clone(i3), "otel.resource.deployment.environment.name", "test")...), // I3 marked by its environment
		rec(archDay, 4, at(archDay, 10), pid...),                                                                           // the pid after midnight
	)
	mixedStore(t, dir, slices.Concat(archived, hot), mixFile{mixName(d, d, 1), daysIn(d, d)})
	downgradeV4(t, dir)
	// Version 4 held no mark: version 5's column step gives each row its
	// own (markSQL), which leaves these false.
	own := rawEngineAttached(t, dir)
	var marked int
	if err := own.wc.QueryRowContext(bg, "SELECT count(*) FROM (SELECT * FROM f.main.records UNION ALL BY NAME SELECT * FROM read_parquet("+
		lit(filepath.Join(dir, ArchiveDir, mixName(d, d, 1)))+")) WHERE "+markSQL+" AND "+idsIn(d, 1, 2, 4)).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	detach(t, own, "f")
	if marked != 0 {
		t.Fatalf("fixture: %d of I1's and I3's children marked on their own", marked)
	}
	migrate(t, dir)
	st := readSplit(t, dir)
	want := map[int64]bool{}
	marksOf(want, true, archived[0], archived[1], archived[3], archived[4], hot[0], hot[2], hot[3])
	marksOf(want, false, archived[2], hot[1])
	checkWhole(t, st, want)
	e := rawEngine(t)
	n, tests := fileRows(t, e, filepath.Join(dir, ArchiveDir, archiveName(d, d, tagTest, 2)))
	if n != 4 || tests != 4 {
		t.Errorf("d's test file: %d rows, %d test, want 4 and 4", n, tests)
	}
	// The view of each mode reads them so too.
	s := openFiles(t, dir, nil)
	defer s.Close()
	wantMarks(t, s, want)
}

// threeDays is a store of three archived days, each a mixed file with two
// app rows and a test row, and two hot rows today; it returns every row's
// mark.
func threeDays(t *testing.T, dir string) map[int64]bool {
	t.Helper()
	var recs []record.Record
	var files []mixFile
	want := map[int64]bool{}
	for d := archDay - 3; d < archDay; d++ {
		a, b := rawed(tagRows(t, d, 1, 2, false)...), rawed(tagRows(t, d, 3, 1, true)...)
		recs = append(recs, append(a, b...)...)
		marksOf(marksOf(want, false, a...), true, b...)
		files = append(files, mixFile{mixName(d, d, d-archDay+4), daysIn(d, d)})
	}
	hot := rawed(tagRows(t, archDay, 1, 2, false)...)
	marksOf(want, false, hot...)
	mixedStore(t, dir, append(recs, hot...), files...)
	downgradeV4(t, dir)
	return want
}

// TestSplitResumesAfterCrash: three day groups, failAfterGroups: 1 ->
// Migrate returns *MigrationError, one day split, two mixed left; OpenFiles
// works on that state and all_app_records/all_test_records filter the mixed
// files; second Migrate finishes; totals equal the start; the pending key is
// gone.
func TestSplitResumesAfterCrash(t *testing.T) {
	dir := t.TempDir()
	want := threeDays(t, dir)
	err := migrator{target: SchemaVersion, steps: steps, failAfterGroups: 1}.run(config.Input{}, nil, MigrateOptions{Dir: dir})
	var me *MigrationError
	if !errors.As(err, &me) || me.File != filepath.Join(dir, ArchiveDir) {
		t.Fatalf("error %v, want a MigrationError for the archive folder", err)
	}
	st := readSplit(t, dir)
	mixed := 0
	for _, n := range st.names {
		if _, _, tag, _, _, _, _ := parseArchiveName(n); tag == "" {
			mixed++
		}
	}
	if len(st.names) != 4 || mixed != 2 {
		t.Errorf("files %v, want one day split and two mixed", st.names)
	}
	checkWhole(t, st, want)
	if !pendingKey(t, dir) {
		t.Error("the pending key is gone before the finish")
	}
	// The store opens on that state, each mode reading its rows only.
	e := openFiles(t, dir, nil)
	for _, test := range []bool{false, true} {
		var n, other int
		if err := e.DB().QueryRow("SELECT count(*), count(*) FILTER (WHERE _test <> ?) FROM "+recordsView(test), test).Scan(&n, &other); err != nil {
			t.Fatal(err)
		}
		wantN := 0
		for _, m := range want {
			if m == test {
				wantN++
			}
		}
		if n != wantN || other != 0 {
			t.Errorf("tests=%v view: %d rows (%d of the other mode), want %d", test, n, other, wantN)
		}
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	migrate(t, dir)
	st = readSplit(t, dir)
	noMixed(t, st)
	checkWhole(t, st, want)
	if pendingKey(t, dir) {
		t.Error("the pending key is left")
	}
	noTmp(t, dir)
}

// TestSplitCommitStopped: stopCommitAfter 1, 2 and 3 inside a group's
// commit, then reopen (recoverCommits) and Migrate again -> same final files
// and rows as an uninterrupted run.
func TestSplitCommitStopped(t *testing.T) {
	ref := t.TempDir()
	want := threeDays(t, ref)
	migrate(t, ref)
	wantSt := readSplit(t, ref)
	checkWhole(t, wantSt, want)
	for stop := 1; stop <= 3; stop++ {
		t.Run(fmt.Sprint("stop", stop), func(t *testing.T) {
			dir := t.TempDir()
			threeDays(t, dir)
			err := migrator{target: SchemaVersion, steps: steps, stopCommitAfter: stop}.run(config.Input{}, nil, MigrateOptions{Dir: dir})
			if !errors.Is(err, errStopped) {
				t.Fatalf("error %v, want the stop", err)
			}
			openFiles(t, dir, nil).Close()
			migrate(t, dir)
			st := readSplit(t, dir)
			if !reflect.DeepEqual(st.names, wantSt.names) {
				t.Errorf("files %v, want %v", st.names, wantSt.names)
			}
			checkWhole(t, st, want)
			noTmp(t, dir)
		})
	}
}

// TestSplitHandRestoredMixed: after a finished split, copy a mixed file
// back: if its range is contained in a later tagged file it is superseded
// and splitPending is false; a mixed file of a day with no tagged file is
// current, splitPending true, and the next Migrate splits it.
func TestSplitHandRestoredMixed(t *testing.T) {
	dir := t.TempDir()
	want := threeDays(t, dir)
	d := archDay - 3
	keep := filepath.Join(t.TempDir(), "kept.parquet")
	mixed := filepath.Join(dir, ArchiveDir, mixName(d, d, 1))
	b, err := os.ReadFile(mixed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keep, b, 0o600); err != nil {
		t.Fatal(err)
	}
	migrate(t, dir)
	// Put back by hand: superseded by the split's tagged files of d.
	if err := os.WriteFile(mixed, b, 0o600); err != nil {
		t.Fatal(err)
	}
	e := rawEngine(t)
	if p, err := e.splitPending(dir); err != nil || p {
		t.Errorf("pending %v, %v after a restored mixed file of a split day", p, err)
	}
	st := readSplit(t, dir)
	if !slices.Contains(st.names, mixName(d, d, 1)+" (superseded)") {
		t.Errorf("files %v, want the restored file superseded", st.names)
	}
	checkWhole(t, st, want)
	// A mixed file of a day with no tagged file is current.
	stage := t.TempDir()
	d9 := archDay - 9
	extra := rawed(append(tagRows(t, d9, 1, 1, false), tagRows(t, d9, 2, 1, true)...)...)
	s := openFiles(t, stage, nil)
	addSync(t, s, extra...)
	s.Close()
	exportMixed(t, stage, dir, false, mixFile{mixName(d9, d9, 1), daysIn(d9, d9)})
	if p, err := e.splitPending(dir); err != nil || !p {
		t.Errorf("pending %v, %v after a mixed file of an unsplit day", p, err)
	}
	migrate(t, dir)
	st = readSplit(t, dir)
	marksOf(marksOf(want, false, extra[0]), true, extra[1])
	checkWhole(t, st, want)
	noMixed(t, st)
	if p, err := e.splitPending(dir); err != nil || p {
		t.Errorf("pending %v, %v after the split", p, err)
	}
}

// TestMigrateV5Idempotent: a finished store: Migrate prints nothing and
// changes no file (names, mtimes).
func TestMigrateV5Idempotent(t *testing.T) {
	dir := t.TempDir()
	threeDays(t, dir)
	var out bytes.Buffer
	if err := Migrate(config.Input{}, nil, migrateOpts(dir, &out)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "(split)") || !strings.Contains(out.String(), "upgrade done") {
		t.Errorf("first run printed %q", out.String())
	}
	before := snapshot(t, dir)
	out.Reset()
	if err := Migrate(config.Input{}, nil, migrateOpts(dir, &out)); err != nil {
		t.Fatal(err)
	}
	if out.Len() > 0 {
		t.Errorf("printed %q", out.String())
	}
	if after := snapshot(t, dir); !reflect.DeepEqual(after, before) {
		t.Error("files changed")
	}
}

// TestSplitLowMemory: as TestMigrateV4WideArchiveLowMemory (256 MB engine,
// wide rows), through the split.
func TestSplitLowMemory(t *testing.T) {
	lowMemory(t, 256<<20)
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	base := time.Date(2025, 11, 22, 0, 0, 0, 0, time.UTC)
	const n = 90_000 // ~300 MB
	d := archDay - 1
	addSync(t, e, wideDay(t, n, d<<32+1, base.Add(500), 1500)...)
	addSync(t, e, tagRows(t, d, n+1, 2, true)...)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	// One mixed file of the day's rows: the app file's rows and the test
	// file's, as the earlier layout held them.
	app, test := filepath.Join(dir, ArchiveDir, archiveName(d, d, tagApp, 1)), filepath.Join(dir, ArchiveDir, archiveName(d, d, tagTest, 1))
	raw := rawEngine(t)
	if err := raw.exportParquet(raw.wc, archiveSelect([]string{app, test}), filepath.Join(dir, ArchiveDir, mixName(d, d, 1)), kvMetadata(SchemaVersion)); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{app, test} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	downgradeV4(t, dir)
	migrate(t, dir)
	var got, tests, bad int
	q := "SELECT count(DISTINCT _id), count(*) FILTER (WHERE _test), count(*) FILTER (WHERE _env IS DISTINCT FROM 'local/dev') FROM read_parquet(" +
		lit(filepath.Join(dir, ArchiveDir, "records-*.g2.parquet")) + ")"
	if err := raw.wc.QueryRowContext(bg, q).Scan(&got, &tests, &bad); err != nil {
		t.Fatal(err)
	}
	if got != n+2 || tests != 2 || bad != 0 {
		t.Errorf("%d rows (want %d), %d test (want 2), %d with a wrong _env", got, n+2, tests, bad)
	}
	noMixed(t, readSplit(t, dir))
}
