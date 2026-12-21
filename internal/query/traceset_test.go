package query

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// TestTraceSet: the traces of the spans a query matches, newest first by
// their latest matching span, capped at the limit; a span with no trace id
// is in no trace.
func TestTraceSet(t *testing.T) {
	at := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	span := func(tid, sid int, start time.Time, ms int) record.Record {
		line := fmt.Sprintf(`{"trace_id":"%032x","span_id":"%016x","name":"op","kind":"server","start":%q,"duration_ms":%d}`,
			tid, sid, start.Format(time.RFC3339Nano), ms)
		r, ok := record.NormalizeSpan([]byte(line))
		if !ok {
			t.Fatalf("bad span %s", line)
		}
		return r
	}
	untraced := record.Record{Source: record.SourceOtel, Time: at.Add(-10 * time.Second), Raw: []byte(`{"name":"loose"}`),
		Fields: map[string]any{"name": "loose", "duration_ms": json.Number("900")}}
	recs := []record.Record{
		span(1, 11, at.Add(-3*time.Minute), 200), // matches
		span(1, 12, at.Add(-time.Minute), 10),    // trace 1's latest span, but not a match
		span(2, 21, at.Add(-2*time.Minute), 300), // matches
		span(3, 31, at.Add(-30*time.Second), 50), // trace 3: never matches the filter
		untraced,
	}
	for i := range recs {
		recs[i].Seq = i + 1
	}
	b := newBackend(t, recs)
	s := b.schema(t, "*", record.SourceOtel)
	id := func(n int) string { return fmt.Sprintf("%032x", n) }
	slow := []Filter{{Field: "duration_ms", Op: ">", Values: []string{"100"}}}
	// The untraced span matches too, so the set leaves it out by its
	// missing trace id alone.
	if res, err := RunSQL(context.Background(), b, s, Query{Source: record.SourceOtel, App: "*", Range: allTime, Filters: slow}, at); err != nil || res.Matched != 3 {
		t.Fatalf("slow spans matched %d, %v; want 3", res.Matched, err)
	}
	for _, c := range []struct {
		name    string
		q       Query
		limit   int
		want    []string
		capped  bool
		fromSet bool
	}{
		{"filter", Query{Range: allTime, Filters: slow}, 10, []string{id(2), id(1)}, false, false},
		{"capped", Query{Range: allTime, Filters: slow}, 1, []string{id(2)}, true, false},
		{"exact limit", Query{Range: allTime, Filters: slow}, 2, []string{id(2), id(1)}, false, false},
		{"no filters", Query{Range: allTime}, 10, []string{id(3), id(1), id(2)}, false, false},
		{"range", Query{Range: Range{From: at.Add(-90 * time.Second).Format(time.RFC3339)}}, 10, []string{id(3), id(1)}, false, true},
		// The ignored fields don't narrow or refuse the set.
		{"view fields ignored", Query{Range: allTime, Filters: slow, View: "table", GroupBy: []string{"name"}, Sort: Sort{Field: "duration_ms"}, Limit: 1, Offset: 5}, 10, []string{id(2), id(1)}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.q.Source, c.q.App = record.SourceOtel, "*"
			got, err := TraceSet(context.Background(), b, s, c.q, at, c.limit)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.IDs, c.want) || got.Capped != c.capped {
				t.Errorf("IDs %v capped %v; want %v capped %v", got.IDs, got.Capped, c.want, c.capped)
			}
			if !got.To.IsZero() || got.From.IsZero() != !c.fromSet {
				t.Errorf("range %v..%v", got.From, got.To)
			}
		})
	}
	if _, err := TraceSet(context.Background(), b, s, Query{Source: record.SourceOtel, Range: allTime}, at, 0); err == nil {
		t.Error("limit 0: no error")
	}
}
