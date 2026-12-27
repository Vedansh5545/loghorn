package query

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// TestToSQLLogIDFields: a query on a log's own span_id or trace_id field
// gives the same answer in SQL as on the page, though the model's column of
// that name is the log's span or trace ID, and so does where_sql.
func TestToSQLLogIDFields(t *testing.T) {
	t.Run("span_id", func(t *testing.T) { checkLogIDField(t, "span_id", `"spanId"`, `"span_id"`) })
	t.Run("trace_id", func(t *testing.T) {
		checkLogIDField(t, "trace_id", `"trace"`, `"logging.googleapis.com/trace"`)
	})
}

func checkLogIDField(t *testing.T, path string, keys ...string) {
	for _, c := range []struct {
		name, payload, other string
		typ                  schema.Type
		values               []string
		bad                  bool // other is a bad value
	}{
		{"string", `"00000000000000CD"`, `"plain"`, schema.TString, []string{"00000000000000CD", "00000000000000cd", "00000000000000ab"}, false},
		{"int", `5`, `7`, schema.TInt, []string{"5", "7", "-6"}, false},
		{"int, one bad", `5`, `5.5`, schema.TInt, []string{"5", "6"}, true},
	} {
		var recs []record.Record
		for i, ids := range []string{
			`"jsonPayload":{path:` + c.payload + `}`,
			`"jsonPayload":{path:` + c.other + `}`,
			keys[0] + `:"00000000000000ab"`, // other keys of the ID
			keys[1] + `:"00000000000000cd"`,
			`"n":1`,
			`"jsonPayload":{path:" 5\t"}`,
			`"jsonPayload":{path:"\u000b\u0085\u00a0\u3000+5\u2028"}`,
			`"jsonPayload":{path:-6}`,
			`"jsonPayload":{path:""}`,
		} {
			line := `{"timestamp":"2026-11-17T17:00:00Z","message":"m",` + ids + `}`
			r, ok := record.Normalize(adapter.New(config.Input{}).ParseLine([]byte(line)), config.Input{})
			if !ok {
				t.Fatalf("not a record: %s", line)
			}
			r.Seq = i + 1
			recs = append(recs, r)
		}
		e, err := duckstore.OpenMemory(config.Input{}, func(string) {})
		if err != nil {
			t.Fatal(err)
		}
		defer e.Close()
		for _, r := range recs {
			e.Add(r)
		}
		if !e.Sync(10 * time.Second) {
			t.Fatal("sync timed out")
		}
		s := duckstore.WithFixed(schema.Schema{Source: record.SourceLog, Fields: []schema.Field{
			{Path: path, Type: c.typ, Count: 2}, {Path: "message", Type: schema.TString, Count: 5}, {Path: "n", Type: schema.TInt, Count: 1}}})
		ddl, views := duckstore.ModelDDL(duckstore.Model{Tables: []duckstore.ModelTable{{Source: record.SourceLog, Fields: s.Fields}}})
		run := func(q Query) (Result, []map[string]any, string) {
			t.Helper()
			q.Range = Range{From: "all"}
			res, err := runSQL(t, recs, s, q, duckNow)
			if err != nil {
				t.Fatal(err)
			}
			sql, err := ToSQL(q, s, &res)
			if err != nil {
				t.Fatal(err)
			}
			text := sql
			if q.View == "" {
				text = strings.Replace(strings.Replace(sql, "\nSELECT\n", "\nSELECT ", 1), "\nSELECT ", "\nSELECT seq, ", 1)
			}
			var rows []map[string]any
			if err := e.WithModel(context.Background(), ddl, views, func() error { rows = modelRun(t, e, text); return nil }); err != nil {
				t.Fatal(err)
			}
			return res, rows, sql
		}
		filters := []Filter{{Field: path, Op: "empty"}, {Field: path, Op: "not-empty"}}
		for _, v := range c.values {
			filters = append(filters, Filter{Field: path, Op: "=", Values: []string{v}}, Filter{Field: path, Op: "!=", Values: []string{v}},
				Filter{Field: "n", Op: "=", Values: []string{"1"}, Or: []Filter{{Field: path, Op: "=", Values: []string{v}}}})
		}
		seen := 0
		for _, f := range filters {
			var sql string
			// path as the column, as the sort and in neither.
			for _, q := range []Query{
				{Columns: []string{path}},
				{Columns: []string{"message"}, Sort: Sort{Field: path}},
				{Columns: []string{"message"}, Sort: Sort{Field: path, Desc: true}},
				{Columns: []string{"message"}},
			} {
				q.Filters, q.Limit = []Filter{f}, 20
				res, rows, text := run(q)
				var got, want []string
				for _, r := range rows {
					got = append(got, fmt.Sprint(r["seq"], " ", r[path]))
				}
				for _, r := range res.Rows {
					var v any
					for i, col := range res.Columns {
						if col.Path == path && !r.Cells[i].Bad {
							v = r.Cells[i].V
						}
					}
					want = append(want, fmt.Sprint(r.Seq, " ", v))
				}
				seen += len(want)
				// A bad value (an int field's 5.5) matches not-empty and !=
				// on the page only ('loghorn help query sql').
				if !(c.bad && f.Op != "=") && fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("%s, %+v:\n SQL gives %q\n  the page %q\n%s", c.name, q, got, want, text)
				}
				sql = text
			}
			w, err := WhereSQL(Query{Filters: []Filter{f}}, s)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(sql, w) {
				t.Errorf("%s, %+v: WhereSQL gives %s, not the condition of\n%s", c.name, f, w, sql)
			}
			// Store.SQL splits a top-N only over the table itself.
			if !strings.Contains(sql, "\nFROM logs\n") {
				t.Errorf("%s: samples don't read logs itself:\n%s", c.name, sql)
			}
		}
		if seen < 10 {
			t.Errorf("%s: only %d rows compared", c.name, seen)
		}
		for _, q := range []Query{
			{View: "table", GroupBy: []string{path}},
			{View: "table", GroupBy: []string{"message"}, Aggregates: []Aggregate{{Op: "max", Field: path}}},
			{View: "table", GroupBy: []string{"n"}, Aggregates: []Aggregate{{Op: "avg", Field: path}}, Order: &Order{Op: "avg", Field: path}},
			{View: "graph", GroupBy: []string{path}},
			{View: "graph", Aggregates: []Aggregate{{Op: "max", Field: path}}, Plot: &Aggregate{Op: "max", Field: path}},
			{View: "graph", GroupBy: []string{"n"}, Aggregates: []Aggregate{{Op: "avg", Field: path}}, Order: &Order{Op: "avg", Field: path}},
		} {
			if c.bad {
				continue // the page groups it apart ('loghorn help query sql')
			}
			if c.typ == schema.TString && (len(q.Aggregates) > 0 || q.Order != nil || q.Plot != nil) {
				continue // an aggregate takes a number
			}
			res, rows, sql := run(q)
			duckCheck(t, q, res, rows, sql)
		}
	}
	// A type the SQL can't read is refused where the field is used, not for
	// a sort the view ignores.
	fs := schema.Schema{Source: record.SourceLog, Fields: []schema.Field{{Path: path, Type: schema.TFloat}, {Path: "message", Type: schema.TString}}}
	if _, err := ToSQL(Query{Range: Range{From: "all"}, Sort: Sort{Field: path}}, fs, nil); err == nil {
		t.Error("a sort on a float ID field: no error")
	}
	if _, err := ToSQL(Query{Range: Range{From: "all"}, Sort: Sort{Field: path}, View: "table", GroupBy: []string{"message"}}, fs, nil); err != nil {
		t.Errorf("a table with an unused sort: %v", err)
	}
	// Other fields and spans are as before.
	if _, err := WhereSQL(Query{Filters: []Filter{{Field: "spanId", Op: "not-empty"}}}, schema.Schema{Source: record.SourceLog}); err != nil {
		t.Error(err)
	}
	if _, err := WhereSQL(Query{Source: record.SourceOtel, Filters: []Filter{{Field: path, Op: "not-empty"}}}, schema.Schema{Source: record.SourceOtel}); err != nil {
		t.Error(err)
	}
	// The query's source decides, also when the schema names none.
	q := Query{Source: record.SourceOtel, Range: Range{From: "all"}, Filters: []Filter{{Field: path, Op: "not-empty"}}}
	w, err := WhereSQL(q, schema.Schema{})
	if err != nil || strings.Contains(w, "attributes") {
		t.Errorf("spans where_sql %s, %v", w, err)
	}
	if sql, err := ToSQL(q, schema.Schema{}, nil); err != nil || strings.Contains(sql, "json_extract_string(attributes") {
		t.Errorf("spans SQL %v:\n%s", err, sql)
	}
}

// TestToSQLBothLogIDFields: a table grouped by both ID fields reads each field
// itself.
func TestToSQLBothLogIDFields(t *testing.T) {
	s := schema.Schema{Source: record.SourceLog, Fields: []schema.Field{{Path: "span_id", Type: schema.TString}, {Path: "trace_id", Type: schema.TString}}}
	sql, err := ToSQL(Query{Range: Range{From: "all"}, View: "table", GroupBy: []string{"span_id", "trace_id"}}, s, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"span_id", "trace_id"} {
		if !strings.Contains(sql, "nullif(json_extract_string(attributes, '"+p+"'), '') AS "+p) {
			t.Errorf("%s isn't read from attributes:\n%s", p, sql)
		}
	}
}
