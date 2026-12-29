package duckstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// logRec normalizes one log line of stream with extra JSON members, the way
// the recorder does. A top-level "service.instance.id" in extra makes no
// instance identity: a process test uses ixRec(app, ixT0, "service.instance.id", ...).
func logRec(t *testing.T, svc, stream, extra string) record.Record {
	t.Helper()
	line := fmt.Sprintf(`{"timestamp":"2026-11-23T10:00:00.123456789Z","severity":"INFO","message":"m","labels":{"schema":%q},"service":{"name":%q}%s}`, stream, svc, extra)
	r, ok := record.Normalize(adapter.New(config.Input{}).ParseLine([]byte(line)), config.Input{})
	if !ok {
		t.Fatalf("not a record: %s", line)
	}
	if r.AppKey == "" {
		r.AppKey = svc
	}
	return r
}

type rig struct {
	t   *testing.T
	e   *Engine
	seq int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	e, err := OpenMemory(config.Input{}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return &rig{t: t, e: e}
}

func (g *rig) add(rs ...record.Record) []record.Record {
	for i := range rs {
		g.seq++
		rs[i].Seq = g.seq
		g.e.Add(rs[i])
	}
	if !g.e.Sync(5 * time.Second) {
		g.t.Fatal("sync timed out")
	}
	return rs
}

func (g *rig) one(q string, args ...any) any {
	g.t.Helper()
	var v any
	if err := g.e.DB().QueryRow(q, args...).Scan(&v); err != nil {
		g.t.Fatalf("%s: %v", q, err)
	}
	return v
}

// relation runs Relation for one field and returns (value, bad) per row in
// _id order.
func (g *rig) relation(src, svc string, f schema.Field) (vals []any, bad []bool) {
	g.t.Helper()
	q, args := g.e.Relation(src, svc, false, []schema.Field{f}, "", nil)
	rows, err := g.e.DB().Query("SELECT v0, x0 FROM ("+q+") ORDER BY _id", args...)
	if err != nil {
		g.t.Fatalf("%v\n%s", err, q)
	}
	defer rows.Close()
	for rows.Next() {
		var v any
		var x bool
		if err := rows.Scan(&v, &x); err != nil {
			g.t.Fatal(err)
		}
		vals, bad = append(vals, v), append(bad, x)
	}
	return vals, bad
}

func TestRecordsRoundTrip(t *testing.T) {
	g := newRig(t)
	in := g.add(
		logRec(t, "s1", "api", `,"requestId":7,"tags":["a","b"]`),
		logRec(t, "s1", "worker", `,"latency":"250ms"`),
		logRec(t, "s2", "api", `,"requestId":8.5`),
	)
	got, err := g.e.Records(context.Background(), "true")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(in) {
		t.Fatalf("got %d records, want %d", len(got), len(in))
	}
	for i := range in {
		w := in[i]
		if !reflect.DeepEqual(got[i], w) {
			t.Errorf("record %d:\n got %+v\nwant %+v", i, got[i], w)
		}
	}
	if n := g.one(`SELECT count(*) FROM all_records`); n != int64(3) {
		t.Errorf("all_records = %v", n)
	}
}

// TestTallies: a path's tally counts the records of the source and service
// that hold it, over every kind (nulls included), and its kinds give the type:
// int with float is float, a number with a string is a string.
func TestTallies(t *testing.T) {
	g := newRig(t)
	g.add(
		logRec(t, "s1", "api", `,"n":7`),
		logRec(t, "s1", "api", `,"n":7.5,"x":null`),
		logRec(t, "s2", "api", `,"n":"seven"`),
		logRec(t, "s1", "web", `,"w":1`),
		spanRec(t, `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000002","name":"chat","start":"2026-11-17T17:01:01.000Z","end":"2026-11-17T17:01:02.500Z","duration_ms":1500,"service.name":"s1"}`),
	)
	type tally struct {
		count int
		typ   schema.Type
	}
	none := tally{}
	for _, c := range []struct {
		src, svc string
		want     map[string]tally
	}{
		{record.SourceLog, "*", map[string]tally{"n": {3, schema.TString}, "x": {1, schema.TString}, "w": {1, schema.TInt}, "severity_text": {4, schema.TString}, "severity_number": {4, schema.TInt}, "duration_ms": none}},
		{record.SourceLog, "", map[string]tally{"n": {3, schema.TString}, "w": {1, schema.TInt}}},
		{record.SourceLog, "s1", map[string]tally{"n": {2, schema.TFloat}, "x": {1, schema.TString}, "w": {1, schema.TInt}}},
		{record.SourceLog, "s2", map[string]tally{"n": {1, schema.TString}, "x": none, "w": none}},
		{record.SourceOtel, "*", map[string]tally{"duration_ms": {1, schema.TInt}, "n": none, "w": none}},
	} {
		tl, err := g.e.Tallies(c.src, c.svc)
		if err != nil {
			t.Fatal(err)
		}
		sch := schema.FromTallies(c.src, tl)
		for path, w := range c.want {
			f, ok := sch.Field(path)
			got := tally{}
			if ok {
				got = tally{f.Count, f.Type}
			}
			if got != w {
				t.Errorf("%s %s: %s = %+v, want %+v", c.src, c.svc, path, got, w)
			}
		}
	}
}

// TestNumbersAsTextAreCanonical: read as text, a number gives its JSON
// form, which can differ from the line's spelling (1.50 reads "1.5").
func TestNumbersAsTextAreCanonical(t *testing.T) {
	g := newRig(t)
	g.add(logRec(t, "s", "api", `,"v":5`), logRec(t, "s", "api", `,"v":1.50`), logRec(t, "s", "api", `,"v":"x"`))
	vals, _ := g.relation(record.SourceLog, "s", schema.Field{Path: "v", Type: schema.TString})
	want := []any{"5", "1.5", "x"}
	if !reflect.DeepEqual(vals, want) {
		t.Errorf("values %v, want %v", vals, want)
	}
}

// TestRawIsLossless: a line that is not valid UTF-8 is kept byte for byte.
func TestRawIsLossless(t *testing.T) {
	g := newRig(t)
	r := logRec(t, "s", "api", ``)
	r.Raw = append([]byte(`{"labels":{"schema":"api"},"m":"`), 0xff, 0x00, '"', '}')
	g.add(r)
	var raw []byte
	if err := g.e.DB().QueryRow(`SELECT _raw FROM all_records`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, r.Raw) {
		t.Errorf("_raw = %q, want %q", raw, r.Raw)
	}
}

// TestUntimedRecordIsStored: a record with no time keeps its day in _id.
func TestUntimedRecordIsStored(t *testing.T) {
	g := newRig(t)
	r := logRec(t, "s", "api", ``)
	r.Time, r.Seq = time.Time{}, 5<<32+1
	g.e.Add(r)
	g.e.Sync(5 * time.Second)
	if v := g.one(`SELECT _time IS NULL FROM all_records`); v != true {
		t.Errorf("_time IS NULL = %v", v)
	}
	recs, err := g.e.Records(context.Background(), "true")
	if err != nil || len(recs) != 1 {
		t.Fatalf("records %v, %v", recs, err)
	}
	if recs[0].Seq != 5<<32+1 || !recs[0].Time.IsZero() {
		t.Errorf("got seq %d time %v", recs[0].Seq, recs[0].Time)
	}
}

func spanRec(t *testing.T, line string) record.Record {
	t.Helper()
	r, ok := record.NormalizeSpan([]byte(line))
	if !ok {
		t.Fatalf("not a span: %s", line)
	}
	return r
}

// TestCommonColumns: the fixed columns are filled from the fields.
func TestCommonColumns(t *testing.T) {
	g := newRig(t)
	g.add(
		spanRec(t, `{"trace_id":"0AF7651916CD43DD8448EB211C80319C","span_id":"A000000000000002","parent_span_id":"a000000000000001","name":"chat","kind":"client","start":"2026-11-17T17:01:01.000Z","end":"2026-11-17T17:01:02.500Z","duration_ms":1500,"status":"error","service.name":"svc","attributes":{"severity_text":"FATAL","severity_number":21}}`),
		logRec(t, "s", "api", `,"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000002"`),
	)
	type row struct {
		trace, span, parent, level, msg sql.NullString
		number                          sql.NullInt64
		dur                             sql.NullFloat64
	}
	read := func(src string) row {
		var r row
		if err := g.e.DB().QueryRow(`SELECT trace_id, span_id, parent_span_id, severity_text, severity_number, message, duration_ms FROM all_records WHERE _source = ?`, src).
			Scan(&r.trace, &r.span, &r.parent, &r.level, &r.number, &r.msg, &r.dur); err != nil {
			t.Fatal(err)
		}
		return r
	}
	sp := read(record.SourceOtel)
	if sp.trace.String != "0af7651916cd43dd8448eb211c80319c" || sp.span.String != "a000000000000002" || sp.parent.String != "a000000000000001" ||
		sp.level.Valid || sp.number.Valid || sp.msg.String != "chat" || sp.dur.Float64 != 1500 {
		t.Errorf("span row %+v", sp)
	}
	lg := read(record.SourceLog)
	if lg.trace.String != "0af7651916cd43dd8448eb211c80319c" || lg.span.String != "a000000000000002" || lg.parent.Valid ||
		lg.level.String != "INFO" || lg.number.Int64 != 9 || lg.msg.String != "m" || lg.dur.Valid {
		t.Errorf("log row %+v", lg)
	}
}

func TestBadValueIsNullAndFlagged(t *testing.T) {
	g := newRig(t)
	g.add(logRec(t, "s", "api", `,"receiveTimestamp":"soon"`), logRec(t, "s", "api", ``))
	vals, bad := g.relation(record.SourceLog, "s", schema.Field{Path: "receiveTimestamp", Type: schema.TTimestamp})
	if vals[0] != nil || !bad[0] {
		t.Errorf("bad value: got (%v, %v), want (nil, true)", vals[0], bad[0])
	}
	if vals[1] != nil || bad[1] {
		t.Errorf("missing value: got (%v, %v), want (nil, false)", vals[1], bad[1])
	}
	recs, err := g.e.Records(context.Background(), "true")
	if err != nil {
		t.Fatal(err)
	}
	if raw := string(recs[0].Raw); !strings.Contains(raw, `"soon"`) {
		t.Errorf("_raw lost the value: %s", raw)
	}
}

func TestNamesDifferingInCaseStaySeparate(t *testing.T) {
	g := newRig(t)
	g.add(
		logRec(t, "s", "api", `,"userId":1,"a.b":"dot"`),
		logRec(t, "s", "api", `,"userID":2`),
		logRec(t, "S", "API", `,"userId":3`),
	)
	for _, c := range []struct {
		svc, path string
		want      []any
	}{
		{"s", "userId", []any{int64(1), nil}},
		{"s", "userID", []any{nil, int64(2)}},
		{"s", "a.b", []any{"dot", nil}},
		{"S", "userId", []any{int64(3)}},
	} {
		vals, _ := g.relation(record.SourceLog, c.svc, schema.Field{Path: c.path, Type: schema.TInt})
		if c.path == "a.b" {
			vals, _ = g.relation(record.SourceLog, c.svc, schema.Field{Path: c.path, Type: schema.TString})
		}
		if !reflect.DeepEqual(vals, c.want) {
			t.Errorf("%s %s = %v, want %v", c.svc, c.path, vals, c.want)
		}
	}
}

// TestRelationConvertsLikeConvert checks every stored type against every
// effective type: the value and the bad flag must be what schema.Convert gives
// the value as received, except the known differences (D-011 #1).
func TestRelationConvertsLikeConvert(t *testing.T) {
	g := newRig(t)
	stored := map[string]string{ // service -> JSON value of f
		"int": `42`, "neg": `-7`, "float": `1.5`, "intfloat": `3.0`, "str": `"12"`, "strf": `" 2.5 "`,
		"word": `"hello"`, "bool": `true`, "strbool": `"T"`, "ts": `"2026-11-23T10:00:00.5Z"`,
		"dur": `"1m30s"`, "json": `[1,"a"]`, "epoch": `1700000000123`,
		// Go's TrimSpace also trims tabs, newlines and Unicode spaces.
		"tabint": `"\t12\n"`, "tabfloat": `"\r\n2.5\t"`, "tabbool": `"\ttrue\n"`, "tabdur": `"\t1m30s\n"`,
		"tabts": `"\n2026-11-23T10:00:00.5Z\t"`, "nbspint": `" 12　"`,
		// Past BIGINT, spelled unusually, empty, nested, and false.
		"tsns": `"2026-11-23T10:00:00.123456789Z"`, "tsoff": `"2026-11-23T12:00:00.123456789+02:00"`,
		"big": `18446744073709551615`, "exp": `1e3`, "zeros": `1.50`, "null": `null`, "empty": `""`,
		"obj": `[{"a":"<b>"}]`, "false": `false`,
		// Too large for a float: Go marks it bad, DuckDB reads infinity.
		"huge": `1e400`, "nhuge": `-1e400`, "hugestr": `"1e400"`,
	}
	for svc, v := range stored {
		g.add(logRec(t, svc, "conv", `,"f":`+v))
	}
	types := []schema.Type{schema.TInt, schema.TFloat, schema.TBool, schema.TString, schema.TDuration, schema.TTimestamp, schema.TJSON}
	for svc, v := range stored {
		var raw any
		dec := json.NewDecoder(strings.NewReader(v))
		dec.UseNumber()
		if err := dec.Decode(&raw); err != nil {
			t.Fatal(err)
		}
		stype := schema.TallyType("f", schema.Classify(raw))
		for _, et := range types {
			if knownDifference(stype, et, raw) {
				continue
			}
			f := schema.Field{Path: "f", Type: et}
			want := schema.Convert(raw, f)
			vals, bad := g.relation(record.SourceLog, svc, f)
			if len(vals) != 1 {
				t.Fatalf("%s: %d rows", svc, len(vals))
			}
			if bad[0] != want.Bad {
				t.Errorf("%s (%s) as %s: bad = %v, want %v", svc, stype, et, bad[0], want.Bad)
				continue
			}
			if want.Bad || want.Empty {
				continue
			}
			if got, w := vals[0], expect(want, et); !reflect.DeepEqual(got, w) {
				t.Errorf("%s (%s) as %s: got %#v, want %#v", svc, stype, et, got, w)
			}
		}
	}
}

// knownDifference lists the values whose text DuckDB's JSON re-spells when
// read as text: a number with an exponent or trailing zeros gives its
// canonical form (TestNumbersAsTextAreCanonical), and an array keeps <, >
// and & where Go's encoder escapes them. The JSON means the same.
func knownDifference(stored, eff schema.Type, raw any) bool {
	if eff != schema.TString && eff != schema.TJSON {
		return false
	}
	switch x := raw.(type) {
	case json.Number:
		s := x.String()
		return strings.ContainsAny(s, "eE") || (strings.Contains(s, ".") && strings.HasSuffix(s, "0") && !strings.HasSuffix(s, ".0"))
	case []any:
		b, _ := json.Marshal(x)
		return strings.Contains(string(b), `\u00`)
	}
	return false
}

func expect(v schema.Value, t schema.Type) any {
	switch t {
	case schema.TInt:
		return v.Int
	case schema.TFloat, schema.TDuration:
		return v.Num
	case schema.TBool:
		return v.Bool
	case schema.TTimestamp:
		return v.Time.UTC()
	}
	return v.Str
}

// TestMemoryEngineSpillsToItsOwnTempDir: an in-memory engine (loghorn
// open, serve's fallback) spills large sorts to a folder of its own under
// the system temp folder, not to .tmp in whatever directory the process
// started in (review §4). The folder exists only once it spills, so an
// engine that is never closed (a test's, a killed process's) leaves none
// (#54), and Close removes it.
func TestMemoryEngineSpillsToItsOwnTempDir(t *testing.T) {
	old := memoryLimit
	memoryLimit = 64 << 20
	t.Cleanup(func() { memoryLimit = old })
	e, err := OpenMemory(config.Input{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var dir string
	if err := e.DB().QueryRow("SELECT current_setting('temp_directory')").Scan(&dir); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(dir) || !strings.HasPrefix(dir, filepath.Clean(os.TempDir())) {
		t.Fatalf("temp_directory %q, want a folder under %s", dir, os.TempDir())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("temp folder made before any spill: %v", err)
	}
	if _, err := e.DB().Exec("CREATE TABLE big AS SELECT hash(i)::VARCHAR || hash(i + 1)::VARCHAR AS s FROM range(5000000) r(i)"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("no temp folder after a spill: %v", err)
	}
	e.Close()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("temp folder left after Close: %v", err)
	}
}

// TestMemoryEngineOpensWithoutATempDir: a missing or unwritable TMPDIR turns
// spilling off, with a warning (records past memory_limit are then lost),
// rather than failing every in-memory store (store.New panics on that).
func TestMemoryEngineOpensWithoutATempDir(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	for _, k := range []string{"TMPDIR", "TMP", "TEMP"} { // Windows reads the last two
		t.Setenv(k, missing)
	}
	var warns []string
	e, err := OpenMemory(config.Input{}, func(m string) { warns = append(warns, m) })
	if err != nil {
		t.Fatalf("OpenMemory with a missing TMPDIR: %v", err)
	}
	defer e.Close()
	if len(warns) != 1 || !strings.Contains(warns[0], "no temp folder") || !strings.Contains(warns[0], "records are lost") {
		t.Errorf("warnings %q, want one that records can be lost", warns)
	}
	var dir string
	if err := e.DB().QueryRow("SELECT current_setting('temp_directory')").Scan(&dir); err != nil {
		t.Fatal(err)
	}
	if dir != "" {
		t.Errorf("temp_directory %q, want spilling off", dir)
	}
	if _, err := e.DB().Exec("SELECT 1"); err != nil {
		t.Fatal(err)
	}
}

// TestRowRetryStopsWhenDuckDBFails: when DuckDB refuses a batch, its first
// row alone and the probe, the fault isn't in the rows: the batch is skipped
// (and counted) without a row-by-row retry, and each distinct error is
// warned about once per session.
func TestRowRetryStopsWhenDuckDBFails(t *testing.T) {
	batch := func(n int) []record.Record {
		rs := make([]record.Record, n)
		for i := range rs {
			rs[i] = withSeq(logRec(t, "api", "s", ``), i+1)
		}
		return rs
	}
	for _, file := range []bool{false, true} {
		var warns []string
		warn := func(m string) { warns = append(warns, m) }
		var e *Engine
		if file {
			e = openFiles(t, t.TempDir(), warn)
		} else {
			var err error
			if e, err = OpenMemory(config.Input{}, warn); err != nil {
				t.Fatal(err)
			}
		}
		tries := 0
		e.wmu.Lock()
		e.failWrites = file
		e.rejectRow = func(record.Record) bool { tries++; return false }
		if err := e.exec("DROP TABLE " + e.mem.ref()); err != nil {
			t.Fatal(err)
		}
		e.write(batch(10))
		e.write(batch(10))
		e.wmu.Unlock()
		// Per batch: its ten rows together, then the first alone, both in
		// memory (the file refuses before any row is looked at).
		want := 22
		if tries != want {
			t.Errorf("file=%v: %d row checks, want %d (no row-by-row loop)", file, tries, want)
		}
		if len(warns) != 1 || !strings.Contains(warns[0], "skipped") || !strings.Contains(warns[0], "without another warning") {
			t.Errorf("file=%v: warnings %q, want one that says later skips go unwarned", file, warns)
		}
		e.mu.Lock()
		skipped := e.skipped
		e.mu.Unlock()
		if skipped != 20 {
			t.Errorf("file=%v: skipped %d, want 20", file, skipped)
		}
		e.wmu.Lock()
		e.failWrites, e.rejectRow = false, nil
		e.wmu.Unlock()
		e.Close()
	}
}

// TestTryReadLock: TryReadLock fails while the writer holds the lock, and
// works once it lets go.
func TestTryReadLock(t *testing.T) {
	e, err := OpenMemory(config.Input{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.schemaMu.Lock()
	if _, ok := e.TryReadLock(); ok {
		t.Error("TryReadLock took the lock the writer holds")
	}
	e.schemaMu.Unlock()
	unlock, ok := e.TryReadLock()
	if !ok {
		t.Fatal("TryReadLock failed on a free lock")
	}
	unlock()
}

// TestConfigLockedAfterHarden: once hardened, no SQL can change DuckDB's
// configuration, even through a connection the guard never saw.
func TestConfigLockedAfterHarden(t *testing.T) {
	g := newRig(t)
	if _, err := g.e.DB().Exec(`SET memory_limit='2GB'`); err == nil {
		t.Fatal("SET memory_limit succeeded")
	}
	if _, err := g.e.DB().Exec(`SET enable_external_access = true`); err == nil {
		t.Fatal("SET enable_external_access succeeded")
	}
}

// TestRowV2: the promoted columns hold an OTLP span's resource attributes,
// scope and kind, attributes keeps every field, and a plain-text log has
// them NULL.
func TestRowV2(t *testing.T) {
	g := newRig(t)
	sp := spanRec(t, `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000001","name":"GET /x","kind":"server","start":"2026-11-17T17:01:01.000Z","duration_ms":3,"service.name":"top","otel.resource.service.name":"shop-api","otel.resource.service.namespace":"shop","otel.resource.service.instance.id":"i-1","otel.resource.deployment.environment.name":"dev","otel.resource.process.pid":4242,"otel.scope.name":"net/http","attributes":{"http.request.method":"GET"}}`)
	pt, ok := record.Normalize(adapter.ParseLine([]byte("panic: boom")), config.Input{})
	if !ok {
		t.Fatal("plain text not a record")
	}
	g.add(sp, pt)
	type cols struct {
		svc, ns, inst, env, scope, kind, msg sql.NullString
		pid                                  sql.NullInt64
		attrs                                string
	}
	read := func(src string) cols {
		var c cols
		if err := g.e.DB().QueryRow(`SELECT "service.name", "service.namespace", "service.instance.id", "deployment.environment.name", "process.pid", "otel.scope.name", "span.kind", message, CAST(attributes AS VARCHAR) FROM all_records WHERE _source = ?`, src).
			Scan(&c.svc, &c.ns, &c.inst, &c.env, &c.pid, &c.scope, &c.kind, &c.msg, &c.attrs); err != nil {
			t.Fatal(err)
		}
		return c
	}
	s := read(record.SourceOtel)
	if s.svc.String != "shop-api" || s.ns.String != "shop" || s.inst.String != "i-1" || s.env.String != "dev" ||
		s.pid.Int64 != 4242 || s.scope.String != "net/http" || s.kind.String != "server" {
		t.Errorf("span columns %+v", s)
	}
	var attrs map[string]any
	if err := json.Unmarshal([]byte(s.attrs), &attrs); err != nil {
		t.Fatal(err)
	}
	for k := range sp.Fields {
		if _, ok := attrs[k]; !ok {
			t.Errorf("attributes lost %q", k)
		}
	}
	if len(attrs) != len(sp.Fields) || attrs["service.name"] != "top" {
		t.Errorf("attributes %v", attrs)
	}
	l := read(record.SourceLog)
	if l.svc.Valid || l.ns.Valid || l.inst.Valid || l.env.Valid || l.pid.Valid || l.scope.Valid || l.kind.Valid || l.msg.String != "panic: boom" {
		t.Errorf("plain-text columns %+v", l)
	}
}

// TestTalliesKeyedByApp: records of one app and source that had different
// streams tally into one row per path.
func TestTalliesKeyedByApp(t *testing.T) {
	g := newRig(t)
	g.add(logRec(t, "shop-api", "api", ""), logRec(t, "shop-api", "db", ""))
	var rows, paths int
	if err := g.e.DB().QueryRow("SELECT count(*), count(DISTINCT path) FROM all_fields").Scan(&rows, &paths); err != nil {
		t.Fatal(err)
	}
	if rows != paths || rows == 0 {
		t.Errorf("%d tally rows for %d paths", rows, paths)
	}
	if n := g.one("SELECT n FROM all_fields WHERE path = 'message' AND app_key = 'shop-api' AND source = 'log'"); n != int64(2) {
		t.Errorf("message n = %v, want 2", n)
	}
}

// TestRelationReadsPromotedColumn: a field with a column of its own is read
// from the column (the resource value), not from attributes.
func TestRelationReadsPromotedColumn(t *testing.T) {
	g := newRig(t)
	g.add(spanRec(t, `{"span_id":"a000000000000001","name":"n","kind":"client","start":"2026-11-17T17:01:01.000Z","service.name":"top","otel.resource.service.name":"shop-api","attributes":{"db.system.name":"pg"}}`))
	fs := []schema.Field{{Path: "service.name", Type: schema.TString}, {Path: "db.system.name", Type: schema.TString}}
	q, args := g.e.Relation(record.SourceOtel, "*", false, fs, "", nil)
	if !strings.Contains(q, `"service.name" AS c0`) || !strings.Contains(q, "c0 AS v0, false AS x0") || strings.Contains(q, lit(jsonPointer("service.name"))) {
		t.Errorf("service.name not read straight from its column:\n%s", q)
	}
	// A type that is not the column's converts the column as JSON.
	if q, _ := g.e.Relation(record.SourceOtel, "*", false, []schema.Field{{Path: "service.name", Type: schema.TInt}}, "", nil); !strings.Contains(q, `to_json(c0)`) {
		t.Errorf("service.name as int not converted:\n%s", q)
	}
	var v0, v1 string
	if err := g.e.DB().QueryRow("SELECT v0, v1 FROM ("+q+")", args...).Scan(&v0, &v1); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	if v0 != "shop-api" || v1 != "pg" {
		t.Errorf("v0 %q v1 %q", v0, v1)
	}
	// Only promoted fields: no attributes parse at all.
	q, _ = g.e.Relation(record.SourceOtel, "*", false, fs[:1], "", nil)
	if strings.Contains(q, "json_extract(attributes") {
		t.Errorf("attributes parsed for a promoted field only:\n%s", q)
	}
	vals, bad := g.relation(record.SourceOtel, "*", schema.Field{Path: "process.pid", Type: schema.TInt})
	if len(vals) != 1 || vals[0] != nil || bad[0] {
		t.Errorf("missing pid: %v %v", vals, bad)
	}
}

// TestRebuildKeepsStoredRunID: a plain-text record's run id, which the
// recorder adds and its line can't carry, reads back from Records and from a
// row whose line no longer normalizes; a JSON record's own run id still comes from its line.
func TestRebuildKeepsStoredRunID(t *testing.T) {
	g := newRig(t)
	plain, ok := record.Normalize(adapter.New(config.Input{}).ParseLine([]byte("plain text line")), config.Input{})
	if !ok {
		t.Fatal("plain line is not a record")
	}
	plain.AppKey = "shop-api"
	plain.Fields[record.RunIDField] = "r1"
	g.add(plain, logRec(t, "shop-api", "app", `,"loghorn.run.id":"r9"`))
	want := []any{"r1", "r9"}
	recs, err := g.e.Records(bg, "true")
	if err != nil {
		t.Fatal(err)
	}
	var got []any
	for _, r := range recs {
		got = append(got, r.Fields[record.RunIDField])
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Records run ids %v, want %v", got, want)
	}
	r := g.e.Rebuild(1, time.Time{}, false, "shop-api", record.SourceOtel, "not a span", "r1")
	if !reflect.DeepEqual(r.Fields, map[string]any{record.RunIDField: "r1"}) {
		t.Errorf("unnormalized row fields %v", r.Fields)
	}
}

// TestRebuildDropsMadeUpLevel: a job log line that an earlier loghorn gave an
// INFO of its own reads back with no level; a marked line, and a line of
// another stream, keep theirs.
func TestRebuildDropsMadeUpLevel(t *testing.T) {
	g := newRig(t)
	for _, c := range []struct {
		line   string
		text   any
		number any
	}{
		{`{"severity":"INFO","message":"ok","labels":{"schema":"github-actions"}}`, nil, nil},
		{`{"severity":"ERROR","message":"bad","labels":{"schema":"github-actions"}}`, "ERROR", json.Number("17")},
		{`{"severity_text":"INFO","message":"ok","labels":{"schema":"github-actions"}}`, "INFO", json.Number("9")},
		{`{"severity":"INFO","message":"ok","labels":{"schema":"shop"}}`, "INFO", json.Number("9")},
	} {
		r := g.e.Rebuild(1, time.Time{}, false, "shop-api", record.SourceLog, c.line, "")
		if r.Fields["message"] == nil || fmt.Sprint(r.Fields["severity_text"], r.Fields["severity_number"]) != fmt.Sprint(c.text, c.number) {
			t.Errorf("%s: level %v %v, want %v %v", c.line, r.Fields["severity_text"], r.Fields["severity_number"], c.text, c.number)
		}
	}
}

// TestRelationReadsLogSpanKindFromAttributes: the "span.kind" column is
// filled only for spans, so a log's own span.kind field is read from its
// attributes.
func TestRelationReadsLogSpanKindFromAttributes(t *testing.T) {
	g := newRig(t)
	g.add(logRec(t, "shop-api", "app", `,"span.kind":"client"`))
	vals, bad := g.relation(record.SourceLog, "*", schema.Field{Path: "span.kind", Type: schema.TString})
	if len(vals) != 1 || vals[0] != "client" || bad[0] {
		t.Errorf("log span.kind: %v %v", vals, bad)
	}
}

// waitFor polls cond every millisecond for up to d.
func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestReserveLeavesLiveHalf: producers that reserve their slots stop at
// half the queue, so live Adds still fit in the other half and skip only at
// the full queue (D-058).
func TestReserveLeavesLiveHalf(t *testing.T) {
	g := newRig(t)
	e := g.e
	e.SetMaxQueue(10)
	resume := e.PauseWriter()
	paused := true
	defer func() {
		if paused {
			resume()
		}
	}()
	var mu sync.Mutex
	seq := 0
	next := func() record.Record {
		mu.Lock()
		defer mu.Unlock()
		seq++
		return withSeq(logRec(t, "s", "api", ""), seq)
	}
	// Park the writer first: it takes this one record, then waits on wmu
	// holding it, so it can take no batch of what follows before resume.
	e.Add(next())
	waitFor(t, 5*time.Second, "the writer parked", func() bool { return e.Queued() == 0 })
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				r := next()
				e.Reserve()
				e.AddReserved(r)
			}
		}()
	}
	waitFor(t, 5*time.Second, "half the queue reserved", func() bool { return e.Queued() == 5 })
	for i := range 5 {
		done := make(chan struct{})
		go func() { e.Add(next()); close(done) }()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("live Add %d blocked", i)
		}
	}
	if n := e.Queued(); n != 10 {
		t.Fatalf("queued %d, want 10", n)
	}
	e.Add(next())
	e.mu.Lock()
	skipped := e.skipped
	e.mu.Unlock()
	if skipped != 1 {
		t.Fatalf("skipped %d, want 1", skipped)
	}
	paused = false
	resume()
	wg.Wait()
	if !e.Sync(time.Minute) {
		t.Fatal("sync timed out")
	}
	if n := g.one(`SELECT count(*) FROM memory.main.records`); n != int64(1+150+5) {
		t.Fatalf("stored %v, want %d", n, 1+150+5)
	}
}
