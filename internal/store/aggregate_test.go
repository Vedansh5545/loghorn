package store

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/duckstore/duckstoretest"
	"github.com/jimbeveridge/loghorn/internal/duckstore/plantest"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
	"github.com/jimbeveridge/loghorn/internal/trace"
)

// span is a span record of trace tid (hex digit, repeated) with id sid,
// lasting 1 ms.
func span(t *testing.T, tid, sid, parent, name, service string, at time.Time) record.Record {
	t.Helper()
	return spanFor(t, tid, sid, parent, name, service, at, time.Millisecond)
}

// spanFor is span lasting d (whole milliseconds).
func spanFor(t *testing.T, tid, sid, parent, name, service string, at time.Time, d time.Duration) record.Record {
	t.Helper()
	line := fmt.Sprintf(`{"trace_id":"%032s","span_id":"%016s","parent_span_id":%q,"name":%q,"start":%q,"end":%q,"duration_ms":%d,"kind":"server","service.name":%q}`,
		tid, sid, parent, name, at.Format(time.RFC3339Nano), at.Add(d).Format(time.RFC3339Nano), d.Milliseconds(), service)
	r, ok := record.NormalizeSpan([]byte(line))
	if !ok {
		t.Fatalf("bad span %s", line)
	}
	return r
}

// spanIDs is the sorted span ids of recs, without leading zeros.
func spanIDs(recs []record.Record) []string {
	var out []string
	for _, r := range recs {
		_, sid := record.TraceRef(r.Fields)
		for len(sid) > 1 && sid[0] == '0' {
			sid = sid[1:]
		}
		out = append(out, sid)
	}
	sort.Strings(out)
	return out
}

// aggregate is s.AggregateRecords over q's spans, against the inferred
// schema of q's app (every app for "" or "*"), at most trace.AggCap traces.
func aggregate(t *testing.T, s *Store, q query.Query) AggregateSet {
	t.Helper()
	app := q.App
	if app == "" {
		app = "*"
	}
	sch, err := s.Schema(app, record.SourceOtel)
	if err != nil {
		t.Fatal(err)
	}
	set, err := s.AggregateRecords(context.Background(), schema.Effective(sch, nil), q, t0.Add(24*time.Hour), trace.AggCap)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// rng is the query range [from, to].
func rng(from, to time.Time) query.Range {
	r := query.Range{From: "all"}
	if !from.IsZero() {
		r.From = from.Format(time.RFC3339Nano)
	}
	if !to.IsZero() {
		r.To = to.Format(time.RFC3339Nano)
	}
	return r
}

// named is the filter name = n.
func named(n string) []query.Filter {
	return []query.Filter{{Field: "name", Op: "=", Values: []string{n}}}
}

// tids is ids as stored: hex digits, padded to a trace id.
func tids(ids ...string) []string {
	var out []string
	for _, id := range ids {
		out = append(out, fmt.Sprintf("%032s", id))
	}
	return out
}

// TestAggregateRecordsScoped: only spans the query matches (its filters,
// app and range) pick traces, newest first, and a picked trace comes whole:
// its spans in other services and at other times. Each child starts within
// its parent's span, as real traces do: the trace is read from the range
// widened by the longest span. A span whose parent is in another trace
// does not bring that trace.
func TestAggregateRecordsScoped(t *testing.T) {
	s := New(ModeHistorical)
	from, to := t0, t0.Add(time.Hour)
	for _, r := range []record.Record{
		spanFor(t, "1", "11", "", "GET /a", "a", t0.Add(10*time.Minute), 2*time.Hour), // in scope
		span(t, "1", "12", "0000000000000011", "db", "b", t0.Add(2*time.Hour)),        // its child: other service, out of range
		span(t, "2", "21", "", "GET /a", "b", t0.Add(10*time.Minute)),                 // other service
		span(t, "3", "31", "", "GET /a", "a", t0.Add(-time.Minute)),                   // before from
		span(t, "4", "41", "", "GET /a", "a", to),                                     // on to: inclusive
		span(t, "5", "51", "0000000000000061", "GET /a", "a", from),                   // on from, parent in trace 6
		spanFor(t, "6", "61", "", "gw", "gw", t0.Add(-time.Hour), 2*time.Hour),
		span(t, "7", "71", "", "GET /b", "a", t0.Add(10*time.Minute)), // other name
	} {
		s.Add(r, time.Time{})
	}

	got := aggregate(t, s, query.Query{App: "a", Range: rng(from, to), Filters: named("GET /a")})
	if want := tids("4", "1", "5"); !reflect.DeepEqual(got.TraceIDs, want) || got.Capped {
		t.Fatalf("scoped: traces %v capped %v, want %v", got.TraceIDs, got.Capped, want)
	}
	if want := []string{"11", "12", "41", "51"}; !reflect.DeepEqual(spanIDs(got.Records), want) {
		t.Fatalf("scoped: spans %v, want %v", spanIDs(got.Records), want)
	}
	if !got.From.Equal(from) || !got.To.Equal(to) {
		t.Errorf("range %v..%v, want %v..%v", got.From, got.To, from, to)
	}

	for _, app := range []string{"", "*"} {
		got = aggregate(t, s, query.Query{App: app, Range: rng(time.Time{}, time.Time{}), Filters: named("GET /a")})
		if want := []string{"11", "12", "21", "31", "41", "51"}; !reflect.DeepEqual(spanIDs(got.Records), want) {
			t.Fatalf("unscoped %q: spans %v, want %v", app, spanIDs(got.Records), want)
		}
		if !got.From.IsZero() || !got.To.IsZero() {
			t.Errorf("unscoped %q: range %v..%v, want open", app, got.From, got.To)
		}
	}

	got = aggregate(t, s, query.Query{App: "a", Range: rng(time.Time{}, t0.Add(-time.Second)), Filters: named("GET /a")})
	if !reflect.DeepEqual(spanIDs(got.Records), []string{"31"}) {
		t.Fatalf("to only: spans %v", spanIDs(got.Records))
	}

	// No filters: every trace with a span in range.
	got = aggregate(t, s, query.Query{App: "*", Range: rng(t0.Add(-time.Second), t0.Add(time.Second))})
	if want := tids("5"); !reflect.DeepEqual(got.TraceIDs, want) {
		t.Fatalf("no filters: traces %v, want %v", got.TraceIDs, want)
	}

	// Nothing matches: an empty set, not an error.
	got = aggregate(t, s, query.Query{App: "a", Range: rng(from, to), Filters: named("GET /none")})
	if got.TraceIDs != nil || got.Records != nil {
		t.Fatalf("no match: %+v", got)
	}
}

// TestAggregateRecordsKeepsSpansBeforeRange: a trace whose root starts
// before the range still comes whole when a matching span is in the range
// (its untimed spans too, and a span whose clock runs a little behind), and
// a trace with no match in it stays out.
func TestAggregateRecordsKeepsSpansBeforeRange(t *testing.T) {
	s := New(ModeHistorical)
	at := t0
	untimed := spanFor(t, "1", "14", "0000000000000011", "flush", "a", time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC), time.Millisecond) // stored untimed: TIMESTAMP_NS can't hold it
	for _, r := range []record.Record{
		spanFor(t, "1", "11", "", "checkout", "a", at.Add(-time.Second), 3*time.Second),
		spanFor(t, "1", "12", "0000000000000011", "work", "a", at.Add(500*time.Millisecond), 10*time.Millisecond),
		spanFor(t, "1", "13", "0000000000000011", "audit", "a", at.Add(-900*time.Millisecond), 5*time.Millisecond),
		spanFor(t, "1", "15", "0000000000000011", "skewed", "a", at.Add(-3500*time.Millisecond), 5*time.Millisecond), // its clock runs behind: before the longest span reaches
		untimed,
		spanFor(t, "2", "21", "", "work", "a", at.Add(2*time.Hour), 10*time.Millisecond),
	} {
		s.Add(r, time.Time{})
	}
	got := aggregate(t, s, query.Query{App: "*", Range: rng(at, at.Add(time.Minute)), Filters: named("work")})
	if want := []string{"11", "12", "13", "14", "15"}; !reflect.DeepEqual(spanIDs(got.Records), want) {
		t.Fatalf("spans %v, want %v", spanIDs(got.Records), want)
	}
}

// TestAggregateRecordsMode: a test-mode focus aggregates only test traces,
// app mode (no focus, or one without Tests) only app traces, under one app
// and under All.
func TestAggregateRecordsMode(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	base := focusBase()
	addAll(s, []record.Record{
		modeSpan(t, "shop", "a1", "1", "", base, false),
		modeSpan(t, "shop", "a1", "2", "1", base.Add(time.Millisecond), false),
		modeSpan(t, "shop", "b1", "3", "", base.Add(time.Minute), true),
		modeSpan(t, "shop", "b1", "4", "3", base.Add(time.Minute+time.Millisecond), true),
		modeSpan(t, "cart", "c1", "5", "", base.Add(2*time.Minute), true),
	})
	for _, c := range []struct {
		app    string
		f      *query.Focus
		traces []string
		spans  []string
	}{
		{"shop", nil, tids("a1"), []string{"1", "2"}},
		{"shop", &query.Focus{}, tids("a1"), []string{"1", "2"}},
		{"shop", &query.Focus{Tests: true}, tids("b1"), []string{"3", "4"}},
		{"*", &query.Focus{Tests: true}, tids("c1", "b1"), []string{"3", "4", "5"}},
		{"*", nil, tids("a1"), []string{"1", "2"}},
	} {
		got := aggregate(t, s, query.Query{App: c.app, Range: rng(time.Time{}, time.Time{}), Focus: c.f})
		if !reflect.DeepEqual(got.TraceIDs, c.traces) || !reflect.DeepEqual(spanIDs(got.Records), c.spans) {
			t.Errorf("app %q focus %+v: traces %v spans %v; want %v %v", c.app, c.f, got.TraceIDs, spanIDs(got.Records), c.traces, c.spans)
		}
	}
}

// TestAggregateRecordsWholeAcrossApps: a trace picked under one app comes
// with its spans of other apps.
func TestAggregateRecordsWholeAcrossApps(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	base := focusBase()
	child := modeSpan(t, "pricing", "d1", "2", "1", base.Add(time.Millisecond), false)
	addAll(s, []record.Record{
		modeSpan(t, "shop", "d1", "1", "", base, false),
		child,
		modeSpan(t, "pricing", "e1", "3", "", base.Add(time.Second), false), // pricing's own trace
	})
	got := aggregate(t, s, query.Query{App: "shop", Range: rng(time.Time{}, time.Time{})})
	if want := tids("d1"); !reflect.DeepEqual(got.TraceIDs, want) {
		t.Fatalf("traces %v, want %v", got.TraceIDs, want)
	}
	if want := []string{"1", "2"}; !reflect.DeepEqual(spanIDs(got.Records), want) {
		t.Fatalf("spans %v, want %v", spanIDs(got.Records), want)
	}
	for _, r := range got.Records {
		if _, sid := record.TraceRef(r.Fields); strings.HasSuffix(sid, "2") && r.AppKey != "pricing" {
			t.Errorf("child span app %q, want pricing", r.AppKey)
		}
	}
}

// TestAggregateRecordsPushTimeDown: the read of whole traces filters on
// _time, so a range skips archives outside it, and reads only its mode's
// files. (The trace-set statement is a TestPageQueriesPushTimeDown case.)
func TestAggregateRecordsPushTimeDown(t *testing.T) {
	e := duckstoretest.OpenPushdown(t, t.TempDir())
	defer e.Close()
	s := wrap(e, ModeHistorical)
	for _, tests := range []bool{false, true} {
		func() {
			defer s.read()()
			bound, args := s.outerBound(context.Background(), duckstoretest.PushdownFrom, duckstoretest.PushdownTo)
			if bound == "" {
				t.Fatal("no outer bound")
			}
			// trace_id IS NOT NULL stands for the read's trace_id IN (…): ids
			// outside a file's trace_id statistics would drop its scan.
			q := "SELECT _id FROM " + duckstore.RecordsView(tests) + " WHERE _source = 'otel' AND trace_id IS NOT NULL" + bound
			plantest.TimeFilters(t, e.DB(), q, args, "_time", duckstoretest.PushdownScans)
		}()
	}
}
