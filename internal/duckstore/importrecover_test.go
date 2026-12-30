package duckstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// recoverRows are the rows the crash tests import: app and test rows on two
// days, so a publish writes four import files.
func recoverRows(t *testing.T) []record.Record {
	t.Helper()
	var recs []record.Record
	for _, d := range []int{archDay, archDay + 1} {
		recs = append(recs, tagRows(t, d, 1, 30, false)...)
		recs = append(recs, tagRows(t, d, 100, 20, true)...)
	}
	return recs
}

// partTallies are the _fields and _instances n sums of scratch part n.
func partTallies(t *testing.T, e *Engine, n string) (fields, inst int) {
	t.Helper()
	return queryInt(t, e, "SELECT coalesce(sum(n), 0) FROM import_"+n+".main._fields"),
		queryInt(t, e, "SELECT coalesce(sum(n), 0) FROM import_"+n+".main._instances")
}

// crashPublish imports recs, then publishes the part with stop set up by
// arm and closes e as a crash would (no closeImports, no checkpoint).
func crashPublish(t *testing.T, dir string, recs []record.Record, arm func(e *Engine)) (fields, inst int) {
	t.Helper()
	e := openFiles(t, dir, nil)
	mustImport(t, e, recs)
	ip := takeOpen(t, e)
	fields, inst = partTallies(t, e, "1")
	arm(e)
	if err := e.publishImport(ip); !errors.Is(err, errStopped) {
		t.Fatalf("publish: %v, want it stopped", err)
	}
	e.close(nil)
	return fields, inst
}

// checkTallies checks the database file holds the part's tallies once, and
// all_fields reads them once. The tally across every part is the view
// all_fields, not _fields.
func checkTallies(t *testing.T, e *Engine, fields, inst int) {
	t.Helper()
	if n := queryInt(t, e, "SELECT coalesce(sum(n), 0) FROM all_fields"); n != fields {
		t.Errorf("all_fields sums %d, want %d", n, fields)
	}
	if n := queryInt(t, e, "SELECT coalesce(sum(n), 0) FROM loghorn_db.main._instances"); n != inst {
		t.Errorf("loghorn_db._instances sums %d, want %d", n, inst)
	}
}

// checkFinished checks nothing of a publish is left: no scratch file,
// journal, marker or temporary.
func checkFinished(t *testing.T, e *Engine, dir string) {
	t.Helper()
	if s := scratchNames(t, dir); len(s) != 0 {
		t.Errorf("duckdb-import/ holds %v", s)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "commit-*")); len(m) != 0 {
		t.Errorf("journals remain: %v", m)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "*.parquet.tmp")); len(m) != 0 {
		t.Errorf("temporaries remain: %v", m)
	}
	if n := queryInt(t, e, "SELECT count(*) FROM loghorn_db.main._meta WHERE key LIKE 'import-applied:%'"); n != 0 {
		t.Errorf("%d import-applied markers remain", n)
	}
}

// TestImportCrashAtEveryStep: a crash at any point of a publish is finished
// or undone at the next open, and the next publish (at Close) finishes the
// rest: every row read once, the tallies counted once (Review Focus 4).
func TestImportCrashAtEveryStep(t *testing.T) {
	cases := []struct {
		name string
		arm  func(e *Engine)
	}{
		{"export", func(e *Engine) { e.afterImportExport = func() error { return errStopped } }},
	}
	for k := 1; k <= 6; k++ {
		cases = append(cases, struct {
			name string
			arm  func(e *Engine)
		}{"hook" + string(rune('0'+k)), func(e *Engine) { e.stopImportAfter = k }})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			recs := recoverRows(t)
			fields, inst := crashPublish(t, dir, recs, tc.arm)

			e := openFiles(t, dir, nil)
			rowsOnce(t, e, len(recs))
			if n := queryInt(t, e, "SELECT coalesce(sum(n), 0) FROM all_fields"); n != fields {
				t.Errorf("after reopen: all_fields sums %d, want %d", n, fields)
			}
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}

			e = openFiles(t, dir, nil)
			defer e.Close()
			rowsOnce(t, e, len(recs))
			checkTallies(t, e, fields, inst)
			checkFinished(t, e, dir)
			if n := len(importFiles(t, dir)); n != 4 {
				t.Errorf("%d import files, want 4", n)
			}
		})
	}
}

// TestImportRecoveryBeforeInstancesRebuild: recovery adds a published
// part's _instances before EnsureInstances rebuilds them from the records,
// so the rebuild counts them once.
func TestImportRecoveryBeforeInstancesRebuild(t *testing.T) {
	dir := t.TempDir()
	recs := recoverRows(t)
	_, inst := crashPublish(t, dir, recs, func(e *Engine) {
		e.stopImportAfter = 3
		e.wmu.Lock()
		defer e.wmu.Unlock()
		if err := e.unstampInstances(fileAlias); err != nil {
			t.Fatal(err)
		}
	})
	e := openFiles(t, dir, nil)
	defer e.Close()
	if err := e.EnsureInstances(nil); err != nil {
		t.Fatal(err)
	}
	if n := queryInt(t, e, "SELECT coalesce(sum(n), 0) FROM loghorn_db.main._instances"); n != inst {
		t.Errorf("loghorn_db._instances sums %d, want %d", n, inst)
	}
	rowsOnce(t, e, len(recs))
	checkFinished(t, e, dir)
}

// TestImportScratchAttachFailsOpen: a scratch file that can't be attached
// fails the open, naming it (Review Focus 5): its ids are never reused.
func TestImportScratchAttachFailsOpen(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	mustImport(t, e, tagRows(t, archDay, 1, 3, false))
	e.close(nil)
	scratch := filepath.Join(dir, ImportDir, "import-1.duckdb")
	os.Remove(scratch + ".wal")
	if err := os.WriteFile(scratch, []byte(strings.Repeat("not a database ", 1000)), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := OpenFiles(config.Input{}, nil, FileOptions{Dir: dir, KeepDays: 3})
	if err == nil {
		e.Close()
		t.Fatal("open succeeded over a damaged scratch file")
	}
	if !strings.Contains(err.Error(), "import-1.duckdb") {
		t.Errorf("open: %v, want it to name import-1.duckdb", err)
	}
}

// TestImportJournalWithScratchGone: a crash after step 4 deleted the
// scratch file leaves the journal and the marker; the next open finishes.
func TestImportJournalWithScratchGone(t *testing.T) {
	dir := t.TempDir()
	recs := recoverRows(t)
	fields, inst := crashPublish(t, dir, recs, func(e *Engine) { e.stopImportAfter = 5 })
	if m, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "commit-*.json")); len(m) != 1 {
		t.Fatalf("journals %v, want one", m)
	}
	e := openFiles(t, dir, nil)
	defer e.Close()
	rowsOnce(t, e, len(recs))
	checkTallies(t, e, fields, inst)
	checkFinished(t, e, dir)
}

// TestImportScratchIdsSeedMaxSeq: an unpublished part's ids count for
// MaxSeq after a reopen, and its number is not given out again.
func TestImportScratchIdsSeedMaxSeq(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	mustImport(t, e, tagRows(t, archDay, 8991, 10, false))
	e.close(nil)
	e = openFiles(t, dir, nil)
	defer e.Close()
	if n, err := e.MaxSeq(archDay); err != nil || n < 9000 {
		t.Errorf("MaxSeq = %d, %v; want >= 9000", n, err)
	}
	e.impMu.Lock()
	next := e.impNext
	e.impMu.Unlock()
	if next < 2 {
		t.Errorf("impNext = %d after re-attaching import-1, want >= 2", next)
	}
	mustImport(t, e, tagRows(t, archDay, 9001, 1, false))
	names := strings.Join(scratchNames(t, dir), " ")
	if !strings.Contains(names, "import-1.duckdb") || !strings.Contains(names, "import-2.duckdb") {
		t.Errorf("duckdb-import/ holds %s, want import-1 and import-2", names)
	}
	rowsOnce(t, e, 11)
}

// TestImportUnpublishedPartReadAfterReopen: a part a crash left with no
// journal is read at once after the reopen, and published once idle.
func TestImportUnpublishedPartReadAfterReopen(t *testing.T) {
	old := defaultImportIdle
	defaultImportIdle = 500 * time.Millisecond
	t.Cleanup(func() { defaultImportIdle = old })
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	mustImport(t, e, tagRows(t, archDay, 1, 7, false))
	e.close(nil)
	e = openFiles(t, dir, nil)
	defer e.Close()
	if n := scratchFiles(t, dir); n != 1 {
		t.Errorf("%d scratch files after reopen, want 1", n)
	}
	rowsOnce(t, e, 7)
	waitFor(t, 10*time.Second, "the re-attached part published", func() bool {
		// The scratch file goes after the marker is written, the marker
		// last (step 4): wait for both gone. Import files appear at step 2,
		// before the marker exists, so they alone prove nothing.
		return len(scratchNames(t, dir)) == 0 && len(importFiles(t, dir)) == 1 &&
			queryInt(t, e, "SELECT count(*) FROM loghorn_db.main._meta WHERE key LIKE 'import-applied:%'") == 0
	})
	rowsOnce(t, e, 7)
	checkFinished(t, e, dir)
}
