package duckstore

import (
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// capRig is a files engine and the warnings it gave.
type capRig struct {
	dir string
	e   *Engine

	mu    sync.Mutex
	warns []string
}

func (r *capRig) warned(sub string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, w := range r.warns {
		if strings.Contains(w, sub) {
			out = append(out, w)
		}
	}
	return out
}

// openCap (re)opens the rig's folder with archive cap limit (0: none).
func (r *capRig) open(t *testing.T, limit int64, noMerge bool) {
	t.Helper()
	if r.e != nil {
		r.e.Close()
	}
	e, err := OpenFiles(config.Input{}, func(m string) {
		r.mu.Lock()
		r.warns = append(r.warns, m)
		r.mu.Unlock()
	}, FileOptions{Dir: r.dir, KeepDays: 60, ArchiveCap: limit, NoMerge: noMerge})
	if err != nil {
		t.Fatal(err)
	}
	r.e = e
	t.Cleanup(func() {
		if r.e == e {
			e.Close()
		}
	})
}

func (r *capRig) archive(t *testing.T) {
	t.Helper()
	if err := r.e.Archive(archDay); err != nil {
		t.Fatal(err)
	}
}

// capDays are the four days before archDay.
var capDays = []int{archDay - 4, archDay - 3, archDay - 2, archDay - 1}

// dated sets each record's time to 10:00 of its arrival day, so the index
// groups it by that day.
func dated(rs []record.Record) []record.Record {
	for i := range rs {
		rs[i].Time = time.Unix(int64(dayOf(rs[i].Seq))*86400+36000, 0).UTC()
	}
	return rs
}

// filesOf are the listed archives of tag ("" for mixed), by first day.
func filesOf(e *Engine, tag string) map[int]archiveFile {
	out := map[int]archiveFile{}
	for _, f := range e.arch.files {
		if f.tag == tag {
			out[f.first] = f
		}
	}
	return out
}

func totalBytes(e *Engine) int64 {
	var n int64
	for _, f := range e.arch.files {
		n += f.bytes
	}
	return n
}

func TestCapFallsBackToSharedByAge(t *testing.T) {
	r := &capRig{dir: t.TempDir()}
	r.open(t, 0, true)
	addSync(t, r.e, dayRows(t, 1, 3, capDays...)...)
	r.archive(t)
	shared := filesOf(r.e, tagApp)
	if len(shared) != 4 {
		t.Fatalf("shared files %v, want 4", fileNames(r.e))
	}
	limit := totalBytes(r.e) - shared[capDays[0]].bytes
	r.open(t, limit, true)
	r.archive(t)
	shared = filesOf(r.e, tagApp)
	if len(shared) != 3 || shared[capDays[0]].path != "" {
		t.Errorf("after the cap: %v, want the oldest gone", fileNames(r.e))
	}
	// A cap nothing but the newest fits: every older file goes, the newest
	// stays, and the archive stays over with a warning.
	r.open(t, 1, true)
	r.archive(t)
	shared = filesOf(r.e, tagApp)
	if len(shared) != 1 || shared[capDays[3]].path == "" {
		t.Errorf("after cap 1: %v, want only the newest", fileNames(r.e))
	}
	if got := r.warned("archive-cap"); len(got) != 1 {
		t.Errorf("cap warnings %v, want one", got)
	}
}

func TestCapOrder(t *testing.T) {
	f := func(day int, tag string, gen int) archiveFile {
		return archiveFile{first: day, last: day, tag: tag, gen: gen, path: archiveName(day, day, tag, gen)}
	}
	old := f(0, tagApp, 1)
	old.superseded = true
	app1, test1, mixed2 := f(1, tagApp, 2), f(1, tagTest, 3), f(2, "", 4)
	test2, app3, test3 := f(2, tagTest, 5), f(3, tagApp, 6), f(3, tagTest, 7)
	files := sortArchives([]archiveFile{app1, test1, mixed2, test2, app3, test3, old})
	for i, want := range []archiveFile{old, test1, test2, app1, mixed2} {
		got, ok := capVictim(files, 100)
		if !ok || got.path != want.path {
			t.Fatalf("pick %d: %q (%v), want %q", i, got.path, ok, want.path)
		}
		files = slices.DeleteFunc(files, func(g archiveFile) bool { return g.path == got.path })
	}
	if got, ok := capVictim(files, 100); ok {
		t.Errorf("victim %q, want none: only the newest of each class is left", got.path)
	}
}

// capArchive archives rows, with a row of archDay, with no cap and no
// merging, and returns the rig.
func capArchive(t *testing.T, rows ...record.Record) *capRig {
	t.Helper()
	r := &capRig{dir: t.TempDir()}
	r.open(t, 0, true)
	addSync(t, r.e, rows...)
	addSync(t, r.e, withSeq(logRec(t, "s", "api", `,"n":0`), archDay<<32+1))
	r.archive(t)
	return r
}

// testDays are 3 test rows on each of days.
func testDays(t *testing.T, days ...int) []record.Record {
	t.Helper()
	var out []record.Record
	for i, d := range days {
		out = append(out, dated(tagRows(t, d, 1+i*100, 3, true))...)
	}
	return out
}

func TestCapOnlyTests(t *testing.T) {
	r := capArchive(t, testDays(t, capDays...)...)
	if len(r.e.arch.files) != 4 || len(filesOf(r.e, tagTest)) != 4 {
		t.Fatalf("archives %v, want 4 test files", fileNames(r.e))
	}
	r.open(t, 1, true)
	r.archive(t)
	r.archive(t)
	left := filesOf(r.e, tagTest)
	if len(r.e.arch.files) != 1 || left[capDays[3]].path == "" {
		t.Errorf("archives %v, want only the newest", fileNames(r.e))
	}
	if got := r.warned("raise [serve] archive-cap"); len(got) != 1 {
		t.Errorf("over-cap warnings %v, want one", got)
	}
	for _, d := range capDays[:3] {
		if got := r.warned("dropped the test archive of " + dayName(d)); len(got) != 1 {
			t.Errorf("eviction log of %s: %v", dayName(d), got)
		}
	}
}

func TestCapDropsInstancesByTag(t *testing.T) {
	const ix = "loghorn_db.main._instances"
	d1, d2 := capDays[0], capDays[1]
	rows := testDays(t, d1, d2)
	rows = append(rows, dated(appRows(t, d1, 5000, 3, "shop", "web"))...)
	r := capArchive(t, rows...)
	count := func(test bool, day int) int {
		return len(ixRows(t, r.e, ix, "test = ? AND first_id >= ? AND last_id < ?",
			test, int64(day)<<32, int64(day+1)<<32))
	}
	app, later := count(false, d1), count(true, d2)
	if count(true, d1) == 0 || app == 0 || later == 0 {
		t.Fatalf("index rows: test d1 %d, app d1 %d, test d2 %d", count(true, d1), app, later)
	}
	r.open(t, totalBytes(r.e)-filesOf(r.e, tagTest)[d1].bytes, true)
	r.archive(t)
	if f := filesOf(r.e, tagTest); len(f) != 1 || f[d2].path == "" || len(filesOf(r.e, tagApp)) != 1 {
		t.Fatalf("archives %v, want the test file of d1 evicted", fileNames(r.e))
	}
	if n := count(true, d1); n != 0 {
		t.Errorf("%d test index rows of the evicted day stayed", n)
	}
	if n := count(false, d1); n != app {
		t.Errorf("app index rows of d1: %d, want %d kept", n, app)
	}
	if n := count(true, d2); n != later {
		t.Errorf("test index rows of d2: %d, want %d kept", n, later)
	}
}

func TestUncoveredDays(t *testing.T) {
	f := func(first, last int, tag string) archiveFile { return archiveFile{first: first, last: last, tag: tag} }
	gone := f(1, 7, tagTest)
	superseded := f(1, 7, tagTest)
	superseded.superseded = true
	for _, c := range []struct {
		name string
		gone archiveFile
		left []archiveFile
		want [][2]int
	}{
		{"nothing left", gone, nil, [][2]int{{1, 7}}},
		{"the other tag and superseded files don't cover", gone,
			[]archiveFile{f(1, 7, tagApp), superseded}, [][2]int{{1, 7}}},
		{"a late file of the tag keeps its day", gone, []archiveFile{f(3, 3, tagTest)}, [][2]int{{1, 2}, {4, 7}}},
		{"a mixed file may hold the tag's rows", gone, []archiveFile{f(5, 9, "")}, [][2]int{{1, 4}}},
		{"any file may hold a mixed file's rows", f(1, 2, ""), []archiveFile{f(1, 1, tagApp), f(2, 2, tagTest)}, nil},
	} {
		if got := uncoveredDays(c.gone, c.left); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestArchiveUsageByTag(t *testing.T) {
	d1, d2 := capDays[0], capDays[1]
	rows := testDays(t, d1, d2)
	rows = append(rows, dated(appRows(t, d2, 5000, 3, "shop", "web"))...)
	r := capArchive(t, rows...)
	app, tests := filesOf(r.e, tagApp), filesOf(r.e, tagTest)
	u := r.e.ArchiveUsage()
	if u.Bytes != totalBytes(r.e) || u.Cap != 0 || u.KeepDays != 60 {
		t.Errorf("usage %+v, want bytes %d, cap 0, 60 days", u, totalBytes(r.e))
	}
	want := []TagUsage{
		{Tag: "app", Bytes: app[d2].bytes, Oldest: d2},
		{Tag: "test", Bytes: tests[d1].bytes + tests[d2].bytes, Oldest: d1},
	}
	if !slices.Equal(u.Tags, want) {
		t.Fatalf("tags %+v, want %+v", u.Tags, want)
	}
	limit := totalBytes(r.e) - tests[d1].bytes
	r.open(t, limit, true)
	r.archive(t)
	u = r.e.ArchiveUsage()
	if u.Cap != limit || u.Bytes != totalBytes(r.e) {
		t.Errorf("usage %+v, want cap %d", u, limit)
	}
	// Capped is per serve: the reopened engine evicted the oldest test file.
	want[1] = TagUsage{Tag: "test", Bytes: tests[d2].bytes, Oldest: d2, Capped: true}
	if !slices.Equal(u.Tags, want) {
		t.Errorf("tags after the cap %+v, want %+v", u.Tags, want)
	}
	m, err := OpenMemory(config.Input{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if u := m.ArchiveUsage(); u.KeepDays != 0 || u.Bytes != 0 {
		t.Errorf("memory usage %+v, want zero", u)
	}
}

func TestCapVictimTies(t *testing.T) {
	f := func(first, last int, gen int, bytes int64) archiveFile {
		return archiveFile{first: first, last: last, tag: tagApp, gen: gen, bytes: bytes,
			path: archiveName(first, last, tagApp, gen)}
	}
	for _, c := range []struct {
		name  string
		files []archiveFile
		want  string // the victim's path; "" for none
	}{
		{"the oldest goes", []archiveFile{f(1, 1, 1, 1), f(2, 2, 2, 1)},
			archiveName(1, 1, tagApp, 1)},
		{"same last day: the larger gen is newest", []archiveFile{f(3, 3, 4, 5), f(3, 3, 7, 5)},
			archiveName(3, 3, tagApp, 4)},
		{"a merged file holding the newest day is kept", []archiveFile{f(1, 7, 2, 5), f(2, 2, 1, 5)},
			archiveName(2, 2, tagApp, 1)},
		{"nothing but the newest file", []archiveFile{f(1, 1, 1, 100)}, ""},
	} {
		got, ok := capVictim(sortArchives(c.files), 100)
		if (c.want == "") == ok || (ok && got.path != c.want) {
			t.Errorf("%s: victim %q (%v), want %q", c.name, got.path, ok, c.want)
		}
	}
}

func TestCapSparesToday(t *testing.T) {
	r := &capRig{dir: t.TempDir()}
	writeImport(t, r.dir, archDay-1, tagTest, 1, testDays(t, archDay-1))
	writeImport(t, r.dir, archDay, tagTest, 2, dated(tagRows(t, archDay, 1, 3, true)))
	writeImport(t, r.dir, archDay, tagTest, 3, dated(tagRows(t, archDay, 11, 3, true)))
	writeImport(t, r.dir, archDay, tagApp, 4, dated(tagRows(t, archDay, 21, 3, false)))
	r.open(t, 1, true)
	r.archive(t)
	check := func() {
		t.Helper()
		var got []string
		for _, f := range r.e.arch.files {
			got = append(got, filepath.Base(f.path))
		}
		slices.Sort(got)
		want := []string{
			importArchiveName(archDay, tagApp, 4),
			importArchiveName(archDay, tagTest, 2),
			importArchiveName(archDay, tagTest, 3),
		}
		if !slices.Equal(got, want) {
			t.Errorf("archives %v, want %v", got, want)
		}
		if w := r.warned("over its cap; raise"); len(w) != 1 {
			t.Errorf("warnings %q, want one that the archive is still over", w)
		}
	}
	check()
	r.archive(t)
	check()
}
