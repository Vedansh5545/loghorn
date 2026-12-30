package query

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
)

var liveT0 = time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)

// liveRec is a log of app shop with id id.
func liveRec(id int, fields map[string]any) record.Record {
	if fields == nil {
		fields = map[string]any{"message": fmt.Sprintf("m%d", id)}
	}
	return record.Record{Seq: id, AppKey: "shop", Source: record.SourceLog,
		Time: liveT0.Add(time.Duration(id&0xffff) * time.Second), Fields: fields, Raw: []byte("x")}
}

func liveRecs(from, to int) []record.Record {
	var out []record.Record
	for i := from; i <= to; i++ {
		out = append(out, liveRec(i, nil))
	}
	return out
}

// live runs Live with the engine's own Written.
func live(t *testing.T, b backend, s schema.Schema, q Query, r LiveRequest) LiveResult {
	t.Helper()
	res, err := Live(context.Background(), b, s, q, r, b.Written())
	if err != nil {
		t.Fatal(err)
	}
	if res.Rows == nil || res.Columns == nil {
		t.Fatalf("nil rows or columns: %+v", res)
	}
	return res
}

func liveIDs(r LiveResult) []int64 {
	out := []int64{}
	for _, row := range r.Rows {
		out = append(out, row.ID)
	}
	return out
}

// seqIDs is from..to.
func seqIDs(from, to int64) []int64 {
	out := []int64{}
	for ; from <= to; from++ {
		out = append(out, from)
	}
	return out
}

func wantLive(t *testing.T, what string, r LiveResult, ids []int64, cursor int64, more bool) {
	t.Helper()
	if got := liveIDs(r); !reflect.DeepEqual(got, ids) || r.Cursor != cursor || r.More != more {
		t.Errorf("%s: ids %v, cursor %d, more %v; want %v, %d, %v", what, got, r.Cursor, r.More, ids, cursor, more)
	}
}

var liveLogs = Query{Source: "log", App: "shop", Columns: []string{"message"}}

func TestLiveAfterCoversEveryRecordOnce(t *testing.T) {
	b := newBackend(t, liveRecs(1, 26))
	s := b.schema(t, "shop", "log")
	r := LiveRequest{After: 1, Limit: 10}
	for i, want := range []struct {
		from, to int64
		more     bool
	}{{2, 11, true}, {12, 21, true}, {22, 26, false}} {
		res := live(t, b, s, liveLogs, r)
		wantLive(t, fmt.Sprint("call ", i), res, seqIDs(want.from, want.to), want.to, want.more)
		r.After = res.Cursor
	}
	if r.After != b.Written() {
		t.Errorf("last cursor %d, written %d", r.After, b.Written())
	}
	// Exactly limit rows left: no more, and nothing new after them.
	wantLive(t, "exactly the limit", live(t, b, s, liveLogs, LiveRequest{After: 16, Limit: 10}), seqIDs(17, 26), 26, false)
	wantLive(t, "caught up", live(t, b, s, liveLogs, LiveRequest{After: 26}), seqIDs(1, 0), 26, false)
}

func TestLiveCursorPassesUnmatched(t *testing.T) {
	b := newBackend(t, liveRecs(1, 101))
	q := liveLogs
	q.Filters = []Filter{{Field: "message", Op: "=", Values: []string{"none"}}}
	wantLive(t, "no match", live(t, b, b.schema(t, "shop", "log"), q, LiveRequest{After: 1}), seqIDs(1, 0), 101, false)
	// A filter that matches some, past the limit.
	q.Filters = []Filter{{Field: "message", Op: "in", Values: []string{"m5", "m50", "m90"}}}
	wantLive(t, "some", live(t, b, b.schema(t, "shop", "log"), q, LiveRequest{After: 1, Limit: 2}), []int64{5, 50}, 50, true)
	wantLive(t, "the rest", live(t, b, b.schema(t, "shop", "log"), q, LiveRequest{After: 50, Limit: 2}), []int64{90}, 101, false)
}

// TestLiveStopsAtWritten: a stored id past written (an import's) is left out
// of both directions and of the count.
func TestLiveStopsAtWritten(t *testing.T) {
	b := newBackend(t, liveRecs(1, 20))
	s := b.schema(t, "shop", "log")
	for _, r := range []LiveRequest{{After: 1}, {After: 1, Upto: 15}, {}, {Before: 18}} {
		res, err := Live(context.Background(), b, s, liveLogs, r, 10)
		if err != nil {
			t.Fatal(err)
		}
		if ids := liveIDs(res); len(ids) == 0 || ids[len(ids)-1] != 10 {
			t.Errorf("%+v: ids %v, want them to end at 10", r, ids)
		}
	}
	res, err := Live(context.Background(), b, s, liveLogs, LiveRequest{After: 1, Count: true}, 10)
	if err != nil || res.Count != 9 {
		t.Errorf("count %d, %v; want 9", res.Count, err)
	}
}

func TestLiveBefore(t *testing.T) {
	b := newBackend(t, liveRecs(1, 25))
	s := b.schema(t, "shop", "log")
	r := LiveRequest{Limit: 10}
	res := live(t, b, s, liveLogs, r)
	wantLive(t, "newest", res, seqIDs(16, 25), 16, true)
	r.Before = res.Rows[0].ID
	res = live(t, b, s, liveLogs, r)
	wantLive(t, "before", res, seqIDs(6, 15), 6, true)
	r.Before = res.Rows[0].ID
	wantLive(t, "at the start", live(t, b, s, liveLogs, r), seqIDs(1, 5), 0, false)
	wantLive(t, "before the first", live(t, b, s, liveLogs, LiveRequest{Before: 1}), seqIDs(1, 0), 0, false)
}

func TestLiveAcrossMidnight(t *testing.T) {
	const day = 20000 << 32
	const next = 20001 << 32
	b := newBackend(t, []record.Record{liveRec(day+1, nil), liveRec(day+2, nil), liveRec(day+3, nil), liveRec(next+1, nil), liveRec(next+2, nil)})
	s := b.schema(t, "shop", "log")
	res := live(t, b, s, liveLogs, LiveRequest{After: day + 1, Limit: 2})
	wantLive(t, "first", res, []int64{day + 2, day + 3}, day+3, true)
	wantLive(t, "next day", live(t, b, s, liveLogs, LiveRequest{After: res.Cursor}), []int64{next + 1, next + 2}, next+2, false)
	wantLive(t, "back", live(t, b, s, liveLogs, LiveRequest{Before: next + 2, Limit: 2}), []int64{day + 3, next + 1}, day+3, true)
}

func TestLiveUpto(t *testing.T) {
	b := newBackend(t, liveRecs(1, 25))
	q := liveLogs
	q.Columns = []string{"message"}
	res := live(t, b, b.schema(t, "shop", "log"), q, LiveRequest{After: 5, Upto: 8})
	wantLive(t, "range", res, seqIDs(6, 8), 8, false)
	if len(res.Columns) != 1 || !reflect.DeepEqual(res.Rows[0].Cells, []any{"m6"}) {
		t.Errorf("columns %+v, cells %v", res.Columns, res.Rows[0].Cells)
	}
	wantLive(t, "nothing", live(t, b, b.schema(t, "shop", "log"), q, LiveRequest{After: 8, Upto: 8}), seqIDs(1, 0), 8, false)
}

func TestLiveCount(t *testing.T) {
	defer func(n int) { liveCountCap = n }(liveCountCap)
	if liveCountCap != 50001 {
		t.Errorf("liveCountCap = %d, want 50001", liveCountCap)
	}
	liveCountCap = 10
	b := newBackend(t, liveRecs(1, 25))
	s := b.schema(t, "shop", "log")
	for after, want := range map[int64]int{1: 10, 15: 10, 16: 9, 25: 0} {
		res := live(t, b, s, liveLogs, LiveRequest{After: after, Count: true})
		if res.Count != want || len(res.Rows) != 0 || res.Cursor != after {
			t.Errorf("after %d: count %d, %d rows, cursor %d; want %d, 0, %d", after, res.Count, len(res.Rows), res.Cursor, want, after)
		}
	}
}

func TestLiveFocus(t *testing.T) {
	app := func(r record.Record, name string) record.Record { r.AppKey = name; return r }
	span := func(r record.Record) record.Record {
		r.Source = record.SourceOtel
		r.Fields["name"], r.Fields["span_id"] = "op", fmt.Sprintf("%016d", r.Seq)
		return r
	}
	with := func(kv ...any) map[string]any {
		m := map[string]any{"message": "m"}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	const branch, env = "otel.resource.vcs.ref.head.name", "otel.resource.deployment.environment.name"
	var recs []record.Record
	add := func(r record.Record) {
		// The even ids are spans, of the same shapes as the logs.
		l := r
		l.Seq = len(recs) + 1
		recs = append(recs, l)
		sp := liveRec(len(recs)+1, map[string]any{})
		for k, v := range r.Fields {
			sp.Fields[k] = v
		}
		sp.AppKey = r.AppKey
		recs = append(recs, span(sp))
	}
	add(liveRec(0, with()))                                             // 1, 2
	add(liveRec(0, with(branch, "main")))                               // 3, 4
	add(liveRec(0, with(branch, "main", env, "prod")))                  // 5, 6
	add(app(liveRec(0, with(branch, "main")), "other"))                 // 7, 8
	add(liveRec(0, with(branch, "main", "test.case.name", "TestCart"))) // 9, 10
	b := newBackend(t, recs)
	var prod string
	if err := b.DB().QueryRow("SELECT _env FROM all_records WHERE _id = 5").Scan(&prod); err != nil {
		t.Fatal(err)
	}
	main := sp("main")
	for _, c := range []struct {
		name string
		app  string
		f    *Focus
		want []int64 // of logs; the span of each is the next id
	}{
		{"no focus is app mode", "shop", nil, []int64{1, 3, 5}},
		{"another app", "other", nil, []int64{7}},
		{"every app", "*", &Focus{}, []int64{1, 3, 5, 7}},
		{"tests", "shop", &Focus{Tests: true}, []int64{9}},
		{"branch", "shop", &Focus{Constraints: map[Facet]*string{FacetBranch: main}}, []int64{3, 5}},
		{"no branch", "shop", &Focus{Constraints: map[Facet]*string{FacetBranch: nil}}, []int64{1}},
		{"environment", "shop", &Focus{Constraints: map[Facet]*string{FacetEnv: &prod}}, []int64{5}},
	} {
		for i, src := range []string{"log", "otel"} {
			q := Query{Source: src, App: c.app, Focus: c.f}
			var want []int64
			for _, id := range c.want {
				want = append(want, id+int64(i))
			}
			s := b.schema(t, c.app, src)
			if got := liveIDs(live(t, b, s, q, LiveRequest{})); !reflect.DeepEqual(got, want) {
				t.Errorf("%s, %s: ids %v, want %v", c.name, src, got, want)
			}
			res := live(t, b, s, q, LiveRequest{Count: true})
			if res.Count != len(want) {
				t.Errorf("%s, %s: count %d, want %d", c.name, src, res.Count, len(want))
			}
		}
	}
}

func TestLiveCells(t *testing.T) {
	long := strings.Repeat("é", 5000)
	b := newBackend(t, []record.Record{
		liveRec(1, map[string]any{"message": long, "n": json.Number("7"), "big": json.Number("9007199254740993"), "ok": true, "obj": []any{json.Number("1"), "a"}}),
		liveRec(2, map[string]any{"message": "short", "n": "seven", "ok": long}),
		{Seq: 3, AppKey: "shop", Source: record.SourceLog, Fields: map[string]any{"n": json.Number("1.5")}, Raw: []byte("x"),
			Time: time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC)}, // no time that fits
	})
	s := schema.Schema{Source: "log", Fields: []schema.Field{
		{Path: "message", Type: schema.TString, Label: "Msg"}, {Path: "n", Type: schema.TInt}, {Path: "big", Type: schema.TInt},
		{Path: "ok", Type: schema.TBool}, {Path: "obj", Type: schema.TJSON},
	}}
	q := Query{Source: "log", App: "shop", Columns: []string{"message", "n", "big", "ok", "obj", "gone", "n"},
		Filters: []Filter{{Field: "gone", Op: "empty"}}}
	res := live(t, b, s, q, LiveRequest{})
	cut := strings.Repeat("é", MaxLiveCell+1)
	want := []LiveRow{
		{ID: 1, Time: liveT0.Add(time.Second).UnixMilli(), Cells: []any{cut, int64(7), "9007199254740993", true, `[1,"a"]`, nil, int64(7)}},
		{ID: 2, Time: liveT0.Add(2 * time.Second).UnixMilli(), Cells: []any{"short", "seven", nil, cut, nil, nil, "seven"}, Bad: []int{1, 3, 6}},
		{ID: 3, Cells: []any{nil, "1.5", nil, nil, nil, nil, "1.5"}, Bad: []int{1, 6}},
	}
	if !reflect.DeepEqual(res.Rows, want) {
		t.Errorf("rows\n%.300v\nwant\n%.300v", res.Rows, want)
	}
	if c := res.Columns; len(c) != 7 || c[0].Label != "Msg" || c[1].Label != "n" || c[1].Type != schema.TInt || c[5].Type != schema.TString {
		t.Errorf("columns %+v", c)
	}
	// No column at all is still a line.
	q.Columns = nil
	if b, err := json.Marshal(live(t, b, s, q, LiveRequest{Limit: 1})); err != nil || !strings.Contains(string(b), `"columns":[],"rows":[{"id":3,"t":0,"c":[]}]`) {
		t.Errorf("JSON %s, %v", b, err)
	}
}

// TestLiveBadPromoted: a promoted field's bad value shows the text the field
// has, the resource attribute's before the record's own.
func TestLiveBadPromoted(t *testing.T) {
	const own, resource = "service.instance.id", "otel.resource.service.instance.id"
	b := newBackend(t, []record.Record{
		liveRec(1, map[string]any{resource: "res"}),
		liveRec(2, map[string]any{resource: "res", own: "own"}),
		liveRec(3, map[string]any{own: "own"}),
		liveRec(4, map[string]any{resource: "12"}),
		liveRec(5, map[string]any{"message": "none"}),
	})
	s := schema.Schema{Source: "log", Fields: []schema.Field{{Path: own, Type: schema.TInt}}}
	res := live(t, b, s, Query{Source: "log", App: "shop", Columns: []string{own}}, LiveRequest{})
	var got []string
	for _, r := range res.Rows {
		got = append(got, fmt.Sprint(r.Cells[0], r.Bad))
	}
	if want := []string{"res[0]", "res[0]", "own[0]", "12 []", "<nil> []"}; !reflect.DeepEqual(got, want) {
		t.Errorf("cells %q, want %q", got, want)
	}
}

// TestLiveIgnoresTheRest: what Live doesn't read neither narrows nor fails it.
func TestLiveIgnoresTheRest(t *testing.T) {
	b := newBackend(t, liveRecs(1, 5))
	q := liveLogs
	q.Search, q.Range, q.Limit, q.Offset = "nothing", Range{From: "bogus"}, 1, 3
	q.View, q.GroupBy, q.Sort = "nope", []string{""}, Sort{Field: "message"}
	wantLive(t, "all", live(t, b, b.schema(t, "shop", "log"), q, LiveRequest{}), seqIDs(1, 5), 0, false)
}

func TestLiveLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("stores 10,002 records")
	}
	b := newBackend(t, liveRecs(1, MaxLiveLimit+2))
	s := b.schema(t, "shop", "log")
	for limit, want := range map[int]int{0: 1000, -1: 1000, 1500: 1500, 1 << 30: 10000} {
		if n := len(live(t, b, s, liveLogs, LiveRequest{Limit: limit}).Rows); n != want {
			t.Errorf("limit %d: %d rows, want %d", limit, n, want)
		}
	}
}
