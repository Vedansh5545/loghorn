package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// sqlLine is a log line (old stream app) from service svc.
func sqlLine(i int, svc, extra string) string {
	return fmt.Sprintf(`{"time":"2026-11-17T17:%02d:%02d.000Z","severity":"INFO","message":"m%d","labels":{"schema":"app"},"service":{"name":%q},"code":%d%s}`,
		i/60%60, i%60, i, svc, 200+i%3*100, extra)
}

func sqlStore(t *testing.T, n int) *Store {
	t.Helper()
	s := New(ModeLive)
	for i := 0; i < n; i++ {
		svc := "api"
		if i%2 == 1 {
			svc = "web"
		}
		s.Add(logRecord(t, sqlLine(i, svc, "")), time.Time{})
	}
	return s
}

func sqlRows(t *testing.T, s *Store, q string, max int) SQLResult {
	t.Helper()
	res, err := s.SQL(context.Background(), q, max, nil, SQLOptions{})
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return res
}

func TestStoreSQL(t *testing.T) {
	s := sqlStore(t, 6)
	res := sqlRows(t, s, `SELECT app_key, code, count(*) AS n FROM logs GROUP BY ALL ORDER BY ALL`, 100)
	if strings.Join(res.Columns, ",") != "app_key,code,n" {
		t.Fatalf("columns %v", res.Columns)
	}
	if got := fmt.Sprint(res.Rows); got != "[[api 200 1] [api 300 1] [api 400 1] [web 200 1] [web 300 1] [web 400 1]]" {
		t.Fatalf("rows %s", got)
	}
	if res.Truncated {
		t.Fatal("truncated")
	}
}

func TestStoreSQLCapsRows(t *testing.T) {
	s := sqlStore(t, 25)
	res := sqlRows(t, s, `SELECT seq FROM logs`, 10)
	if len(res.Rows) != 10 || !res.Truncated {
		t.Fatalf("%d rows, truncated %v", len(res.Rows), res.Truncated)
	}
	res = sqlRows(t, s, `SELECT seq FROM logs`, 25)
	if len(res.Rows) != 25 || res.Truncated {
		t.Fatalf("%d rows, truncated %v", len(res.Rows), res.Truncated)
	}
}

func TestStoreSQLRefusesWrites(t *testing.T) {
	s := sqlStore(t, 2)
	if _, err := s.SQL(context.Background(), `DELETE FROM loghorn_db.main.records`, 10, nil, SQLOptions{}); err == nil {
		t.Fatal("DELETE allowed")
	}
	if n := sqlRows(t, s, `SELECT count(*) FROM logs`, 10).Rows[0][0]; n != int64(2) {
		t.Fatalf("count after refused DELETE = %v", n)
	}
}

func TestStoreSQLEmpty(t *testing.T) {
	s := New(ModeLive)
	sqlRows(t, s, `SHOW ALL TABLES`, 10)
	// An empty store still has both tables, with no rows.
	for _, q := range []string{`FROM logs`, `FROM spans`,
		`SELECT severity_text, severity_number FROM logs`, `SELECT severity_text, severity_number FROM spans`} {
		if res := sqlRows(t, s, q, 10); len(res.Rows) != 0 {
			t.Fatalf("%s: %v", q, res.Rows)
		}
	}
}

// TestStoredImports: a finished import's record is "empty" when its level is
// below INFO, whatever its text, and "finished" otherwise, with no level too.
func TestStoredImports(t *testing.T) {
	s := New(ModeLive)
	for id, level := range map[string]string{
		"1": `"severity_number":5`, "2": `"severity_number":9`, "3": `"severity_number":13`,
		"4": `"severity_number":8,"severity_text":"INFO"`, "5": `"x":1`,
	} {
		r := logRecord(t, `{"timestamp":"2026-11-23T10:00:00Z","message":"m",`+level+`}`)
		r.Fields["otel.scope.name"] = duckstore.ImportScope
		r.Fields["event.name"] = duckstore.ImportFinished
		r.Fields[duckstore.ArtifactResourceKey] = id
		s.Add(r, time.Time{})
	}
	// An artifact is test data.
	res, err := s.SQL(context.Background(), `SELECT id, kind FROM (`+StoredImportsSQL+`) ORDER BY id`, 10, nil, SQLOptions{Tests: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(res.Rows), "[[1 empty] [2 finished] [3 finished] [4 empty] [5 finished]]"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestStoreSQLSeesNewFields(t *testing.T) {
	s := sqlStore(t, 2)
	sqlRows(t, s, `SELECT count(*) FROM logs`, 10)
	s.Add(logRecord(t, sqlLine(3, "api", `,"region":"eu"`)), time.Time{})
	res := sqlRows(t, s, `SELECT region FROM logs WHERE region IS NOT NULL`, 10)
	if fmt.Sprint(res.Rows) != "[[eu]]" {
		t.Fatalf("rows %v", res.Rows)
	}
}

// TestModelNoMacros: the run macros (loghorn.this_run_id, this_run_start) are
// retired; calling one is an unknown-function error.
func TestModelNoMacros(t *testing.T) {
	s := sqlStore(t, 1)
	for _, q := range []string{`SELECT loghorn.this_run_id()`, `SELECT loghorn.this_run_start()`} {
		_, err := s.SQL(context.Background(), q, 10, nil, SQLOptions{})
		if err == nil || !strings.Contains(err.Error(), "this_run") {
			t.Errorf("%s: err = %v; want an unknown function", q, err)
		}
	}
}

func TestStoreSQLConcurrent(t *testing.T) {
	s := sqlStore(t, 10)
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			s.Add(logRecord(t, sqlLine(100+i, "api", fmt.Sprintf(`,"f%d":%d`, i, i))), time.Time{})
		}(i)
		go func() {
			defer wg.Done()
			if _, err := s.SQL(context.Background(), `SELECT count(*) FROM logs`, 10, nil, SQLOptions{}); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestStoreSQLRoundsFloats(t *testing.T) {
	s := sqlStore(t, 1)
	res := sqlRows(t, s, `SELECT 0.1 + 0.2 AS x, CAST(2828.0499999999997 AS DOUBLE) AS y, 7.0 / 3 AS z`, 10)
	if fmt.Sprint(res.Rows) != "[[0.3 2828.05 2.33333333333333]]" {
		t.Fatalf("rows %v", res.Rows)
	}
}

func TestStoreSQLLimitKeepsOrder(t *testing.T) {
	s := sqlStore(t, 6)
	res := sqlRows(t, s, "SELECT seq FROM logs ORDER BY seq DESC  -- newest first\n", 2)
	if len(res.Rows) != 2 || !res.Truncated || res.Rows[0][0].(int64) < res.Rows[1][0].(int64) {
		t.Fatalf("rows %v truncated %v", res.Rows, res.Truncated)
	}
	if res := sqlRows(t, s, `DESCRIBE logs`, 3); len(res.Rows) != 3 || !res.Truncated {
		t.Fatalf("DESCRIBE: %d rows", len(res.Rows))
	}
}

// TestStoreSQLOneTablePerSource: records of every old stream are in logs.
func TestStoreSQLOneTablePerSource(t *testing.T) {
	s := New(ModeLive)
	for i, stream := range []string{"app", "app", "App", "db"} {
		s.Add(logRecord(t, strings.Replace(sqlLine(i, "api", ""), `"schema":"app"`, `"schema":"`+stream+`"`, 1)), time.Time{})
	}
	if n := sqlRows(t, s, `SELECT count(*) FROM logs`, 10).Rows[0][0]; n != int64(4) {
		t.Fatalf("logs has %v records, want 4", n)
	}
	if got := fmt.Sprint(sqlRows(t, s, `SELECT name FROM loghorn.tables ORDER BY name`, 10).Rows); got != "[[loghorn.\"columns\"] [loghorn.favorites] [loghorn.fields] [loghorn.flaky_tests] [loghorn.instances] [loghorn.test_cases] [loghorn.test_regressions] [logs] [spans]]" {
		t.Fatalf("loghorn.tables = %s", got)
	}
}

// TestStoreSQLReviewAttacks: the review's exact inputs change nothing and
// read no file.
func TestStoreSQLReviewAttacks(t *testing.T) {
	s := sqlStore(t, 4)
	secret := filepath.Join(t.TempDir(), "secret.csv")
	os.WriteFile(secret, []byte("key,value\nhunter2,x\n"), 0o600)
	for _, q := range []string{
		`WITH d AS (DELETE FROM records RETURNING _id) SELECT (WITH records AS (SELECT 1) SELECT 1), count(*) FROM d`,
		`WITH u AS (UPDATE _fields SET n = 0 RETURNING 1) SELECT (WITH _fields AS (SELECT 1) SELECT 1), count(*) FROM u`,
		`SELECT * FROM (SELECT (WITH "` + secret + `" AS (SELECT 1 a) SELECT a FROM "` + secret + `") AS x), '` + secret + `'`,
		`SELECT * FROM read_csv('` + secret + `')`,
	} {
		res, err := s.SQL(context.Background(), q, 10, nil, SQLOptions{})
		if err == nil {
			t.Errorf("answered %v: %s", res.Rows, q)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("error leaks the file: %v", err)
		}
	}
	if n := sqlRows(t, s, `SELECT count(*) FROM logs`, 10).Rows[0][0]; n != int64(4) {
		t.Fatalf("records after the attacks: %v", n)
	}
}

// TestStoreSQLCapStopsTheQuery: the cap is part of the query, so a huge
// answer is not built before the first row is read.
func TestStoreSQLCapStopsTheQuery(t *testing.T) {
	s := sqlStore(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := s.SQL(ctx, `SELECT range AS n FROM range(10000000000)`, 3, nil, SQLOptions{})
	if err != nil || len(res.Rows) != 3 || !res.Truncated {
		t.Fatalf("%v rows, truncated %v, err %v", len(res.Rows), res.Truncated, err)
	}
}

// TestSQLTrailingSemicolonKeepsCap: a trailing ; (and space) is stripped
// before the row cap wraps the query, so the cap still holds: DuckDB stops
// after max+1 rows instead of building ten billion.
func TestSQLTrailingSemicolonKeepsCap(t *testing.T) {
	s := sqlStore(t, 1)
	for _, q := range []string{
		`SELECT range FROM range(10000000000);`,
		"SELECT range FROM range(10000000000) ;; \n\t",
		"SELECT range FROM range(10000000000) -- a comment",
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res, err := s.SQL(ctx, q, 10, nil, SQLOptions{})
		cancel()
		if err != nil || len(res.Rows) != 10 || !res.Truncated {
			t.Errorf("%q: %d rows, truncated %v, err %v", q, len(res.Rows), res.Truncated, err)
		}
	}
}

// TestSQLTrailingTextRefused: text the row cap cannot wrap is refused, never
// run as it is.
func TestSQLTrailingTextRefused(t *testing.T) {
	s := sqlStore(t, 1)
	for _, q := range []string{
		`SELECT 1; SELECT 2`,
		`SELECT range FROM range(1000000); -- trailing`,
		`SELECT range FROM range(1000000) /*`,
	} {
		if res, err := s.SQL(context.Background(), q, 10, nil, SQLOptions{}); err == nil {
			t.Errorf("%q: answered %d rows", q, len(res.Rows))
		}
	}
	_, err := s.SQL(context.Background(), `SELECT range FROM range(1000000); -- trailing`, 10, nil, SQLOptions{})
	if err == nil || err != errTrailingText {
		t.Errorf("error %v", err)
	}
	// What the guard allows still runs inside the wrapper.
	for _, q := range []string{`DESCRIBE logs`, `SHOW ALL TABLES`, `SUMMARIZE logs`, `FROM logs`} {
		sqlRows(t, s, q, 10)
	}
}

// TestInstancesView: loghorn.instances through Store.SQL gives the run's key
// for an instance that has a run attribute, and the instance's key otherwise.
func TestInstancesView(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	s.SetRunAttrs(map[string]string{"shop": "acme.run.id"})
	at := focusBase()
	a := identRec(at, "a", "service.instance.id", "I1")
	a.Fields["acme.run.id"] = "S1"
	b := identRec(at.Add(time.Minute), "b", "service.instance.id", "I2")
	addAll(s, []record.Record{a, b})
	s.Flush()
	res := sqlRows(t, s, `SELECT key, run_key FROM loghorn.instances ORDER BY key`, 10)
	if got := fmt.Sprint(res.Rows); got != "[[I1 run:S1] [I2 I2]]" {
		t.Fatalf("rows %s", got)
	}
}

func TestModelFixedColumnsAlwaysPresent(t *testing.T) {
	s := sqlStore(t, 2)
	want := "seq,time,app_key,env_key,test,raw,service.instance.id,process.pid,service.name,deployment.environment.name,host.name,vcs.repository.url.full,vcs.ref.head.name,vcs.ref.head.revision,loghorn.run.id"
	var fixed []string
	for _, f := range duckstore.FixedFields {
		fixed = append(fixed, f.Path)
	}
	for _, tbl := range []string{"logs", "spans"} {
		res := sqlRows(t, s, `DESCRIBE `+tbl, 200)
		var names []string
		for _, r := range res.Rows {
			names = append(names, fmt.Sprint(r[0]))
		}
		got := strings.Join(names, ",")
		if !strings.HasPrefix(got, want+","+strings.Join(fixed, ",")) || !strings.HasSuffix(got, ",attributes") {
			t.Errorf("%s columns\n got %s\nwant %s,%s ... attributes", tbl, got, want, strings.Join(fixed, ","))
		}
	}
	sqlRows(t, s, `SELECT trace_id, duration_ms FROM spans`, 10)
}

func TestModelAttributesColumn(t *testing.T) {
	s := New(ModeLive)
	s.Add(logRecord(t, `{"time":"2026-11-17T17:00:00.000Z","severity":"INFO","message":"m","http":{"route":"a"},"http.route":"b"}`), time.Time{})
	res := sqlRows(t, s, `SELECT attributes->>'http.route', attributes->>'$.http.route', list_contains(json_keys(attributes), '_nested.http.route') FROM logs`, 10)
	if got := fmt.Sprint(res.Rows); got != "[[b <nil> true]]" {
		t.Fatalf("rows %s", got)
	}
}

// TestColumnsView: loghorn.columns lists each column of logs and spans once,
// with the type DuckDB gives it; fast ones are those stored on their own.
func TestColumnsView(t *testing.T) {
	s := New(ModeLive)
	s.Add(logRecord(t, sqlLine(1, "api", `,"http.route":"/a","end":"x","seq":7,"process.pid":5`)), time.Time{})
	s.Flush()
	for _, tbl := range []string{"logs", "spans"} {
		got := sqlRows(t, s, `SELECT sql_name, sql_type FROM loghorn.columns WHERE source = '`+tbl+`' ORDER BY ALL`, 500).Rows
		// The columns of tbl as loghorn.tables' own name rule and DuckDB give them.
		want := sqlRows(t, s, `SELECT DISTINCT unnest(string_split(columns, ', ')) AS c FROM loghorn.tables WHERE name = '`+tbl+`' ORDER BY c`, 500).Rows
		var a, b []string
		for _, r := range got {
			a = append(a, fmt.Sprintf("%v %v", r[0], r[1]))
		}
		for _, r := range want {
			b = append(b, fmt.Sprint(r[0]))
		}
		slices.Sort(a)
		slices.Sort(b)
		if !slices.Equal(a, b) {
			t.Errorf("%s:\n got %q\nwant %q", tbl, a, b)
		}
	}
	const promoted = `"deployment.environment.name", "otel.scope.name", "process.pid", "service.instance.id", "service.name", "service.namespace", `
	const vcs = `"vcs.ref.head.name", "vcs.repository.url.full"`
	for tbl, want := range map[string]string{
		"logs":  promoted + vcs + `, app_key, env_key, seq, severity_number, severity_text, span_id, test, "time", trace_id`,
		"spans": promoted + `"span.kind", ` + vcs + `, app_key, duration_ms, env_key, parent_span_id, seq, severity_number, severity_text, span_id, status, test, "time", trace_id`,
	} {
		got := fmt.Sprint(sqlRows(t, s, `SELECT string_agg(sql_name, ', ' ORDER BY trim(sql_name, '"') <> sql_name AND sql_name LIKE '%.%' DESC, trim(sql_name, '"')) FROM loghorn.columns WHERE fast AND source = '`+tbl+`'`, 1).Rows[0][0])
		if got != want {
			t.Errorf("fast columns of %s:\n got %s\nwant %s", tbl, got, want)
		}
	}
	// n is the count of a field; unused is 0, and a column not read from the
	// key of its name has none, whatever that key's own tally (here seq).
	for col, want := range map[string]string{
		`"http.route"`: "[[false 1]]", "trace_id": "[[true <nil>]]", "span_id": "[[true <nil>]]", "seq": "[[true <nil>]]",
		`"process.pid"`: "[[true <nil>]]", `"service.namespace"`: "[[true <nil>]]", `"host.name"`: "[[false <nil>]]",
	} {
		if got := fmt.Sprint(sqlRows(t, s, `SELECT fast, n FROM loghorn.columns WHERE source = 'logs' AND sql_name = '`+col+`'`, 5).Rows); got != want {
			t.Errorf("%s: fast, n = %s, want %s", col, got, want)
		}
	}
}

func TestFieldsView(t *testing.T) {
	s := New(ModeLive)
	s.Add(logRecord(t, sqlLine(1, "api", `,"http.route":"/a","seq":7,"process.pid":5`)), time.Time{})
	s.Add(logRecord(t, sqlLine(2, "web", "")), time.Time{})
	s.Flush()
	res := sqlRows(t, s, `SELECT source, app_key, path, sql_name, sql_type, sum(n) FROM loghorn.fields WHERE path IN ('http.route', 'code') GROUP BY ALL ORDER BY ALL`, 20)
	want := `[[logs api code code BIGINT 1] [logs api http.route "http.route" VARCHAR 1] [logs web code code BIGINT 1]]`
	if got := fmt.Sprint(res.Rows); got != want {
		t.Fatalf("rows %s\nwant %s", got, want)
	}
	res = sqlRows(t, s, `SELECT path, sql_name, sql_type FROM loghorn.fields WHERE path IN ('service.name', 'process.pid') GROUP BY ALL ORDER BY ALL`, 20)
	if got := fmt.Sprint(res.Rows); got != `[[process.pid "process.pid" BIGINT] [service.name "service.name" VARCHAR]]` {
		t.Fatalf("identity rows %s", got)
	}
	// seq is the model's own column: tallied, but no column of its own.
	res = sqlRows(t, s, `SELECT sql_name IS NULL, sql_type IS NULL FROM loghorn.fields WHERE path = 'seq'`, 20)
	if got := fmt.Sprint(res.Rows); got != `[[true true]]` {
		t.Fatalf("seq rows %s", got)
	}
	// Live records are tallied under the (local) day they arrived.
	before := time.Now().Format("2006-01-02")
	res = sqlRows(t, s, `SELECT DISTINCT CAST(day AS VARCHAR) FROM loghorn.fields`, 20)
	after := time.Now().Format("2006-01-02")
	if got := fmt.Sprint(res.Rows); got != "["+"["+before+"]]" && got != "["+"["+after+"]]" {
		t.Fatalf("days %s; want %s", got, before)
	}
}

// TestAttrMacro: attributes is flat (a nested object is stored under its dotted
// key, a clash under _nested.<key>), so the JSON path $.a.b finds nothing and
// only the flat key reads the value.
func TestAttrMacro(t *testing.T) {
	s := New(ModeLive)
	s.Add(logRecord(t, sqlLine(1, "api", `,"a.b":"x","a":{"b":"y"},"$k":"d","p/q":"s","n":"12.5"`)), time.Time{})
	s.Flush()
	res := sqlRows(t, s, `SELECT loghorn.attr(attributes, 'a.b'), attributes->>'a.b', attributes->>'$.a.b', loghorn.attr(attributes, '$k'),
  loghorn.attr(attributes, 'p/q'), loghorn.attr(attributes, 'missing') IS NULL, TRY_CAST(loghorn.attr(attributes, 'n') AS DOUBLE) FROM logs`, 5)
	if got := fmt.Sprint(res.Rows); got != `[[x x <nil> d s true 12.5]]` {
		t.Fatalf("rows %s", got)
	}
}

// TestStoreSQLServiceNameTrap pins the trap the help warns about: an unquoted
// service.name is table service, column name.
func TestStoreSQLServiceNameTrap(t *testing.T) {
	s := viewStore(t)
	sqlRows(t, s, `SELECT "service.name" FROM spans`, 5)
	if _, err := s.SQL(context.Background(), `SELECT service.name FROM spans`, 5, nil, SQLOptions{}); err == nil || !strings.Contains(err.Error(), "service") {
		t.Fatalf("unquoted service.name: err = %v; want DuckDB's error naming service", err)
	}
}

func sqlErrText(t *testing.T, s *Store, q string) string {
	t.Helper()
	_, err := s.SQL(context.Background(), q, 5, nil, SQLOptions{})
	if err == nil {
		t.Fatalf("%s: no error", q)
	}
	return err.Error()
}

func TestStoreSQLDottedNameHint(t *testing.T) {
	s := sqlStore(t, 2)
	for q, want := range map[string]string{
		`SELECT service.name FROM logs`:                     `"service.name" is a column: quote dotted names, e.g. SELECT "service.name" FROM logs`,
		`SELECT l.service.name FROM logs l`:                 `"service.name" is a column: quote dotted names, e.g. SELECT "service.name" FROM logs`,
		"SELECT code\nFROM logs WHERE Service.Name = 'api'": `"Service.Name" is a column`,
		`SELECT service.name.x FROM logs`:                   `"service.name" is a column`,
	} {
		if got := sqlErrText(t, s, q); !strings.Contains(got, want) {
			t.Errorf("%s:\n got %s\nwant it to contain %s", q, got, want)
		}
	}
	// No hint when the dotted name is no column.
	for _, q := range []string{`SELECT foo.bar FROM logs`, `SELECT l.foo.bar FROM logs l`, `SELECT "service".name FROM logs`, `SELECT 'service.name', service.nope FROM logs`} {
		if got := sqlErrText(t, s, q); strings.Contains(got, "is a column") {
			t.Errorf("%s: unexpected hint in %s", q, got)
		}
	}
}

func TestStoreSQLErrorLineNumbers(t *testing.T) {
	s := sqlStore(t, 2)
	if got := sqlErrText(t, s, `SELECT nope FROM logs`); !strings.Contains(got, "LINE 1: SELECT nope") {
		t.Errorf("one line: %s", got)
	}
	if got := sqlErrText(t, s, "SELECT code,\n  nope FROM logs"); !strings.Contains(got, "LINE 2:   nope") {
		t.Errorf("two lines: %s", got)
	}
}

func TestModelSpanFixedColumns(t *testing.T) {
	s := viewStore(t) // spans with no status, status_message or events
	res := sqlRows(t, s, `SELECT count(*) FILTER (WHERE status IS NULL), count(*) FILTER (WHERE status IS DISTINCT FROM 'error'), count(status_message), count(events) FROM spans`, 10)
	if got := fmt.Sprint(res.Rows); got != "[[3 3 0 0]]" {
		t.Fatalf("rows %s", got)
	}
	if got := sqlErrText(t, s, `SELECT status FROM logs`); !strings.Contains(got, `"status"`) {
		t.Fatalf("logs.status: %s", got)
	}
}

// TestSQLByMode: the tables hold one mode: spans and loghorn.instances only
// app records and processes by default, only test ones with Tests, and a
// favorite's view follows spans; loghorn.fields counts both modes.
func TestSQLByMode(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	base := focusBase()
	// One process each, so each has its own instance row.
	recs := []record.Record{
		modeSpan(t, "shop", "a1", "1", "", base, false),
		modeSpan(t, "shop", "a2", "2", "", base.Add(time.Minute), true),
		modeSpan(t, "cart", "a3", "3", "", base.Add(2*time.Minute), true),
	}
	for i := range recs {
		recs[i].Fields["service.instance.id"] = fmt.Sprintf("i%d", i)
	}
	addAll(s, recs)
	favs := []SQLFavorite{{ID: "names", Name: "Names", Scope: "global",
		Query: query.Query{Source: record.SourceOtel, Columns: []string{"name"}}}}
	run := func(q string, tests bool) string {
		t.Helper()
		res, err := s.SQL(context.Background(), q, 100, favs, SQLOptions{Tests: tests})
		if err != nil {
			t.Fatalf("%s (tests %v): %v", q, tests, err)
		}
		return fmt.Sprint(res.Rows)
	}
	for _, c := range []struct {
		q          string
		app, tests string
	}{
		{`SELECT app_key, test FROM spans ORDER BY seq`, "[[shop false]]", "[[shop true] [cart true]]"},
		{`SELECT DISTINCT app_key, test FROM loghorn.instances ORDER BY app_key`, "[[shop false]]", "[[cart true] [shop true]]"},
		{`SELECT count(*) FROM favorites.names`, "[[1]]", "[[2]]"},
		{`SELECT sum(n) FROM loghorn.fields WHERE source = 'spans' AND path = 'test.case.name'`, "[[2]]", "[[2]]"},
	} {
		if got := run(c.q, false); got != c.app {
			t.Errorf("%s: app mode %s, want %s", c.q, got, c.app)
		}
		if got := run(c.q, true); got != c.tests {
			t.Errorf("%s: test mode %s, want %s", c.q, got, c.tests)
		}
	}
}

func traceIDs(t *testing.T, s *Store, q string, max int) ([]string, int) {
	t.Helper()
	ids, matched, err := s.SQLTraceIDs(context.Background(), q, nil, SQLOptions{}, max)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	sort.Strings(ids)
	return ids, matched
}

func TestSQLTraceIDs(t *testing.T) {
	s := sqlStore(t, 6)
	ids, matched := traceIDs(t, s, `SELECT printf('%032x', code) AS trace_id, app_key FROM logs`, 1000)
	want := []string{fmt.Sprintf("%032x", 200), fmt.Sprintf("%032x", 300), fmt.Sprintf("%032x", 400)}
	if !reflect.DeepEqual(ids, want) || matched != 3 {
		t.Fatalf("ids %v matched %d", ids, matched)
	}
	_, _, err := s.SQLTraceIDs(context.Background(), `SELECT code FROM logs`, nil, SQLOptions{}, 1000)
	if !errors.Is(err, ErrNoTraceID) {
		t.Fatalf("no column: %v", err)
	}
	if _, _, err := s.SQLTraceIDs(context.Background(), `DELETE FROM logs`, nil, SQLOptions{}, 1000); err == nil {
		t.Fatal("DELETE allowed")
	}
	if _, _, err := s.SQLTraceIDs(context.Background(), "SELECT 1 AS trace_id; -- x", nil, SQLOptions{}, 1000); !errors.Is(err, errTrailingText) {
		t.Fatalf("trailing text: %v", err)
	}
}

func TestSQLTraceIDsAwkwardRows(t *testing.T) {
	s := sqlStore(t, 1001)
	// NULLs, one trace on many rows, an upper-case alias, mixed case.
	ids, matched := traceIDs(t, s, `SELECT CASE WHEN seq % 3 = 0 THEN NULL WHEN seq % 3 = 1 THEN 'ABCDEF0000000000000000000000000a' ELSE 'abcdef0000000000000000000000000a' END AS TRACE_ID FROM logs`, 1000)
	if !reflect.DeepEqual(ids, []string{"abcdef0000000000000000000000000a"}) || matched != 1 {
		t.Fatalf("ids %v matched %d", ids, matched)
	}
	// 1001 distinct IDs over a bound of 1000: all 1001 read, so the caller
	// can refuse the set with its count.
	ids, matched = traceIDs(t, s, `SELECT printf('%032x', seq + 1) AS trace_id FROM logs`, 1000)
	if len(ids) != 1001 || matched != 1001 {
		t.Fatalf("%d ids, matched %d", len(ids), matched)
	}
	// Empty and all-zero IDs are not traces: they never take a place under
	// the bound, so the set is still seen as over it.
	ids, matched = traceIDs(t, s, `SELECT printf('%032x', seq + 1) AS trace_id FROM logs UNION ALL SELECT '' UNION ALL SELECT ' ' UNION ALL SELECT '00000000000000000000000000000000'`, 1000)
	if len(ids) != 1001 || matched != 1001 {
		t.Fatalf("with empty rows: %d ids, matched %d", len(ids), matched)
	}
	ids, matched = traceIDs(t, s, `SELECT printf('%032x', seq + 1) AS trace_id FROM logs`, 10)
	if len(ids) != 11 || matched != 1001 {
		t.Fatalf("bound 10: %d ids, matched %d", len(ids), matched)
	}
}
