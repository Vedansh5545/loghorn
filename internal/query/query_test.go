package query

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

func TestValidateOpTypeMismatch(t *testing.T) {
	s := schema.Schema{Fields: []schema.Field{
		{Path: "n", Type: schema.TInt}, {Path: "s", Type: schema.TString},
		{Path: "d", Type: schema.TDuration}, {Path: "t", Type: schema.TTimestamp},
	}}
	bad := []Filter{
		{Field: "n", Op: "contains", Values: []string{"1"}},
		{Field: "s", Op: "<", Values: []string{"x"}},
		{Field: "n", Op: "=", Values: []string{"abc"}},
		{Field: "d", Op: ">", Values: []string{"fast"}},
		{Field: "t", Op: ">", Values: []string{"yesterday"}},
		{Field: "n", Op: "=", Values: nil},
		{Field: "n", Op: "empty", Values: []string{"1"}},
		{Field: "n", Op: "regex", Values: []string{"1"}},
		{Field: "s", Op: "regex", Values: []string{"(unclosed"}},
		{Field: "s", Op: "regex", Values: []string{"a", "b"}},
		{Field: "s", Op: "not-contains", Values: nil},
	}
	for _, f := range bad {
		if err := (Query{Filters: []Filter{f}}).Validate(s); err == nil {
			t.Errorf("%+v accepted", f)
		}
	}
	good := []Filter{
		{Field: "n", Op: "<=", Values: []string{"5"}},
		{Field: "d", Op: ">", Values: []string{"50ms"}},
		{Field: "t", Op: ">", Values: []string{"2026-11-17 10:00:00.000"}},
		{Field: "t", Op: "<", Values: []string{"2026-11-17T10:00:00Z"}},
		{Field: "unknown", Op: "contains", Values: []string{"x"}}, // absent => string
		{Field: "s", Op: "in", Values: []string{"a", "b"}},
		{Field: "n", Op: "not-empty"},
		{Field: "s", Op: "not-contains", Values: []string{"x"}},
		{Field: "s", Op: "regex", Values: []string{`^a\d+$`}},
	}
	for _, f := range good {
		if err := (Query{Filters: []Filter{f}}).Validate(s); err != nil {
			t.Errorf("%+v rejected: %v", f, err)
		}
	}
	if err := (Query{Range: Range{From: "bogus"}}).Validate(s); err == nil {
		t.Error("bad range accepted")
	}
}

func TestValidateSeveralValues(t *testing.T) {
	s := schema.Schema{Fields: []schema.Field{
		{Path: "b", Type: schema.TBool}, {Path: "d", Type: schema.TDuration},
		{Path: "f", Type: schema.TFloat}, {Path: "j", Type: schema.TJSON},
		{Path: "n", Type: schema.TInt}, {Path: "s", Type: schema.TString},
		{Path: "t", Type: schema.TTimestamp},
	}}
	f := func(field, op string, vals ...string) Filter {
		return Filter{Field: field, Op: op, Values: vals}
	}
	check := func(x Filter) error { return (Query{Filters: []Filter{x}}).Validate(s) }
	ab := []string{"a", "b"}
	good := []Filter{
		f("n", "=", "5", "6"), f("n", "!=", "5", "6"),
		f("f", "=", "1.5", "2"), f("f", "!=", "1.5", "2"),
		f("d", "=", "1ms", "2s"), f("d", "!=", "1ms", "2s"),
		f("j", "contains", ab...),
		f("s", "in", "a"), f("s", "in", ab...), f("s", "not-in", "a"), f("s", "not-in", ab...),
		f("n", "in", "5"), f("n", "in", "5", "6"), f("n", "not-in", "5"), f("n", "not-in", "5", "6"),
		f("s", "like", `abc\\`),
	}
	for _, op := range []string{"=", "!=", "contains", "not-contains", "starts-with", "like", "not-like"} {
		good = append(good, f("s", op, ab...))
	}
	for _, x := range good {
		if err := check(x); err != nil {
			t.Errorf("%+v rejected: %v", x, err)
		}
	}
	bad := []Filter{
		f("n", "<", "5", "6"), f("s", "regex", ab...), f("b", "=", "true", "false"),
		f("t", "=", "2026-11-17T10:00:00Z", "2026-11-17T11:00:00Z"),
		f("b", "in", "true", "false"),
		f("n", "=", "5", "abc"), f("n", "like", "5"), f("j", "like", "a"),
		f("n", "starts-with", "5"), f("j", "not-like", "a"),
	}
	for _, op := range []string{"=", "!=", "contains", "not-contains", "starts-with", "like", "not-like", "in", "not-in"} {
		bad = append(bad, f("s", op))
	}
	for _, x := range bad {
		if err := check(x); err == nil {
			t.Errorf("%+v accepted", x)
		}
	}
	const lone = `field "s": the pattern ends in a single \ (write \\ for a backslash)`
	for _, x := range []Filter{
		f("s", "like", `abc\`), f("s", "not-like", `abc\`), f("s", "like", "a", `b\\\`),
	} {
		if err := check(x); err == nil || err.Error() != lone {
			t.Errorf("%+v: error %v, want %s", x, err, lone)
		}
	}
}

func TestCanonOp(t *testing.T) {
	for op, want := range map[string]string{"in": "=", "not-in": "!=", "=": "=", "!=": "!=", "like": "like", "": ""} {
		if got := CanonOp(op); got != want {
			t.Errorf("CanonOp(%q) = %q, want %q", op, got, want)
		}
	}
}

func TestMultiValue(t *testing.T) {
	types := []schema.Type{schema.TString, schema.TInt, schema.TFloat, schema.TDuration, schema.TTimestamp, schema.TBool, schema.TJSON}
	for _, typ := range types {
		for _, op := range []string{"=", "!="} {
			want := typ != schema.TBool && typ != schema.TTimestamp
			if got := MultiValue(typ, op); got != want {
				t.Errorf("MultiValue(%s, %s) = %v", typ, op, got)
			}
		}
		for _, op := range []string{"contains", "not-contains", "starts-with", "like", "not-like"} {
			if !MultiValue(typ, op) {
				t.Errorf("MultiValue(%s, %s) = false", typ, op)
			}
		}
		for _, op := range []string{"<", "<=", ">", ">=", "regex", "empty", "not-empty"} {
			if MultiValue(typ, op) {
				t.Errorf("MultiValue(%s, %s) = true", typ, op)
			}
		}
	}
	want := []string{"=", "!=", "contains", "not-contains", "starts-with", "like", "not-like", "regex", "empty", "not-empty"}
	if got := OpsFor(schema.TString); !slices.Equal(got, want) {
		t.Errorf("string ops = %v", got)
	}
}

func TestOpsFor(t *testing.T) {
	if got := OpsFor(schema.TBool); len(got) != 3 || got[0] != "=" {
		t.Errorf("bool ops = %v", got)
	}
}

func TestQueryAcceptsServiceAlias(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{`{"app":"a"}`, "a"},
		{`{"service":"b"}`, "b"},
		{`{"app":"a","service":"b"}`, "a"},
		{`{"service":"b","app":"a"}`, "a"},
		{`{"app":"","service":"b"}`, ""},
		{`{"source":"otel"}`, ""},
	} {
		var q Query
		if err := json.Unmarshal([]byte(c.body), &q); err != nil {
			t.Fatalf("%s: %v", c.body, err)
		}
		if q.App != c.want {
			t.Errorf("%s: App = %q; want %q", c.body, q.App, c.want)
		}
	}
	var q Query
	if err := json.Unmarshal([]byte(`{"service":"b","source":"otel","limit":7}`), &q); err != nil {
		t.Fatal(err)
	}
	if q.Source != "otel" || q.Limit != 7 {
		t.Fatalf("other fields lost: %+v", q)
	}
	b, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"app":"b"`) || strings.Contains(string(b), `"service"`) {
		t.Fatalf("Marshal = %s; want app and no service", b)
	}
}

func TestValidateOr(t *testing.T) {
	s := schema.Schema{Fields: []schema.Field{{Path: "code", Type: schema.TInt}, {Path: "msg", Type: schema.TString}}}
	ok := Filter{Field: "msg", Op: "contains", Values: []string{"x"}, Or: []Filter{{Field: "code", Op: "=", Values: []string{"5"}}}}
	if err := (Query{Filters: []Filter{ok}}).Validate(s); err != nil {
		t.Fatalf("good alternative: %v", err)
	}
	for _, c := range []struct {
		name string
		alt  Filter
		want string
	}{
		{"bad operator", Filter{Field: "code", Op: "contains", Values: []string{"5"}}, `"code"`},
		{"bad value", Filter{Field: "code", Op: "=", Values: []string{"abc"}}, `"code"`},
		{"nested", Filter{Field: "msg", Op: "empty", Or: []Filter{{Field: "msg", Op: "empty"}}}, "an alternative can't have alternatives"},
	} {
		f := ok
		f.Or = []Filter{c.alt}
		err := (Query{Filters: []Filter{f}}).Validate(s)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to mention %s", c.name, err, c.want)
		}
	}
}

// TestValidateFilterErrorLocates checks that a refused filter reports its
// place: the page marks that row with the message.
func TestValidateFilterErrorLocates(t *testing.T) {
	s := schema.Schema{Fields: []schema.Field{{Path: "code", Type: schema.TInt}, {Path: "msg", Type: schema.TString}}}
	good := Filter{Field: "msg", Op: "contains", Values: []string{"x"}}
	bad := Filter{Field: "code", Op: "=", Values: []string{"abc"}}
	for _, c := range []struct {
		name       string
		filters    []Filter
		index, alt int
	}{
		{"second filter", []Filter{good, bad}, 1, -1},
		{"alternative", []Filter{good, {Field: "msg", Op: "empty", Or: []Filter{good, bad}}}, 1, 1},
		{"nested alternative", []Filter{{Field: "msg", Op: "empty", Or: []Filter{{Field: "msg", Op: "empty", Or: []Filter{good}}}}}, 0, 0},
	} {
		err := (Query{Filters: c.filters}).Validate(s)
		var fe *FilterError
		if !errors.As(err, &fe) {
			t.Errorf("%s: err = %v, want a *FilterError", c.name, err)
			continue
		}
		if fe.Index != c.index || fe.Alt != c.alt {
			t.Errorf("%s: at %d/%d, want %d/%d", c.name, fe.Index, fe.Alt, c.index, c.alt)
		}
	}
}

// TestLiveViewValidates: a query of the Live view, of logs or spans, is
// valid, and its SQL is the samples view's.
func TestLiveViewValidates(t *testing.T) {
	for _, src := range []string{record.SourceLog, record.SourceOtel} {
		q := Query{Source: src, View: "live"}
		if err := q.Validate(schema.Schema{}); err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		live, err := ToSQL(q, schema.Schema{}, &Result{})
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		q.View = "samples"
		samples, err := ToSQL(q, schema.Schema{}, &Result{})
		if err != nil || live != samples {
			t.Errorf("%s: %v\nlive:\n%s\nsamples:\n%s", src, err, live, samples)
		}
	}
}

// TestOriginalRefused: a log's line as emitted can be a column or a filter,
// and nothing else; a span's attribute of the name is an ordinary field.
func TestOriginalRefused(t *testing.T) {
	const path = schema.OriginalPath
	const want = "raw (log.record.original) can only be a column or a filter"
	logs, spans := schema.Schema{Source: "log"}, schema.Schema{Source: "otel"}
	refused := map[string]Query{
		"group by":       {View: "table", GroupBy: []string{path}},
		"sort":           {Sort: Sort{Field: path}},
		"metric":         {View: "table", Aggregates: []Aggregate{{Op: "count_distinct", Field: path}}},
		"numeric metric": {View: "table", Aggregates: []Aggregate{{Op: "max", Field: path}}},
	}
	for name, q := range refused {
		if err := q.Validate(logs); err == nil || err.Error() != want {
			t.Errorf("%s: %v", name, err)
		}
		if err := q.Validate(spans); err != nil && err.Error() == want {
			t.Errorf("%s of spans: %v", name, err)
		}
		// The query's source wins over the schema's.
		q.Source = "otel"
		if err := q.Validate(logs); err != nil && err.Error() == want {
			t.Errorf("%s, source otel: %v", name, err)
		}
	}
	ok := Query{Columns: []string{path}, Filters: []Filter{{Field: path, Op: "contains", Values: []string{"x"}}}}
	if err := ok.Validate(logs); err != nil {
		t.Errorf("column and filter: %v", err)
	}
	// Its own values don't give it another type.
	typed := schema.Schema{Source: "log", Fields: []schema.Field{{Path: path, Type: schema.TInt}}}
	if err := ok.Validate(typed); err != nil {
		t.Errorf("typed int: %v", err)
	}
}
