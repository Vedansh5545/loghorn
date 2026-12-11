package duckstore

import (
	"reflect"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// writeBatch writes recs as one batch, as the writer does, under wmu.
func writeBatch(e *Engine, recs ...record.Record) {
	e.wmu.Lock()
	defer e.wmu.Unlock()
	e.write(recs)
}

// marks is every stored record's _test (all_records: the parts and the
// archives), by _id.
func marks(t *testing.T, e *Engine) map[int64]bool {
	t.Helper()
	rows, err := e.DB().Query("SELECT _id, _test FROM " + sessionSchema + "all_records")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	m := map[int64]bool{}
	for rows.Next() {
		var id int64
		var test bool
		if err := rows.Scan(&id, &test); err != nil {
			t.Fatal(err)
		}
		m[id] = test
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return m
}

// wantMarks fails unless the stored _test of each id is want's.
func wantMarks(t *testing.T, e *Engine, want map[int64]bool) {
	t.Helper()
	got := marks(t, e)
	for id, w := range want {
		if g, ok := got[id]; !ok || g != w {
			t.Errorf("_id %d: _test %v (stored %v), want %v", id, g, ok, w)
		}
	}
}

// procTests is the test column of every _instances row (all_instances) of
// kind and key; it fails when there is none.
func procTests(t *testing.T, e *Engine, kind, key string) []bool {
	t.Helper()
	rows := ixRows(t, e, "all_instances", "kind = ? AND key = ?", kind, key)
	if len(rows) == 0 {
		t.Fatalf("no %s row %q", kind, key)
	}
	out := make([]bool, len(rows))
	for i, r := range rows {
		out[i] = r.test
	}
	return out
}

func allTrue(bs []bool) bool {
	for _, b := range bs {
		if !b {
			return false
		}
	}
	return true
}

// inst is a record of instance id at minute m with seq, plus kv.
func inst(id string, seq int, m time.Duration, kv ...any) record.Record {
	return withSeq(ixRec("shop", ixT0.Add(m*time.Minute), append([]any{"otel.resource.service.instance.id", id,
		"otel.resource.service.name", "shop-api"}, kv...)...), seq)
}

// TestProcessMarkLateMarker: instance I1 writes child records c1, c2 (no
// marker) in batch 1, then the test span (test.case.name) in batch 2: all
// three rows _test = true, and every _instances row of I1 test = true. A
// second instance I2 with no marker stays false.
func TestProcessMarkLateMarker(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	writeBatch(e, inst("I1", 1, 0), inst("I2", 2, 0), inst("I1", 3, 1))
	wantMarks(t, e, map[int64]bool{1: false, 2: false, 3: false})
	writeBatch(e, inst("I1", 4, 2, "test.case.name", "TestCart"), inst("I2", 5, 2))
	wantMarks(t, e, map[int64]bool{1: true, 2: false, 3: true, 4: true, 5: false})
	if got := procTests(t, e, record.IndexInstance, "I1"); !allTrue(got) {
		t.Errorf("I1 rows test %v", got)
	}
	if got := procTests(t, e, record.IndexInstance, "I2"); got[0] {
		t.Errorf("I2 rows test %v", got)
	}
	if got := ixRows(t, e, "loghorn_db.main._instances", "key = 'I1'"); len(got) != 1 || !got[0].test {
		t.Errorf("file's I1 rows %+v", got)
	}
}

// TestProcessMarkPidAndLaunch: the same for a pid session (no instance id)
// and a launch (loghorn.run.id, no pid). The same pid on another host, and
// another launch of the same app and service, stay false.
func TestProcessMarkPidAndLaunch(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	pid := func(host string, seq int, m time.Duration, kv ...any) record.Record {
		return withSeq(ixRec("shop", ixT0.Add(m*time.Minute), append([]any{"process.pid", 42, "service.name", "shop-api",
			"host.name", host}, kv...)...), seq)
	}
	launch := func(run string, seq int, m time.Duration, kv ...any) record.Record {
		return withSeq(ixRec("shop", ixT0.Add(m*time.Minute), append([]any{record.RunIDField, run, "service.name", "shop-api"}, kv...)...), seq)
	}
	writeBatch(e, pid("laptop", 1, 0), pid("other", 2, 0), launch("R1", 3, 0), launch("R2", 4, 0), pid("laptop", 5, 1), launch("R1", 6, 1))
	writeBatch(e, pid("laptop", 7, 2, "test.suite.name", "cart"), launch("R1", 8, 2, "otel.resource.test.suite.name", "cart"))
	wantMarks(t, e, map[int64]bool{1: true, 2: false, 3: true, 4: false, 5: true, 6: true, 7: true, 8: true})
	for _, r := range ixRows(t, e, "all_instances", "true") {
		want := r.key == "pid:laptop:shop-api:42:1" || r.key == record.LaunchKey("R1", "shop", "shop-api")
		if r.test != want {
			t.Errorf("%s %q: test %v, want %v", r.kind, r.key, r.test, want)
		}
	}
}

// TestProcessMarkSameBatch: a child before its marker inside one batch: both
// are written true, with nothing left for relabel to change.
func TestProcessMarkSameBatch(t *testing.T) {
	recs := []record.Record{inst("I1", 1, 0), inst("I1", 2, 1, "test.case.name", "TestCart"), inst("I2", 3, 1)}
	x := newIndexer(nil, nil)
	b, _ := x.assign(recs)
	if want := []bool{true, true, false}; !reflect.DeepEqual(b.test, want) {
		t.Errorf("assign's test %v, want %v", b.test, want)
	}
	if len(b.marked) != 1 || b.marked[0].procKey != (procKey{record.IndexInstance, "I1"}) {
		t.Errorf("marked %+v", b.marked)
	}
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	writeBatch(e, recs...)
	wantMarks(t, e, map[int64]bool{1: true, 2: true, 3: false})
	if got := procTests(t, e, record.IndexInstance, "I1"); !allTrue(got) {
		t.Errorf("I1 rows test %v", got)
	}
}

// TestProcessMarkSurvivesRestart: batch 1 marks I1; after a reopen (a fresh
// indexer), batch 2's unmarked record of I1 is written true: the mark is
// loaded from _instances.
func TestProcessMarkSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	writeBatch(e, inst("I1", 1, 0, "test.case.name", "TestCart"))
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = openFiles(t, dir, nil)
	defer e.Close()
	writeBatch(e, inst("I1", 2, 1), inst("I2", 3, 1))
	wantMarks(t, e, map[int64]bool{1: true, 2: true, 3: false})
	if !e.ix.tests[procKey{record.IndexInstance, "I1"}] {
		t.Error("the loaded mark is not cached")
	}
}

// TestProcessMarkPidReuse: pid 42 is marked at t0; pid 42 again more than
// PidGap later is a new session, and not a test.
func TestProcessMarkPidReuse(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	pid := func(seq int, at time.Time, kv ...any) record.Record {
		return withSeq(ixRec("shop", at, append([]any{"process.pid", 42, "service.name", "shop-api"}, kv...)...), seq)
	}
	writeBatch(e, pid(1, ixT0, "test.case.name", "TestCart"))
	writeBatch(e, pid(2, ixT0.Add(PidGap+time.Minute)))
	wantMarks(t, e, map[int64]bool{1: true, 2: false})
	rows := ixRows(t, e, "all_instances", "kind = 'pid'")
	if len(rows) != 2 || !rows[0].test || rows[1].test {
		t.Errorf("pid rows %+v", rows)
	}
}

// TestProcessMarkRollback: when the marker's batch is refused, batch 1's
// rows stay false and the cache doesn't hold the mark; the marker again
// later makes them all true.
func TestProcessMarkRollback(t *testing.T) {
	e := openFiles(t, t.TempDir(), func(string) {})
	defer e.Close()
	k := procKey{record.IndexInstance, "I1"}
	writeBatch(e, inst("I1", 1, 0), inst("I1", 2, 1))
	e.wmu.Lock()
	e.rejectRow = func(r record.Record) bool { return r.Seq == 3 }
	e.write([]record.Record{inst("I1", 3, 2, "test.case.name", "TestCart")})
	e.rejectRow = nil
	cached := e.ix.tests[k]
	e.wmu.Unlock()
	if e.failed {
		t.Fatal("a refused row sent the session to memory")
	}
	if cached {
		t.Error("the refused batch's mark is cached")
	}
	wantMarks(t, e, map[int64]bool{1: false, 2: false})
	if got := procTests(t, e, k.kind, k.key); got[0] {
		t.Errorf("I1 rows test %v after the refused batch", got)
	}
	writeBatch(e, inst("I1", 4, 3, "test.case.name", "TestCart"))
	wantMarks(t, e, map[int64]bool{1: true, 2: true, 4: true})
	if got := procTests(t, e, k.kind, k.key); !allTrue(got) {
		t.Errorf("I1 rows test %v", got)
	}
}

// TestProcessMarkTwoEnvs: I1's records in local/dev and local/staging, the
// marker in local/staging: every I1 row is true in both environments, both
// _instances rows are tests, and _env is unchanged.
func TestProcessMarkTwoEnvs(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	const staging = "otel.resource.deployment.environment.name"
	writeBatch(e, inst("I1", 1, 0), inst("I1", 2, 1, staging, "staging"))
	writeBatch(e, inst("I1", 3, 2, staging, "staging", "test.case.name", "TestCart"))
	wantMarks(t, e, map[int64]bool{1: true, 2: true, 3: true})
	rows := ixRows(t, e, "all_instances", "key = 'I1'")
	if len(rows) != 2 || !rows[0].test || !rows[1].test {
		t.Errorf("I1 rows %+v", rows)
	}
	envs := map[int64]string{}
	q, err := e.DB().Query("SELECT _id, _env FROM " + sessionSchema + "all_records")
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	for q.Next() {
		var id int64
		var env string
		if err := q.Scan(&id, &env); err != nil {
			t.Fatal(err)
		}
		envs[id] = env
	}
	if want := map[int64]string{1: "local/dev", 2: "local/staging", 3: "local/staging"}; !reflect.DeepEqual(envs, want) {
		t.Errorf("_env %v, want %v", envs, want)
	}
}

// TestProcessMarkArchivedRowsStay: I1's record archived on day d, its marker
// on d+1: the archived row stays false, the hot rows are true.
func TestProcessMarkArchivedRowsStay(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	d := archDay
	at := func(day, n int, kv ...any) record.Record {
		r := ixRec("shop", time.Unix(int64(day)*86400+3600, 0).UTC(), append([]any{"otel.resource.service.instance.id", "I1"}, kv...)...)
		return withSeq(r, day<<32+n)
	}
	old, hot := at(d, 1), at(d+1, 1)
	writeBatch(e, old)
	if err := e.Archive(d + 1); err != nil {
		t.Fatal(err)
	}
	if len(e.arch.files) != 1 {
		t.Fatalf("%d archives, want 1", len(e.arch.files))
	}
	writeBatch(e, hot)
	marker := at(d+1, 2, "test.case.name", "TestCart")
	writeBatch(e, marker)
	wantMarks(t, e, map[int64]bool{int64(old.Seq): false, int64(hot.Seq): true, int64(marker.Seq): true})
	if got := procTests(t, e, record.IndexInstance, "I1"); !allTrue(got) {
		t.Errorf("I1 rows test %v", got)
	}
}

// TestGroupKeepsRecordRule: two records with no identity in one group, one
// of them marked: only that one is a test; the group's row is a test.
func TestGroupKeepsRecordRule(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	writeBatch(e, withSeq(ixRec("shop", ixT0, "host.name", "laptop"), 1))
	writeBatch(e, withSeq(ixRec("shop", ixT0, "host.name", "laptop", "test.case.name", "TestCart"), 2),
		withSeq(ixRec("shop", ixT0, "host.name", "laptop"), 3))
	wantMarks(t, e, map[int64]bool{1: false, 2: true, 3: false})
	rows := ixRows(t, e, "all_instances", "true")
	if len(rows) != 1 || rows[0].kind != record.IndexGroup || !rows[0].test || rows[0].n != 3 {
		t.Errorf("rows %+v", rows)
	}
}
