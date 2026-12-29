package query

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

func on() *bool  { b := true; return &b }
func off() *bool { b := false; return &b }

// adaptive is the paths of res's columns that fill added.
func adaptive(res Result) []string {
	var out []string
	for _, c := range res.Columns {
		if c.Adaptive {
			out = append(out, c.Path)
		}
	}
	return out
}

// varied is n log records at t0 holding timestamp plus kv, each value
// suffixed with the record's index so no field is constant.
func varied(n int, keys ...string) []record.Record {
	var recs []record.Record
	for i := 1; i <= n; i++ {
		kv := []any{"timestamp", t0.Add(time.Duration(i) * time.Second).Format(time.RFC3339)}
		for _, k := range keys {
			kv = append(kv, k, fmt.Sprintf("%s%d", k, i))
		}
		recs = append(recs, rec(i, t0.Add(time.Duration(i)*time.Second), "x", kv...))
	}
	return recs
}

var allTime = Range{From: "all"}

// Fill unset is derived: pinned columns alone (as before fill), or, with
// no pins, every column inferred and marked adaptive.
func TestSamplesFillUnsetDerived(t *testing.T) {
	recs := varied(4, "x", "y")
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime, Columns: []string{"timestamp", "x"}})
	if got := colPaths(res); !reflect.DeepEqual(got, []string{"timestamp", "x"}) {
		t.Fatalf("pinned columns = %v, want [timestamp x]", got)
	}
	if a := adaptive(res); a != nil {
		t.Errorf("pinned query has adaptive columns %v", a)
	}
	res = run(t, recs, s, Query{Range: allTime})
	if len(res.Columns) == 0 || !reflect.DeepEqual(adaptive(res), colPaths(res)) {
		t.Fatalf("columns %v, adaptive %v: want every one adaptive", colPaths(res), adaptive(res))
	}
}

// Pins come first and are not adaptive; fill adds the rest up to the limit.
func TestSamplesPinsThenFill(t *testing.T) {
	recs := varied(4, "name", "a", "b", "c", "d", "e", "f", "g", "h")
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime, Columns: []string{"timestamp", "name"}, Fill: on()})
	cols := res.Columns
	if len(cols) != schema.MaxColumns || cols[0].Path != "timestamp" || cols[1].Path != "name" || cols[0].Adaptive || cols[1].Adaptive {
		t.Fatalf("columns = %+v", cols)
	}
	for _, c := range cols[2:] {
		if !c.Adaptive {
			t.Errorf("%s not adaptive", c.Path)
		}
	}
}

// A built-in's pin that no matched record holds is dropped; the basic fields, which a real
// record carries outside its attributes too, are held and kept.
func TestSamplesAbsentPinDropped(t *testing.T) {
	var spans []record.Record
	for i := range 3 {
		line := fmt.Sprintf(`{"trace_id":"%032x","span_id":"%016x","name":"GET /x","kind":"server","start":"2026-11-17T11:59:0%dZ","duration_ms":5,"attributes":{"http.response.status_code":200}}`, i+1, i+1, i)
		r, ok := record.NormalizeSpan([]byte(line))
		if !ok {
			t.Fatal("span not normalized")
		}
		r.Seq = i + 1
		spans = append(spans, r)
	}
	s := inferred(t, spans, record.SourceOtel)
	pins := []string{"timestamp", "http.status_code", "http.response.status_code", "duration_ms", "name", "kind"}
	res := run(t, spans, s, Query{Source: record.SourceOtel, Range: allTime, Columns: pins})
	want := []string{"timestamp", "http.response.status_code", "duration_ms", "name", "kind"}
	if got := colPaths(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("span columns = %v, want %v", got, want)
	}

	var logs []record.Record
	for i := range 3 {
		line := fmt.Sprintf(`{"timestamp":"2026-11-17T11:59:0%dZ","severity":"ERROR","message":"boom %d"}`, i, i)
		r, ok := record.Normalize(adapter.New(config.Input{}).ParseLine([]byte(line)), config.Input{})
		if !ok {
			t.Fatal("log not normalized")
		}
		r.Seq = i + 1
		logs = append(logs, r)
	}
	s = inferred(t, logs, record.SourceLog)
	res = run(t, logs, s, Query{Range: allTime, Columns: []string{"timestamp", "severity_text", "message", "http.status_code"}})
	if got := colPaths(res); !reflect.DeepEqual(got, []string{"timestamp", "severity_text", "message"}) {
		t.Fatalf("log columns = %v, want [timestamp severity_text message]", got)
	}
}

// Fill skips hidden paths; a pinned path that is also hidden still shows.
func TestSamplesHideSkipsFill(t *testing.T) {
	recs := varied(4, "a", "b")
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime})
	if !slices.Contains(colPaths(res), "a") {
		t.Fatalf("a not adaptive without hide: %v", colPaths(res))
	}
	res = run(t, recs, s, Query{Range: allTime, Columns: []string{"b"}, Hide: []string{"a", "b"}, Fill: on()})
	cols := colPaths(res)
	if slices.Contains(cols, "a") || !slices.Contains(cols, "b") {
		t.Fatalf("columns = %v, want b and not a", cols)
	}
}

// A field with one value in every matched record is not added by fill.
func TestSamplesConstantSkipped(t *testing.T) {
	var recs []record.Record
	for i := 1; i <= 4; i++ {
		recs = append(recs, rec(i, t0.Add(time.Duration(i)*time.Second), "x",
			"svc", "shop", "k", fmt.Sprint(i%2), "it's", fmt.Sprint(i), "a/b~c", fmt.Sprint(i), "n", json.Number("7")))
	}
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime})
	cols := colPaths(res)
	for _, p := range []string{"svc", "n"} {
		if slices.Contains(cols, p) {
			t.Errorf("constant %s shown: %v", p, cols)
		}
	}
	for _, p := range []string{"k", "it's", "a/b~c"} {
		if !slices.Contains(cols, p) {
			t.Errorf("varied %s not shown: %v", p, cols)
		}
	}
}

// The constant check reads at most three batches; past them, candidates
// are taken unchecked.
func TestSamplesConstantBatchesCapped(t *testing.T) {
	var recs []record.Record
	for i := 1; i <= 2; i++ {
		kv := []any{"timestamp", t0.Add(time.Duration(i) * time.Second).Format(time.RFC3339)}
		for c := range 40 {
			kv = append(kv, fmt.Sprintf("c%02d", c), "same")
		}
		recs = append(recs, rec(i, t0.Add(time.Duration(i)*time.Second), "x", kv...))
	}
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime})
	// 7 to fill, so batches of 11: c00–c32 are checked and constant.
	want := []string{"timestamp", "c33", "c34", "c35", "c36", "c37", "c38", "c39"}
	if got := colPaths(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
}

// Pins are never cut by the limit, and leave fill nothing to add.
func TestSamplesPinsAtLimit(t *testing.T) {
	keys := []string{"p1", "p2", "p3", "p4", "p5", "p6", "p7", "p8", "p9", "q"}
	recs := varied(3, keys...)
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime, Columns: keys[:9], Fill: on()})
	if got := colPaths(res); !reflect.DeepEqual(got, keys[:9]) || adaptive(res) != nil {
		t.Fatalf("columns = %v, adaptive %v", got, adaptive(res))
	}
}

// Nothing matched: the schema's own columns, as before fill.
func TestSamplesNothingMatched(t *testing.T) {
	recs := varied(3, "a", "b")
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime, Filters: []Filter{{Field: "a", Op: "empty"}}})
	if res.Matched != 0 {
		t.Fatalf("matched %d", res.Matched)
	}
	if got := colPaths(res); !reflect.DeepEqual(got, s.Columns) {
		t.Fatalf("columns = %v, want %v", got, s.Columns)
	}
}

// FieldCounts counts the matched records holding each path, for every
// samples query, pinned or not.
func TestSamplesFieldCounts(t *testing.T) {
	recs := varied(5, "b")
	for i := range 3 {
		recs[i].Fields["a"] = fmt.Sprint(i)
	}
	s := inferred(t, recs, record.SourceLog)
	for _, q := range []Query{{Range: allTime}, {Range: allTime, Columns: []string{"b"}}} {
		res := run(t, recs, s, q)
		if res.FieldCounts["a"] != 3 || res.FieldCounts["b"] != 5 {
			t.Errorf("columns %v: counts = %v", q.Columns, res.FieldCounts)
		}
	}
}

// Fill off with nothing pinned still fills: the table is never empty.
func TestSamplesFillOffNoPins(t *testing.T) {
	recs := varied(3, "a")
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime, Fill: off()})
	if len(res.Columns) == 0 || !reflect.DeepEqual(adaptive(res), colPaths(res)) {
		t.Fatalf("columns = %v, adaptive %v", colPaths(res), adaptive(res))
	}
}

func TestFillOn(t *testing.T) {
	for _, c := range []struct {
		q    Query
		want bool
	}{
		{Query{}, true},
		{Query{Columns: []string{}}, true},
		{Query{Columns: []string{"a"}}, false},
		{Query{Columns: []string{"a"}, Fill: on()}, true},
		{Query{Fill: off()}, false},
	} {
		if got := c.q.FillOn(); got != c.want {
			t.Errorf("%+v FillOn = %v, want %v", c.q, got, c.want)
		}
	}
}

// When every candidate is constant (or one record matched), fill still
// shows columns rather than none.
func TestSamplesAllConstantKeepsColumns(t *testing.T) {
	recs := []record.Record{rec(1, t0, "x", "a", "1", "b", "2"), rec(2, t0.Add(time.Second), "x", "a", "1", "b", "2")}
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime})
	if got := colPaths(res); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("columns = %v, want [a b]", got)
	}
	res = run(t, recs[:1], s, Query{Range: allTime})
	if got := colPaths(res); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("one record: columns = %v, want [a b]", got)
	}
}

// Past tallyRows matched records, the counts and the constant check cover
// only the newest tallyRows: a field only older records hold gets no count
// and no column, and FieldCountsOf says how many were tallied.
func TestSamplesTallyNewest(t *testing.T) {
	defer func(n int) { tallyRows = n }(tallyRows)
	tallyRows = 3
	recs := varied(6, "b")
	for i := range 3 { // the three oldest
		recs[i].Fields["old"] = fmt.Sprint(i)
	}
	for i := 3; i < 6; i++ { // the three newest, one value: constant
		recs[i].Fields["same"] = "v"
		recs[i].Fields["new"] = fmt.Sprint(i)
	}
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime})
	if res.Matched != 6 || res.FieldCountsOf != 3 {
		t.Fatalf("matched %d, tallied %d; want 6, 3", res.Matched, res.FieldCountsOf)
	}
	if res.FieldCounts["old"] != 0 || res.FieldCounts["new"] != 3 || res.FieldCounts["b"] != 3 {
		t.Errorf("counts = %v; want new and b 3, no old", res.FieldCounts)
	}
	cols := colPaths(res)
	if slices.Contains(cols, "old") || slices.Contains(cols, "same") || !slices.Contains(cols, "new") {
		t.Errorf("columns = %v; want new, not old or the constant same", cols)
	}
	// At most tallyRows matched: every one is tallied.
	res = run(t, recs, s, Query{Range: allTime, Filters: []Filter{{Field: "old", Op: "not-empty"}}})
	if res.FieldCountsOf != 3 || res.FieldCounts["old"] != 3 {
		t.Errorf("filtered: tallied %d, counts %v", res.FieldCountsOf, res.FieldCounts)
	}
}

// With more records matched than tallied, a pin no tallied record holds
// stays (an untallied one may), and an oldest-first page tallies the
// oldest records: the fields of the rows it shows.
func TestSamplesTallyPinsAndOrder(t *testing.T) {
	defer func(n int) { tallyRows = n }(tallyRows)
	tallyRows = 3
	recs := varied(6, "b")
	for i := range 3 { // the three oldest
		recs[i].Fields["old"] = fmt.Sprint(i)
	}
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime, Columns: []string{"old"}, Fill: off()})
	if cols := colPaths(res); !slices.Contains(cols, "old") {
		t.Errorf("newest first, pinned old: columns %v; want old kept", cols)
	}
	res = run(t, recs, s, Query{Range: allTime, Sort: Sort{Field: "timestamp"}, Limit: 2})
	if res.FieldCountsOf != 3 || res.FieldCounts["old"] != 3 || !slices.Contains(colPaths(res), "old") {
		t.Errorf("oldest first: tallied %d, counts %v, columns %v; want old from the oldest", res.FieldCountsOf, res.FieldCounts, colPaths(res))
	}
}

// A pin of the user's own stays, empty, when the matched records don't hold
// it; a built-in's pin does while it is on show (Keep).
func TestSamplesAbsentPinKept(t *testing.T) {
	recs := varied(4, "a")
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime, Columns: []string{"timestamp", "cicd.pipeline.run.id", "http.method", "http.route"}, Keep: []string{"http.route"}})
	if got, want := colPaths(res), []string{"timestamp", "cicd.pipeline.run.id", "http.route"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
}

// Adaptive columns on show stay while a matched record holds them: constant
// or past the limit too. A hidden or absent one goes.
func TestSamplesKeepAdaptive(t *testing.T) {
	recs := varied(4, "a", "b", "c", "d", "e", "f", "g", "h", "i")
	for i := range recs {
		recs[i].Fields["same"] = "x"
	}
	s := inferred(t, recs, record.SourceLog)
	q := Query{Range: allTime, Columns: []string{"timestamp", "i"}, Fill: on(), Hide: []string{"b"},
		Keep: []string{"timestamp", "h", "same", "gone", "b", "a", "c", "d", "e", "f", "g"}}
	want := []string{"timestamp", "i", "h", "same", "a", "c", "d", "e", "f", "g"}
	res := run(t, recs, s, q)
	if got := colPaths(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
	if got := adaptive(res); !reflect.DeepEqual(got, want[2:]) {
		t.Errorf("adaptive = %v, want %v", got, want[2:])
	}
	// Nothing matched: the columns on show stay.
	q.Search = "no such text"
	res = run(t, recs, s, q)
	want = []string{"timestamp", "i", "h", "same", "gone", "a", "c", "d", "e", "f", "g"}
	if got := colPaths(res); res.Matched != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("%d matched, columns = %v, want %v", res.Matched, got, want)
	}
}

// Past the tally a kept column may be held by a record it left out: it stays.
func TestSamplesKeepPastTally(t *testing.T) {
	defer func(n int) { tallyRows = n }(tallyRows)
	tallyRows = 3
	recs := varied(6, "a")
	recs[0].Fields["old"] = "x"
	s := inferred(t, recs, record.SourceLog)
	res := run(t, recs, s, Query{Range: allTime, Keep: []string{"old"}})
	if got := colPaths(res); !slices.Contains(got, "old") {
		t.Fatalf("columns = %v, want old kept", got)
	}
}
