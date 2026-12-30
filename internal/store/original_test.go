package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

// TestOriginal: the raw column and filter (schema.OriginalSQL) say the same
// of every kind of line, in Samples, in Live and in the exported SQL.
func TestOriginal(t *testing.T) {
	const path = schema.OriginalPath
	in := config.Default().Input
	java := "2026-12-27T15:59:01.123Z ERROR 12 --- [main] c.e.App : boom\njava.lang.IllegalStateException: boom\n\tat com.example.App.main(App.java:10)"
	// want is the line's value: a string, nil for none, or anyValue.
	type anyValue struct{}
	self := func(s string) any { return s }
	cases := []struct {
		line string
		want any
	}{
		{"plain words", self("plain words")},
		{"E1229 10:02:11.123456    4121 conn.go:88] dial timed out", self("E1229 10:02:11.123456    4121 conn.go:88] dial timed out")},
		{`level=error msg="dial timed out"`, self(`level=error msg="dial timed out"`)},
		{java, self(java)},
		{`{"message":"m"}`, nil},
		{`{"message":"m","loghorn.source":"otlp"}`, nil},
		{"---\nmessage: y", self("---\nmessage: y")},
		{"{not json", self("{not json")},
		{"bad \xff byte", anyValue{}},
		{"{\"message\":\"\xff\"}", anyValue{}},
		{`{"message":"m","log.record.original":"own"}`, self("own")},
	}

	s := New(ModeLive)
	t.Cleanup(func() { s.Close() })
	for _, c := range cases {
		r, ok := record.Normalize(adapter.New(in).ParseLine([]byte(c.line)), in)
		if !ok {
			t.Fatalf("%q: no record", c.line)
		}
		s.Add(r, time.Time{})
	}
	s.Flush()
	recs := s.Records()
	if len(recs) != len(cases) {
		t.Fatalf("%d records stored, want %d", len(recs), len(cases))
	}
	seqs := make([]int, len(recs))
	for i, r := range recs {
		if string(r.Raw) != cases[i].line {
			t.Fatalf("record %d is %q, want %q", i, r.Raw, cases[i].line)
		}
		seqs[i] = r.Seq
	}

	sch := schema.Schema{Source: "log"}
	off := false
	base := query.Query{Source: "log", Range: query.Range{From: "all"}, Columns: []string{path}, Fill: &off}
	// samples and live are each row's value, keyed by seq, nil for none.
	samples := func(q query.Query) map[int]any {
		t.Helper()
		res, err := s.Query(context.Background(), sch, q, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		out := map[int]any{}
		for _, row := range res.Rows {
			var v any
			if i := slices.IndexFunc(res.Columns, func(c query.Column) bool { return c.Path == path }); i >= 0 {
				v = row.Cells[i].V
			}
			out[row.Seq] = v
		}
		return out
	}
	live := func(q query.Query) map[int]any {
		t.Helper()
		res, err := s.Live(context.Background(), sch, q, query.LiveRequest{})
		if err != nil {
			t.Fatal(err)
		}
		out := map[int]any{}
		for _, row := range res.Rows {
			var v any
			if len(q.Columns) > 0 {
				v = row.Cells[0]
			}
			out[int(row.ID)] = v
		}
		return out
	}

	cells := samples(base)
	liveCells := live(base)
	raws := map[int]any{}
	for _, row := range sqlRows(t, s, "SELECT seq, raw FROM logs", 100).Rows {
		raws[int(row[0].(int64))] = row[1]
	}
	none := map[int]bool{}
	for i, c := range cases {
		seq := seqs[i]
		got := cells[seq]
		if liveCells[seq] != got {
			t.Errorf("%q: live %q, samples %q", c.line, liveCells[seq], got)
		}
		switch c.want.(type) {
		case anyValue:
			if c.line == "bad \xff byte" && got != raws[seq] {
				t.Errorf("%q: value %q, raw %q", c.line, got, raws[seq])
			}
		default:
			if got != c.want {
				t.Errorf("%q: value %q, want %q", c.line, got, c.want)
			}
		}
		if got == nil {
			none[seq] = true
		}
	}

	// check asserts that Samples, Live, WhereSQL and ToSQL give the rows of
	// want for filter f.
	check := func(f query.Filter, want []int) {
		t.Helper()
		q := base
		q.Filters = []query.Filter{f}
		keys := func(m map[int]any) []int {
			out := []int{}
			for k := range m {
				out = append(out, k)
			}
			slices.Sort(out)
			return out
		}
		got := samples(q)
		if g := keys(got); !slices.Equal(g, want) {
			t.Errorf("%s %q: samples %v, want %v", f.Op, f.Values, g, want)
		}
		if g := keys(live(q)); !slices.Equal(g, want) {
			t.Errorf("%s %q: live %v, want %v", f.Op, f.Values, g, want)
		}
		// raw is the only filter, with no column, and another column only.
		bare := q
		bare.Columns = nil
		if g := keys(live(bare)); !slices.Equal(g, want) {
			t.Errorf("%s %q: live with no column %v, want %v", f.Op, f.Values, g, want)
		}
		other := q
		other.Columns = []string{"message"}
		if g := keys(samples(other)); !slices.Equal(g, want) {
			t.Errorf("%s %q: samples with another column %v, want %v", f.Op, f.Values, g, want)
		}
		where, err := query.WhereSQL(q, sch)
		if err != nil {
			t.Fatal(err)
		}
		if g := sqlIDs(t, s, "SELECT seq FROM logs WHERE "+where, nil); fmt.Sprint(g) != fmt.Sprint(want) {
			t.Errorf("%s %q: where_sql %v, want %v", f.Op, f.Values, g, want)
		}
		text, err := query.ToSQL(q, sch, nil)
		if err != nil {
			t.Fatal(err)
		}
		var exported, page []string
		for _, row := range sqlRows(t, s, text, 100).Rows {
			exported = append(exported, fmt.Sprint(row[0]))
		}
		for _, v := range got {
			page = append(page, fmt.Sprint(v))
		}
		slices.Sort(exported)
		slices.Sort(page)
		if !slices.Equal(exported, page) {
			t.Errorf("%s %q: exported %q, page %q\n%s", f.Op, f.Values, exported, page, text)
		}
	}
	var empty []int
	byValue := map[string][]int{}
	for _, seq := range seqs {
		if none[seq] {
			empty = append(empty, seq)
		} else {
			v := fmt.Sprint(cells[seq])
			byValue[v] = append(byValue[v], seq)
		}
	}
	check(query.Filter{Field: path, Op: "empty"}, empty)
	for v, want := range byValue {
		check(query.Filter{Field: path, Op: "=", Values: []string{v}}, want)
	}

	// The exported top-N is still read in two steps.
	where, err := query.WhereSQL(query.Query{Source: "log", Filters: []query.Filter{{Field: path, Op: "contains", Values: []string{"conn.go:88"}}}}, sch)
	if err != nil {
		t.Fatal(err)
	}
	failed := map[string]error{}
	topNFailed = func(q string, err error) { failed[q] = err }
	t.Cleanup(func() { topNFailed = func(string, error) {} })
	top := "SELECT * FROM logs WHERE " + where + " ORDER BY time DESC LIMIT 5"
	if _, ok := duckstore.FindTopN(context.Background(), s.e.DB(), trimSQL(top), 100); !ok {
		t.Errorf("not split:\n%s", top)
	}
	if n := len(sqlRows(t, s, top, 100).Rows); n != 1 || len(failed) != 0 {
		t.Errorf("%d rows, ran as written: %v", n, failed)
	}
}

// TestOriginalOwnKinds: logs whose own log.record.original values look like
// times or durations leave raw text, in the page and in the model's view.
func TestOriginalOwnKinds(t *testing.T) {
	const path = schema.OriginalPath
	for _, own := range []string{"2026-12-27T15:59:01Z", "150ms", "42"} {
		s := New(ModeLive)
		s.Add(logRecord(t, `{"message":"m","log.record.original":"`+own+`"}`), time.Time{})
		s.Add(logRecord(t, "plain words"), time.Time{})
		s.Flush()
		sch, err := s.Schema("*", record.SourceLog)
		if err != nil {
			t.Fatal(err)
		}
		got := fmt.Sprint(sqlRows(t, s, `SELECT "`+path+`" FROM logs ORDER BY seq`, 10).Rows)
		if want := "[[" + own + "] [plain words]]"; got != want {
			t.Errorf("%s: view %s, want %s", own, got, want)
		}
		q := query.Query{Source: "log", Range: query.Range{From: "all"}, Columns: []string{path},
			Filters: []query.Filter{{Field: path, Op: "contains", Values: []string{"plain"}}}}
		res, err := s.Query(context.Background(), sch, q, time.Now())
		if err != nil {
			t.Fatalf("%s: %v", own, err)
		}
		if len(res.Rows) != 1 {
			t.Errorf("%s: %d rows", own, len(res.Rows))
		}
		s.Close()
	}
}

// sqlSpy is a query.Backend that keeps the statements run.
type sqlSpy struct {
	query.Backend
	ran []string
}

func (b *sqlSpy) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	b.ran = append(b.ran, q)
	return b.Backend.QueryContext(ctx, q, args...)
}

// TestOriginalUnnamedSQL: a query that doesn't name the field reads its page
// with no SQL for it.
func TestOriginalUnnamedSQL(t *testing.T) {
	s := New(ModeLive)
	t.Cleanup(func() { s.Close() })
	s.Add(logRecord(t, "plain words"), time.Time{})
	s.Flush()
	for _, c := range []struct {
		source, column string
		named          bool
	}{
		{"log", "message", false},
		{"otel", schema.OriginalPath, false},
		{"log", schema.OriginalPath, true},
	} {
		var spy *sqlSpy
		q := query.Query{Source: c.source, Range: query.Range{From: "all"}, Columns: []string{c.column}}
		_, err := s.run(context.Background(), q, func(b query.Backend, q query.Query) (query.Result, error) {
			spy = &sqlSpy{Backend: b}
			return query.RunSQL(context.Background(), spy, schema.Schema{Source: c.source}, q, time.Now())
		})
		if err != nil {
			t.Fatal(err)
		}
		// The page read is the statement with the run id.
		i := slices.IndexFunc(spy.ran, func(q string) bool { return strings.Contains(q, "_source, _raw, json_extract_string") })
		if i < 0 {
			t.Fatalf("%s %s: no page read in %q", c.source, c.column, spy.ran)
		}
		plain := strings.Contains(spy.ran[i], "'/"+record.RunIDField+"') FROM (SELECT * FROM m")
		if plain == c.named {
			t.Errorf("%s %s: page read %s", c.source, c.column, spy.ran[i])
		}
	}
}
