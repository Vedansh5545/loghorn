package duckstore

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore/plantest"
	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
)

const logSpanTrace = "0af7651916cd43dd8448eb211c80319c"

// otlpLogLine is the line the OTLP receiver stores for a log record of span
// n (0: of no span).
func otlpLogLine(t *testing.T, n byte) string {
	t.Helper()
	lr := &logspb.LogRecord{TimeUnixNano: 1763899200e9}
	if n != 0 {
		lr.TraceId = []byte{0x0a, 0xf7, 0x65, 0x19, 0x16, 0xcd, 0x43, 0xdd, 0x84, 0x48, 0xeb, 0x21, 0x1c, 0x80, 0x31, 0x9c}
		lr.SpanId = []byte{0, 0, 0, 0, 0, 0, 0, n}
	}
	lines := otlp.MapLogs(&collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{lr}}}}}}, time.Now())
	if len(lines) != 1 {
		t.Fatalf("%d lines", len(lines))
	}
	return string(lines[0])
}

// logSpanEngine is a file engine that holds, for each of three arrival days
// (the first two archived), spans 1 to 8 and a log of each, in every
// spelling a log's span ID comes in, then two logs with no span ID.
func logSpanEngine(t *testing.T) *Engine {
	t.Helper()
	const today = 20415
	e := openFiles(t, t.TempDir(), nil)
	t.Cleanup(func() { e.Close() })
	for day := today - 2; day <= today; day++ {
		var lines []string
		for n := 1; n <= 8; n++ {
			lines = append(lines, fmt.Sprintf(`{"trace_id":%q,"span_id":"%016x","name":"s%d","start":"2025-11-23T12:00:00Z","duration_ms":1}`, logSpanTrace, n, n))
		}
		log := func(ids string) string {
			return `{"timestamp":"2025-11-23T12:00:00Z","message":"m",` + ids + `}`
		}
		lines = append(lines,
			otlpLogLine(t, 1),
			log(`"span_id":"0000000000000002","trace_id":"`+strings.ToUpper(logSpanTrace)+`"`),
			log(`"spanId":"0000000000000003","trace":"`+logSpanTrace+`"`),
			log(`"logging.googleapis.com/spanId":"0000000000000004","logging.googleapis.com/trace":"projects/p/traces/`+logSpanTrace+`"`),
			log(`"jsonPayload":{"span_id":"0000000000000005","trace_id":"`+logSpanTrace+`"}`),
			log(`"span_id":" 000000000000000A ","trace":"projects/p/traces/`+logSpanTrace+`"`), // of no stored span
			log(`"spanId":"0000000000000007","span_id":"0000000000000006"`),
			log(`"span_id":"0000000000000008","trace_id":"0000000000000000000000000000000`+fmt.Sprint(day-today+3)+`"`),
			otlpLogLine(t, 0),
			log(`"span_id":"0000000000000000","trace_id":"00000000000000000000000000000000"`),
		)
		var recs []record.Record
		for i, line := range lines {
			r, ok := record.Normalize(adapter.New(config.Input{}).ParseLine([]byte(line)), config.Input{})
			if !ok {
				t.Fatalf("not a record: %s", line)
			}
			recs = append(recs, withSeq(r, day<<32+i+1))
		}
		addSync(t, e, recs...)
	}
	if err := e.Archive(today); err != nil {
		t.Fatal(err)
	}
	if n := hotCount(t, e); n != 18 {
		t.Fatalf("%d hot rows, want today's 18", n)
	}
	return e
}

// TestLogTraceID: trace_id of the logs table is the log's trace ID, bare and
// lower-case, whatever key and form the line gives it in, in the hot table
// and in the archives; it joins logs to spans, and a filter on it reaches
// every records scan.
func TestLogTraceID(t *testing.T) {
	e := logSpanEngine(t)
	g := &rig{t: t, e: e}
	table := func(source string, more ...schema.Field) ModelTable {
		return ModelTable{Source: source, Fields: WithFixed(schema.Schema{Source: source, Fields: more}).Fields}
	}
	trace := schema.Field{Path: "trace", Type: schema.TString}
	for name, logs := range map[string]ModelTable{
		"tallied as string": table(record.SourceLog, trace),
		"tallied as int":    table(record.SourceLog, trace, schema.Field{Path: "trace_id", Type: schema.TInt, Count: 9}),
	} {
		withModel(t, g, func() {
			for day := int64(20413); day <= 20415; day++ {
				got := g.one(`SELECT string_agg(CASE trace_id WHEN '`+logSpanTrace+`' THEN 'T' ELSE coalesce(ltrim(trace_id, '0'), '-') END, ' ' ORDER BY seq) FROM logs WHERE seq >> 32 = ?`, day)
				if want := fmt.Sprintf("T T T T T T - %d - -", day-20412); got != want {
					t.Errorf("%s, day %d: trace IDs %v, want %s", name, day, got, want)
				}
			}
			if typ := g.one(`SELECT DISTINCT typeof(trace_id) FROM logs`); typ != "VARCHAR" {
				t.Errorf("%s: trace_id is %v", name, typ)
			}
			// Five of the six have a stored span too; each joins its three copies.
			if n := g.one(`SELECT count(*) FROM logs l JOIN spans s USING (trace_id, span_id)`); n != int64(3*5*3) {
				t.Errorf("%s: join gives %v rows, want 45", name, n)
			}
			// trace keeps the line's own value.
			if n := g.one(`SELECT count(*) FROM logs WHERE trace = 'projects/p/traces/` + logSpanTrace + `'`); n != int64(6) {
				t.Errorf("%s: trace finds %v logs, want 6", name, n)
			}
			const eq = `SELECT * FROM logs WHERE trace_id = '` + logSpanTrace + `'`
			const in = `SELECT * FROM logs WHERE trace_id IN ('` + logSpanTrace + `', '05000000000000000000000000000000')`
			for _, q := range []string{eq, in} {
				if n := countRows(t, e, q, nil); n != 18 {
					t.Errorf("%s: %s finds %d logs, want 18", name, q, n)
				}
			}
			if _, err := plantest.Check(e.DB(), eq, nil, "trace_id", plantest.Scans{Tables: 1, Parquet: 1}); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			// plantest doesn't read an IN list; DuckDB shows one only on the
			// scans it reaches: the hot table's and the archives'.
			var kind, plan string
			if err := e.DB().QueryRow("EXPLAIN (FORMAT json) "+in).Scan(&kind, &plan); err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(plan, "(trace_id IN ("); n != 2 {
				t.Errorf("%s: the IN list reaches %d scans, want 2:\n%s", name, n, plan)
			}
			if got := g.one(`SELECT sql_type || ' ' || fast || ' ' || (n IS NULL) FROM loghorn.columns WHERE source = 'logs' AND sql_name = 'trace_id'`); got != "VARCHAR true true" {
				t.Errorf("%s: loghorn.columns says %v", name, got)
			}
			if got := g.one(`SELECT DISTINCT sql_name || ' ' || sql_type FROM loghorn.fields WHERE source = 'logs' AND path = 'trace_id'`); got != "trace_id VARCHAR" {
				t.Errorf("%s: loghorn.fields says %v", name, got)
			}
		}, table(record.SourceOtel), logs)
	}
}

// TestLogSpanID: span_id of the logs table is the log's span ID whatever key
// the line spells it with, in the hot table and in the archives; it joins
// logs to spans, and a filter on it reaches every records scan.
func TestLogSpanID(t *testing.T) {
	e := logSpanEngine(t)
	g := &rig{t: t, e: e}
	table := func(source string, more ...schema.Field) ModelTable {
		return ModelTable{Source: source, Fields: WithFixed(schema.Schema{Source: source, Fields: more}).Fields}
	}
	spans := table(record.SourceOtel, schema.Field{Path: "name", Type: schema.TString})
	spanID := schema.Field{Path: "spanId", Type: schema.TString}
	for name, logs := range map[string]ModelTable{
		"not tallied": table(record.SourceLog, spanID),
		// An app that logs a number as its payload's span_id makes the
		// field an int; every other log's ID must stay readable.
		"tallied as int": table(record.SourceLog, spanID, schema.Field{Path: "span_id", Type: schema.TInt, Count: 9}),
	} {
		withModel(t, g, func() {
			const ids = `1 2 3 4 5 a 6 8 - -`
			for day := int64(20413); day <= 20415; day++ {
				got := g.one(`SELECT string_agg(coalesce(ltrim(span_id, '0'), '-'), ' ' ORDER BY seq) FROM logs WHERE seq >> 32 = ?`, day)
				if got != ids {
					t.Errorf("%s, day %d: span IDs %v, want %s", name, day, got, ids)
				}
			}
			if typ := g.one(`SELECT DISTINCT typeof(span_id) FROM logs`); typ != "VARCHAR" {
				t.Errorf("%s: span_id is %v", name, typ)
			}
			// Each day's seven logs of a stored span, against three days' spans.
			if n := g.one(`SELECT count(*) FROM logs l JOIN spans s USING (span_id)`); n != int64(3*7*3) {
				t.Errorf("%s: join gives %v rows, want 63", name, n)
			}
			// spanId keeps reading its own key.
			if n := g.one(`SELECT count(*) FROM logs WHERE "spanId" = '0000000000000002'`); n != int64(3) {
				t.Errorf(`%s: "spanId" finds %v logs, want 3`, name, n)
			}
			const q = `SELECT * FROM logs WHERE span_id = '0000000000000002'`
			if n := countRows(t, e, q, nil); n != 3 {
				t.Errorf("%s: filter finds %d logs, want 3", name, n)
			}
			if _, err := plantest.Check(e.DB(), q, nil, "span_id", plantest.Scans{Tables: 1, Parquet: 1}); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if got := g.one(`SELECT sql_type || ' ' || fast || ' ' || (n IS NULL) FROM loghorn.columns WHERE source = 'logs' AND sql_name = 'span_id'`); got != "VARCHAR true true" {
				t.Errorf("%s: loghorn.columns says %v", name, got)
			}
			if got := g.one(`SELECT DISTINCT sql_name || ' ' || sql_type FROM loghorn.fields WHERE source = 'logs' AND path = 'span_id'`); got != "span_id VARCHAR" {
				t.Errorf("%s: loghorn.fields says %v", name, got)
			}
		}, spans, logs)
	}
}
