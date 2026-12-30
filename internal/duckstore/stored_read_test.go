package duckstore

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// storedValues are the JSON values the parity test gives each field, "" for
// none at all: every kind a field can hold, and IDs that normalize.
var storedValues = []string{
	``, `null`, `""`, `"x"`, `"ABCDEF0123456789 "`, `"0000"`, `"projects/p/traces/AB12"`,
	`42`, `-7`, `1.5`, `3.0`, `1e400`, `18446744073709551615`, `"5"`, `" 2.5 "`, `"5ms"`, `"1e400"`,
	`true`, `[1,"a"]`, `{"a":1}`, `"0x1p4"`,
	`"error"`, `"ok"`,
}

// storedFields are the fields storedRead may read from a column.
var storedFields = []string{
	"severity_text", "severity_number", "status", "message", "trace_id", "span_id", "parent_span_id", "duration_ms",
	"service.name", "service.namespace", "process.pid", "otel.scope.name", "span.kind",
	"deployment.environment.name",
}

// TestStoredReadParity: for every field storedRead reads from a column, as
// every type, each row's value and bad flag are what reading the JSON gives
// (the promoted columns as JSON, as before), for logs made from any fields
// and for spans as record.NormalizeSpan makes them. The fields read bare
// that are not promoted (a log's level, a span's status and IDs) are equal where the
// column is set, and NULL and not bad where the field is not of its kind.
func TestStoredReadParity(t *testing.T) {
	g := newRig(t)
	at := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	var recs []record.Record
	for i, v := range storedValues {
		// A log made straight from fields, every stored field set to v.
		fields := map[string]any{"message": "m"}
		var line strings.Builder
		line.WriteString(`{"span_id":`)
		sid := `"a00000000000000` + fmt.Sprintf("%x", i%16) + `"`
		if strings.HasPrefix(v, `"`) && v != `""` {
			sid = v
		}
		line.WriteString(sid + `,"start":"2026-11-23T10:00:00Z","name":"n","kind":"Client"`)
		if v != "" {
			var x any
			dec := json.NewDecoder(strings.NewReader(v))
			dec.UseNumber()
			if err := dec.Decode(&x); err != nil {
				t.Fatal(err)
			}
			for _, f := range storedFields {
				fields[f] = x
				if f != "span_id" && f != "span.kind" {
					line.WriteString(`,"` + f + `":` + v)
				}
			}
			if i%2 == 0 {
				// A span whose trace_id is elsewhere: TraceRef's fallback.
				line.WriteString(`,"trace":"CAFE"`)
			}
		}
		line.WriteString("}")
		recs = append(recs,
			record.Record{Source: record.SourceLog, AppKey: "p", Fields: fields, Raw: []byte("x"), Time: at},
			spanRec(t, line.String()))
	}
	g.add(recs...)

	old := func(source string, f schema.Field) (string, int) {
		if promoted(source, f.Path) {
			return f.Path, readPromotedJSON
		}
		return "", readJSON
	}
	types := []schema.Type{"", schema.TString, schema.TJSON, schema.TInt, schema.TFloat, schema.TBool, schema.TDuration, schema.TTimestamp}
	used, set := 0, 0
	for _, src := range []string{record.SourceLog, record.SourceOtel} {
		for _, path := range storedFields {
			for _, typ := range types {
				f := schema.Field{Path: path, Type: typ}
				if _, form := storedRead(src, f); form != readJSON && form != readPromotedJSON {
					used++
				}
				gotV, gotX := g.relation(src, "*", f)
				readOf = old
				wantV, wantX := g.relation(src, "*", f)
				readOf = storedRead
				if len(gotV) != len(storedValues) || len(wantV) != len(storedValues) {
					t.Fatalf("%s %s: %d and %d rows", src, path, len(gotV), len(wantV))
				}
				_, form := storedRead(src, f)
				bare := form == readColumn && !promoted(src, path)
				for i := range gotV {
					if bare && gotV[i] == nil && !normalizes(path, storedValues[i]) {
						// Read bare, a value of another kind, or an ID
						// that doesn't normalize (all zeros), is NULL
						// (storedRead); attributes still hold it.
						if gotX[i] {
							t.Errorf("%s %s as %q, value %s: bad", src, path, typ, storedValues[i])
						}
						continue
					}
					if bare && gotV[i] != nil {
						set++
					}
					if !reflect.DeepEqual(gotV[i], wantV[i]) || gotX[i] != wantX[i] {
						t.Errorf("%s %s as %q, value %s: column gives %#v bad %v, JSON %#v bad %v",
							src, path, typ, storedValues[i], gotV[i], gotX[i], wantV[i], wantX[i])
					}
				}
			}
		}
	}
	if used < 20 {
		t.Errorf("only %d fields read from a column", used)
	}
	if set < 50 {
		t.Errorf("only %d values read bare from a set column: the check proves little", set)
	}
}

// normalizes reports whether JSON value v of field path is one the writer
// keeps in its column: a string, for an ID one that normalizes to an ID, and
// for a level's number an integer.
func normalizes(path, v string) bool {
	if path == "severity_number" {
		_, err := strconv.ParseInt(v, 10, 32)
		return err == nil
	}
	var s string
	if json.Unmarshal([]byte(v), &s) != nil {
		return false
	}
	switch path {
	case "trace_id":
		return record.NormalizeTraceID(s) != ""
	case "span_id", "parent_span_id":
		return record.NormalizeSpanID(s) != ""
	}
	return true
}

// TestStoredReadForms: the fields read from a column, and how.
func TestStoredReadForms(t *testing.T) {
	for _, c := range []struct {
		src, path string
		typ       schema.Type
		want      int
	}{
		{record.SourceOtel, "service.name", "", readColumn},
		{record.SourceLog, "service.name", schema.TJSON, readColumn},
		{record.SourceLog, "service.name", schema.TInt, readPromotedJSON},
		{record.SourceOtel, "process.pid", schema.TInt, readColumn},
		{record.SourceOtel, "process.pid", schema.TString, readPromotedJSON},
		{record.SourceLog, "span.kind", schema.TString, readJSON},
		{record.SourceOtel, "duration_ms", schema.TFloat, readColumnOrBad},
		{record.SourceOtel, "duration_ms", schema.TDuration, readJSON},
		{record.SourceLog, "duration_ms", schema.TFloat, readJSON},
		{record.SourceOtel, "trace_id", schema.TString, readColumn},
		{record.SourceOtel, "span_id", schema.TJSON, readColumn},
		{record.SourceOtel, "parent_span_id", "", readColumn},
		{record.SourceLog, "trace_id", schema.TString, readJSON},
		{record.SourceOtel, "message", schema.TString, readJSON},
		{record.SourceLog, "message", schema.TString, readColumnElseJSON},
		{record.SourceLog, "severity_text", schema.TString, readColumn},
		{record.SourceOtel, "severity_text", schema.TString, readColumn},
		{record.SourceLog, "severity_text", schema.TInt, readJSON},
		{record.SourceLog, "severity_number", schema.TInt, readColumn},
		{record.SourceOtel, "severity_number", schema.TInt, readColumn},
		{record.SourceLog, "severity_number", schema.TString, readJSON},
		{record.SourceLog, "severity_number", schema.TFloat, readJSON},
		{record.SourceLog, "severity", schema.TString, readJSON},
		{record.SourceLog, "status", schema.TString, readJSON},
		{record.SourceLog, "status", schema.TInt, readJSON},
		{record.SourceOtel, "status", schema.TString, readColumn},
		{record.SourceOtel, "status", schema.TJSON, readColumn},
		{record.SourceOtel, "status", schema.TInt, readJSON},
	} {
		if _, got := storedRead(c.src, schema.Field{Path: c.path, Type: c.typ}); got != c.want {
			t.Errorf("%s %s as %q: %d, want %d", c.src, c.path, c.typ, got, c.want)
		}
	}
}

// TestStatusColumn: the status column holds a span's status when it is a
// string, and is NULL for a log, whatever its own status is; attributes hold
// the field in every case.
func TestStatusColumn(t *testing.T) {
	g := newRig(t)
	span := func(status string) record.Record {
		return spanRec(t, `{"span_id":"a1","start":"2026-11-23T10:00:00Z","name":"n"`+status+`}`)
	}
	g.add(span(`,"status":"error"`), span(`,"status":"ok"`), span(""), span(`,"status":""`), span(`,"status":200`),
		span(`,"attributes":{"status":200}`), span(`,"status":"ok","attributes":{"status":"error"}`),
		logRec(t, "shop", "m", `,"status":200`), logRec(t, "shop", "m", `,"status":"error"`))
	rows, err := g.e.DB().Query("SELECT coalesce(status, 'NULL') || ' ' || coalesce(CAST(json_extract(attributes, '/status') AS VARCHAR), 'none') FROM all_records ORDER BY _id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{`error "error"`, `ok "ok"`, "NULL none", `NULL ""`, "NULL 200", "NULL 200", `ok "ok"`, "NULL 200", `NULL "error"`}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("status columns and fields\n got %q\nwant %q", got, want)
	}
	// Read as a field, a log's status is its own, the number too.
	v, _ := g.relation(record.SourceLog, "*", schema.Field{Path: "status", Type: schema.TString})
	if !reflect.DeepEqual(v, []any{"200", "error"}) {
		t.Errorf("a log's status = %#v, want its own", v)
	}
}

// TestSpanIDsKeepTheirOwnField: a span's IDs are normalized in place, never
// taken from its trace or spanId attributes, and its columns follow.
func TestSpanIDsKeepTheirOwnField(t *testing.T) {
	r := spanRec(t, `{"trace_id":42,"span_id":" A1 ","start":"2026-01-01T00:00:00Z","attributes":{"trace":"CAFE","spanId":"B2"}}`)
	if r.Fields["trace_id"] != json.Number("42") || r.Fields["span_id"] != "a1" {
		t.Errorf("fields trace_id %#v span_id %#v", r.Fields["trace_id"], r.Fields["span_id"])
	}
	v := row(r, false)
	if v[11] != nil || v[12] != "a1" {
		t.Errorf("columns trace_id %#v span_id %#v", v[11], v[12])
	}
}
