package duckstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/config"
)

func TestArchiveNameRoundTrip(t *testing.T) {
	const prod = "0123456789ab" // an earlier version's producer key
	for _, c := range []struct {
		first, last    int
		tag            string
		legacyProducer bool
		gen            int
		name           string
	}{
		{archDay, archDay, tagApp, false, 4, "records-2025-11-23.app.g4.parquet"},
		{archDay, archDay + 6, tagTest, false, 12, "records-2025-11-23_2025-11-29.test.g12.parquet"},
		{archDay, archDay, "", false, 4, "records-2025-11-23.g4.parquet"},
		{archDay, archDay + 6, "", false, 12, "records-2025-11-23_2025-11-29.g12.parquet"},
		{archDay, archDay, "", true, 7, "records-2025-11-23." + prod + ".g7.parquet"},
		{archDay, archDay, "", false, 0, "records-2025-11-23.parquet"},
	} {
		if !c.legacyProducer {
			if got := archiveName(c.first, c.last, c.tag, c.gen); got != c.name {
				t.Errorf("archiveName = %q, want %q", got, c.name)
			}
		}
		first, last, tag, legacy, gen, _, ok := parseArchiveName(c.name)
		if !ok || first != c.first || last != c.last || tag != c.tag || legacy != c.legacyProducer || gen != c.gen {
			t.Errorf("parseArchiveName(%q) = %d %d %q %v %d %v", c.name, first, last, tag, legacy, gen, ok)
		}
	}
	if tagOf(true) != tagTest || tagOf(false) != tagApp {
		t.Errorf("tagOf: %q %q", tagOf(true), tagOf(false))
	}
	for _, bad := range []string{
		"records-2025-11-23.parquet.tmp", "records-2025-11-23.g0.parquet", "records-2025-11-23.g04.parquet",
		"records-2025-11-23.abc.g4.parquet", "records-2025-11-23.App.g4.parquet", "records-2025-11-23.app.parquet",
		"records-2025-11-23_2025-11-22.g4.parquet",
		"records-2025-11-23_2025-11-29.parquet", "records-x.g1.parquet", "other.parquet", "commit-4.json",
	} {
		if _, _, _, _, _, _, ok := parseArchiveName(bad); ok {
			t.Errorf("parseArchiveName(%q) accepted", bad)
		}
	}
}

// rowSums is the view's count, _id sum and xor-hash of _raw.
func rowSums(t *testing.T, e *Engine) string {
	t.Helper()
	var n, sum, h any
	if err := e.DB().QueryRow("SELECT count(*), sum(_id), bit_xor(hash(_raw)) FROM all_records").Scan(&n, &sum, &h); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(n, sum, h)
}

// dayFiles are the names of the archives (and anything else) of day in dir.
func dayFiles(t *testing.T, dir string, day int) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, ArchiveDir, archivePrefix+dayName(day)+"*"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range m {
		m[i] = filepath.Base(m[i])
	}
	return m
}

// lateDay archives archDay−1 once (one file), then adds late rows for it,
// so the next export of the day replaces that file.
func lateDay(t *testing.T, dir string) *Engine {
	t.Helper()
	e := openFiles(t, dir, nil)
	twoDays(t, e)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	addSync(t, e,
		withSeq(logRec(t, "s", "api", `,"n":4`), (archDay-1)<<32+3),
		withSeq(logRec(t, "s", "api", `,"n":5`), (archDay-1)<<32+4))
	return e
}

// crashCommit stops a commit of the late day at stop, reopens, and checks
// the view reads every row once and the day has one generation's files.
func crashCommit(t *testing.T, stop int, run func(e *Engine) error) {
	dir := t.TempDir()
	e := lateDay(t, dir)
	want := rowSums(t, e)
	e.wmu.Lock()
	e.stopCommitAfter = stop
	err := run(e)
	e.stopCommitAfter = 0
	e.wmu.Unlock()
	if !errors.Is(err, errStopped) {
		t.Fatalf("commit: %v, want errStopped", err)
	}
	if got := rowSums(t, e); got != want {
		t.Errorf("before reopen: %s, want %s", got, want)
	}
	e.Close()
	e = openFiles(t, dir, nil)
	defer e.Close()
	if got := rowSums(t, e); got != want {
		t.Errorf("after reopen: %s, want %s", got, want)
	}
	gens := map[string]bool{}
	for _, name := range dayFiles(t, dir, archDay-1) {
		_, _, _, _, g, _, ok := parseArchiveName(name)
		if !ok {
			t.Errorf("stray file %s", name)
		}
		gens[fmt.Sprint(g)] = true
	}
	if len(gens) != 1 {
		t.Errorf("day files %v: want one generation", dayFiles(t, dir, archDay-1))
	}
	if j, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "commit-*")); len(j) != 0 {
		t.Errorf("journals left: %v", j)
	}
	// The next export folds the rows still hot in, each once.
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if got := rowSums(t, e); got != want || hotCount(t, e) != 1 {
		t.Errorf("after re-export: %s (hot %d), want %s", got, hotCount(t, e), want)
	}
}

// TestCommitCrashAfterFirstRename: a commit of two files stopped with one
// published is undone at the next open; what it replaced is still whole.
func TestCommitCrashAfterFirstRename(t *testing.T) {
	crashCommit(t, 1, func(e *Engine) error {
		day := archDay - 1
		lo, hi := int64(day)<<32, int64(day+1)<<32
		p := e.dest
		src := fmt.Sprintf("SELECT %s FROM %s WHERE _id >= %d AND _id < %d", columnList(), p.ref(), lo, hi) +
			" UNION ALL " + archiveSelect([]string{e.arch.files[0].path}) + " WHERE _id NOT IN (SELECT _id FROM " + p.ref() + ")"
		mid := lo + 3
		g := e.nextGen()
		out := []newFile{
			{name: archiveName(day, day, tagApp, g), src: fmt.Sprintf("SELECT * FROM (%s) WHERE _id < %d", src, mid)},
			{name: archiveName(day, day, tagTest, g), src: fmt.Sprintf("SELECT * FROM (%s) WHERE _id >= %d", src, mid)},
		}
		return e.commit(out, e.arch.files[:1], lo, hi)
	})
}

func TestCommitCrashAfterAllRenames(t *testing.T) {
	crashCommit(t, 2, func(e *Engine) error { return e.archiveDay(e.dest, archDay-1) })
}

func TestCommitCrashAfterSwap(t *testing.T) {
	crashCommit(t, 3, func(e *Engine) error { return e.archiveDay(e.dest, archDay-1) })
}

// TestCommitJournalSurvivesReplace: a commit whose replaced file outlives
// it (here: stopped after the swap) keeps its journal; a later commit in
// the same session replaces its file; the next open still finishes it, so
// the old file isn't read beside the new one.
func TestCommitJournalSurvivesReplace(t *testing.T) {
	dir := t.TempDir()
	e := lateDay(t, dir)
	e.wmu.Lock()
	e.stopCommitAfter = 3
	err := e.archiveDay(e.dest, archDay-1)
	e.stopCommitAfter = 0
	e.wmu.Unlock()
	if !errors.Is(err, errStopped) {
		t.Fatalf("commit: %v, want errStopped", err)
	}
	addSync(t, e, withSeq(logRec(t, "s", "api", `,"n":6`), (archDay-1)<<32+5))
	want := rowSums(t, e)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	e.Close()
	e = openFiles(t, dir, nil)
	defer e.Close()
	if got := rowSums(t, e); got != want {
		t.Errorf("after reopen: %s, want %s (files %v)", got, want, dayFiles(t, dir, archDay-1))
	}
	if f := dayFiles(t, dir, archDay-1); len(f) != 1 {
		t.Errorf("day files %v, want one", f)
	}
}

// TestCommitOverlappingOutputsRefused: two files of one commit holding the
// same _id publish nothing.
func TestCommitOverlappingOutputsRefused(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	twoDays(t, e)
	want := rowSums(t, e)
	day := archDay - 1
	lo, hi := int64(day)<<32, int64(day+1)<<32
	e.wmu.Lock()
	src := fmt.Sprintf("SELECT %s FROM %s WHERE _id >= %d AND _id < %d", columnList(), e.dest.ref(), lo, hi)
	g := e.nextGen()
	err := e.commit([]newFile{{name: archiveName(day, day, tagApp, g), src: src},
		{name: archiveName(day, day, tagTest, g), src: src}}, nil, lo, hi)
	e.wmu.Unlock()
	if err == nil {
		t.Fatal("overlapping outputs published")
	}
	if f, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "*")); len(f) != 0 {
		t.Errorf("files left: %v", f)
	}
	if got := rowSums(t, e); got != want || hotCount(t, e) != 3 {
		t.Errorf("view %s (hot %d), want %s (3)", got, hotCount(t, e), want)
	}
}

// TestCommitRefusesDuplicateIds: a source holding one _id twice publishes
// one row for it.
func TestCommitRefusesDuplicateIds(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	twoDays(t, e)
	want := rowSums(t, e)
	day := archDay - 1
	lo, hi := int64(day)<<32, int64(day+1)<<32
	e.wmu.Lock()
	src := fmt.Sprintf("SELECT %s FROM %s WHERE _id >= %d AND _id < %d", columnList(), e.dest.ref(), lo, hi)
	name := archiveName(day, day, tagApp, e.nextGen())
	err := e.commit([]newFile{{name: name, src: src + " UNION ALL " + src + " AND _id = " + fmt.Sprint(lo+1)}}, nil, lo, hi)
	e.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var n, distinct int
	path := filepath.Join(dir, ArchiveDir, name)
	if err := e.DB().QueryRow("SELECT count(*), count(DISTINCT _id) FROM read_parquet("+lit(path)+")").Scan(&n, &distinct); err != nil {
		t.Fatal(err)
	}
	if n != 2 || distinct != 2 {
		t.Errorf("file holds %d rows, %d ids; want 2, 2", n, distinct)
	}
	if got := rowSums(t, e); got != want {
		t.Errorf("view %s, want %s", got, want)
	}
}

// TestLegacyArchiveName: an archive under the old name (no gen, no commit
// metadata) is read, and the next export of its day replaces it.
func TestLegacyArchiveName(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	twoDays(t, e)
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	e.Close()
	cur := archivePath(dir, archDay-1)
	legacy := filepath.Join(dir, ArchiveDir, "records-"+dayName(archDay-1)+".parquet")
	r := rawEngine(t)
	if err := r.exec("COPY (SELECT * FROM read_parquet(" + lit(cur) + ")) TO " + lit(legacy) + " (FORMAT parquet" + kvMetadata(SchemaVersion) + ")"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cur); err != nil {
		t.Fatal(err)
	}
	e = openFiles(t, dir, nil)
	defer e.Close()
	if n := count(t, e); n != 3 {
		t.Fatalf("records = %d, want 3", n)
	}
	addSync(t, e, withSeq(logRec(t, "s", "api", ``), (archDay-1)<<32+3))
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	files := dayFiles(t, dir, archDay-1)
	if len(files) != 1 || !strings.Contains(files[0], ".g") {
		t.Errorf("day files %v, want one .g<N> file", files)
	}
	if n := count(t, e); n != 4 || hotCount(t, e) != 1 {
		t.Errorf("records = %d (hot %d), want 4 (1)", n, hotCount(t, e))
	}
}

func TestExpiryKeepsDays(t *testing.T) {
	dir := t.TempDir()
	e, err := OpenFiles(config.Input{}, nil, FileOptions{Dir: dir, KeepDays: 60})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	addSync(t, e,
		withSeq(logRec(t, "s", "api", ``), (archDay-61)<<32+1),
		withSeq(logRec(t, "s", "api", ``), (archDay-60)<<32+1),
		withSeq(logRec(t, "s", "api", ``), (archDay-59)<<32+1))
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if f := dayFiles(t, dir, archDay-59); len(f) != 1 {
		t.Errorf("59 days old: %v, want kept", f)
	}
	if f := dayFiles(t, dir, archDay-60); len(f) != 1 {
		t.Errorf("60 days old (the cutoff): %v, want kept", f)
	}
	if f := dayFiles(t, dir, archDay-61); len(f) != 0 {
		t.Errorf("61 days old: %v, want gone", f)
	}
	if n := count(t, e); n != 2 {
		t.Errorf("records = %d, want 2", n)
	}
}

// TestExpiryHidesDaysBeforeCutoff: a file spanning the cutoff stays, and
// the view leaves out its expired days.
func TestExpiryHidesDaysBeforeCutoff(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil) // KeepDays 3
	defer e.Close()
	addSync(t, e,
		withSeq(logRec(t, "s", "api", ``), (archDay-5)<<32+1),
		withSeq(logRec(t, "s", "api", ``), (archDay-1)<<32+1))
	e.wmu.Lock()
	lo, hi := int64(archDay-5)<<32, int64(archDay)<<32
	src := fmt.Sprintf("SELECT %s FROM %s WHERE _id >= %d AND _id < %d", columnList(), e.dest.ref(), lo, hi)
	err := e.commit([]newFile{{name: archiveName(archDay-5, archDay-1, tagApp, e.nextGen()), src: src}}, nil, lo, hi)
	e.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, e); n != 2 {
		t.Fatalf("before expiry: %d records, want 2", n)
	}
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if n := count(t, e); n != 1 || len(e.arch.files) != 1 {
		t.Errorf("after expiry: %d records in %d files, want 1 in 1", n, len(e.arch.files))
	}
}

// TestCommitKeepsJournalWhenRemovalSyncFails: when the folder sync after
// removing the replaced files fails, their removal may not reach the disk;
// the journal stays, so a replaced file that comes back is removed at the
// next open rather than read next to its replacement.
func TestCommitKeepsJournalWhenRemovalSyncFails(t *testing.T) {
	dir := t.TempDir()
	e := lateDay(t, dir)
	defer e.Close()
	e.wmu.Lock()
	e.failReplaceSync = true
	err := e.archiveDay(e.dest, archDay-1)
	e.failReplaceSync = false
	e.wmu.Unlock()
	if err == nil {
		t.Fatal("commit succeeded with a failed sync")
	}
	if j, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "commit-*")); len(j) != 1 {
		t.Errorf("journals %v, want the commit's kept", j)
	}
}

// TestCommitRefusesUntagged: a commit never publishes a mixed (untagged)
// file; nothing is written and the hot rows stay.
func TestCommitRefusesUntagged(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	twoDays(t, e)
	day := archDay - 1
	lo, hi := int64(day)<<32, int64(day+1)<<32
	e.wmu.Lock()
	src := fmt.Sprintf("SELECT %s FROM %s WHERE _id >= %d AND _id < %d", columnList(), e.dest.ref(), lo, hi)
	g := e.nextGen()
	var errs []error
	// Untagged, and an earlier version's producer name.
	for _, tag := range []string{"", "0123456789ab"} {
		errs = append(errs, e.commit([]newFile{{name: archiveName(day, day, tag, g), src: src}}, nil, lo, hi))
	}
	e.wmu.Unlock()
	for i, err := range errs {
		if err == nil {
			t.Fatalf("untagged file %d published", i)
		}
	}
	if f, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "*")); len(f) != 0 {
		t.Errorf("files left: %v", f)
	}
	if hotCount(t, e) != 3 {
		t.Errorf("hot rows %d, want 3", hotCount(t, e))
	}
}

func TestImportArchiveNameRoundTrip(t *testing.T) {
	name := importArchiveName(archDay, tagTest, 7)
	if want := "records-2025-11-23.test.i7.parquet"; name != want {
		t.Errorf("importArchiveName = %q, want %q", name, want)
	}
	first, last, tag, legacy, gen, imported, ok := parseArchiveName(name)
	if !ok || first != archDay || last != archDay || tag != tagTest || legacy || gen != 7 || !imported {
		t.Errorf("parseArchiveName(%q) = %d %d %q %v %d %v %v", name, first, last, tag, legacy, gen, imported, ok)
	}
	if _, _, _, _, _, imported, _ := parseArchiveName(archiveName(archDay, archDay, tagTest, 7)); imported {
		t.Error("a .g name reads as imported")
	}
	for _, bad := range []string{
		"records-2025-11-23_2025-11-24.test.i7.parquet", "records-2025-11-23.i7.parquet",
		"records-2025-11-23.app.i0.parquet", "records-2025-11-23.app.i07.parquet",
		"records-2025-11-23.0123456789ab.i7.parquet",
	} {
		if _, _, _, _, _, _, ok := parseArchiveName(bad); ok {
			t.Errorf("parseArchiveName(%q) accepted", bad)
		}
	}
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	if err := os.MkdirAll(e.archiveDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.archiveDir(), name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.wmu.Lock()
	defer e.wmu.Unlock()
	if g := e.nextGen(); g != 8 {
		t.Errorf("nextGen = %d, want 8", g)
	}
	// Only a publish writes an import file.
	_, err := e.writeCommit([]newFile{{name: importArchiveName(archDay, tagApp, 9), src: "SELECT 1"}}, &commitMeta{})
	if err == nil || !strings.Contains(err.Error(), "bad file name") {
		t.Errorf("writeCommit of an import name: %v, want it refused", err)
	}
}
