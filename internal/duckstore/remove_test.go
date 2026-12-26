package duckstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/capture"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// ghJob is one import of GitHub job id: its log lines (one with a pid), its
// step's span and its own span, numbered from day's id first. copy marks the
// import, as its run ID does.
func ghJob(t *testing.T, id string, day, first int, copy string) []record.Record {
	t.Helper()
	span := func(sid, parent string) record.Record {
		r, ok := record.NormalizeSpan([]byte(fmt.Sprintf(`{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":%q,"parent_span_id":%q,"name":"s","start":"2026-11-17T17:01:01Z","end":"2026-11-17T17:01:02Z","service.name":"r","attributes":{"gh.job_id":%q,"copy":%q}}`,
			sid, parent, id, copy)))
		if !ok {
			t.Fatal("not a span")
		}
		return r
	}
	mark := fmt.Sprintf(`,"gh.job_id":%q,"copy":%q,"loghorn.run.id":%q`, id, copy, copy+id)
	recs := []record.Record{
		logRec(t, "r", "api", mark),
		logRec(t, "r", "api", mark+`,"only.`+copy+`":1`),
		logRec(t, "r", "api", mark+`,"process.pid":77`),
		span("b0000000000000"+id, "a0000000000000"+id),
		span("a0000000000000"+id, "c000000000000001"),
	}
	for i := range recs {
		recs[i].Seq = day<<32 + first + i
	}
	return recs
}

// ghRoot is the run's root span.
func ghRoot(t *testing.T, day, n int) record.Record {
	r, ok := record.NormalizeSpan([]byte(`{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"c000000000000001","name":"run","start":"2026-11-17T17:01:01Z","service.name":"r","attributes":{"gh.run_attempt":1}}`))
	if !ok {
		t.Fatal("not a span")
	}
	return withSeq(r, day<<32+n)
}

func replaced11(day, before int) Replaced {
	return Replaced{JobIDs: []string{"11"}, JobSpans: []string{"a000000000000011"}, Before: int64(day<<32 + before)}
}

// removal is what a store holds: its records by _id, tallies and index.
func removal(t *testing.T, e *Engine) string {
	t.Helper()
	defer e.ReadLock()()
	out := ""
	for _, q := range []string{
		"SELECT string_agg(_id || ':' || md5(_raw), ',' ORDER BY _id) FROM all_records",
		"SELECT string_agg(concat_ws('/', day, app_key, source, path, n), ',' ORDER BY day, app_key, source, path) FROM (SELECT day, app_key, source, path, sum(n) AS n FROM all_fields GROUP BY ALL)",
		"SELECT string_agg(concat_ws('/', kind, CASE WHEN kind = 'pid' THEN pid::VARCHAR ELSE key END, env_key, n), ',' ORDER BY kind, key, env_key) FROM all_instances",
	} {
		var s *string
		if err := e.DB().QueryRow(q).Scan(&s); err != nil {
			t.Fatal(err)
		}
		if s != nil {
			out += *s
		}
		out += "\n"
	}
	return out
}

// TestRemoveReplaced: wherever the earlier copy of job 11 is stored, removing
// it leaves the store as if only the newer copy had ever been imported: job
// 12, the run's root, app rows and hot rows stay, and so do the tallies and
// index rows they share.
func TestRemoveReplaced(t *testing.T) {
	old := archDay - 3
	for name, c := range map[string]struct {
		day   int // the earlier copy's
		setup func(t *testing.T, e *Engine)
	}{
		"import file of today":  {archDay, func(t *testing.T, e *Engine) {}},
		"unpublished part":      {archDay, nil},
		"archived with others":  {old, func(t *testing.T, e *Engine) { archive(t, e, archDay) }},
		"in the database table": {archDay, nil},
	} {
		t.Run(name, func(t *testing.T) {
			build := func(withOld bool) *Engine {
				e := openFiles(t, t.TempDir(), nil)
				t.Cleanup(func() { e.Close() })
				live := append(tagRows(t, c.day, 1, 20, false), tagRows(t, c.day, 21, 20, true)...)
				if withOld && name == "in the database table" {
					live = append(live, ghJob(t, "11", c.day, 100, "old")...)
				}
				addSync(t, e, live...)
				imp := append(ghJob(t, "12", c.day, 200, "old"), ghRoot(t, c.day, 300))
				if withOld && name != "in the database table" {
					imp = append(ghJob(t, "11", c.day, 100, "old"), imp...)
				}
				mustImport(t, e, imp)
				if c.setup != nil {
					publish(t, e, takeOpen(t, e))
					c.setup(t, e)
				}
				mustImport(t, e, ghJob(t, "11", archDay, 5000, "new"))
				return e
			}
			want := removal(t, build(false))
			e := build(true)
			n, err := e.RemoveReplaced(replaced11(archDay, 5000))
			if err != nil || n != 5 {
				t.Fatalf("removed %d, %v; want 5", n, err)
			}
			if got := removal(t, e); got != want {
				t.Errorf("after the removal:\n%s\nwant, as if never stored:\n%s", got, want)
			}
			if n, err := e.RemoveReplaced(replaced11(archDay, 5000)); err != nil || n != 0 {
				t.Errorf("again: removed %d, %v; want 0", n, err)
			}
		})
	}
}

func archive(t *testing.T, e *Engine, today int) {
	t.Helper()
	if err := e.Archive(today); err != nil {
		t.Fatal(err)
	}
}

// A merged file is replaced with a late single-day file it overlaps, and the
// app's merged file of the same days stays.
func TestRemoveReplacedFromMergedFile(t *testing.T) {
	dir := t.TempDir()
	first := archDay - archDay%mergeBucketDays - mergeBucketDays // a whole past bucket
	writeImport(t, dir, first, tagTest, 1, append(tagRows(t, first, 1, 5, true), ghJob(t, "11", first, 100, "old")...))
	writeImport(t, dir, first+1, tagTest, 2, tagRows(t, first+1, 1, 5, true))
	writeImport(t, dir, first, tagApp, 3, tagRows(t, first, 50, 5, false))
	e := openFiles(t, dir, nil)
	defer func() { e.Close() }()
	e.wmu.Lock()
	var tests []archiveFile
	for _, f := range e.arch.files {
		if f.tag == tagTest {
			tests = append(tests, f)
		}
	}
	err := e.mergeGroup(tests)
	e.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	rowsOnce(t, e, 20)
	n, err := e.RemoveReplaced(replaced11(archDay, 1))
	if err != nil || n != 5 {
		t.Fatalf("removed %d, %v; want 5", n, err)
	}
	rowsOnce(t, e, 15)
	e.Close()
	e = openFiles(t, dir, nil)
	rowsOnce(t, e, 15)
	for _, f := range e.arch.files {
		if f.superseded {
			t.Errorf("%s is superseded", filepath.Base(f.path))
		}
	}
}

// A crash at any point of the rewrite loses no other record, and removing
// again finishes: the store then holds what it should, index included.
func TestRemoveReplacedCrash(t *testing.T) {
	for stop := 1; stop <= 3; stop++ {
		dir := t.TempDir()
		e := openFiles(t, dir, nil)
		mustImport(t, e, append(ghJob(t, "11", archDay, 100, "old"), ghJob(t, "12", archDay, 200, "old")...))
		publish(t, e, takeOpen(t, e))
		mustImport(t, e, ghJob(t, "11", archDay, 5000, "new"))
		publish(t, e, takeOpen(t, e))
		e.wmu.Lock()
		e.stopCommitAfter = stop
		e.wmu.Unlock()
		if _, err := e.RemoveReplaced(replaced11(archDay, 5000)); !errors.Is(err, errStopped) {
			t.Fatalf("stop %d: %v, want errStopped", stop, err)
		}
		e.Close()
		e = openFiles(t, dir, nil)
		if err := e.EnsureInstances(nil); err != nil {
			t.Fatal(err)
		}
		if _, err := e.RemoveReplaced(replaced11(archDay, 5000)); err != nil {
			t.Fatal(err)
		}
		rowsOnce(t, e, 10)
		if n := queryInt(t, e, "SELECT count(*) FROM all_records WHERE attributes ->> '/copy' = 'old' AND attributes ->> '/gh.job_id' = '11'"); n != 0 {
			t.Errorf("stop %d: %d old rows left", stop, n)
		}
		if n := queryInt(t, e, "SELECT sum(n) FROM all_instances"); n != 10 {
			t.Errorf("stop %d: the index counts %d records, want 10", stop, n)
		}
		e.Close()
	}
}

// A removal that failed after its rows left the views is never taken for a
// clean one: after a retry in the same session the index has no stamp, and
// the next open rebuilds it.
func TestRemoveReplacedRetrySameSession(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	defer func() { e.Close() }()
	if err := e.EnsureInstances(nil); err != nil {
		t.Fatal(err)
	}
	mustImport(t, e, append(ghJob(t, "11", archDay, 100, "old"), ghJob(t, "12", archDay, 200, "old")...))
	mustImport(t, e, ghJob(t, "11", archDay, 5000, "new"))
	e.wmu.Lock()
	e.stopCommitAfter = 3
	e.wmu.Unlock()
	if _, err := e.RemoveReplaced(replaced11(archDay, 5000)); !errors.Is(err, errStopped) {
		t.Fatalf("%v, want errStopped", err)
	}
	e.wmu.Lock()
	e.stopCommitAfter = 0
	e.wmu.Unlock()
	mustImport(t, e, ghJob(t, "11", archDay, 9000, "newer"))
	if n, err := e.RemoveReplaced(replaced11(archDay, 9000)); err != nil || n != 5 {
		t.Fatalf("retry removed %d, %v; want 5", n, err)
	}
	e.Close()
	e = openFiles(t, dir, nil)
	if err := e.EnsureInstances(nil); err != nil {
		t.Fatal(err)
	}
	rowsOnce(t, e, 10)
	if n := queryInt(t, e, "SELECT sum(n) FROM all_instances"); n != 10 {
		t.Errorf("the index counts %d records, want 10", n)
	}
}

// A copy another import writes while the parts are published is published
// and removed too, not only counted.
func TestRemoveReplacedDuringImport(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	mustImport(t, e, append(ghJob(t, "11", archDay, 100, "old"), ghJob(t, "11", archDay, 5000, "new")...))
	wrote := false
	e.afterImportExport = func() error {
		if !wrote {
			wrote = true
			mustImport(t, e, ghJob(t, "11", archDay, 300, "other"))
		}
		return nil
	}
	n, err := e.RemoveReplaced(replaced11(archDay, 5000))
	if err != nil || n != 10 {
		t.Fatalf("removed %d, %v; want 10", n, err)
	}
	rowsOnce(t, e, 5)
	if n := queryInt(t, e, "SELECT sum(n) FROM all_instances"); n != 5 {
		t.Errorf("the index counts %d records, want 5", n)
	}
	if n := queryInt(t, e, "SELECT sum(n) FROM all_fields WHERE path = 'gh.job_id'"); n != 5 {
		t.Errorf("gh.job_id is counted %d times, want 5", n)
	}
}

// Two sessions of a pid whose id ranges overlap, as a rebuild can leave
// them: neither is touched, and the index is left for a rebuild.
func TestRemoveReplacedUnclearPid(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	if err := e.EnsureInstances(nil); err != nil {
		t.Fatal(err)
	}
	mustImport(t, e, append(ghJob(t, "11", archDay, 100, "old"), ghJob(t, "11", archDay, 5000, "new")...))
	publish(t, e, takeOpen(t, e))
	e.wmu.Lock()
	err := e.exec("INSERT INTO loghorn_db.main._instances (" + instanceColumns + ") SELECT " +
		"kind, key || 'x', " + instanceColumns[len("kind, key, "):] + " FROM loghorn_db.main._instances WHERE kind = 'pid'")
	e.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if n, err := e.RemoveReplaced(replaced11(archDay, 5000)); err != nil || n != 5 {
		t.Fatalf("removed %d, %v; want 5", n, err)
	}
	if n := queryInt(t, e, "SELECT count(*) FROM all_instances WHERE kind = 'pid'"); n != 2 {
		t.Errorf("%d pid sessions, want both kept", n)
	}
	if err := e.EnsureInstances(nil); err != nil {
		t.Fatal(err)
	}
	if n := queryInt(t, e, "SELECT sum(n) FROM all_instances"); n != 5 {
		t.Errorf("rebuilt, the index counts %d records, want 5", n)
	}
}

// When nothing is left of a day, a superseded file of it goes too: with no
// newer name beside it, the next open would read it again.
func TestRemoveReplacedTakesSuperseded(t *testing.T) {
	dir := t.TempDir()
	old := archDay - 3
	rows := ghJob(t, "11", old, 100, "old")
	for gen := 1; gen <= 2; gen++ {
		writeImport(t, dir, old, tagTest, gen, rows)
		a := filepath.Join(dir, ArchiveDir)
		if err := os.Rename(filepath.Join(a, importArchiveName(old, tagTest, gen)), filepath.Join(a, archiveName(old, old, tagTest, gen))); err != nil {
			t.Fatal(err)
		}
	}
	e := openFiles(t, dir, func(string) {})
	defer func() { e.Close() }()
	rowsOnce(t, e, 5)
	if n, err := e.RemoveReplaced(replaced11(archDay, 1)); err != nil || n != 5 {
		t.Fatalf("removed %d, %v; want 5", n, err)
	}
	e.Close()
	e = openFiles(t, dir, nil)
	rowsOnce(t, e, 0)
}

// An index whose stamp is of another config still waits for its rebuild: a
// removal never stamps it as current.
func TestRemoveReplacedOutdatedStamp(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	if err := e.EnsureInstances(nil); err != nil {
		t.Fatal(err)
	}
	mustImport(t, e, append(ghJob(t, "11", archDay, 100, "old"), ghJob(t, "11", archDay, 5000, "new")...))
	publish(t, e, takeOpen(t, e))
	stamp := func() string {
		e.wmu.Lock()
		defer e.wmu.Unlock()
		s, err := e.instancesStamp(e.dest.alias)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	current := stamp()
	e.wmu.Lock()
	err := e.exec("UPDATE loghorn_db.main._meta SET value = 'outdated' WHERE key = 'instances_config'")
	e.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if n, err := e.RemoveReplaced(replaced11(archDay, 5000)); err != nil || n != 5 {
		t.Fatalf("removed %d, %v; want 5", n, err)
	}
	if got := stamp(); current == "" || got == current {
		t.Errorf("stamp %q after the removal, want it not current (%q)", got, current)
	}
}

const (
	artStart  = `"event.name":"loghorn.import.started","otel.scope.name":"loghorn.import"`
	artFinish = `"event.name":"loghorn.import.finished","otel.scope.name":"loghorn.import"`
)

// artLog is a log record of GitHub artifact id with extra JSON members, as
// its import stores it.
func artLog(t *testing.T, id, copy, extra string, seq int) record.Record {
	return withSeq(logRec(t, "r", "api", fmt.Sprintf(`,"otel.resource.gh.artifact_id":%q,"copy":%q,"loghorn.run.id":%q,%s`, id, copy, copy+id, extra)), seq)
}

// artSpan is a span of GitHub artifact id.
func artSpan(t *testing.T, id, sid, parent string, seq int) record.Record {
	t.Helper()
	r, ok := record.NormalizeSpan([]byte(fmt.Sprintf(`{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":%q,"parent_span_id":%q,"name":"s","start":"2026-11-17T17:01:01Z","service.name":"r","otel.resource.gh.artifact_id":%q}`, sid, parent, id)))
	if !ok {
		t.Fatal("not a span")
	}
	return withSeq(r, seq)
}

// ghArtifact is one import of artifact id, from _id first: its start record,
// two logs (one with a pid), a span, and the finish record unless it was cut
// off.
func ghArtifact(t *testing.T, id string, first int, copy string, whole bool) []record.Record {
	recs := []record.Record{
		artLog(t, id, copy, artStart, first),
		artLog(t, id, copy, `"only.`+copy+`":1`, first+1),
		artLog(t, id, copy, `"process.pid":88`, first+2),
		artSpan(t, id, "d0000000000000"+id, "", first+3),
	}
	if whole {
		recs = append(recs, artLog(t, id, copy, artFinish, first+4))
	}
	return recs
}

func replacedArt(before int, ids ...string) Replaced {
	return Replaced{ArtifactIDs: ids, Before: int64(before)}
}

func TestImportScopeIsCaptures(t *testing.T) {
	if ImportScope != capture.ImportScope {
		t.Errorf("importScope %q, capture's %q", ImportScope, capture.ImportScope)
	}
}

// TestRemoveReplacedArtifact: an earlier whole copy and an earlier cut-off
// copy of artifact 21 go, spans included, and the store is then as if it had
// never held them: artifact 22, a job and the newer copy stay.
func TestRemoveReplacedArtifact(t *testing.T) {
	old, before := (archDay-3)<<32, archDay<<32+5000
	for name, archived := range map[string]bool{"import files": false, "archived with others": true} {
		t.Run(name, func(t *testing.T) {
			build := func(withOld bool) *Engine {
				e := openFiles(t, t.TempDir(), nil)
				t.Cleanup(func() { e.Close() })
				addSync(t, e, append(tagRows(t, archDay-3, 1, 20, false), tagRows(t, archDay-3, 21, 20, true)...)...)
				var imp []record.Record
				if withOld {
					imp = append(imp, ghArtifact(t, "21", old+100, "old", true)...)
				}
				imp = append(imp, ghArtifact(t, "22", old+200, "other", true)...)
				imp = append(imp, ghJob(t, "12", archDay-3, 300, "job")...)
				mustImport(t, e, imp)
				if withOld {
					mustImport(t, e, ghArtifact(t, "21", archDay<<32+100, "cut", false))
				}
				publish(t, e, takeOpen(t, e))
				if archived {
					archive(t, e, archDay)
				}
				mustImport(t, e, ghArtifact(t, "21", before, "new", true))
				return e
			}
			want := removal(t, build(false))
			e := build(true)
			if n, err := e.RemoveReplaced(replacedArt(before, "21")); err != nil || n != 9 {
				t.Fatalf("removed %d, %v; want 9", n, err)
			}
			if got := removal(t, e); got != want {
				t.Errorf("after the removal:\n%s\nwant, as if never stored:\n%s", got, want)
			}
			if n, err := e.RemoveReplaced(replacedArt(before, "21")); err != nil || n != 0 {
				t.Errorf("again: removed %d, %v; want 0", n, err)
			}
		})
	}
}

// A copy that crossed midnight goes whole, finished or cut off. A cut-off
// copy's range ends with the day after its start.
func TestRemoveReplacedArtifactAcrossMidnight(t *testing.T) {
	for _, whole := range []bool{true, false} {
		e := openFiles(t, t.TempDir(), nil)
		recs := ghArtifact(t, "21", (archDay-6)<<32+100, "old", whole)
		for i := range recs[2:] {
			recs[2+i].Seq = (archDay-5)<<32 + 1 + i
		}
		far := artLog(t, "21", "far", `"x":1`, (archDay-4)<<32+1) // in no copy's range
		mustImport(t, e, append(recs, far))
		mustImport(t, e, ghArtifact(t, "21", archDay<<32+1, "new", true))
		if n, err := e.RemoveReplaced(replacedArt(archDay<<32+1, "21")); err != nil || n != int64(len(recs)) {
			t.Errorf("whole %v: removed %d, %v; want %d", whole, n, err, len(recs))
		}
		rowsOnce(t, e, 6)
		e.Close()
	}
}

// A removal that crashed between the two days of a copy finishes when it is
// called again, though the start record went first.
func TestRemoveReplacedArtifactCrash(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	recs := ghArtifact(t, "21", (archDay-1)<<32+100, "old", true)
	for i := range recs[2:] {
		recs[2+i].Seq = archDay<<32 + 1 + i
	}
	mustImport(t, e, append(recs, tagRows(t, archDay-1, 1, 2, true)...))
	mustImport(t, e, ghArtifact(t, "21", archDay<<32+500, "new", true))
	publish(t, e, takeOpen(t, e))
	e.wmu.Lock()
	e.stopCommitAfter = 3
	e.wmu.Unlock()
	if _, err := e.RemoveReplaced(replacedArt(archDay<<32+500, "21")); !errors.Is(err, errStopped) {
		t.Fatalf("%v, want errStopped", err)
	}
	e.Close()
	e = openFiles(t, dir, nil)
	defer func() { e.Close() }()
	if err := e.EnsureInstances(nil); err != nil {
		t.Fatal(err)
	}
	rowsOnce(t, e, 10) // the first day's two are gone
	if n, err := e.RemoveReplaced(replacedArt(archDay<<32+500, "21")); err != nil || n != 3 {
		t.Fatalf("again: removed %d, %v; want 3", n, err)
	}
	rowsOnce(t, e, 7)
}

// A job's log line made to look like the importer's record opens no range,
// also when its gh.job_id is null or stands on the resource.
func TestRemoveReplacedArtifactForged(t *testing.T) {
	for _, job := range []string{`"gh.job_id":"11"`, `"gh.job_id":null`, `"otel.resource.gh.job_id":"11"`, `"otel.resource.gh.job_id":null`,
		`"gh.job_id":{"a":1}`, `"gh.job_id":{}`, `"otel.resource.gh.job_id":{"a":1}`, `"gh":{"job_id":{"a":1}}`} {
		e := openFiles(t, t.TempDir(), nil)
		first := (archDay-3)<<32 + 1
		mustImport(t, e, []record.Record{
			artLog(t, "21", "forged", artStart+","+job, first),
			artLog(t, "21", "x", `"x":1`, first+1),
			artLog(t, "21", "forged", artFinish+","+job, first+2),
		})
		if n, err := e.RemoveReplaced(replacedArt(archDay<<32+1, "21")); err != nil || n != 0 {
			t.Errorf("%s: removed %d, %v; want 0", job, n, err)
		}
		rowsOnce(t, e, 3)
		e.Close()
	}
}

// Replacing a job leaves an artifact's spans that name the job's span as
// their parent, or claim its ID, and its logs that hold the job's ID: the
// artifact may not be stored again.
func TestRemoveReplacedJobKeepsArtifact(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	mustImport(t, e, append(ghJob(t, "11", archDay, 100, "old"),
		artSpan(t, "21", "d000000000000021", "a000000000000011", archDay<<32+200),
		artSpan(t, "21", "a000000000000011", "", archDay<<32+201),
		artLog(t, "21", "x", `"gh.job_id":"11"`, archDay<<32+202)))
	if n, err := e.RemoveReplaced(replaced11(archDay, 5000)); err != nil || n != 5 {
		t.Fatalf("removed %d, %v; want 5", n, err)
	}
	rowsOnce(t, e, 3)
}

// TestArtifactMarksTest: a log or a span that holds an artifact's ID, as a
// record or a resource attribute, is test data, by the Go rule and the SQL
// one alike.
func TestArtifactMarksTest(t *testing.T) {
	e := rawEngine(t)
	if err := e.exec(tableDDL("memory.main.artmark")); err != nil {
		t.Fatal(err)
	}
	for i, key := range []string{"gh.artifact_id", "otel.resource.gh.artifact_id"} {
		sp, ok := record.NormalizeSpan([]byte(fmt.Sprintf(`{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"d000000000000021","name":"s","start":"2026-11-17T17:01:01Z","service.name":"r",%q:"21"}`, key)))
		if !ok {
			t.Fatal("not a span")
		}
		for j, r := range []record.Record{logRec(t, "r", "api", fmt.Sprintf(`,%q:"21"`, key)), sp} {
			r = withSeq(r, 2*i+j+1)
			if !isTestMark(r) {
				t.Errorf("%s: %s is no test mark", key, r.Raw)
			}
			if err := e.appendTo(e.wc, "memory", "artmark", []record.Record{r}, []bool{false}); err != nil {
				t.Fatal(err)
			}
		}
	}
	var n, marked int
	if err := e.wc.QueryRowContext(bg, "SELECT count(*), count(*) FILTER (WHERE "+markSQL+") FROM memory.main.artmark").Scan(&n, &marked); err != nil {
		t.Fatal(err)
	}
	if n != 4 || marked != 4 {
		t.Errorf("SQL marks %d of %d rows, want 4 of 4", marked, n)
	}
}
