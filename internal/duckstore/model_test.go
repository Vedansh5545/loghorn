package duckstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore/plantest"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

func appTable() ModelTable {
	return ModelTable{Source: record.SourceLog, Fields: []schema.Field{
		{Path: "code", Type: schema.TInt},
		{Path: "latency", Type: schema.TDuration},
		{Path: "Code", Type: schema.TInt},       // same column as code in DuckDB: no column
		{Path: "App_Key", Type: schema.TString}, // a model column: no column
		{Path: "when", Type: schema.TTimestamp},
		{Path: "http.method", Type: schema.TString},
	}}
}

func spanTable() ModelTable {
	return ModelTable{Source: record.SourceOtel, Fields: []schema.Field{
		{Path: "duration_ms", Type: schema.TFloat},
		{Path: "name", Type: schema.TString},
	}}
}

// withModel applies the model of tables and runs fn under it.
func withModel(t *testing.T, g *rig, fn func(), tables ...ModelTable) {
	t.Helper()
	withModelOf(t, g, Model{Tables: tables}, fn)
}

// withModelOf runs fn with the model m applied.
func withModelOf(t *testing.T, g *rig, m Model, fn func()) {
	t.Helper()
	core, views := ModelDDL(m)
	err := g.e.WithModel(context.Background(), core, views, func() error { fn(); return nil })
	if err != nil {
		t.Fatal(err)
	}
}

func TestModelViews(t *testing.T) {
	g := newRig(t)
	g.add(logRec(t, "api", "app", `,"code":200`), logRec(t, "api", "db", ``))
	withModel(t, g, func() {
		rows, err := g.e.DB().Query(`SELECT column_name, data_type FROM information_schema.columns
			WHERE table_catalog = 'memory' AND table_schema = 'main' AND table_name = 'logs' ORDER BY ordinal_position`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var n, ty string
			rows.Scan(&n, &ty)
			got = append(got, n+" "+ty)
		}
		want := "seq BIGINT|time TIMESTAMP WITH TIME ZONE|app_key VARCHAR|env_key VARCHAR|test BOOLEAN|raw VARCHAR|service.instance.id VARCHAR|process.pid BIGINT|service.name VARCHAR|deployment.environment.name VARCHAR|host.name VARCHAR|vcs.repository.url.full VARCHAR|vcs.ref.head.name VARCHAR|vcs.ref.head.revision VARCHAR|loghorn.run.id VARCHAR|code BIGINT|latency DOUBLE|when TIMESTAMP WITH TIME ZONE|http.method VARCHAR|attributes JSON"
		if strings.Join(got, "|") != want {
			t.Fatalf("logs columns\n got %s\nwant %s", strings.Join(got, "|"), want)
		}
		// Records of every old stream are in the one table.
		if n := g.one(`SELECT count(*) FROM logs`); n != int64(2) {
			t.Fatalf("logs has %v rows, want 2", n)
		}
		if n := g.one(`SELECT count(*) FROM spans`); n != int64(0) {
			t.Fatalf("spans has %v rows, want 0", n)
		}
		if v := g.one(`SELECT string_agg(name, ',' ORDER BY name) FROM loghorn.tables`); v != "loghorn.\"columns\",loghorn.favorites,loghorn.fields,loghorn.flaky_tests,loghorn.instances,loghorn.test_cases,loghorn.test_regressions,logs,spans" {
			t.Fatalf("loghorn.tables = %v", v)
		}
		if n := g.one(`SELECT count(*) FROM information_schema.schemata WHERE catalog_name = 'memory' AND schema_name IN ('logs', 'spans')`); n != int64(0) {
			t.Fatalf("%v logs/spans schemas, want none", n)
		}
	}, appTable(), spanTable())
}

func TestModelValues(t *testing.T) {
	g := newRig(t)
	g.add(
		logRec(t, "api", "app", `,"code":200,"latency":"1.1s","when":"2026-11-23T10:00:01Z","http":{"method":"GET"}`),
		logRec(t, "web", "app", `,"code":"oops","latency":"12ms"`),
		spanRec(t, `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000001","name":"chat","kind":"client","start":"2026-11-17T17:01:01.000Z","end":"2026-11-17T17:01:02.500Z","duration_ms":1500,"service.name":"svc"}`),
	)
	withModel(t, g, func() {
		rows, err := g.e.DB().Query(`SELECT app_key, code, latency, "when" = TIMESTAMPTZ '2026-11-23 10:00:01+00', "http.method", raw LIKE '%oops%' FROM logs ORDER BY seq`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var svc string
			var code, lat, when, method any
			var oops bool
			if err := rows.Scan(&svc, &code, &lat, &when, &method, &oops); err != nil {
				t.Fatal(err)
			}
			got = append(got, strings.Join([]string{svc, str(code), str(lat), str(when), str(method), str(oops)}, ","))
		}
		want := []string{"api,200,1100,true,GET,false", "web,<nil>,12,<nil>,<nil>,true"}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("got  %v\nwant %v", got, want)
		}
		if v := g.one(`SELECT name || ' ' || duration_ms FROM spans`); v != "chat 1500.0" {
			t.Fatalf("spans = %v", v)
		}
	}, appTable(), spanTable())
}

func TestModelDDLAppliedOnlyWhenChanged(t *testing.T) {
	g := newRig(t)
	withModel(t, g, func() {}, appTable())
	if _, err := g.e.DB().Exec(`DROP VIEW memory.main.logs`); err != nil {
		t.Fatal(err)
	}
	count := `SELECT count(*) FROM information_schema.tables WHERE table_catalog = 'memory' AND table_schema = 'main' AND table_name = 'logs'`
	withModel(t, g, func() {
		if v := g.one(count); v != int64(0) {
			t.Fatalf("same DDL ran again: %v views", v)
		}
	}, appTable())
	withModel(t, g, func() {
		if v := g.one(count); v != int64(1) {
			t.Fatalf("changed DDL: %v logs views, want 1", v)
		}
	}, ModelTable{Source: record.SourceLog})
}

func str(v any) string { return fmt.Sprint(v) }

func TestModelTablesView(t *testing.T) {
	g := newRig(t)
	withModel(t, g, func() {
		rows, err := g.e.DB().Query(`SELECT name, columns FROM loghorn.tables WHERE name IN ('logs', 'spans') ORDER BY name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var n, c string
			rows.Scan(&n, &c)
			got = append(got, n+" | "+c)
		}
		want := []string{
			`logs | seq BIGINT, "time" TIMESTAMPTZ, app_key VARCHAR, env_key VARCHAR, test BOOLEAN, raw VARCHAR, "service.instance.id" VARCHAR, "process.pid" BIGINT, "service.name" VARCHAR, "deployment.environment.name" VARCHAR, "host.name" VARCHAR, "vcs.repository.url.full" VARCHAR, "vcs.ref.head.name" VARCHAR, "vcs.ref.head.revision" VARCHAR, "loghorn.run.id" VARCHAR, code BIGINT, latency DOUBLE, "when" TIMESTAMPTZ, "http.method" VARCHAR, attributes JSON`,
			`spans | seq BIGINT, "time" TIMESTAMPTZ, app_key VARCHAR, env_key VARCHAR, test BOOLEAN, raw VARCHAR, "service.instance.id" VARCHAR, "process.pid" BIGINT, "service.name" VARCHAR, "deployment.environment.name" VARCHAR, "host.name" VARCHAR, "vcs.repository.url.full" VARCHAR, "vcs.ref.head.name" VARCHAR, "vcs.ref.head.revision" VARCHAR, "loghorn.run.id" VARCHAR, duration_ms DOUBLE, name VARCHAR, attributes JSON`,
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}, appTable(), spanTable())
}

// TestModelNameClashes: of fields that differ only in case, the one with
// the most values gets the column; a second table of the same source is
// ignored.
func TestModelNameClashes(t *testing.T) {
	g := newRig(t)
	g.add(logRec(t, "api", "app", `,"code":200`), logRec(t, "api", "app", `,"code":300`), logRec(t, "api", "App", `,"Code":"x"`))
	withModel(t, g, func() {
		rows, err := g.e.DB().Query(`SELECT code FROM logs ORDER BY seq`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var v any
			rows.Scan(&v)
			got = append(got, fmt.Sprint(v))
		}
		if strings.Join(got, ",") != "200,300,<nil>" {
			t.Fatalf("code = %v", got)
		}
	},
		ModelTable{Source: record.SourceLog, Fields: []schema.Field{
			{Path: "Code", Type: schema.TString, Count: 1}, {Path: "code", Type: schema.TInt, Count: 2}}},
		ModelTable{Source: record.SourceLog},
	)
}

// TestRelationIgnoresStream: one Relation over a source returns the
// records of every old stream.
func TestRelationIgnoresStream(t *testing.T) {
	g := newRig(t)
	g.add(logRec(t, "api", "app", `,"n":1`), logRec(t, "web", "db", `,"n":2`))
	vals, _ := g.relation(record.SourceLog, "*", schema.Field{Path: "n", Type: schema.TInt})
	if fmt.Sprint(vals) != "[1 2]" {
		t.Fatalf("values %v, want [1 2]", vals)
	}
}

// TestModelIdentityColumns: the nine identity columns are always there, read
// resource first, and a field of the same path has no column of its own.
func TestModelIdentityColumns(t *testing.T) {
	g := newRig(t)
	const res = "otel.resource."
	r1 := logRec(t, "api", "app", ``)
	r1.Fields[res+"host.name"] = "a"
	r1.Fields["host.name"] = "b"
	r1.Fields[res+"service.instance.id"] = "I1"
	r1.Fields[res+"process.pid"] = json.Number("7")
	r1.Fields["vcs.ref.head.name"] = "main"
	r1.Fields["loghorn.run.id"] = 5 // not a string: absent
	r2 := logRec(t, "api", "app", ``)
	r2.Fields["host.name"] = ""
	g.add(r1, r2)
	withModel(t, g, func() {
		var n int
		if err := g.e.DB().QueryRow(`SELECT count(*) FROM information_schema.columns WHERE table_catalog = 'memory'
			AND table_schema = 'main' AND table_name = 'spans' AND column_name IN ('service.instance.id', 'process.pid',
			'service.name', 'deployment.environment.name', 'host.name', 'vcs.repository.url.full', 'vcs.ref.head.name',
			'vcs.ref.head.revision', 'loghorn.run.id')`).Scan(&n); err != nil || n != 9 {
			t.Fatalf("spans has %d identity columns (%v), want 9", n, err)
		}
		rows, err := g.e.DB().Query(`SELECT "host.name", "service.instance.id", "process.pid", "service.name", "vcs.ref.head.name",
			"loghorn.run.id" FROM logs ORDER BY seq`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var h, i, s, b, run sql.NullString
			var p sql.NullInt64
			if err := rows.Scan(&h, &i, &p, &s, &b, &run); err != nil {
				t.Fatal(err)
			}
			got = append(got, fmt.Sprint(h, i, p, s, b, run))
		}
		want := []string{
			"{a true} {I1 true} {7 true} {api true} {main true} { false}",
			"{ false} { false} {0 false} {api true} { false} { false}",
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}, ModelTable{Source: record.SourceLog, Fields: []schema.Field{
		{Path: "host.name", Type: schema.TString}, {Path: "service.name", Type: schema.TString}}}, spanTable())
}

// TestInstancesView: loghorn.instances shows the index with a run_key, and
// its times as TIMESTAMPTZ.
func TestInstancesView(t *testing.T) {
	g := newRig(t)
	g.e.SetRunAttrs(map[string]string{"api": "acme.run.id"})
	a := logRec(t, "api", "app", ``)
	a.Time = time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	a.Fields["otel.resource.service.instance.id"] = "I1"
	a.Fields["acme.run.id"] = "S1"
	b := logRec(t, "api", "app", ``)
	b.Time = a.Time.Add(time.Minute)
	b.Fields["otel.resource.service.instance.id"] = "I2"
	g.add(a, b)
	withModel(t, g, func() {
		rows, err := g.e.DB().Query(`SELECT key, run_key, CAST(timezone('UTC', first_time) AS VARCHAR), n FROM loghorn.instances ORDER BY key`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var k, rk, ft string
			var n int64
			if err := rows.Scan(&k, &rk, &ft, &n); err != nil {
				t.Fatal(err)
			}
			got = append(got, fmt.Sprint(k, " ", rk, " ", ft, " ", n))
		}
		want := "I1 run:S1 2026-11-23 10:00:00 1|I2 I2 2026-11-23 10:01:00 1"
		if strings.Join(got, "|") != want {
			t.Fatalf("got %q\nwant %q", strings.Join(got, "|"), want)
		}
	}, appTable(), spanTable())
}

func TestModelSpanKindColumn(t *testing.T) {
	g := newRig(t)
	span := func(kind string) record.Record {
		return spanRec(t, `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000002","name":"x","kind":"`+kind+`","start":"2026-11-17T17:01:01.000Z","end":"2026-11-17T17:01:02.500Z","duration_ms":1500,"service.name":"svc"}`)
	}
	g.add(span("SERVER"), span("CLIENT"))
	tbl := ModelTable{Source: record.SourceOtel, Fields: WithFixed(schema.Schema{Fields: []schema.Field{
		{Path: "kind", Type: schema.TString}, {Path: "name", Type: schema.TString}}}).Fields}
	withModel(t, g, func() {
		rows, err := g.e.DB().Query(`SELECT "span.kind", kind FROM spans ORDER BY seq`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var a, b sql.NullString
			rows.Scan(&a, &b)
			got = append(got, a.String+"/"+b.String)
		}
		if strings.Join(got, ",") != "server/SERVER,client/CLIENT" {
			t.Fatalf("span.kind, kind = %v", got)
		}
	}, tbl)
}

func TestModelFieldNamedAttributes(t *testing.T) {
	g := newRig(t)
	g.add(logRec(t, "api", "app", `,"Attributes":"x"`))
	withModel(t, g, func() {
		var n int
		if err := g.e.DB().QueryRow(`SELECT count(*) FROM duckdb_columns() WHERE table_name = 'logs' AND lower(column_name) = 'attributes'`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("attributes columns = %d, %v; want 1", n, err)
		}
		if v := g.one(`SELECT typeof(attributes) FROM logs`); v != "JSON" {
			t.Fatalf("attributes is %v, want JSON", v)
		}
		if v := g.one(`SELECT attributes->>'Attributes' FROM logs`); v != "x" {
			t.Fatalf("attributes->>'Attributes' = %v", v)
		}
	}, ModelTable{Source: record.SourceLog, Fields: []schema.Field{{Path: "Attributes", Type: schema.TString, Count: 1}}})
}

// TestModelFixedColumnCaseClash: a fixed path wins a case clash with a field
// that has more values, so the fixed column is always there.
func TestModelFixedColumnCaseClash(t *testing.T) {
	g := newRig(t)
	g.add(logRec(t, "api", "app", `,"Severity_Text":"WARN"`))
	tbl := ModelTable{Source: record.SourceLog, Fields: WithFixed(schema.Schema{Fields: []schema.Field{
		{Path: "Severity_Text", Type: schema.TString, Count: 5}}}).Fields}
	withModel(t, g, func() {
		var names []string
		rows, err := g.e.DB().Query(`SELECT column_name FROM duckdb_columns() WHERE table_name = 'logs' AND lower(column_name) = 'severity_text'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			rows.Scan(&n)
			names = append(names, n)
		}
		if strings.Join(names, ",") != "severity_text" {
			t.Fatalf("severity_text columns = %v, want [severity_text]", names)
		}
	}, tbl)
}

// TestFavoriteViewBindFailure: a favorite view that fails to bind is left
// out with a warning naming it; the model, the other views and fn are not.
func TestFavoriteViewBindFailure(t *testing.T) {
	var warned []string
	e, err := OpenMemory(config.Input{}, func(m string) { warned = append(warned, m) })
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	g := &rig{t: t, e: e}
	g.add(logRec(t, "api", "app", ``))
	m := Model{Tables: []ModelTable{appTable()}, Favorites: []ModelFavorite{
		{ID: "bad", Name: "b", Scope: "global", Table: "logs", RangeFrom: "all", RangeTo: "now", View: "SELECT nope FROM memory.main.logs"},
		{ID: "good one", Name: "g", Scope: "global", Table: "logs", RangeFrom: "all", RangeTo: "now", View: "SELECT seq FROM memory.main.logs"},
	}}
	core, views := ModelDDL(m)
	ran := false
	for range 2 {
		err = e.WithModel(context.Background(), core, views, func() error {
			ran = true
			if n := g.one(`SELECT count(*) FROM favorites."good one"`); n != int64(1) {
				t.Errorf("good view has %v rows", n)
			}
			if n := g.one(`SELECT count(*) FROM logs`); n != int64(1) {
				t.Errorf("logs has %v rows", n)
			}
			if n := g.one(`SELECT count(*) FROM duckdb_views() WHERE database_name = 'memory' AND schema_name = 'favorites'`); n != int64(1) {
				t.Errorf("%v favorite views, want 1", n)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if !ran {
		t.Fatal("fn did not run")
	}
	if len(warned) != 1 || !strings.Contains(warned[0], `favorites."bad"`) {
		t.Fatalf("warnings %q, want one naming favorites.\"bad\"", warned)
	}
}

// TestModelViewsEnvKey: env_key is the record's _env and test its _test,
// in logs, and the model holds one mode: app records, or with Tests only
// test ones.
func TestModelViewsEnvKey(t *testing.T) {
	g := newRig(t)
	g.add(
		logRec(t, "api", "app", `,"test.case.name":"TestX"`),
		logRec(t, "api", "app", `,"deployment.environment.name":"staging"`),
	)
	for _, tests := range []bool{false, true} {
		withModelOf(t, g, Model{Tables: []ModelTable{appTable()}, Tests: tests}, func() {
			var n int
			var env string
			var test bool
			if err := g.e.DB().QueryRow(`SELECT count(*) OVER (), env_key, test FROM logs`).Scan(&n, &env, &test); err != nil {
				t.Fatal(err)
			}
			want := "local/staging"
			if tests {
				want = "local/dev"
			}
			if n != 1 || env != want || test != tests {
				t.Errorf("tests %v: %d rows, env %s, test %v; want 1, %s", tests, n, env, test, want)
			}
		})
	}
}

// testSpan is a span line for TestTestViews: trace and span ids from short
// names, at minute min, with the given name, parent, status and attributes.
func testSpan(t *testing.T, trace, span, parent, name string, min int, status, attrs string) record.Record {
	t.Helper()
	start := time.Date(2026, 11, 20, 10, min, 0, 0, time.UTC)
	st := ""
	if status != "" {
		st = `,"status":"` + status + `"`
	}
	return spanRec(t, fmt.Sprintf(`{"trace_id":"%032s","span_id":"%016s","parent_span_id":%q,"name":%q,"kind":"internal","start":%q,"end":%q,"duration_ms":%d%s,"service.name":"shop-test","service.instance.id":"I-test","attributes":{%s}}`,
		trace, span, parent, name, start.Format(time.RFC3339Nano), start.Add(time.Second).Format(time.RFC3339Nano), 1000+min, st, attrs))
}

// TestTestViews: loghorn.test_cases lists test results (records with
// test.case.result.status, spans named after their test.case.name) from
// spans and logs, with the name, status and error fallbacks, and leaves out
// spans that only carry a stamped test.case.name, spans with no test
// conventions and logs that name no test; flaky_tests and test_regressions are built over it.
func TestTestViews(t *testing.T) {
	g := newRig(t)
	vcs := func(commit, branch string) string {
		return `"vcs.ref.head.revision":"` + commit + `","vcs.ref.head.name":"` + branch + `"`
	}
	levelLog := func(fields string) record.Record {
		line := `{"timestamp":"2026-11-23T10:00:00Z","message":"m","service":{"name":"shop-test"},"test.case.result.status":"",` + fields + `}`
		r, ok := record.Normalize(adapter.New(config.Input{}).ParseLine([]byte(line)), config.Input{})
		if !ok {
			t.Fatalf("not a record: %s", line)
		}
		return r
	}
	g.add(
		// A: TestA fails on c1 (feat).
		testSpan(t, "1", "a", "", "run TestA", 1, "", `"test.case.name":"TestA","test.case.result.status":"fail","exception.message":"want 2",`+vcs("c1", "feat")),
		// B: TestA passes later on c1: flaky.
		testSpan(t, "2", "b", "", "run TestA", 2, "", `"test.case.name":"TestA","test.case.result.status":"pass",`+vcs("c1", "feat")),
		// C: TestB's span, named after it, with error status: TestB fails on feat.
		testSpan(t, "3", "c", "", "TestB", 3, "error", `"test.case.name":"TestB",`+vcs("c2", "feat")),
		// D: TestB's span on main, no status: a pass on base.
		testSpan(t, "4", "d", "", "TestB", 0, "", `"test.case.name":"TestB",`+vcs("c0", "main")),
		// E: a child of C with the test's name stamped on it: no test case.
		testSpan(t, "3", "e", fmt.Sprintf("%016s", "c"), "BEGIN", 3, "error", `"test.case.name":"TestB",`+vcs("c2", "feat")),
		// F, G: TestC fails on another repo's feat and passes on this repo's
		// main: no regression across repos.
		testSpan(t, "6", "f", "", "TestC", 4, "error", `"test.case.name":"TestC",`+vcs("c9", "feat")+`,"vcs.repository.url.full":"github.com/acme/other"`),
		testSpan(t, "7", "g", "", "TestC", 5, "", `"test.case.name":"TestC",`+vcs("c0", "main")),
		// H: a root span with no test conventions: no test case.
		testSpan(t, "8", "h", "", "TestD", 6, "error", vcs("c2", "feat")),
		// I, J: results that arrive as logs: TestE skipped, TestF failed.
		logRec(t, "shop-test", "x", `,"test.case.name":"TestE","test.case.result.status":"skip",`+vcs("c2", "feat")),
		logRec(t, "shop-test", "x", `,"test.case.name":"TestF","test.case.result.status":"FAIL","exception.type":"AssertionError",`+vcs("c2", "feat")),
		// L, M: logs with an empty result, judged by their level: TestG failed,
		// TestH, whose level has no number, passed.
		levelLog(`"severity_text":"boom","severity_number":18,"test.case.name":"TestG"`),
		levelLog(`"severity_text":"error?","test.case.name":"TestH"`),
		// K: a result log that names no test: no test case.
		logRec(t, "shop-test", "x", `,"test.case.result.status":"pass",`+vcs("c2", "feat")),
	)
	spans := ModelTable{Source: record.SourceOtel, Fields: WithFixed(schema.Schema{Source: record.SourceOtel, Fields: spanTable().Fields}).Fields}
	logs := ModelTable{Source: record.SourceLog, Fields: WithFixed(schema.Schema{Source: record.SourceLog}).Fields}
	rows := func(q string) string {
		t.Helper()
		r, err := g.e.DB().Query(q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		defer r.Close()
		cols, _ := r.Columns()
		var out []string
		for r.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			var cells []string
			for _, v := range vals {
				if tm, ok := v.(time.Time); ok {
					v = tm.UTC().Format("15:04")
				}
				cells = append(cells, fmt.Sprint(v))
			}
			out = append(out, strings.Join(cells, " "))
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(out, "\n")
	}
	withModelOf(t, g, Model{Tables: []ModelTable{logs, spans}, Tests: true, BaseBranch: "main"}, func() {
		got := rows(`SELECT "time", test, suite, status, error, duration_ms, "commit", branch, env_key,
			right(trace_id, 1), right(span_id, 1) FROM loghorn.test_cases ORDER BY "time", test`)
		want := strings.Join([]string{
			"10:00 TestB <nil> pass <nil> 1000 c0 main local/dev 4 d",
			"10:01 TestA <nil> fail want 2 1001 c1 feat local/dev 1 a",
			"10:02 TestA <nil> pass <nil> 1002 c1 feat local/dev 2 b",
			"10:03 TestB <nil> fail <nil> 1003 c2 feat local/dev 3 c",
			"10:04 TestC <nil> fail <nil> 1004 c9 feat local/dev 6 f",
			"10:05 TestC <nil> pass <nil> 1005 c0 main local/dev 7 g",
			"10:00 TestG <nil> fail <nil> <nil> <nil> <nil> local/dev <nil> <nil>",
			"10:00 TestH <nil> pass <nil> <nil> <nil> <nil> local/dev <nil> <nil>",
			"10:00 TestE <nil> skip <nil> <nil> c2 feat local/dev <nil> <nil>",
			"10:00 TestF <nil> fail AssertionError <nil> c2 feat local/dev <nil> <nil>",
		}, "\n")
		if got != want {
			t.Errorf("test_cases\n got %s\nwant %s", got, want)
		}
		if got := rows(`SELECT test, suite, "commit", passed, failed, "last" FROM loghorn.flaky_tests`); got != "TestA <nil> c1 1 1 10:02" {
			t.Errorf("flaky_tests = %q", got)
		}
		got = rows(`SELECT test, suite, branch, failed_at, error, right(trace_id, 1), base_branch, base_passed_at FROM loghorn.test_regressions`)
		if got != "TestB <nil> feat 10:03 <nil> 3 main 10:00" {
			t.Errorf("test_regressions = %q", got)
		}
		cols := rows(`SELECT name, columns FROM loghorn.tables WHERE name LIKE 'loghorn.test%' OR name = 'loghorn.flaky_tests' ORDER BY name`)
		wantCols := strings.Join([]string{
			`loghorn.flaky_tests test VARCHAR, suite VARCHAR, commit VARCHAR, passed BIGINT, failed BIGINT, last TIMESTAMPTZ, app_key VARCHAR, repo VARCHAR`,
			`loghorn.test_cases "time" TIMESTAMPTZ, trace_id VARCHAR, span_id VARCHAR, test VARCHAR, suite VARCHAR, status VARCHAR, error VARCHAR, duration_ms DOUBLE, commit VARCHAR, branch VARCHAR, env_key VARCHAR, app_key VARCHAR, repo VARCHAR`,
			`loghorn.test_regressions test VARCHAR, suite VARCHAR, branch VARCHAR, failed_at TIMESTAMPTZ, error VARCHAR, trace_id VARCHAR, base_branch VARCHAR, base_passed_at TIMESTAMPTZ, app_key VARCHAR, repo VARCHAR`,
		}, "\n")
		if cols != wantCols {
			t.Errorf("columns\n got %s\nwant %s", cols, wantCols)
		}
	})
	// Another base branch: no regression against it.
	withModelOf(t, g, Model{Tables: []ModelTable{spans}, Tests: true, BaseBranch: "trunk"}, func() {
		if n := g.one(`SELECT count(*) FROM loghorn.test_regressions`); n != int64(0) {
			t.Errorf("regressions against trunk = %v", n)
		}
	})
	// App mode: the views are there and empty.
	withModelOf(t, g, Model{Tables: []ModelTable{spans}}, func() {
		if n := g.one(`SELECT count(*) FROM loghorn.test_cases`); n != int64(0) {
			t.Errorf("app mode test_cases = %v", n)
		}
	})
}

// TestTestCasesTimePushdown: a "time" filter on loghorn.test_cases reaches
// both records scans (spans and logs) as a filter on _ts, and the view reads
// the records view, not the model's logs and spans. A view that checks
// across a trace (a self-join, or a CTE it reads twice) scans every test
// record whatever the range, and ran out of memory on a large store.
func TestTestCasesTimePushdown(t *testing.T) {
	g := newRig(t)
	for min := 1; min <= 3; min++ {
		g.add(testSpan(t, fmt.Sprint(min), "a", "", "TestA", min, "", `"test.case.name":"TestA","test.case.result.status":"pass"`))
	}
	g.add(logRec(t, "shop-test", "x", `,"test.case.name":"TestB","test.case.result.status":"pass"`))
	spans := ModelTable{Source: record.SourceOtel, Fields: WithFixed(schema.Schema{Source: record.SourceOtel, Fields: spanTable().Fields}).Fields}
	logs := ModelTable{Source: record.SourceLog, Fields: WithFixed(schema.Schema{Source: record.SourceLog}).Fields}
	withModelOf(t, g, Model{Tables: []ModelTable{logs, spans}, Tests: true}, func() {
		// Strictly inside the records' times (the plantest statistics trap).
		from := time.Date(2026, 11, 20, 10, 2, 0, 0, time.UTC)
		plantest.TimeFilters(t, g.e.DB(), `SELECT test FROM loghorn.test_cases WHERE "time" >= ?`, []any{from}, "_ts", plantest.Scans{Tables: 2})
		// A model column of logs or spans comes from one extraction of every
		// field the model has: the view reads the records view instead.
		def, _ := g.one(`SELECT sql FROM duckdb_views() WHERE schema_name = 'loghorn' AND view_name = 'test_cases'`).(string)
		if def == "" || strings.Contains(def, "main.spans") || strings.Contains(def, "main.logs") {
			t.Errorf("test_cases reads a model view (or has no definition):\n%s", def)
		}
	})
}

// TestTestViewsAnyStore: the views bind on a spans table without the fixed
// columns (with no logs table) and over spans with none of the test.*
// fields; a test's span named after its test.case.name is its test case,
// read from the attributes, and a root span with no test conventions is
// none.
func TestTestViewsAnyStore(t *testing.T) {
	g := newRig(t)
	g.add(
		spanRec(t, `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000001","name":"plain","kind":"server","start":"2026-11-17T17:01:01.000Z","end":"2026-11-17T17:01:02.000Z","duration_ms":1000,"service.name":"svc"}`),
		spanRec(t, `{"trace_id":"0af7651916cd43dd8448eb211c80319d","span_id":"a000000000000002","name":"TestEnv","kind":"server","start":"2026-11-17T17:01:01.000Z","end":"2026-11-17T17:01:02.000Z","duration_ms":250,"status":"error","status_message":"boom","service.name":"svc","deployment.environment.name":"test","attributes":{"test.case.name":"TestEnv"}}`),
		spanRec(t, `{"trace_id":"0af7651916cd43dd8448eb211c80319e","span_id":"a000000000000003","name":"TestBare","kind":"server","start":"2026-11-17T17:01:01.000Z","end":"2026-11-17T17:01:02.000Z","duration_ms":250,"status":"error","service.name":"svc","deployment.environment.name":"test"}`),
	)
	withModelOf(t, g, Model{Tables: []ModelTable{spanTable()}, Tests: true}, func() {
		var test, status, errText string
		var dur float64
		if err := g.e.DB().QueryRow(`SELECT test, status, error, duration_ms FROM loghorn.test_cases`).Scan(&test, &status, &errText, &dur); err != nil {
			t.Fatal(err)
		}
		if test != "TestEnv" || status != "fail" || errText != "boom" || dur != 250 {
			t.Errorf("test_cases = %s %s %s %v", test, status, errText, dur)
		}
		if n := g.one(`SELECT count(*) FROM loghorn.test_cases`); n != int64(1) {
			t.Errorf("test_cases has %v rows, want 1 (no bare root span)", n)
		}
		for _, v := range []string{"flaky_tests", "test_regressions"} {
			if n := g.one(`SELECT count(*) FROM loghorn.` + v); n != int64(0) {
				t.Errorf("%s has %v rows", v, n)
			}
		}
	})
}
