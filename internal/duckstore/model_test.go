package duckstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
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
		if v := g.one(`SELECT string_agg(name, ',' ORDER BY name) FROM loghorn.tables`); v != "loghorn.favorites,loghorn.fields,loghorn.instances,logs,spans" {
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
	g.add(logRec(t, "api", "app", `,"Severity":"WARN"`))
	tbl := ModelTable{Source: record.SourceLog, Fields: WithFixed(schema.Schema{Fields: []schema.Field{
		{Path: "Severity", Type: schema.TString, Count: 5}}}).Fields}
	withModel(t, g, func() {
		var names []string
		rows, err := g.e.DB().Query(`SELECT column_name FROM duckdb_columns() WHERE table_name = 'logs' AND lower(column_name) = 'severity'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			rows.Scan(&n)
			names = append(names, n)
		}
		if strings.Join(names, ",") != "severity" {
			t.Fatalf("severity columns = %v, want [severity]", names)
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
