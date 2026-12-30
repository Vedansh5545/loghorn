package duckstore

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/config"
)

// legacyKey is an earlier version's producer key.
const legacyKey = "0123456789ab"

// supFile is a file for markSuperseded: tag app, test, "" (mixed) or
// legacyKey (an earlier version's producer file).
type supFile struct {
	first, last int
	tag         string
	gen         int
}

// supersededOf runs markSuperseded over files and returns the indexes of
// the superseded ones.
func supersededOf(files []supFile) []int {
	var fs []archiveFile
	for _, x := range files {
		name := archiveName(x.first, x.last, x.tag, x.gen)
		first, last, tag, legacy, gen, _, _ := parseArchiveName(name)
		fs = append(fs, archiveFile{first: first, last: last, tag: tag, legacyProducer: legacy, gen: gen, path: name})
	}
	markSuperseded(fs)
	var got []int
	for i, x := range fs {
		if x.superseded {
			got = append(got, i)
		}
	}
	return got
}

type supCase struct {
	name  string
	files []supFile
	want  []int // indexes of the superseded files
}

func runSupersede(t *testing.T, cases []supCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := supersededOf(tc.files); !slices.Equal(got, tc.want) {
				t.Errorf("superseded %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSupersededRules(t *testing.T) {
	const d = 20000
	const a, p = tagApp, legacyKey
	runSupersede(t, []supCase{
		{"legacy under a gen", []supFile{{d, d, "", 0}, {d, d, a, 5}}, []int{0}},
		{"legacy alone", []supFile{{d, d, "", 0}}, nil},
		{"app and test of one gen", []supFile{{d, d, a, 3}, {d, d, tagTest, 3}}, nil},
		{"rule 1: lower gen app", []supFile{{d, d, a, 3}, {d, d, tagTest, 5}}, []int{0}},
		{"rule 1: lower gen producer", []supFile{{d, d, p, 3}, {d, d, a, 5}, {d, d, tagTest, 5}}, []int{0}},
		{"rule 1: other days untouched", []supFile{{d, d, a, 3}, {d + 1, d + 1, a, 5}}, nil},
		{"rule 2: app consumed by a merge", []supFile{{d, d + 2, a, 7}, {d + 1, d + 1, a, 3}}, []int{1}},
		{"rule 2: mixed consumed by a mixed merge", []supFile{{d, d + 2, "", 7}, {d + 1, d + 1, "", 3}}, []int{1}},
		{"rule 2: legacy consumed by a mixed merge", []supFile{{d, d + 2, "", 7}, {d + 2, d + 2, "", 0}}, []int{1}},
		{"rule 2: late rows after a merge", []supFile{{d, d + 2, a, 7}, {d + 1, d + 1, a, 9}}, nil},
		{"rule 2: outside the range", []supFile{{d, d + 2, a, 7}, {d + 3, d + 3, a, 3}}, nil},
		{"rule 3: overlapping merges", []supFile{{d, d + 2, a, 5}, {d, d + 4, a, 9}}, []int{0}},
		{"rule 3: disjoint merges", []supFile{{d, d + 1, a, 5}, {d + 2, d + 4, a, 9}}, nil},
		{"rule 3: other tag", []supFile{{d, d + 2, tagTest, 5}, {d, d + 4, a, 9}}, nil},
	})
}

// TestSupersededByTag: rules 2 and 3 hold within one tag only.
func TestSupersededByTag(t *testing.T) {
	const d = 20000
	runSupersede(t, []supCase{
		{"test single-day beside an app merge", []supFile{{d + 1, d + 7, tagApp, 5}, {d + 3, d + 3, tagTest, 3}}, nil},
		{"app single-day beside an app merge", []supFile{{d + 1, d + 7, tagApp, 5}, {d + 3, d + 3, tagApp, 3}}, []int{1}},
		{"app merge over an older test merge", []supFile{{d + 1, d + 7, tagTest, 2}, {d + 1, d + 7, tagApp, 5}}, nil},
	})
}

// TestSupersededMixedRule4: a mixed file goes once a tagged file of a
// higher gen contains its whole range.
func TestSupersededMixedRule4(t *testing.T) {
	const d = 20000
	runSupersede(t, []supCase{
		{"contained, lower gen", []supFile{{d + 3, d + 3, "", 2}, {d + 1, d + 7, tagApp, 5}}, []int{0}},
		{"contained, higher gen", []supFile{{d + 3, d + 3, "", 6}, {d + 1, d + 7, tagApp, 5}}, nil},
		{"not contained", []supFile{{d + 1, d + 7, "", 2}, {d + 1, d + 3, tagTest, 5}}, nil},
		{"merged mixed, contained by a test file", []supFile{{d + 1, d + 3, "", 2}, {d + 1, d + 7, tagTest, 5}}, []int{0}},
		{"legacy producer, contained", []supFile{{d + 3, d + 3, legacyKey, 2}, {d + 1, d + 7, tagApp, 5}}, []int{0}},
	})
}

// TestSupersededLegacyProducer: an earlier version's producer file was
// never merged, so a mixed merge never supersedes it.
func TestSupersededLegacyProducer(t *testing.T) {
	const d = 20000
	runSupersede(t, []supCase{
		{"beside a mixed merge", []supFile{{d + 3, d + 3, legacyKey, 3}, {d + 1, d + 7, "", 5}}, nil},
		{"rule 1 still applies", []supFile{{d + 3, d + 3, legacyKey, 3}, {d + 3, d + 3, "", 5}}, []int{0}},
	})
}

// TestMergeGroupsKeepOverlapsTogether: a merge never leaves out a current
// file of its tag whose days its range covers, which markSuperseded relies on.
func TestMergeGroupsKeepOverlapsTogether(t *testing.T) {
	const d = 20000
	file := func(first, last, gen int, bytes int64) archiveFile {
		return archiveFile{first: first, last: last, tag: tagApp, gen: gen, bytes: bytes, path: archiveName(first, last, tagApp, gen)}
	}
	merged := file(d+1, d+3, 5, 10)
	late := file(d+2, d+2, 8, 1)
	// Room for the merged file and a neighbour, not for the late file too:
	// the merged file and its late rows stay out rather than split.
	if g := mergeGroups([]archiveFile{file(d, d, 1, 1), merged, late}, nil, 10); len(g) != 0 {
		t.Errorf("groups %v, want none", g)
	}
	if g := mergeGroups([]archiveFile{merged, late, file(d+4, d+4, 9, 1)}, nil, 12); len(g) != 1 || len(g[0]) != 3 {
		t.Errorf("groups %v, want all three together", g)
	}
	// A blocked file between two candidates stops the run.
	a, hot, b := file(d, d, 1, 1), file(d+1, d+1, 2, 1), file(d+2, d+2, 3, 1)
	if g := mergeGroups([]archiveFile{a, hot, b}, map[string]bool{hot.path: true}, 100); len(g) != 0 {
		t.Errorf("groups %v, want none across the blocked file", g)
	}
	// Files of one day are never merged alone: a .g file of one day reads as
	// an export of it.
	if g := mergeGroups([]archiveFile{file(d, d, 1, 1), file(d, d, 2, 1)}, nil, 100); len(g) != 0 {
		t.Errorf("groups %v, want none for one day", g)
	}
}

// warnRig opens dir's files and keeps the warnings given.
type warnRig struct {
	mu    sync.Mutex
	warns []string
}

func (r *warnRig) open(t *testing.T, o FileOptions) *Engine {
	t.Helper()
	e, err := OpenFiles(config.Input{}, func(m string) {
		r.mu.Lock()
		r.warns = append(r.warns, m)
		r.mu.Unlock()
	}, o)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (r *warnRig) superseded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, w := range r.warns {
		if strings.Contains(w, "superseded") {
			out = append(out, w)
		}
	}
	return out
}

// sharedFile is the listed app single-day archive of day.
func sharedFile(t *testing.T, e *Engine, day int) archiveFile {
	t.Helper()
	for _, f := range e.arch.files {
		if f.tag == tagApp && f.first == day && f.last == day {
			return f
		}
	}
	t.Fatalf("no app file of %s in %v", dayName(day), fileNames(e))
	return archiveFile{}
}

// mergedWithCopy exports three days of dir, merges them, and returns the
// view's sums and a copy of the middle day's pre-merge file (path, bytes).
func mergedWithCopy(t *testing.T, e *Engine) (want, name string, data []byte) {
	t.Helper()
	addSync(t, e, dayRows(t, 1, 3, mergeWeek, mergeWeek+1, mergeWeek+2)...)
	exportDays(t, e, mergeWeek, mergeWeek+1, mergeWeek+2)
	want = rowSums(t, e)
	f := sharedFile(t, e, mergeWeek+1)
	data, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	mergeNow(t, e)
	if len(e.arch.files) != 1 {
		t.Fatalf("archives %v, want one merged file", fileNames(e))
	}
	return want, filepath.Base(f.path), data
}

func TestRestoredDailyFileNotReadTwice(t *testing.T) {
	dir := t.TempDir()
	var r warnRig
	o := FileOptions{Dir: dir, KeepDays: 60}
	e := r.open(t, o)
	want, name, data := mergedWithCopy(t, e)
	e.Close()
	restored := filepath.Join(dir, ArchiveDir, name)
	if err := os.WriteFile(restored, data, 0o600); err != nil {
		t.Fatal(err)
	}
	e = r.open(t, o)
	defer func() { e.Close() }()
	if got := rowSums(t, e); got != want {
		t.Errorf("after restore: %s, want %s", got, want)
	}
	checkDistinct(t, e)
	if w := r.superseded(); len(w) != 1 || !strings.Contains(w[0], "ignoring 1 superseded file") || !strings.Contains(w[0], name) {
		t.Errorf("warnings %q, want one naming %s", w, name)
	}
	if _, err := os.Stat(restored); err != nil {
		t.Errorf("superseded file deleted at open: %v", err)
	}
	if u := e.ArchiveUsage(); u.Bytes != totalBytes(e) {
		t.Errorf("usage %d bytes, want %d (superseded counted)", u.Bytes, totalBytes(e))
	}
	// An archive pass reads it nowhere: not merged, not re-exported.
	if err := e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
	if got := rowSums(t, e); got != want {
		t.Errorf("after an archive pass: %s, want %s", got, want)
	}
	if _, err := os.Stat(restored); err != nil {
		t.Errorf("superseded file gone before it expired: %v", err)
	}
	// Past keep-days it expires like any file.
	if err := e.Archive(mergeWeek + 1 + 61); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(restored); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("superseded file after expiry: %v", err)
	}
}

func TestLostJournalAfterMerge(t *testing.T) {
	dir := t.TempDir()
	var r warnRig
	o := FileOptions{Dir: dir, KeepDays: 60}
	e := r.open(t, o)
	addSync(t, e, dayRows(t, 1, 3, mergeWeek, mergeWeek+1, mergeWeek+2)...)
	exportDays(t, e, mergeWeek, mergeWeek+1, mergeWeek+2)
	want := rowSums(t, e)
	e.wmu.Lock()
	e.stopCommitAfter = 2 // every file renamed, journal not yet published
	err := e.mergeArchives(archDay)
	e.stopCommitAfter = 0
	e.wmu.Unlock()
	if !errors.Is(err, errStopped) {
		t.Fatalf("merge: %v, want errStopped", err)
	}
	e.Close()
	journals, _ := filepath.Glob(filepath.Join(dir, ArchiveDir, "commit-*.json"))
	if len(journals) != 1 {
		t.Fatalf("journals %v, want one", journals)
	}
	if err := os.Remove(journals[0]); err != nil {
		t.Fatal(err)
	}
	e = r.open(t, o)
	defer e.Close()
	if got := rowSums(t, e); got != want {
		t.Errorf("after reopen: %s, want %s", got, want)
	}
	checkDistinct(t, e)
	n := 0
	for _, f := range e.arch.files {
		if f.superseded {
			n++
			if f.first != f.last {
				t.Errorf("merged file %s superseded", filepath.Base(f.path))
			}
		}
	}
	if n != 3 || len(r.superseded()) != 1 {
		t.Errorf("%d superseded (warnings %q), want the three daily files and one warning", n, r.superseded())
	}
}

func TestCapEvictsSupersededFirst(t *testing.T) {
	r := &capRig{dir: t.TempDir()}
	r.open(t, 0, true)
	for i, d := range []int{mergeWeek, mergeWeek + 1, mergeWeek + 2} {
		addSync(t, r.e, appRows(t, d, 1+i*100, 12, "a", "x")...)
	}
	addSync(t, r.e, withSeq(logRec(t, "s", "api", `,"n":0`), archDay<<32+1))
	exportDays(t, r.e, mergeWeek, mergeWeek+1, mergeWeek+2)
	want := rowSums(t, r.e)
	saved := sharedFile(t, r.e, mergeWeek+1)
	data, err := os.ReadFile(saved.path)
	if err != nil {
		t.Fatal(err)
	}
	r.e.files.NoMerge = false
	mergeNow(t, r.e)
	if len(r.e.arch.files) != 1 {
		t.Fatalf("archives %v, want one merged", fileNames(r.e))
	}
	merged := fileNames(r.e)
	r.e.Close()
	if err := os.WriteFile(saved.path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	r.open(t, 0, true)
	limit := totalBytes(r.e) - saved.bytes
	// (No merge: one would fold a restored file the cap missed into the merged one.)
	r.open(t, limit, true)
	r.archive(t)
	if _, err := os.Stat(saved.path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("superseded file kept: %v", err)
	}
	if got := fileNames(r.e); !slices.Equal(got, merged) {
		t.Errorf("archives %v, want the merged one kept", got)
	}
	if got := r.warned("dropped"); len(got) != 0 {
		t.Errorf("eviction logs %q, want none for a superseded file", got)
	}
	if got := rowSums(t, r.e); got != want {
		t.Errorf("after the cap: %s, want %s", got, want)
	}
}

func TestSupersededRebuildsIndex(t *testing.T) {
	dir := t.TempDir()
	var r warnRig
	o := FileOptions{Dir: dir, KeepDays: 60}
	e := r.open(t, o)
	mergedWithCopy(t, e)
	merged := e.arch.files[0]
	// A stale index row, as rows no longer read would leave.
	ghostRow := func(e *Engine) {
		t.Helper()
		e.wmu.Lock()
		defer e.wmu.Unlock()
		if err := e.exec("INSERT INTO loghorn_db.main._instances SELECT * REPLACE ('ghost' AS app_key, key || '-ghost' AS key) FROM loghorn_db.main._instances WHERE app_key = 's' LIMIT 1"); err != nil {
			t.Fatal(err)
		}
	}
	ghostRow(e)
	e.Close()

	// A file of ghost rows for a merged day, older than the merge.
	other := t.TempDir()
	g := r.open(t, FileOptions{Dir: other, KeepDays: 60})
	addSync(t, g, appRows(t, mergeWeek+1, 1000, 3, "ghost", "")...)
	exportDays(t, g, mergeWeek+1)
	data, err := os.ReadFile(sharedFile(t, g, mergeWeek+1).path)
	g.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ArchiveDir, archiveName(mergeWeek+1, mergeWeek+1, tagApp, merged.gen-1)), data, 0o600); err != nil {
		t.Fatal(err)
	}

	reopen := func() *Engine {
		t.Helper()
		e := r.open(t, o)
		if err := e.EnsureInstances(nil); err != nil {
			t.Fatal(err)
		}
		return e
	}
	e = reopen()
	if rows := ixRows(t, e, "all_instances", "app_key = 'ghost'"); len(rows) != 0 {
		t.Errorf("index rows of ghost after the rebuild: %v", rows)
	}
	if rows := ixRows(t, e, "all_instances", "app_key = 's'"); len(rows) == 0 {
		t.Error("no index rows of s after the rebuild")
	}
	var n int
	if err := e.DB().QueryRow("SELECT count(*) FROM all_records WHERE _app_key = 'ghost'").Scan(&n); err != nil || n != 0 {
		t.Errorf("ghost records read: %d (%v)", n, err)
	}
	// The same superseded files at the next open: no rebuild.
	ghostRow(e)
	e.Close()
	e = reopen()
	defer e.Close()
	if rows := ixRows(t, e, "all_instances", "app_key = 'ghost'"); len(rows) != 1 {
		t.Errorf("index rows of ghost %v, want the one added (no second rebuild)", rows)
	}
}

func TestImportFilesCoexist(t *testing.T) {
	file := func(name string) archiveFile {
		first, last, tag, legacy, gen, imported, ok := parseArchiveName(name)
		if !ok {
			t.Fatalf("bad name %q", name)
		}
		return archiveFile{first: first, last: last, tag: tag, legacyProducer: legacy, gen: gen, imported: imported, path: name}
	}
	superseded := func(files []archiveFile) []bool {
		markSuperseded(files)
		var out []bool
		for _, f := range files {
			out = append(out, f.superseded)
		}
		return out
	}
	files := []archiveFile{
		file(archiveName(archDay, archDay, tagApp, 5)),
		file(importArchiveName(archDay, tagTest, 6)),
		file(importArchiveName(archDay, tagTest, 7)),
	}
	if got, want := superseded(files), []bool{false, false, false}; !slices.Equal(got, want) {
		t.Errorf("superseded %v, want %v", got, want)
	}
	files = append(files,
		file(archiveName(archDay, archDay, tagApp, 8)),
		file(importArchiveName(archDay, tagTest, 9)))
	if got, want := superseded(files), []bool{true, true, true, false, false}; !slices.Equal(got, want) {
		t.Errorf("after an export, superseded %v, want %v", got, want)
	}
}
