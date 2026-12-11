package duckstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// mergeWeek is the first day of the merge bucket before archDay's:
// mergeWeek … mergeWeek+6 are all at least two days before archDay.
const mergeWeek = (archDay/mergeBucketDays - 1) * mergeBucketDays

// openMerge opens a store keeping 60 days, with the default merge bound.
func openMerge(t *testing.T, dir string) *Engine {
	t.Helper()
	e, err := OpenFiles(config.Input{}, nil, FileOptions{Dir: dir, KeepDays: 60})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// dayRows are n log records of each of days, ids from first, and one of
// today (archDay), which stays hot.
func dayRows(t *testing.T, first, n int, days ...int) []record.Record {
	t.Helper()
	var out []record.Record
	for _, d := range days {
		for i := 0; i < n; i++ {
			out = append(out, withSeq(logRec(t, "s", "api", fmt.Sprintf(`,"n":%d`, d*100+first+i)), d<<32+first+i))
		}
	}
	return append(out, withSeq(logRec(t, "s", "api", `,"n":0`), archDay<<32+1))
}

// exportDays exports each of days as archiveDay does, with no merge.
func exportDays(t *testing.T, e *Engine, days ...int) {
	t.Helper()
	e.wmu.Lock()
	defer e.wmu.Unlock()
	for _, d := range days {
		if err := e.archiveDay(e.dest, d); err != nil {
			t.Fatal(err)
		}
	}
}

// mergeNow runs mergeArchives as archive() does, for today archDay.
func mergeNow(t *testing.T, e *Engine) {
	t.Helper()
	e.wmu.Lock()
	err := e.mergeArchives(archDay)
	e.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
}

// fileNames are the listed archives' names, oldest first.
func fileNames(e *Engine) []string {
	var out []string
	for _, f := range e.arch.files {
		out = append(out, filepath.Base(f.path))
	}
	return out
}

func days(first, last int) []int {
	var out []int
	for d := first; d <= last; d++ {
		out = append(out, d)
	}
	return out
}

// checkDistinct fails when the view reads an _id twice.
func checkDistinct(t *testing.T, e *Engine) {
	t.Helper()
	var n, distinct int
	if err := e.DB().QueryRow("SELECT count(*), count(DISTINCT _id) FROM all_records").Scan(&n, &distinct); err != nil || n != distinct {
		t.Errorf("rows %d, distinct ids %d (%v)", n, distinct, err)
	}
}

// weekMerged archives a week of single-day files in one pass, which merges
// them; it returns the view's sums before the archive.
func weekMerged(t *testing.T, e *Engine) string {
	t.Helper()
	addSync(t, e, dayRows(t, 1, 3, days(mergeWeek, mergeWeek+6)...)...)
	want := rowSums(t, e)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	return want
}

func TestMergeWeek(t *testing.T) {
	e := openMerge(t, t.TempDir())
	defer e.Close()
	want := weekMerged(t, e)
	names := fileNames(e)
	if len(names) != 1 || len(e.arch.files) != 1 {
		t.Fatalf("archives %v, want one merged file", names)
	}
	f := e.arch.files[0]
	if wantName := archiveName(mergeWeek, mergeWeek+6, tagApp, f.gen); names[0] != wantName {
		t.Errorf("merged file %s, want %s", names[0], wantName)
	}
	if got := rowSums(t, e); got != want {
		t.Errorf("after merge: %s, want %s", got, want)
	}
	if n := count(t, e); n != 22 || hotCount(t, e) != 1 {
		t.Errorf("records = %d (hot %d), want 22 (1)", n, hotCount(t, e))
	}
	checkDistinct(t, e)
}

func TestMergeRespectsBucket(t *testing.T) {
	e := openMerge(t, t.TempDir())
	defer e.Close()
	b := mergeWeek + mergeBucketDays
	addSync(t, e, dayRows(t, 1, 2, mergeWeek+5, mergeWeek+6, b, b+1)...)
	want := rowSums(t, e)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	names := fileNames(e)
	if len(e.arch.files) != 2 ||
		names[0] != archiveName(mergeWeek+5, mergeWeek+6, tagApp, e.arch.files[0].gen) ||
		names[1] != archiveName(b, b+1, tagApp, e.arch.files[1].gen) {
		t.Errorf("archives %v, want one merged file per bucket", names)
	}
	if got := rowSums(t, e); got != want {
		t.Errorf("after merge: %s, want %s", got, want)
	}
}

// TestMergeSkipsHotAndYesterday: a day with hot rows and yesterday's file
// stay single; either would otherwise merge with the bucket's other file.
func TestMergeSkipsHotAndYesterday(t *testing.T) {
	e := openMerge(t, t.TempDir())
	defer e.Close()
	b := mergeWeek + mergeBucketDays // archDay's bucket: b … archDay−1
	addSync(t, e, dayRows(t, 1, 2, b, b+1, archDay-1)...)
	exportDays(t, e, b, b+1, archDay-1)
	addSync(t, e, withSeq(logRec(t, "s", "api", `,"n":7`), (b+1)<<32+50))
	want := rowSums(t, e)
	mergeNow(t, e)
	for _, f := range e.arch.files {
		if f.first != f.last {
			t.Errorf("merged %s", filepath.Base(f.path))
		}
	}
	if len(e.arch.files) != 3 {
		t.Errorf("archives %v, want three single-day files", fileNames(e))
	}
	if got := rowSums(t, e); got != want {
		t.Errorf("after merge: %s, want %s", got, want)
	}
	// Once the late row is exported, b and b+1 merge; yesterday stays.
	exportDays(t, e, b+1)
	mergeNow(t, e)
	names := fileNames(e)
	if len(names) != 2 || names[0] != archiveName(b, b+1, tagApp, e.arch.files[0].gen) {
		t.Errorf("archives %v, want b…b+1 merged and yesterday alone", names)
	}
	if got := rowSums(t, e); got != want {
		t.Errorf("after the second merge: %s, want %s", got, want)
	}
}

func TestMergeRespectsBytes(t *testing.T) {
	e := openMerge(t, t.TempDir())
	defer e.Close()
	addSync(t, e, dayRows(t, 1, 2, mergeWeek, mergeWeek+1)...)
	exportDays(t, e, mergeWeek, mergeWeek+1)
	if len(e.arch.files) != 2 {
		t.Fatalf("archives %v, want two", fileNames(e))
	}
	both := e.arch.files[0].bytes + e.arch.files[1].bytes
	e.files.MergeBytes = both - 1
	mergeNow(t, e)
	if len(e.arch.files) != 2 {
		t.Errorf("MergeBytes %d < %d: archives %v, want both kept", both-1, both, fileNames(e))
	}
	e.files.MergeBytes = both
	mergeNow(t, e)
	if len(e.arch.files) != 1 {
		t.Errorf("MergeBytes %d: archives %v, want one merged", both, fileNames(e))
	}
}

// TestMergeByTag: the app and test files of a week merge into one app and
// one test file.
func TestMergeByTag(t *testing.T) {
	e := openMerge(t, t.TempDir())
	defer e.Close()
	for _, d := range []int{mergeWeek, mergeWeek + 1} {
		addSync(t, e, tagRows(t, d, 1, 3, false)...)
		addSync(t, e, tagRows(t, d, 10, 2, true)...)
	}
	addSync(t, e, withSeq(logRec(t, "s", "api", ``), archDay<<32+1))
	want := rowSums(t, e)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range e.arch.files {
		if f.first != mergeWeek || f.last != mergeWeek+1 {
			t.Errorf("unexpected archive %s", filepath.Base(f.path))
		}
		n, tests := fileRows(t, e, f.path)
		if f.tag == tagApp && (n != 6 || tests != 0) || f.tag == tagTest && (n != 4 || tests != 4) {
			t.Errorf("%s: %d rows, %d test", filepath.Base(f.path), n, tests)
		}
		got[f.tag] = true
	}
	if len(e.arch.files) != 2 || !got[tagApp] || !got[tagTest] {
		t.Errorf("archives %v, want one merged app file and one merged test file", fileNames(e))
	}
	if got := rowSums(t, e); got != want {
		t.Errorf("after merge: %s, want %s", got, want)
	}
	checkDistinct(t, e)
}

// TestMergeBlockedByMixed: a week holding a current mixed file merges
// nothing, of either tag.
func TestMergeBlockedByMixed(t *testing.T) {
	dir := t.TempDir()
	e := openMerge(t, dir)
	days := []int{mergeWeek, mergeWeek + 1, mergeWeek + 2}
	for _, d := range days {
		addSync(t, e, tagRows(t, d, 1, 3, false)...)
		addSync(t, e, tagRows(t, d, 10, 2, true)...)
	}
	addSync(t, e, withSeq(logRec(t, "s", "api", ``), archDay<<32+1))
	want := rowSums(t, e)
	exportDays(t, e, days...)
	// The last day's app file becomes a mixed file, as an earlier version
	// wrote it (it holds only app rows here; the name is what counts).
	var app archiveFile
	for _, f := range e.arch.files {
		if f.first == mergeWeek+2 && f.tag == tagApp {
			app = f
		}
	}
	e.Close()
	mixed := filepath.Join(dir, ArchiveDir, archiveName(app.first, app.last, "", app.gen))
	if err := os.Rename(app.path, mixed); err != nil {
		t.Fatal(err)
	}
	e = openMerge(t, dir)
	defer e.Close()
	before := fileNames(e)
	if len(before) != 6 {
		t.Fatalf("archives %v, want six single-day files", before)
	}
	mergeNow(t, e)
	if got := fileNames(e); !slices.Equal(got, before) {
		t.Errorf("archives %v, want %v kept", got, before)
	}
	if got := rowSums(t, e); got != want {
		t.Errorf("after merge: %s, want %s", got, want)
	}
}

// TestMergeLateRowsForMergedDay: late rows for a day already merged go to
// a single-day file beside the merged one, read once; the next merge folds
// them in.
func TestMergeLateRowsForMergedDay(t *testing.T) {
	e := openMerge(t, t.TempDir())
	defer e.Close()
	weekMerged(t, e)
	late := mergeWeek + 3
	addSync(t, e,
		withSeq(logRec(t, "s", "api", `,"n":-1`), late<<32+50),
		withSeq(logRec(t, "s", "api", `,"n":-2`), late<<32+51))
	want := rowSums(t, e)
	if n := count(t, e); n != 24 {
		t.Errorf("late rows hot: %d records, want 24", n)
	}
	exportDays(t, e, late)
	if f := dayFiles(t, e.files.Dir, late); len(f) != 1 || len(e.arch.files) != 2 {
		t.Errorf("late day's files %v, archives %v: want a single-day file beside the merged one", f, fileNames(e))
	}
	if got := rowSums(t, e); got != want {
		t.Errorf("after export: %s, want %s", got, want)
	}
	checkDistinct(t, e)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if names := fileNames(e); len(names) != 1 || names[0] != archiveName(mergeWeek, mergeWeek+6, tagApp, e.arch.files[0].gen) {
		t.Errorf("archives %v, want the late file merged", names)
	}
	if got := rowSums(t, e); got != want {
		t.Errorf("after the next merge: %s, want %s", got, want)
	}
	checkDistinct(t, e)
}

// TestMergeCrashKeepsOneCopy: a merge stopped after publishing its file
// (stop 1, 2) or after the view swap (stop 3) reads every row once, before
// and after a reopen; the next archive pass finishes the merge.
func TestMergeCrashKeepsOneCopy(t *testing.T) {
	for _, stop := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(stop), func(t *testing.T) {
			dir := t.TempDir()
			e := openMerge(t, dir)
			addSync(t, e, dayRows(t, 1, 3, days(mergeWeek, mergeWeek+6)...)...)
			exportDays(t, e, days(mergeWeek, mergeWeek+6)...)
			want := rowSums(t, e)
			e.wmu.Lock()
			e.stopCommitAfter = stop
			err := e.mergeArchives(archDay)
			e.stopCommitAfter = 0
			e.wmu.Unlock()
			if !errors.Is(err, errStopped) {
				t.Fatalf("merge: %v, want errStopped", err)
			}
			if got := rowSums(t, e); got != want {
				t.Errorf("before reopen: %s, want %s", got, want)
			}
			e.Close()
			e = openMerge(t, dir)
			defer e.Close()
			if got := rowSums(t, e); got != want {
				t.Errorf("after reopen: %s, want %s", got, want)
			}
			checkDistinct(t, e)
			if j, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "commit-*")); len(j) != 0 {
				t.Errorf("journals left: %v", j)
			}
			if err := e.Archive(archDay); err != nil {
				t.Fatal(err)
			}
			if names := fileNames(e); len(names) != 1 {
				t.Errorf("archives %v, want one merged file", names)
			}
			if got := rowSums(t, e); got != want {
				t.Errorf("after the next archive: %s, want %s", got, want)
			}
		})
	}
}

// TestExpiryHidesStraddlingMerged: a merged file whose first days fall
// before the cutoff stays, and the view leaves those days out.
func TestExpiryHidesStraddlingMerged(t *testing.T) {
	dir := t.TempDir()
	e, err := OpenFiles(config.Input{}, nil, FileOptions{Dir: dir, KeepDays: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	weekMerged(t, e)
	if len(e.arch.files) != 1 {
		t.Fatalf("archives %v, want one merged file", fileNames(e))
	}
	merged := e.arch.files[0].path
	// The cutoff lands on mergeWeek+3: three of the file's days expire.
	if err := e.Archive(mergeWeek + 3 + 10); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(fileNames(e), filepath.Base(merged)) {
		t.Errorf("archives %v, want the merged file kept", fileNames(e))
	}
	var n, early int
	if err := e.DB().QueryRow(fmt.Sprintf("SELECT count(*), count(*) FILTER (WHERE _id < %d) FROM all_records", int64(mergeWeek+3)<<32)).Scan(&n, &early); err != nil {
		t.Fatal(err)
	}
	if n != 13 || early != 0 { // 4 days × 3 + archDay's
		t.Errorf("records = %d (%d expired), want 13 (0)", n, early)
	}
}

// TestNoMergeKeepsFiles: with NoMerge (the text upgrade's archive pass) the
// week stays in single-day files.
func TestNoMergeKeepsFiles(t *testing.T) {
	e, err := OpenFiles(config.Input{}, nil, FileOptions{Dir: t.TempDir(), KeepDays: 60, NoMerge: true})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	weekMerged(t, e)
	if len(e.arch.files) != 7 {
		t.Errorf("archives %v, want seven single-day files", fileNames(e))
	}
}
