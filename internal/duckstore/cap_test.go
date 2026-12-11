package duckstore

import (
	"path/filepath"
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

// twoProducers archives a/x with 2000 rows and b/y with 20 a day over
// capDays, with extra, with no cap, and returns the rig.
func twoProducers(t *testing.T, extra ...record.Record) *capRig {
	t.Helper()
	r := &capRig{dir: t.TempDir()}
	r.open(t, 0, false)
	for i, d := range capDays {
		addSync(t, r.e, dated(appRows(t, d, 1+i*10000, 2000, "a", "x"))...)
		addSync(t, r.e, dated(appRows(t, d, 5000+i*10000, 20, "b", "y"))...)
	}
	addSync(t, r.e, extra...)
	addSync(t, r.e, withSeq(logRec(t, "s", "api", `,"n":0`), archDay<<32+1))
	r.archive(t)
	return r
}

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

func TestCapEvictsHeaviestProducer(t *testing.T) {
	t.Skip("Task 2")
	r := twoProducers(t)
	a, b := "a", "b"
	fa, fb := filesOf(r.e, a), filesOf(r.e, b)
	if len(fa) != 4 || len(fb) != 4 {
		t.Fatalf("producer files a %d, b %d, want 4 each: %v", len(fa), len(fb), fileNames(r.e))
	}
	// Over by just under a's two oldest files: those two go.
	limit := totalBytes(r.e) - fa[capDays[0]].bytes - fa[capDays[1]].bytes + 1
	r.open(t, limit, false)
	r.archive(t)
	fa, fb = filesOf(r.e, a), filesOf(r.e, b)
	if len(fb) != 4 {
		t.Errorf("b kept %d files, want 4: %v", len(fb), fileNames(r.e))
	}
	if len(fa) != 2 || fa[capDays[2]].path == "" || fa[capDays[3]].path == "" {
		t.Errorf("a kept %v, want its two newest: %v", fa, fileNames(r.e))
	}
	for _, d := range capDays[:2] {
		if m, _ := filepath.Glob(filepath.Join(r.dir, ArchiveDir, archivePrefix+dayName(d)+"."+a+".*")); len(m) != 0 {
			t.Errorf("evicted file still on disk: %v", m)
		}
		if got := r.warned("dropped a/x " + dayName(d)); len(got) != 1 {
			t.Errorf("eviction log of %s: %v", dayName(d), got)
		}
	}
	if totalBytes(r.e) > limit {
		t.Errorf("archive %d bytes over cap %d", totalBytes(r.e), limit)
	}
	var n int
	if err := r.e.DB().QueryRow("SELECT count(*) FROM all_records WHERE _app_key = 'a'").Scan(&n); err != nil || n != 4000 {
		t.Errorf("a's records = %d (%v), want 4000", n, err)
	}
	checkDistinct(t, r.e)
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

func TestCapNothingEvictable(t *testing.T) {
	t.Skip("Task 2")
	r := &capRig{dir: t.TempDir()}
	r.open(t, 0, false)
	d := archDay - 1
	addSync(t, r.e, appRows(t, d, 1, 30, "a", "x")...)
	addSync(t, r.e, appRows(t, d, 100, 3, "b", "y")...)
	addSync(t, r.e, withSeq(logRec(t, "s", "api", `,"n":0`), archDay<<32+1))
	r.archive(t)
	before := fileNames(r.e)
	if len(before) != 2 {
		t.Fatalf("archives %v, want a producer file and a shared one", before)
	}
	r.open(t, 1, false)
	r.archive(t)
	r.archive(t)
	if got := fileNames(r.e); strings.Join(got, ",") != strings.Join(before, ",") {
		t.Errorf("archives %v, want %v kept", got, before)
	}
	got := r.warned("archive-cap")
	if len(got) != 1 || !strings.Contains(got[0], "over its cap") {
		t.Errorf("cap warnings %v, want exactly one", got)
	}
	if n := len(r.warned("dropped")); n != 0 {
		t.Errorf("%d eviction logs, want none", n)
	}
}

func TestCapDropsInstancesOfEvicted(t *testing.T) {
	t.Skip("Task 2")
	// a was light the day before capDays: its 3 rows went to the shared file,
	// which the cap keeps, so their index rows must stay.
	const ix = "loghorn_db.main._instances"
	light := capDays[0] - 1
	r := twoProducers(t, dated(appRows(t, light, 9000, 3, "a", "x"))...)
	if len(filesOf(r.e, tagApp)) != 1 {
		t.Fatalf("archives %v, want a shared file of the light day", fileNames(r.e))
	}
	lightRows := len(ixRows(t, r.e, ix, "app_key = 'a' AND last_id < ?", int64(light+1)<<32))
	if lightRows == 0 {
		t.Fatal("no _instances rows of a's light day")
	}
	rowsOf := func(app string) []ixRow { return ixRows(t, r.e, ix, "app_key = ?", app) }
	if len(rowsOf("a")) == 0 || len(rowsOf("b")) == 0 {
		t.Fatalf("no _instances rows: a %v, b %v", rowsOf("a"), rowsOf("b"))
	}
	bBefore := len(rowsOf("b"))
	evicted := func() (n int) {
		for _, row := range rowsOf("a") {
			if dayOf(int(row.firstID)) == capDays[0] && dayOf(int(row.lastID)) == capDays[0] {
				n++
			}
		}
		return n
	}
	if evicted() == 0 {
		t.Fatal("no _instances rows of a's first heavy day")
	}
	fa := filesOf(r.e, "a")
	r.open(t, totalBytes(r.e)-fa[capDays[0]].bytes, false)
	r.archive(t)
	if len(filesOf(r.e, "a")) != 3 {
		t.Fatalf("archives %v, want a's oldest evicted", fileNames(r.e))
	}
	if n := evicted(); n != 0 {
		t.Errorf("%d rows of a's evicted day stayed", n)
	}
	if len(rowsOf("a")) == 0 {
		t.Error("a's rows of later days went too")
	}
	if got := len(ixRows(t, r.e, ix, "app_key = 'a' AND last_id < ?", int64(light+1)<<32)); got != lightRows {
		t.Errorf("a's rows of its light day %d, want %d kept", got, lightRows)
	}
	if got := len(rowsOf("b")); got != bBefore {
		t.Errorf("b's rows %d, want %d", got, bBefore)
	}
}

func TestArchiveUsage(t *testing.T) {
	t.Skip("Task 2")
	r := twoProducers(t)
	u := r.e.ArchiveUsage()
	if u.Bytes != totalBytes(r.e) || u.Cap != 0 || u.KeepDays != 60 {
		t.Errorf("usage %+v, want bytes %d, cap 0, 60 days", u, totalBytes(r.e))
	}
	if len(u.Producers) != 2 || u.Producers[0].App != "a" || u.Producers[0].Service != "x" ||
		u.Producers[1].App != "b" || u.Producers[1].Service != "y" ||
		u.Producers[0].Bytes < u.Producers[1].Bytes || u.Producers[0].Oldest != capDays[0] ||
		u.Producers[0].Capped || u.Producers[1].Capped {
		t.Fatalf("producers %+v", u.Producers)
	}
	fa := filesOf(r.e, "a")
	limit := totalBytes(r.e) - fa[capDays[0]].bytes
	r.open(t, limit, false)
	r.archive(t)
	u = r.e.ArchiveUsage()
	if u.Cap != limit || u.Bytes != totalBytes(r.e) {
		t.Errorf("usage %+v, want cap %d", u, limit)
	}
	// Capped is per serve: the reopened engine evicted a's oldest file.
	if !u.Producers[0].Capped || u.Producers[0].Oldest != capDays[1] || u.Producers[1].Capped {
		t.Errorf("producers after the cap %+v", u.Producers)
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
		got, ok := capVictim(sortArchives(c.files))
		if (c.want == "") == ok || (ok && got.path != c.want) {
			t.Errorf("%s: victim %q (%v), want %q", c.name, got.path, ok, c.want)
		}
	}
}
