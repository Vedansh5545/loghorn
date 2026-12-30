package duckstore

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
)

// v1Columns is the version 1 records table, as loghorn wrote it.
const v1Columns = `_id BIGINT, _time TIMESTAMP_NS, _time_inherited BOOLEAN, _source VARCHAR, _service VARCHAR, _stream VARCHAR, trace_id VARCHAR, span_id VARCHAR, parent_span_id VARCHAR, severity VARCHAR, message VARCHAR, duration_ms DOUBLE, attributes JSON, _raw BLOB`

// v1Fields is the version 1 field tallies table.
const v1Fields = `day INTEGER, service VARCHAR, source VARCHAR, kind VARCHAR, path VARCHAR, n BIGINT, kinds INTEGER, PRIMARY KEY (day, service, source, kind, path)`

// v1Row is one version 1 row; a zero tm is a NULL _time.
type v1Row struct {
	id                      int64
	tm                      time.Time
	inherited               bool
	source, service, stream string
	raw                     string
}

func v1ID(day, k int) int64 { return int64(day)<<32 + int64(k) }

// writeV1Fixture writes dir as a version 1 loghorn left it: the DuckDB file
// (records and _fields, no _meta) holding hot, and an unstamped archive per
// day of archived.
//
// It writes the literal version 1 table definitions, never the current ones
// (tables.go moves on with each version, and a fixture built from it is not
// version 1). Check what a migration wrote through rawEngine and ATTACH ...
// (READ_ONLY), not OpenFiles: OpenFiles refuses a file at any other version,
// so it can't show a half-migrated folder.
func writeV1Fixture(t *testing.T, dir string, hot []v1Row, archived map[int][]v1Row) {
	t.Helper()
	e := rawEngine(t)
	if err := os.MkdirAll(filepath.Join(dir, ArchiveDir), 0o700); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if err := e.exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(table string, rows []v1Row) {
		t.Helper()
		for _, r := range rows {
			var ns any
			if !r.tm.IsZero() {
				ns = r.tm.UnixNano()
			}
			exec("INSERT INTO "+table+" (_id, _time, _time_inherited, _source, _service, _stream, message, attributes, _raw) VALUES (?, make_timestamp_ns(CAST(? AS BIGINT)), ?, ?, ?, ?, 'v1', '{}', encode(?))",
				r.id, ns, r.inherited, r.source, r.service, r.stream, r.raw)
		}
	}
	exec("ATTACH " + lit(filepath.Join(dir, FileName)) + " AS v1")
	exec("CREATE TABLE v1.main.records (" + v1Columns + ")")
	exec("CREATE TABLE v1.main._fields (" + v1Fields + ")")
	exec("INSERT INTO v1.main._fields VALUES (1, 'x', 'log', 'api', 'message', 1, 1)")
	insert("v1.main.records", hot)
	exec("DETACH v1")
	for day, rows := range archived {
		exec("CREATE OR REPLACE TABLE memory.main.a (" + v1Columns + ")")
		insert("memory.main.a", rows)
		exec("COPY (SELECT * FROM memory.main.a ORDER BY _id) TO " + lit(archivePath(dir, day)) + " (FORMAT parquet, COMPRESSION zstd)")
	}
	exec("DROP TABLE IF EXISTS memory.main.a")
}

// v2Row is a row read back after the migration.
type v2Row struct {
	tm                                   sql.NullTime
	inherited                            bool
	source, app                          string
	svc, ns, inst, env, scope, kind, msg sql.NullString
	pid                                  sql.NullInt64
	attrs                                string
}

// v2Rows reads every row of dir's files (archives and DuckDB file, each
// row as stored, duplicates included) by id, through a raw engine.
func v2Rows(t *testing.T, dir string) (map[int64]v2Row, int) {
	t.Helper()
	e := rawEngine(t)
	attachRO(t, e, dir, "f")
	archives, _, err := listArchives(filepath.Join(dir, ArchiveDir))
	if err != nil {
		t.Fatal(err)
	}
	srcs := []string{"SELECT * FROM f.main.records"}
	for _, a := range archives {
		srcs = append(srcs, "SELECT * FROM read_parquet("+lit(a.path)+")")
	}
	out := map[int64]v2Row{}
	n := 0
	for _, src := range srcs {
		rows, err := e.wc.QueryContext(bg, `SELECT _id, _time, _time_inherited, _source, _app_key, "service.name", "service.namespace", "service.instance.id", "deployment.environment.name", "otel.scope.name", "span.kind", message, "process.pid", CAST(attributes AS VARCHAR) FROM (`+src+`)`)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		for rows.Next() {
			var id int64
			var r v2Row
			if err := rows.Scan(&id, &r.tm, &r.inherited, &r.source, &r.app, &r.svc, &r.ns, &r.inst, &r.env, &r.scope, &r.kind, &r.msg, &r.pid, &r.attrs); err != nil {
				t.Fatal(err)
			}
			out[id] = r
			n++
		}
		rows.Close()
	}
	detach(t, e, "f")
	return out, n
}

// columnsOf is the column names of query src.
func columnsOf(t *testing.T, e *Engine, src string) []string {
	t.Helper()
	rows, err := e.wc.QueryContext(bg, "SELECT * FROM ("+src+") LIMIT 0")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	return cols
}

var (
	v1Day = time.Unix(int64(archDay)*86400, 0).UTC()
	// The span names its app by namespace; its resource attributes and scope
	// fill the promoted columns.
	v1Span = `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"b000000000000001","name":"GET /x","kind":"server","start":"2025-11-21T10:00:00Z","duration_ms":5,"service.name":"shop-api","otel.resource.service.namespace":"shop","otel.resource.service.instance.id":"i-1","otel.resource.deployment.environment.name":"dev","otel.resource.process.pid":42,"otel.scope.name":"http","attributes":{"http.request.method":"GET"}}`
	v1Log  = `{"timestamp":"2025-11-21T10:00:01Z","severity":"INFO","message":"hello","labels":{"schema":"api"}}`
	v1OTLP = `{"timestamp":"2025-11-22T10:00:00Z","severity":"INFO","message":"sent","loghorn.source":"otlp","service.name":"mail-worker","otel.scope.name":"mailer","event.name":"mail.sent"}`
	// No time of its own: _time was inherited from the line before.
	v1Untimed = `{"message":"no time","labels":{"schema":"api"}}`
	v1Hot     = `{"timestamp":"2025-11-23T09:00:00Z","severity":"WARNING","message":"hot","labels":{"schema":"db"}}`
)

func v1Fixture() (hot []v1Row, archived map[int][]v1Row) {
	inheritedAt := v1Day.Add(-26*time.Hour + 123456789)
	archived = map[int][]v1Row{
		archDay - 2: {
			{v1ID(archDay-2, 1), time.Date(2025, 11, 21, 10, 0, 0, 0, time.UTC), false, "otel", "shop", "http.server", v1Span},
			// _service shop-api though the line names no service.
			{v1ID(archDay-2, 2), time.Date(2025, 11, 21, 10, 0, 1, 0, time.UTC), false, "log", "shop-api", "api", v1Log},
		},
		archDay - 1: {
			{v1ID(archDay-1, 1), time.Date(2025, 11, 22, 10, 0, 0, 0, time.UTC), false, "log", "mail-worker", "mail.sent", v1OTLP},
			{v1ID(archDay-1, 2), inheritedAt, true, "log", "shop-api", "api", v1Untimed},
		},
	}
	hot = []v1Row{
		{v1ID(archDay, 1), time.Date(2025, 11, 23, 9, 0, 0, 0, time.UTC), false, "log", "default", "db", v1Hot},
	}
	return hot, archived
}

func TestMigrateV2(t *testing.T) {
	dir := t.TempDir()
	hot, archived := v1Fixture()
	writeV1Fixture(t, dir, hot, archived)
	for name, v := range versions(t, dir) {
		if v != 1 {
			t.Fatalf("fixture %s at version %d", name, v)
		}
	}
	var out bytes.Buffer
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir, Progress: &out}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), " 3/3 ") {
		t.Errorf("progress:\n%s", out.String())
	}
	vs := versions(t, dir)
	if len(vs) != 3 {
		t.Errorf("files %v", vs)
	}
	for name, v := range vs {
		if v != SchemaVersion {
			t.Errorf("%s at version %d, want %d", name, v, SchemaVersion)
		}
	}
	got, n := v2Rows(t, dir)
	all := append([]v1Row(nil), hot...)
	for _, rows := range archived {
		all = append(all, rows...)
	}
	if n != len(all) {
		t.Errorf("%d rows, want %d", n, len(all))
	}
	for _, w := range all {
		g, ok := got[w.id]
		if !ok {
			t.Errorf("row %d lost", w.id)
			continue
		}
		if !g.tm.Valid || !g.tm.Time.Equal(w.tm) || g.inherited != w.inherited || g.source != w.source || g.app != w.service {
			t.Errorf("row %d: time %v inherited %v source %q app %q; want %v %v %q %q", w.id, g.tm.Time, g.inherited, g.source, g.app, w.tm, w.inherited, w.source, w.service)
		}
		var attrs map[string]any
		if err := json.Unmarshal([]byte(g.attrs), &attrs); err != nil || len(attrs) == 0 {
			t.Errorf("row %d: attributes %s", w.id, g.attrs)
		}
	}
	span := got[v1ID(archDay-2, 1)]
	if span.svc.String != "shop-api" || span.ns.String != "shop" || span.inst.String != "i-1" || span.env.String != "dev" ||
		span.pid.Int64 != 42 || span.scope.String != "http" || span.kind.String != "server" || span.msg.String != "GET /x" {
		t.Errorf("span promoted columns %+v", span)
	}
	lg := got[v1ID(archDay-2, 2)]
	if lg.svc.Valid || lg.ns.Valid || lg.inst.Valid || lg.env.Valid || lg.pid.Valid || lg.scope.Valid || lg.kind.Valid || lg.msg.String != "hello" {
		t.Errorf("log promoted columns %+v", lg)
	}
	otlp := got[v1ID(archDay-1, 1)]
	if otlp.svc.String != "mail-worker" || otlp.scope.String != "mailer" || otlp.kind.Valid {
		t.Errorf("otlp log promoted columns %+v", otlp)
	}

	e := rawEngine(t)
	attachRO(t, e, dir, "f")
	srcs := []string{"SELECT * FROM f.main.records"}
	for day := range archived {
		srcs = append(srcs, "SELECT * FROM read_parquet("+lit(archivePath(dir, day))+")")
	}
	for _, src := range srcs {
		cols := columnsOf(t, e, src)
		if strings.Join(cols, ", ") != strings.ReplaceAll(columnList(), `"`, "") {
			t.Errorf("%s: columns %v", src, cols)
		}
		// Version 1 to 3: the record step, then the column step adding _ts.
		var bad, ts, tm int
		if err := e.wc.QueryRowContext(bg, "SELECT count(*) FILTER (WHERE _ts IS DISTINCT FROM "+tsExpr+"), count(_ts), count(_time) FROM ("+src+")").Scan(&bad, &ts, &tm); err != nil {
			t.Fatal(err)
		}
		if bad != 0 || ts != tm || ts == 0 {
			t.Errorf("%s: %d rows with _ts not the cast of _time; count(_ts) %d, count(_time) %d", src, bad, ts, tm)
		}
	}
	fcols := strings.Join(columnsOf(t, e, "SELECT * FROM f.main._fields"), ",")
	if fcols != "day,app_key,source,path,n,kinds" {
		t.Errorf("_fields columns %s", fcols)
	}
	// The tallies are rebuilt from the rows: per app, every retained day.
	var apps string
	if err := e.wc.QueryRowContext(bg, "SELECT string_agg(DISTINCT app_key, ',' ORDER BY app_key) FROM f.main._fields WHERE path = 'message'").Scan(&apps); err != nil {
		t.Fatal(err)
	}
	if apps != "default,mail-worker,shop-api" {
		t.Errorf("message tallied for apps %q", apps)
	}
	noTmp(t, dir)
}

// A day both archived and still in the DuckDB file (a crash between
// publishing its archive and deleting its rows): both copies migrate, and
// queries see each _id once.
func TestMigrateV2DayInBothTableAndArchive(t *testing.T) {
	dir := t.TempDir()
	hot, archived := v1Fixture()
	hot = append(hot, archived[archDay-1]...)
	writeV1Fixture(t, dir, hot, archived)
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	for name, v := range versions(t, dir) {
		if v != SchemaVersion {
			t.Errorf("%s at version %d, want %d", name, v, SchemaVersion)
		}
	}
	_, stored := v2Rows(t, dir)
	if stored != 7 {
		t.Errorf("%d stored rows, want 7 (two days' rows twice)", stored)
	}
	e := openFiles(t, dir, nil)
	defer e.Close()
	var n, distinct int
	if err := e.DB().QueryRow("SELECT count(*), count(DISTINCT _id) FROM all_records").Scan(&n, &distinct); err != nil {
		t.Fatal(err)
	}
	if n != distinct || n != 5 {
		t.Errorf("all_records: %d rows, %d ids; want 5 and 5", n, distinct)
	}
	var withStream int
	if err := e.DB().QueryRow(`SELECT count(*) FROM all_records WHERE "span.kind" = 'server'`).Scan(&withStream); err != nil || withStream != 1 {
		t.Errorf("v2 columns: %d server spans, err %v", withStream, err)
	}
}

// A row whose _raw no longer normalizes is kept, with its carried values and
// empty attributes.
func TestMigrateV2KeepsUnparseableRow(t *testing.T) {
	dir := t.TempDir()
	at := v1Day.Add(3 * time.Hour)
	bad := v1Row{v1ID(archDay, 1), at, true, "otel", "shop-api", "span", "not json at all"}
	// A log line that is span-shaped now normalizes as a span: another
	// source, so it is kept the same way.
	other := v1Row{v1ID(archDay, 2), at, false, "log", "mail-worker", "log", `{"span_id":"s","start":"2025-11-23T03:00:00Z"}`}
	writeV1Fixture(t, dir, []v1Row{bad, other}, nil)
	if err := Migrate(config.Input{}, nil, MigrateOptions{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	got, n := v2Rows(t, dir)
	if n != 2 {
		t.Fatalf("%d rows, want 2", n)
	}
	for _, w := range []v1Row{bad, other} {
		g := got[w.id]
		if !g.tm.Time.Equal(w.tm) || g.inherited != w.inherited || g.source != w.source || g.app != w.service || g.attrs != "{}" {
			t.Errorf("row %d: %+v", w.id, g)
		}
	}
}
