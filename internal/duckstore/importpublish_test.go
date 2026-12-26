package duckstore

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// takeOpen takes e's open import part from the sink, closed, so a test can
// publish it itself (it is not pending, so no publisher touches it).
func takeOpen(t *testing.T, e *Engine) *importPart {
	t.Helper()
	e.impMu.Lock()
	k := e.imp
	e.impMu.Unlock()
	if k == nil {
		t.Fatal("no import sink")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	ip := k.open
	if ip == nil {
		t.Fatal("no open import part")
	}
	ip.closed = true
	k.open = nil
	return ip
}

// scratchNames are the entries of dir's duckdb-import/ folder.
func scratchNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(dir, ImportDir))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, en := range ents {
		out = append(out, en.Name())
	}
	return out
}

// scratchFiles counts dir's scratch files (import-<n>.duckdb, no WAL).
func scratchFiles(t *testing.T, dir string) int {
	n := 0
	for _, s := range scratchNames(t, dir) {
		if strings.HasSuffix(s, ".duckdb") {
			n++
		}
	}
	return n
}

// importFiles are the import files in dir's archive folder.
func importFiles(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, ArchiveDir, archivePrefix+"*.i*.parquet"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// rowsOnce checks all_records has want rows, each _id once.
func rowsOnce(t *testing.T, e *Engine, want int) {
	t.Helper()
	var n, distinct int
	if err := e.DB().QueryRow("SELECT count(*), count(DISTINCT _id) FROM all_records").Scan(&n, &distinct); err != nil {
		t.Fatal(err)
	}
	if n != want || distinct != want {
		t.Errorf("all_records: %d rows, %d distinct ids, want %d", n, distinct, want)
	}
}

func publish(t *testing.T, e *Engine, ip *importPart) {
	t.Helper()
	if err := e.publishImport(ip); err != nil {
		t.Fatal(err)
	}
}

func TestPublishMovesRowsToImportFiles(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	recs := tagRows(t, archDay, 1, 1000, true)
	for i := range recs {
		if i%2 == 1 {
			recs[i].AppKey = "b"
		}
	}
	mustImport(t, e, recs)
	ip := takeOpen(t, e)
	fieldsN := queryInt(t, e, "SELECT sum(n) FROM import_1.main._fields")
	instN := queryInt(t, e, "SELECT sum(n) FROM import_1.main._instances")
	publish(t, e, ip)

	rowsOnce(t, e, 1000)
	if m, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, archivePrefix+dayName(archDay)+".test.i*.parquet")); len(m) != 1 {
		t.Errorf("import files of the day %v, want one", m)
	}
	if s := scratchNames(t, dir); len(s) != 0 {
		t.Errorf("duckdb-import/ holds %v", s)
	}
	if n := queryInt(t, e, "SELECT coalesce(sum(n), 0) FROM loghorn_db.main._fields"); n != fieldsN {
		t.Errorf("loghorn_db._fields sums %d, want %d", n, fieldsN)
	}
	if n := queryInt(t, e, "SELECT coalesce(sum(n), 0) FROM loghorn_db.main._instances"); n != instN {
		t.Errorf("loghorn_db._instances sums %d, want %d", n, instN)
	}
	if n := queryInt(t, e, "SELECT sum(n) FROM all_fields"); n != fieldsN {
		t.Errorf("all_fields sums %d, want %d", n, fieldsN)
	}
	if n := hotCount(t, e); n != 0 {
		t.Errorf("%d hot rows", n)
	}
	if n := queryInt(t, e, "SELECT count(*) FROM loghorn_db.main._meta WHERE key LIKE 'import-applied:%'"); n != 0 {
		t.Errorf("%d import-applied markers remain", n)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "commit-*")); len(m) != 0 {
		t.Errorf("journals remain: %v", m)
	}
	e.wmu.Lock()
	for _, p := range e.parts {
		if p.imported {
			t.Errorf("part %s still attached", p.alias)
		}
	}
	e.wmu.Unlock()
}

// TestPublishTakesGenAfterExport: an archive, merge or cap that runs while
// a publish exports (afterImportExport) never leaves the import file
// superseded, evicted or read twice after a reopen.
func TestPublishTakesGenAfterExport(t *testing.T) {
	live := func(t *testing.T) record.Record { return withSeq(logRec(t, "s", "api", `,"n":0`), archDay<<32+1) }
	cases := []struct {
		name  string
		opts  FileOptions
		setup func(t *testing.T, e *Engine)
		day   int // the import's day
		hook  func(t *testing.T, e *Engine) error
		want  int // rows after the reopen, with the import's 10
	}{{
		name: "archive",
		opts: FileOptions{KeepDays: 3},
		setup: func(t *testing.T, e *Engine) {
			addSync(t, e, live(t))
		},
		day:  archDay,
		hook: func(t *testing.T, e *Engine) error { return e.Archive(archDay + 1) },
		want: 11,
	}, {
		name: "merge",
		opts: FileOptions{KeepDays: 60},
		setup: func(t *testing.T, e *Engine) {
			addSync(t, e, dayRows(t, 1, 3, days(mergeWeek, mergeWeek+6)...)...)
			exportDays(t, e, days(mergeWeek, mergeWeek+6)...)
		},
		day: mergeWeek + 3,
		hook: func(t *testing.T, e *Engine) error {
			e.wmu.Lock()
			defer e.wmu.Unlock()
			if err := e.mergeArchives(archDay); err != nil {
				return err
			}
			for _, f := range e.arch.files {
				if f.first < f.last {
					return nil
				}
			}
			t.Error("nothing merged")
			return nil
		},
		want: 32,
	}, {
		name: "cap",
		opts: FileOptions{KeepDays: 60, NoMerge: true},
		setup: func(t *testing.T, e *Engine) {
			addSync(t, e, testDays(t, archDay-4, archDay-3)...)
			addSync(t, e, live(t))
			if err := e.Archive(archDay); err != nil {
				t.Fatal(err)
			}
		},
		day: archDay - 1,
		hook: func(t *testing.T, e *Engine) error {
			e.wmu.Lock()
			defer e.wmu.Unlock()
			e.files.ArchiveCap = 1
			n := len(e.arch.files)
			err := e.enforceCap(archDay)
			if len(e.arch.files) >= n {
				t.Error("the cap evicted nothing")
			}
			return err
		},
		want: 14, // the cap took the older test file and keeps the newest
	}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			o := c.opts
			o.Dir = dir
			e, err := OpenFiles(config.Input{}, nil, o)
			if err != nil {
				t.Fatal(err)
			}
			c.setup(t, e)
			mustImport(t, e, append(tagRows(t, c.day, 1000, 5, true), tagRows(t, c.day, 1100, 5, false)...))
			ip := takeOpen(t, e)
			e.afterImportExport = func() error { return c.hook(t, e) }
			publish(t, e, ip)
			e.afterImportExport = nil
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			o.ArchiveCap = 0
			e, err = OpenFiles(config.Input{}, nil, o)
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			rowsOnce(t, e, c.want)
			if n := queryInt(t, e, "SELECT count(*) FROM all_records WHERE _id >= "+itoa(c.day<<32+1000)+" AND _id < "+itoa(c.day<<32+1200)); n != 10 {
				t.Errorf("%d of the import's 10 rows read", n)
			}
			imported := 0
			for _, f := range e.arch.files {
				if f.imported {
					imported++
					if f.superseded {
						t.Errorf("%s superseded", filepath.Base(f.path))
					}
				}
			}
			if imported != 2 {
				t.Errorf("%d import files listed, want 2", imported)
			}
		})
	}
}

// TestPublishRefreshesWriterIndexer: a process the import marks a test is
// a test to the live writer after the publish, though the writer had
// cached it as none.
func TestPublishRefreshesWriterIndexer(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	p := func(seq int, kv ...any) record.Record {
		return withSeq(ixRec("shop", ixT0, append([]any{"service.instance.id", "P"}, kv...)...), archDay<<32+seq)
	}
	addSync(t, e, p(1)) // the writer caches P as no test
	mustImport(t, e, []record.Record{p(1000, "test.name", "TestX")})
	publish(t, e, takeOpen(t, e))
	addSync(t, e, p(2))
	if n := queryInt(t, e, "SELECT count(*) FROM loghorn_db.main.records WHERE _id = "+itoa(archDay<<32+2)+" AND _test"); n != 1 {
		t.Error("a live record of the import's test process is stored as an app record")
	}
}

func TestPublishSkippedWhenFileFailed(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	var warns []string
	e := openFiles(t, dir, func(m string) {
		mu.Lock()
		warns = append(warns, m)
		mu.Unlock()
	})
	defer e.Close()
	mustImport(t, e, tagRows(t, archDay, 1, 3, true))
	ip := takeOpen(t, e)
	e.wmu.Lock()
	e.failed = true
	e.wmu.Unlock()
	for i := 0; i < 2; i++ {
		if err := e.publishImport(ip); err != nil {
			t.Fatal(err)
		}
	}
	e.wmu.Lock()
	attached := false
	for _, p := range e.parts {
		attached = attached || p == ip.p
	}
	e.wmu.Unlock()
	if !attached {
		t.Error("the part left the engine's parts")
	}
	if _, err := os.Stat(ip.path); err != nil {
		t.Errorf("scratch file: %v", err)
	}
	if len(importFiles(t, dir)) != 0 {
		t.Error("an import file was published")
	}
	mu.Lock()
	n := 0
	for _, w := range warns {
		if strings.Contains(w, "not publishing import") {
			n++
		}
	}
	mu.Unlock()
	if n != 1 {
		t.Errorf("%d warnings, want 1", n)
	}
}

// TestPublishAtBatchBytes: a request crossing importBatchBytes has its
// first part published in the background while the next takes writes.
func TestPublishAtBatchBytes(t *testing.T) {
	old := importBatchBytes
	importBatchBytes = 1000
	t.Cleanup(func() { importBatchBytes = old })
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	rec := func(seq int) []record.Record {
		r := withSeq(logRec(t, "s", "api", `,"n":1`), archDay<<32+seq)
		r.Raw = []byte(strings.Repeat("x", 400))
		return []record.Record{r}
	}
	k, err := e.Import()
	if err != nil {
		t.Fatal(err)
	}
	for seq := 1; seq <= 3; seq++ { // the third goes to a second part
		if _, err := k.Write(rec(seq), 0); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, 10*time.Second, "the first part published", func() bool {
		return scratchFiles(t, dir) == 1 && len(importFiles(t, dir)) == 1
	})
	if _, err := k.Write(rec(4), 0); err != nil {
		t.Fatal(err)
	}
	k.Done()
	rowsOnce(t, e, 4)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = openFiles(t, dir, nil)
	defer e.Close()
	rowsOnce(t, e, 4)
	if s := scratchNames(t, dir); len(s) != 0 {
		t.Errorf("duckdb-import/ holds %v", s)
	}
}

// One request spans two part rotations and midnight (Review Focus 2): its
// writes go to three parts, the middle one holding both days, and parts are
// published while the request still writes. Every record is read once and
// its tallies are counted once, before and after a reopen.
func TestImportRequestAcrossRotationTalliesOnce(t *testing.T) {
	old := importBatchBytes
	importBatchBytes = 1000
	t.Cleanup(func() { importBatchBytes = old })
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	e.importIdle = 50 * time.Millisecond
	k, err := e.Import()
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 6; i++ { // 400 bytes each: parts {1,2} {3,4} {5,6}
		day := archDay
		if i > 3 {
			day = archDay + 1
		}
		r := withSeq(logRec(t, "s", "api", `,"n":1`), day<<32+i)
		r.Raw = []byte(strings.Repeat("x", 400))
		if _, err := k.Write([]record.Record{r}, 0); err != nil {
			t.Fatal(err)
		}
	}
	k.Done()
	check := func(when string) {
		t.Helper()
		defer e.ReadLock()() // as a reader does: a publish may still run
		rowsOnce(t, e, 6)
		if n := queryInt(t, e, "SELECT sum(n) FROM all_fields WHERE path = 'message'"); n != 6 {
			t.Errorf("%s: the message field counts %d, want 6", when, n)
		}
	}
	check("after Done") // parts and files mixed, as far as publishing got
	waitFor(t, 10*time.Second, "every part published", func() bool {
		return len(scratchNames(t, dir)) == 0 &&
			queryInt(t, e, "SELECT count(*) FROM loghorn_db.main._meta WHERE key LIKE 'import-applied:%'") == 0
	})
	check("after publishing")
	if n := len(importFiles(t, dir)); n != 4 { // one per part and day
		t.Errorf("%d import files, want 4", n)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = openFiles(t, dir, nil)
	defer e.Close()
	check("after reopen")
}

func TestPublishWhenIdle(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	e.importIdle = 50 * time.Millisecond
	mustImport(t, e, tagRows(t, archDay, 1, 3, false))
	waitFor(t, 5*time.Second, "the idle part published", func() bool {
		return len(scratchNames(t, dir)) == 0 && len(importFiles(t, dir)) == 1
	})
	rowsOnce(t, e, 3)
}

func TestPublishAtClose(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	k, err := e.Import()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.Write(tagRows(t, archDay, 1, 5, false), 0); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Write(tagRows(t, archDay, 10, 1, false), 0); err == nil || !strings.Contains(err.Error(), "serve is stopping") {
		t.Errorf("a write after Close: %v", err)
	}
	e = openFiles(t, dir, nil)
	defer e.Close()
	if n := len(importFiles(t, dir)); n != 1 {
		t.Errorf("%d import files, want 1", n)
	}
	if s := scratchNames(t, dir); len(s) != 0 {
		t.Errorf("duckdb-import/ holds %v", s)
	}
	rowsOnce(t, e, 5)
}

func TestPublishBatchAcrossMidnight(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer e.Close()
	var recs []record.Record
	for _, d := range []int{archDay, archDay + 1} {
		recs = append(recs, tagRows(t, d, 1, 2, false)...)
		recs = append(recs, tagRows(t, d, 10, 2, true)...)
	}
	mustImport(t, e, recs)
	publish(t, e, takeOpen(t, e))
	files := importFiles(t, dir)
	if len(files) != 4 {
		t.Fatalf("import files %v, want 4", files)
	}
	gens := map[int]bool{}
	kinds := map[string]bool{}
	for _, f := range files {
		first, _, tag, _, gen, imported, ok := parseArchiveName(filepath.Base(f))
		if !ok || !imported {
			t.Fatalf("%s: not an import file", f)
		}
		gens[gen] = true
		kinds[dayName(first)+"."+tag] = true
	}
	if len(gens) != 1 || len(kinds) != 4 {
		t.Errorf("gens %v, day/tags %v: want one gen, four files", gens, kinds)
	}
	rowsOnce(t, e, 8)
}
