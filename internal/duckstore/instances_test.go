package duckstore

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

var ixT0 = time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)

// ixRec is a log record of app at ts (zero: no time) with the given fields,
// given as key, value pairs; an int value is a json.Number.
func ixRec(app string, ts time.Time, kv ...any) record.Record {
	f := map[string]any{"message": "m"}
	for i := 0; i < len(kv); i += 2 {
		v := kv[i+1]
		if n, ok := v.(int); ok {
			v = json.Number(strconv.Itoa(n))
		}
		f[kv[i].(string)] = v
	}
	return record.Record{Time: ts, AppKey: app, Fields: f}
}

type ixRow struct {
	kind, key, envKey                                  string
	app, host, repo, branch, env, service, commit, run sql.NullString
	pid                                                sql.NullInt64
	day                                                sql.NullInt32
	first, last                                        sql.NullTime
	firstID, lastID, n                                 int64
	test                                               bool
	testRun                                            sql.NullString
}

// ixRows reads table's rows (all_instances, or a part's _instances) that
// match where, in key order.
func ixRows(t *testing.T, e *Engine, table, where string, args ...any) []ixRow {
	t.Helper()
	q := "SELECT " + instanceColumns + " FROM " + table + " WHERE " + where + " ORDER BY kind, first_id"
	rows, err := e.DB().Query(q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	var out []ixRow
	for rows.Next() {
		var r ixRow
		if err := rows.Scan(&r.kind, &r.key, &r.app, &r.envKey, &r.host, &r.repo, &r.branch, &r.env, &r.service, &r.commit,
			&r.pid, &r.run, &r.day, &r.first, &r.last, &r.firstID, &r.lastID, &r.n, &r.test, &r.testRun); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func ns(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

func TestInstanceRows(t *testing.T) {
	g := newRig(t)
	id := func(inst, commit string, at time.Duration) record.Record {
		return ixRec("shop", ixT0.Add(at), "otel.resource.service.instance.id", inst,
			"otel.resource.host.name", "laptop", "otel.resource.vcs.repository.url.full", "git@github.com:me/shop.git",
			"otel.resource.vcs.ref.head.name", "fix-bids", "otel.resource.deployment.environment.name", "dev",
			"otel.resource.service.name", "shop-api", "otel.resource.vcs.ref.head.revision", commit)
	}
	g.add(id("A", "c1", 0), id("A", "c2", time.Minute))
	g.add(id("B", "c3", 2*time.Minute))
	rows := ixRows(t, g.e, "all_instances", "true")
	if len(rows) != 2 {
		t.Fatalf("%d rows, want 2: %+v", len(rows), rows)
	}
	a, b := rows[0], rows[1]
	if a.kind != record.IndexInstance || a.key != "A" || a.n != 2 || a.firstID != 1 || a.lastID != 2 ||
		!a.first.Time.Equal(ixT0) || !a.last.Time.Equal(ixT0.Add(time.Minute)) {
		t.Errorf("A = %+v", a)
	}
	if a.app != ns("shop") || a.host != ns("laptop") || a.repo != ns("git@github.com:me/shop.git") || a.branch != ns("fix-bids") ||
		a.env != ns("dev") || a.service != ns("shop-api") || a.commit != ns("c1") || a.pid.Valid || a.day.Valid || a.run.Valid {
		t.Errorf("A facets = %+v (commit is the first record's)", a)
	}
	if b.key != "B" || b.n != 1 || b.firstID != 3 || b.commit != ns("c3") {
		t.Errorf("B = %+v", b)
	}
}

func TestPidInstances(t *testing.T) {
	g := newRig(t)
	pid := func(p int, at time.Duration) record.Record {
		return ixRec("shop", ixT0.Add(at), "otel.resource.process.pid", p, "otel.resource.service.name", "shop-api",
			"otel.resource.host.name", "laptop")
	}
	// Two pre-fork workers, interleaved.
	g.add(pid(101, 0), pid(102, time.Minute), pid(101, 5*time.Minute), pid(102, 10*time.Minute))
	rows := ixRows(t, g.e, "all_instances", "true")
	if len(rows) != 2 || rows[0].n != 2 || rows[1].n != 2 || rows[0].pid.Int64 != 101 || rows[1].pid.Int64 != 102 {
		t.Fatalf("rows %+v", rows)
	}
	if rows[0].key != "pid:laptop:shop-api:101:1" || rows[0].kind != record.IndexPid {
		t.Errorf("key %q", rows[0].key)
	}
	// 29 minutes after its last record: the same session (a later batch);
	// then 31 minutes after that: a new one (in the same batch).
	g.add(pid(101, 34*time.Minute), pid(101, 65*time.Minute))
	rows = ixRows(t, g.e, "all_instances", "pid = 101")
	if len(rows) != 2 || rows[0].n != 3 || rows[1].n != 1 {
		t.Fatalf("rows %+v", rows)
	}
	if rows[1].key != "pid:laptop:shop-api:101:6" || rows[1].firstID != 6 {
		t.Errorf("new session key %q", rows[1].key)
	}
	// A later batch joins the new session, not the old one.
	g.add(pid(101, 70*time.Minute))
	if rows = ixRows(t, g.e, "all_instances", "pid = 101"); len(rows) != 2 || rows[1].n != 2 {
		t.Errorf("rows %+v", rows)
	}
}

func TestPidInstanceAfterRestart(t *testing.T) {
	dir := t.TempDir()
	e := openFiles(t, dir, nil)
	addSync(t, e, withSeq(ixRec("shop", ixT0, "process.pid", 101), 1))
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = openFiles(t, dir, nil)
	defer e.Close()
	addSync(t, e, withSeq(ixRec("shop", ixT0.Add(10*time.Minute), "process.pid", 101), 2))
	rows := ixRows(t, e, "all_instances", "true")
	if len(rows) != 1 || rows[0].n != 2 || rows[0].key != "pid:::101:1" {
		t.Errorf("rows %+v", rows)
	}
}

func TestLaunchAndGroupRows(t *testing.T) {
	g := newRig(t)
	day := int(ixT0.Unix() / 86400)
	g.add(ixRec("shop", ixT0, record.RunIDField, "R"),
		ixRec("shop", ixT0, "host.name", "laptop"),
		ixRec("shop", ixT0.Add(24*time.Hour), "host.name", "laptop"),
		ixRec("shop", ixT0, "host.name", "laptop", "deployment.environment.name", "staging"))
	rows := ixRows(t, g.e, "all_instances", "true")
	if len(rows) != 4 {
		t.Fatalf("%d rows: %+v", len(rows), rows)
	}
	if rows[3].kind != record.IndexLaunch || rows[3].key != record.LaunchKey("R", "shop", "") || rows[3].n != 1 {
		t.Errorf("launch row %+v", rows[3])
	}
	host, env := "laptop", "staging"
	d1 := day + 1
	for i, want := range []struct {
		key string
		day int
		env sql.NullString
	}{
		{GroupKey("shop", &host, nil, nil, nil, nil, nil, &day), day, ns("")},
		{GroupKey("shop", &host, nil, nil, nil, nil, nil, &d1), d1, ns("")},
		{GroupKey("shop", &host, nil, nil, &env, nil, nil, &day), day, ns("staging")},
	} {
		r := rows[i]
		if r.kind != record.IndexGroup || r.key != want.key || r.day.Int32 != int32(want.day) || !r.day.Valid || r.env != want.env || r.host != ns("laptop") {
			t.Errorf("group %d = %+v, want key %s day %d", i, r, want.key, want.day)
		}
	}
	if !strings.HasPrefix(rows[0].key, "group:") || len(rows[0].key) != len("group:")+32 {
		t.Errorf("group key %q", rows[0].key)
	}
}

func TestGroupKey(t *testing.T) {
	// The md5 (by printf | md5) of "shop\x1flaptop\x1f\x00\x1f\x00\x1f\x00\x1f\x00\x1f\x00\x1f20409".
	h, d := "laptop", 20409
	if got := GroupKey("shop", &h, nil, nil, nil, nil, nil, &d); got != "group:6746865f2e78f43d8ca04f4f496c1d04" {
		t.Errorf("GroupKey = %s", got)
	}
	e := ""
	if GroupKey("shop", &e, nil, nil, nil, nil, nil, nil) == GroupKey("shop", nil, nil, nil, nil, nil, nil, nil) {
		t.Error("an empty facet and a NULL one share a key")
	}
}

func TestInstancesNullTime(t *testing.T) {
	g := newRig(t)
	g.add(ixRec("shop", time.Time{}, "process.pid", 7))
	rows := ixRows(t, g.e, "all_instances", "true")
	if len(rows) != 1 || rows[0].n != 1 || rows[0].first.Valid || rows[0].last.Valid {
		t.Fatalf("untimed pid row %+v", rows)
	}
	inst := func(ts time.Time) record.Record { return ixRec("shop", ts, "service.instance.id", "X") }
	g.add(inst(ixT0), inst(time.Time{})) // merged in Go
	g.add(inst(time.Time{}))             // upserted onto a timed row
	rows = ixRows(t, g.e, "all_instances", "key = 'X'")
	if len(rows) != 1 || rows[0].n != 3 || !rows[0].first.Time.Equal(ixT0) || !rows[0].last.Time.Equal(ixT0) {
		t.Errorf("X = %+v", rows)
	}
	// An untimed group record has no day, and a timed pid record joins
	// the untimed session.
	g.add(ixRec("shop", time.Time{}), ixRec("shop", ixT0, "process.pid", 7))
	if rows = ixRows(t, g.e, "all_instances", "kind = 'group'"); len(rows) != 1 || rows[0].day.Valid ||
		rows[0].key != GroupKey("shop", nil, nil, nil, nil, nil, nil, nil) {
		t.Errorf("untimed group %+v", rows)
	}
	if rows = ixRows(t, g.e, "all_instances", "kind = 'pid'"); len(rows) != 1 || rows[0].n != 2 || !rows[0].first.Time.Equal(ixT0) {
		t.Errorf("pid %+v", rows)
	}
}

func TestRunValue(t *testing.T) {
	g := newRig(t)
	g.e.SetRunAttrs(map[string]string{"shop": "acme.run.id"})
	g.add(ixRec("shop", ixT0, "otel.resource.service.instance.id", "i-1", "otel.resource.acme.run.id", "S1"),
		ixRec("shop", ixT0, "otel.resource.service.instance.id", "i-2", "acme.run.id", "S1"),
		ixRec("web", ixT0, "otel.resource.service.instance.id", "i-3", "otel.resource.acme.run.id", "S1"),
		ixRec("shop", ixT0, "acme.run.id", "S1"))
	rows := ixRows(t, g.e, "all_instances", "true")
	if len(rows) != 4 {
		t.Fatalf("rows %+v", rows)
	}
	for _, r := range rows {
		want := ns("")
		if r.app.String == "shop" && r.kind == record.IndexInstance {
			want = ns("S1")
		}
		if r.run != want {
			t.Errorf("%s %s run_value %v, want %v", r.kind, r.key, r.run, want)
		}
	}
}

// TestInstancesRollback: a batch refused as a whole and stored row by row
// counts each stored record once, and a refused record's pid session never
// opens.
func TestInstancesRollback(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	e.wmu.Lock()
	e.rejectRow = func(r record.Record) bool { return r.Seq == 2 }
	e.write([]record.Record{
		withSeq(ixRec("shop", ixT0, "service.instance.id", "A"), 1),
		withSeq(ixRec("shop", ixT0, "process.pid", 9), 2),
		withSeq(ixRec("shop", ixT0, "service.instance.id", "A"), 3),
	})
	e.rejectRow = nil
	e.wmu.Unlock()
	if e.failed {
		t.Fatal("a refused row sent the session to memory")
	}
	rows := ixRows(t, e, "all_instances", "true")
	if len(rows) != 1 || rows[0].key != "A" || rows[0].n != 2 || rows[0].firstID != 1 || rows[0].lastID != 3 {
		t.Fatalf("rows %+v", rows)
	}
	addSync(t, e, withSeq(ixRec("shop", ixT0.Add(time.Minute), "process.pid", 9), 4))
	if rows = ixRows(t, e, "all_instances", "kind = 'pid'"); len(rows) != 1 || rows[0].key != "pid:::9:4" || rows[0].n != 1 {
		t.Errorf("pid rows %+v", rows)
	}
}

// TestInstancesAcrossParts: after a file write fails, later batches go to
// memory, and all_instances merges an instance's rows from both parts.
func TestInstancesAcrossParts(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	inst := func(seq int, at time.Duration) record.Record {
		return withSeq(ixRec("shop", ixT0.Add(at), "service.instance.id", "A"), seq)
	}
	pid := func(seq int, at time.Duration) record.Record {
		return withSeq(ixRec("shop", ixT0.Add(at), "process.pid", 9), seq)
	}
	addSync(t, e, inst(1, 0), pid(2, 0))
	e.wmu.Lock()
	e.failWrites = true
	e.wmu.Unlock()
	addSync(t, e, inst(3, time.Hour), pid(4, time.Minute))
	addSync(t, e, inst(5, 2*time.Hour))
	if !e.failed {
		t.Fatal("the file write did not fail")
	}
	if f, m := ixRows(t, e, "loghorn_db.main._instances", "key = 'A'"), ixRows(t, e, "memory.main._instances", "key = 'A'"); len(f) != 1 || f[0].n != 1 || len(m) != 1 || m[0].n != 2 {
		t.Fatalf("file %+v, memory %+v", f, m)
	}
	rows := ixRows(t, e, "all_instances", "true")
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	a, p := rows[0], rows[1]
	if a.key != "A" || a.n != 3 || a.firstID != 1 || a.lastID != 5 || !a.first.Time.Equal(ixT0) || !a.last.Time.Equal(ixT0.Add(2*time.Hour)) || a.app != ns("shop") {
		t.Errorf("A = %+v", a)
	}
	if p.key != "pid:::9:2" || p.n != 2 || p.lastID != 4 || p.pid.Int64 != 9 {
		t.Errorf("pid = %+v", p)
	}
}

func TestExpireDeletesInstances(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil) // KeepDays 3
	defer e.Close()
	addSync(t, e,
		withSeq(ixRec("shop", ixT0, "service.instance.id", "old"), (archDay-1)<<32+1),
		withSeq(ixRec("shop", ixT0, "service.instance.id", "spans"), (archDay-1)<<32+2),
		withSeq(ixRec("shop", ixT0, "service.instance.id", "spans"), archDay<<32+1),
		withSeq(ixRec("shop", ixT0, "service.instance.id", "new"), archDay<<32+2))
	if err := e.Archive(archDay + 2); err != nil { // cutoff archDay−1: nothing expires
		t.Fatal(err)
	}
	if rows := ixRows(t, e, "all_instances", "true"); len(rows) != 3 {
		t.Fatalf("before expiry: %+v", rows)
	}
	if err := e.Archive(archDay + 3); err != nil { // cutoff archDay
		t.Fatal(err)
	}
	rows := ixRows(t, e, "all_instances", "true")
	if len(rows) != 2 || rows[0].key != "spans" || rows[0].n != 2 || rows[1].key != "new" {
		t.Errorf("after expiry: %+v", rows)
	}
}

func TestGroupKeySQL(t *testing.T) {
	e := openFiles(t, t.TempDir(), nil)
	defer e.Close()
	s := func(v string) *string { return &v }
	d := func(v int) *int { return &v }
	q := "SELECT " + groupKeySQL("?", "?", "?", "?", "?", "?", "?", "CAST(? AS INTEGER)")
	for _, c := range []struct {
		app                                      string
		host, repo, branch, env, service, commit *string
		day                                      *int
	}{
		{"shop", s("laptop"), s("git@github.com:me/shop.git"), s("fix-bids"), s("dev"), s("shop-api"), s("abc"), d(20409)},
		{"shop", nil, nil, nil, nil, nil, nil, nil},
		{"", s("laptop"), nil, s(""), nil, s("shop-api"), nil, d(-1)},
	} {
		want := GroupKey(c.app, c.host, c.repo, c.branch, c.env, c.service, c.commit, c.day)
		var dayArg any
		if c.day != nil {
			dayArg = *c.day
		}
		arg := func(p *string) any {
			if p == nil {
				return nil
			}
			return *p
		}
		var got string
		if err := e.DB().QueryRow(q, c.app, arg(c.host), arg(c.repo), arg(c.branch), arg(c.env), arg(c.service), arg(c.commit), dayArg).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%+v: SQL %s, Go %s", c, got, want)
		}
	}
}

// TestRebuildMatchesLive: the rows EnsureInstances rebuilds from the stored
// records (the file's and an archive's) are the rows the writer indexed.
func TestRebuildMatchesLive(t *testing.T) {
	dir := t.TempDir()
	attrs := map[string]string{"shop": "acme.run.id"}
	open := func() *Engine {
		e, err := OpenFiles(config.Input{}, nil, FileOptions{Dir: dir, KeepDays: 3, RunAttrs: attrs})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := open()
	d1 := floorDay(ixT0)
	d2 := d1 + 1
	var recs []record.Record
	at := func(day int, ts time.Time, app string, kv ...any) {
		r := ixRec(app, ts, kv...)
		r.Seq = day<<32 + len(recs) + 1
		recs = append(recs, r)
	}
	t1 := func(m time.Duration) time.Time { return ixT0.Add(m * time.Minute) }
	t2 := func(m time.Duration) time.Time { return ixT0.Add(24*time.Hour + m*time.Minute) }
	pid := func(p int) []any {
		return []any{"otel.resource.process.pid", p, "otel.resource.service.name", "shop-api", "otel.resource.host.name", "laptop"}
	}
	at(d1, t1(0), "shop", "otel.resource.service.instance.id", "A", "otel.resource.service.name", "shop-api",
		"otel.resource.host.name", "laptop", "acme.run.id", "r1", "deployment.environment.name", "dev")
	at(d1, t1(1), "shop", append(pid(101), "vcs.ref.head.name", "main")...)
	at(d1, t1(2), "shop", pid(102)...)
	at(d1, t1(5), "shop", append(pid(101), "otel.resource.vcs.ref.head.revision", "c1", "acme.run.id", "r3")...)
	at(d1, t1(6), "shop", pid(102)...)
	at(d1, t1(36), "shop", pid(101)...) // 31 minutes later: a new session
	at(d1, t1(40), "shop", record.RunIDField, "R1", "acme.run.id", "r2", "host.name", 42)
	at(d1, t1(41), "shop", "host.name", "laptop", "acme.run.id", "ignored")
	at(d1, t1(42), "shop")
	at(d1, t1(43), "shop", "otel.resource.service.instance.id", "A", "otel.resource.host.name", "laptop",
		"host.name", "other", "vcs.ref.head.revision", "c2")
	at(d1, t1(44), "other", "acme.run.id", "x", "vcs.repository.url.full", "git@github.com:me/shop.git")
	at(d1, t1(45), "other", "service.instance.id", "B", "acme.run.id", "x", "test.case.name", "TestB")
	// The same launch after its lines joined the child's app and service: a
	// second launch row.
	at(d1, t1(46), "other", record.RunIDField, "R1", "otel.resource.service.name", "shop-api")
	// A process whose records split between environments; its test mark is
	// on one environment's record only.
	at(d1, t1(47), "shop", "otel.resource.service.instance.id", "S", "test.case.name", "TestS")
	at(d1, t1(48), "shop", "otel.resource.service.instance.id", "S", "otel.resource.deployment.environment.name", "staging")
	at(d1, time.Time{}, "shop", "host.name", "laptop")
	at(d2, t2(0), "shop", "host.name", "laptop")
	at(d2, t2(1), "shop", "otel.resource.service.instance.id", "A")
	at(d2, t2(2), "shop", pid(101)...)
	at(d2, time.Time{}, "shop", pid(101)...) // untimed, after its session's timed records
	addSync(t, e, recs...)
	// A process whose test mark comes in a later batch than its first
	// record: relabel makes both rows tests, as the rebuild reads them.
	n := len(recs)
	at(d2, t2(3), "shop", "otel.resource.service.instance.id", "L")
	addSync(t, e, recs[n:]...)
	at(d2, t2(4), "shop", "otel.resource.service.instance.id", "L", "test.case.name", "TestL")
	addSync(t, e, recs[n+1:]...)
	if err := e.Archive(d2); err != nil {
		t.Fatal(err)
	}
	if len(e.arch.files) != 2 { // d1's app and test files
		t.Fatalf("%d archives, want 2", len(e.arch.files))
	}
	const table = "loghorn_db.main._instances"
	live := ixRows(t, e, table, "true")
	if len(live) != 16 {
		t.Errorf("%d live rows: %+v", len(live), live)
	}
	if _, err := e.DB().Exec("DELETE FROM loghorn_db.main._meta WHERE key = 'instances_config'"); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = open()
	defer e.Close()
	var progress strings.Builder
	if err := e.EnsureInstances(&progress); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(progress.String(), "indexing runs in 22 records") {
		t.Errorf("progress %q", progress.String())
	}
	rebuilt := ixRows(t, e, table, "true")
	if !reflect.DeepEqual(live, rebuilt) {
		t.Errorf("rebuilt rows differ:\nlive    %+v\nrebuilt %+v", live, rebuilt)
	}
}

// testFlags is the test column of table's rows, by key.
func testFlags(t *testing.T, e *Engine, table string) map[string]bool {
	t.Helper()
	m := map[string]bool{}
	for _, r := range ixRows(t, e, table, "true") {
		m[r.key] = r.test
	}
	return m
}

// TestInstancesTestFlag: a row is a test row when one of its records has a
// key in OTel's test.* namespace, as a record attribute or a resource one;
// an app's own <app>.test.* key doesn't count. The rebuild agrees.
func TestInstancesTestFlag(t *testing.T) {
	dir := t.TempDir()
	open := func() *Engine {
		e, err := OpenFiles(config.Input{}, nil, FileOptions{Dir: dir, KeepDays: 3})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := open()
	d := floorDay(ixT0)
	var recs []record.Record
	at := func(m time.Duration, inst string, kv ...any) {
		r := ixRec("shop", ixT0.Add(m*time.Minute), append([]any{"otel.resource.service.instance.id", inst,
			"otel.resource.service.name", "shop-api"}, kv...)...)
		r.Seq = d<<32 + len(recs) + 1
		recs = append(recs, r)
	}
	at(0, "A", "http.route", "/cart")
	at(1, "A", "test.case.name", "TestCart", "http.route", "/cart")
	at(2, "A")
	at(3, "B", "otel.resource.test.suite.name", "cart")
	at(4, "C", "shop.test.file", "cart_test.go")
	at(5, "D", "http.route", "/bids", "testing", "x", "otel.resource.tests", "y")
	addSync(t, e, recs...)
	const table = "loghorn_db.main._instances"
	want := map[string]bool{"A": true, "B": true, "C": false, "D": false}
	if got := testFlags(t, e, table); !reflect.DeepEqual(got, want) {
		t.Errorf("live test flags %v, want %v", got, want)
	}
	if got := testFlags(t, e, "all_instances"); !reflect.DeepEqual(got, want) {
		t.Errorf("all_instances test flags %v, want %v", got, want)
	}
	if _, err := e.DB().Exec("DELETE FROM loghorn_db.main._meta WHERE key = 'instances_config'"); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = open()
	defer e.Close()
	if err := e.EnsureInstances(nil); err != nil {
		t.Fatal(err)
	}
	if got := testFlags(t, e, table); !reflect.DeepEqual(got, want) {
		t.Errorf("rebuilt test flags %v, want %v", got, want)
	}
}

// TestInstancesTestFlagAcrossBatches: a test record that arrives in a later
// batch than the row's first records still marks the row.
func TestInstancesTestFlagAcrossBatches(t *testing.T) {
	g := newRig(t)
	inst := func(kv ...any) record.Record {
		return ixRec("shop", ixT0, append([]any{"otel.resource.service.instance.id", "A"}, kv...)...)
	}
	g.add(inst())
	if got := testFlags(t, g.e, "all_instances"); got["A"] {
		t.Fatalf("before the test record: %v", got)
	}
	g.add(inst("test.case.name", "TestCart"))
	g.add(inst())
	if got := testFlags(t, g.e, "all_instances"); !got["A"] {
		t.Errorf("after the test record: %v, want A true", got)
	}
}

// TestInstancesTestRun: test_run is the first of cicd.pipeline.run.id,
// test.run.id, test.run_id and loghorn.run.id a row's records give, each
// read resource first, strings only; a group has none. The rebuild agrees.
func TestInstancesTestRun(t *testing.T) {
	dir := t.TempDir()
	open := func() *Engine {
		e, err := OpenFiles(config.Input{}, nil, FileOptions{Dir: dir, KeepDays: 3})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := open()
	d := floorDay(ixT0)
	var recs []record.Record
	at := func(m time.Duration, kv ...any) {
		r := ixRec("shop", ixT0.Add(m*time.Minute), kv...)
		r.Seq = d<<32 + len(recs) + 1
		recs = append(recs, r)
	}
	inst := func(id string, kv ...any) []any {
		return append([]any{"otel.resource.service.instance.id", id, "test.case.name", "T"}, kv...)
	}
	at(0, inst("A", record.RunIDField, "L", "test.run_id", "u", "test.run.id", "t", "cicd.pipeline.run.id", "ci")...)
	at(1, inst("B", record.RunIDField, "L", "test.run_id", "u", "test.run.id", "t")...)
	at(2, inst("C", record.RunIDField, "L", "test.run_id", "u")...)
	at(3, inst("D", record.RunIDField, "L")...)
	at(4, inst("E", "test.run.id", "rec", "otel.resource.test.run.id", "res")...)
	at(5, inst("F", "test.run.id", 7, "test.run_id", "s")...) // a number is not an id
	at(6, inst("G")...)
	at(7, inst("G", "test.run.id", "late")...) // first non-NULL in record order
	at(8, "otel.resource.process.pid", 42, "test.run.id", "p")
	at(9, "test.run.id", "grp", "host.name", "laptop") // a group: no test run
	addSync(t, e, recs...)
	runs := func(table string) map[string]string {
		m := map[string]string{}
		for _, r := range ixRows(t, e, table, "true") {
			k := r.key
			if r.kind != record.IndexInstance {
				k = r.kind
			}
			m[k] = r.testRun.String
			if !r.testRun.Valid {
				m[k] = "<null>"
			}
		}
		return m
	}
	want := map[string]string{"A": "ci", "B": "t", "C": "u", "D": "L", "E": "res", "F": "s", "G": "late",
		record.IndexPid: "p", record.IndexGroup: "<null>"}
	const table = "loghorn_db.main._instances"
	if got := runs(table); !reflect.DeepEqual(got, want) {
		t.Errorf("live test_run %v, want %v", got, want)
	}
	if got := runs("all_instances"); !reflect.DeepEqual(got, want) {
		t.Errorf("all_instances test_run %v, want %v", got, want)
	}
	live := ixRows(t, e, table, "true")
	if _, err := e.DB().Exec("DELETE FROM loghorn_db.main._meta WHERE key = 'instances_config'"); err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	e = open()
	defer e.Close()
	if err := e.EnsureInstances(nil); err != nil {
		t.Fatal(err)
	}
	if got := ixRows(t, e, table, "true"); !reflect.DeepEqual(got, live) {
		t.Errorf("rebuilt rows differ:\nlive    %+v\nrebuilt %+v", live, got)
	}
}

// splitRecs is a process "I1" of app shop whose first record names no
// environment (local/dev) and whose second names staging (local/staging);
// pid session records the same without an id.
func splitRecs(ids bool) (dev, staging record.Record) {
	kv := []any{"otel.resource.service.name", "shop-api", "otel.resource.host.name", "laptop"}
	if ids {
		kv = append(kv, "otel.resource.service.instance.id", "I1")
	} else {
		kv = append(kv, "otel.resource.process.pid", 77)
	}
	dev = ixRec("shop", ixT0, kv...)
	staging = ixRec("shop", ixT0.Add(time.Minute), append([]any{"deployment.environment.name", "staging"}, kv...)...)
	return
}

func TestInstancesEnvKeySplit(t *testing.T) {
	for _, ids := range []bool{true, false} {
		g := newRig(t)
		dev, staging := splitRecs(ids)
		g.add(dev)
		g.add(staging)
		rows := ixRows(t, g.e, "all_instances", "true")
		if len(rows) != 2 {
			t.Fatalf("ids=%v: %d rows, want 2: %+v", ids, len(rows), rows)
		}
		a, b := rows[0], rows[1]
		if a.key != b.key {
			t.Errorf("ids=%v: keys %q, %q differ", ids, a.key, b.key)
		}
		if a.envKey != record.EnvDefault || a.n != 1 || !a.first.Time.Equal(ixT0) || !a.last.Time.Equal(ixT0) || a.test {
			t.Errorf("ids=%v: local/dev row %+v", ids, a)
		}
		if b.envKey != "local/staging" || b.n != 1 || !b.first.Time.Equal(ixT0.Add(time.Minute)) || !b.last.Time.Equal(b.first.Time) || b.test {
			t.Errorf("ids=%v: local/staging row %+v", ids, b)
		}
	}
}

// TestOldInstancesTableReplaced: an _instances made before env_key (PRIMARY
// KEY (kind, key)) is replaced at open, its stamp goes, EnsureInstances
// rebuilds it from the records, and a following Add upserts.
func TestOldInstancesTableReplaced(t *testing.T) {
	dir := t.TempDir()
	open := func() *Engine {
		e, err := OpenFiles(config.Input{}, nil, FileOptions{Dir: dir, KeepDays: 3})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := open()
	dev, staging := splitRecs(true)
	addSync(t, e, withSeq(dev, 1), withSeq(staging, 2))
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	raw := rawEngine(t)
	for _, q := range []string{
		"ATTACH " + lit(filepath.Join(dir, FileName)) + " AS d",
		"DROP TABLE d.main._instances",
		`CREATE TABLE d.main._instances (kind VARCHAR, key VARCHAR, app_key VARCHAR, host VARCHAR, repo VARCHAR, branch VARCHAR, env VARCHAR, service VARCHAR, "commit" VARCHAR, pid BIGINT, run_value VARCHAR, day INTEGER, first_time TIMESTAMP_NS, last_time TIMESTAMP_NS, first_id BIGINT, last_id BIGINT, n BIGINT, test BOOLEAN DEFAULT false, test_run VARCHAR, PRIMARY KEY (kind, key))`,
		"INSERT INTO d.main._instances (kind, key, n, first_id, last_id) VALUES ('instance', 'I1', 2, 1, 2)",
		"CHECKPOINT d",
		"DETACH d",
	} {
		if err := raw.exec(q); err != nil {
			t.Fatal(err)
		}
	}
	e = open()
	defer e.Close()
	if have, err := e.instancesStamp(e.dest.alias); err != nil || have != "" {
		t.Fatalf("stamp %q, %v: want none", have, err)
	}
	if err := e.EnsureInstances(nil); err != nil {
		t.Fatal(err)
	}
	rows := ixRows(t, e, "all_instances", "true")
	if len(rows) != 2 || rows[0].envKey != record.EnvDefault || rows[1].envKey != "local/staging" || rows[0].n != 1 || rows[1].n != 1 {
		t.Fatalf("rebuilt rows %+v", rows)
	}
	more, _ := splitRecs(true)
	addSync(t, e, withSeq(more, 3))
	if rows = ixRows(t, e, "all_instances", "true"); len(rows) != 2 || rows[0].n != 2 {
		t.Errorf("after Add: %+v", rows)
	}
}
