package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// nulStore holds two logs and a span with the fields a<NUL>b and a<NUL>c, and
// a log without them.
func nulStore(t *testing.T) *Store {
	t.Helper()
	const odd = `,"a\u0000b":7,"a\u0000c":"x","it's":"q"`
	s := New(ModeLive)
	t.Cleanup(func() { s.Close() })
	s.Add(logRecord(t, sqlLine(1, "api", odd)), time.Time{})
	s.Add(logRecord(t, sqlLine(2, "api", "")), time.Time{})
	s.Add(logRecord(t, sqlLine(3, "api", odd)), time.Time{})
	span, ok := record.NormalizeSpan([]byte(`{"name":"GET /","trace_id":"0123456789abcdef0123456789abcdef","span_id":"0123456789abcdef",` +
		`"start":"2026-11-17T17:00:00Z","duration_ms":1000,"code":200` + odd + `}`))
	if !ok {
		t.Fatal("not a span")
	}
	s.Add(span, time.Time{})
	s.Flush()
	return s
}

// TestSQLWithNULFieldName: a field with a NUL in its name gets no column, and
// takes nothing else down: DuckDB ends the statement at the NUL.
func TestSQLWithNULFieldName(t *testing.T) {
	s := nulStore(t)
	for _, c := range []struct{ q, want string }{
		{`SELECT code, "it's" FROM logs ORDER BY seq`, "[[300 q] [400 <nil>] [200 q]]"},
		{`SELECT code, "it's" FROM spans`, "[[200 q]]"},
		// The field is still in attributes, and still listed.
		{`SELECT loghorn.attr(attributes, 'a' || chr(0) || 'b') FROM logs ORDER BY seq`, "[[7] [<nil>] [7]]"},
		{`SELECT source, sql_name, sql_type, n FROM loghorn.fields WHERE path = 'a' || chr(0) || 'b' ORDER BY source`,
			"[[logs <nil> <nil> 2] [spans <nil> <nil> 1]]"},
		{`SELECT count(*) FROM loghorn.columns WHERE contains(sql_name, chr(0))`, "[[0]]"},
		{`SELECT count(*) FROM loghorn.columns WHERE sql_name = 'code'`, "[[2]]"},
	} {
		res, err := s.SQL(context.Background(), c.q, 100, nil, SQLOptions{})
		if err != nil {
			t.Errorf("%s: %v", c.q, err)
			continue
		}
		if got := fmt.Sprint(res.Rows); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.q, got, c.want)
		}
	}
}

// TestPageQueryNULFieldName: the page's queries read such a field by its whole
// name, and work when they don't name it but the records hold it.
func TestPageQueryNULFieldName(t *testing.T) {
	s := nulStore(t)
	const b, c = "a\x00b", "a\x00c"
	num := query.Aggregate{Op: "max", Field: b}
	for _, src := range []string{record.SourceLog, record.SourceOtel} {
		inferred, err := s.Schema("*", src)
		if err != nil {
			t.Fatal(err)
		}
		sch := schema.Effective(inferred, nil)
		for name, q := range map[string]query.Query{
			"plain":     {},
			"pinned":    {Columns: []string{b}},
			"sorted":    {Sort: query.Sort{Field: b}},
			"number":    {Filters: []query.Filter{eqFilter(b, "7")}},
			"text":      {Filters: []query.Filter{eqFilter(c, "x")}},
			"grouped":   {View: "table", GroupBy: []string{c}, Filters: []query.Filter{eqFilter(c, "x")}},
			"aggregate": {View: "table", Aggregates: []query.Aggregate{num}, Order: &query.Order{Op: "max", Field: b}},
			"graph":     {View: "graph", GroupBy: []string{c}},
		} {
			q.Source = src
			res, err := s.Query(context.Background(), sch, q, time.Now())
			if err != nil {
				t.Errorf("%s %s: %v", src, name, err)
				continue
			}
			want := 1
			if src == record.SourceLog {
				want = 3
				if len(q.Filters) > 0 {
					want = 2 // every match holds the fields: they are checked for one value
				}
			}
			if res.Matched != want {
				t.Errorf("%s %s: matched %d, want %d", src, name, res.Matched, want)
			}
			// The page's SQL refuses the name, or doesn't hold it.
			if text, err := query.ToSQL(q, sch, &res); err == nil && strings.Contains(text, "\x00") {
				t.Errorf("%s %s: SQL with a NUL: %q", src, name, text)
			}
		}
		n, err := s.Counts(context.Background(), sch, src, []query.CountSpec{{Filters: []query.Filter{eqFilter(b, "7")}}}, time.Time{}, time.Time{}, nil)
		want := map[string]int{record.SourceLog: 2, record.SourceOtel: 1}[src]
		if err != nil || n[0].N != want || n[0].Err != "" {
			t.Errorf("%s count: %+v, %v", src, n, err)
		}
	}
}
