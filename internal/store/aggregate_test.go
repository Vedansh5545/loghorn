package store

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore/duckstoretest"
	"github.com/jimbeveridge/loghorn/internal/duckstore/plantest"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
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

// TestAggregateRecordsScoped: only candidate roots in the service and range
// pick traces, and a picked trace comes whole (its spans in other services
// and at other times), with a parent span from another trace. Each child
// starts within its parent's span, as real traces do: the aggregate reads
// spans from the range widened by the longest span.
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
		span(t, "6", "62", "", "other", "gw", t0.Add(-time.Hour)),     // trace 6's other span: not needed
		span(t, "7", "71", "", "GET /b", "a", t0.Add(10*time.Minute)), // other name
	} {
		s.Add(r, time.Time{})
	}

	got, err := s.AggregateRecords("GET /a", "a", from, to, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"11", "12", "41", "51", "61"}; !reflect.DeepEqual(spanIDs(got), want) {
		t.Fatalf("scoped: spans %v, want %v", spanIDs(got), want)
	}
	op, ok := trace.Aggregate(got, trace.AggOptions{Name: "GET /a", App: "a", From: from, To: to})
	if !ok || op.Matched != 2 { // 1 and 4; 5 is nested under 61
		t.Fatalf("scoped aggregate: ok=%v matched=%d", ok, op.Matched)
	}

	for _, svc := range []string{"", "*"} {
		got, err = s.AggregateRecords("GET /a", svc, time.Time{}, time.Time{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"11", "12", "21", "31", "41", "51", "61"}; !reflect.DeepEqual(spanIDs(got), want) {
			t.Fatalf("unscoped %q: spans %v, want %v", svc, spanIDs(got), want)
		}
	}

	if got, err = s.AggregateRecords("GET /a", "a", time.Time{}, t0.Add(-time.Second), nil); err != nil || !reflect.DeepEqual(spanIDs(got), []string{"31"}) {
		t.Fatalf("to only: spans %v, err %v", spanIDs(got), err)
	}
}

// TestAggregateRecordsKeepsSpansBeforeRange: a trace whose root starts
// before the range still comes whole when a candidate is in the range (its
// untimed spans too, and a span whose clock runs a little behind), and a
// trace with no candidate in it stays out.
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
	got, err := s.AggregateRecords("work", "*", at, at.Add(time.Minute), nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"11", "12", "13", "14", "15"}; !reflect.DeepEqual(spanIDs(got), want) {
		t.Fatalf("spans %v, want %v", spanIDs(got), want)
	}
}

// TestAggregateRecordsPushTimeDown: the aggregate's outer scan and both
// candidate subqueries filter on _time, so a range skips archives outside
// it. The outer scan reads both modes' files, each subquery its mode's.
func TestAggregateRecordsPushTimeDown(t *testing.T) {
	e := duckstoretest.OpenPushdown(t, t.TempDir())
	defer e.Close()
	s := wrap(e, ModeHistorical)
	for _, f := range []*query.Focus{nil, {App: "shop", Constraints: map[query.Facet]*string{query.FacetBranch: sp("main")}}, {App: "shop", Tests: true}} {
		func() {
			defer s.read()()
			where, args, err := s.aggregateWhere(context.Background(), "GET /x", "shop", duckstoretest.PushdownFrom, duckstoretest.PushdownTo, f)
			if err != nil {
				t.Fatal(err)
			}
			plantest.TimeFilters(t, e.DB(), "SELECT _id FROM all_records WHERE "+where, args, "_time", plantest.Scans{Tables: 4, Parquet: 8})
		}()
	}
}
