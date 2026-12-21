package trace

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/store"
)

func aggFixture(t testing.TB) []record.Record {
	t.Helper()
	st := store.New(store.ModeHistorical)
	if err := store.Preload(st, []string{"../../testdata/web/aggregate.jsonl"}, config.Input{}); err != nil {
		t.Fatal(err)
	}
	recs := st.Records()
	return recs
}

// fixtureIDs are the fixture's five GET /orders traces (a1 to a5; a5's root
// is an orphan, a7 holds only a nested call).
func fixtureIDs(_ []record.Record, _ string) []string {
	var ids []string
	for i := 1; i <= 5; i++ {
		ids = append(ids, fmt.Sprintf("a%d000000000000000000000000000000", i))
	}
	return ids
}

func fixtureOp(t testing.TB) (Operation, bool) {
	recs := aggFixture(t)
	return Aggregate(recs, AggOptions{TraceIDs: fixtureIDs(recs, "GET /orders")})
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestAggregateFixture(t *testing.T) {
	op, ok := fixtureOp(t)
	if !ok {
		t.Fatal("Aggregate = false")
	}
	if op.Traces != 5 || op.Matched != 5 || op.Capped || op.Cap != AggCap || !near(op.OpTotalMs, 600) || op.Name != "selected traces" ||
		op.OutsideSpans != 0 || op.IncompleteTraces != 0 || op.TruncatedTraces != 0 || op.NodesTruncated {
		t.Errorf("header: %+v", op)
	}
	type row struct {
		id, parent, name                string
		depth, children, traces, calls  int
		perTrace, p50, p95, total, self float64
		totalPct, selfPct               float64
		errors, serial                  int
		serialPerTrace, serialPct       float64
		apps                            []string
	}
	api, pr := []string{"api-server"}, []string{"pricing"}
	want := []row{
		{"n0", "", "selected traces", 0, 2, 5, 5, 1, 100, 200, 600, 0, 100, 0, 0, 0, 0, 0, api},
		{"n1", "n0", "GET /orders", 1, 3, 5, 5, 1, 100, 200, 600, 300, 100, 50, 1, 0, 0, 0, api},
		{"n2", "n1", "auth check", 2, 0, 5, 5, 1, 10, 10, 50, 50, 50.0 / 6, 50.0 / 6, 0, 0, 0, 0, api},
		{"n3", "n1", "SELECT orders", 2, 0, 4, 14, 3.5, 10, 40, 230, 230, 230.0 / 6, 230.0 / 6, 0, 9, 2.25, 15, api},
		{"n4", "n1", "GET /price", 2, 1, 1, 1, 1, 100, 100, 100, 10, 100.0 / 6, 10.0 / 6, 0, 0, 0, 0, api},
		{"n5", "n4", "GET /price", 3, 1, 1, 1, 1, 90, 90, 90, 70, 15, 70.0 / 6, 0, 0, 0, 0, pr},
		{"n6", "n5", "SELECT prices", 4, 0, 1, 1, 1, 20, 20, 20, 20, 20.0 / 6, 20.0 / 6, 0, 0, 0, 0, pr},
		{"n7", "n0", "cache get", 1, 0, 1, 1, 1, 5, 5, 5, 5, 5.0 / 6, 5.0 / 6, 0, 0, 0, 0, api},
	}
	if len(op.Nodes) != len(want) {
		t.Fatalf("%d nodes; want %d: %+v", len(op.Nodes), len(want), op.Nodes)
	}
	for i, w := range want {
		n := op.Nodes[i]
		got := row{n.ID, n.Parent, n.Name, n.Depth, n.Children, n.Traces, n.Calls,
			n.CallsPerTrace, n.P50Ms, n.P95Ms, n.TotalMs, n.SelfMs, n.TotalPct, n.SelfPct,
			n.Errors, n.SerialCalls, n.SerialPerTrace, n.SerialPct, n.Apps}
		ints := got.id == w.id && got.parent == w.parent && got.name == w.name && got.depth == w.depth &&
			got.children == w.children && got.traces == w.traces && got.calls == w.calls &&
			got.errors == w.errors && got.serial == w.serial && reflect.DeepEqual(got.apps, w.apps)
		floats := near(got.perTrace, w.perTrace) && near(got.p50, w.p50) && near(got.p95, w.p95) &&
			near(got.total, w.total) && near(got.self, w.self) && near(got.totalPct, w.totalPct) &&
			near(got.selfPct, w.selfPct) && near(got.serialPerTrace, w.serialPerTrace) && near(got.serialPct, w.serialPct)
		if !ints || !floats {
			t.Errorf("node %d:\n got %+v\nwant %+v", i, got, w)
		}
	}
	if !near(op.Nodes[3].SerialMs, 90) {
		t.Errorf("n3 serialMs %v", op.Nodes[2].SerialMs)
	}
	for i, typ := range []string{"span", "http.server", "span", "db", "http.client", "http.server", "db", "span"} {
		if op.Nodes[i].Type != typ {
			t.Errorf("node %d type %q; want %q", i, op.Nodes[i].Type, typ)
		}
	}
	t4 := "a4000000000000000000000000000000"
	if s := op.Nodes[1].Slowest; s != (Slowest{t4, "a400000000000001", 200}) {
		t.Errorf("n1 slowest %+v", s)
	}
	if s := op.Nodes[3].Slowest; s != (Slowest{t4, "a400000000000003", 40}) {
		t.Errorf("n3 slowest %+v", s)
	}
}

func TestAggregateCap(t *testing.T) {
	recs := aggFixture(t)
	from := ts(0)
	op, ok := Aggregate(recs, AggOptions{TraceIDs: fixtureIDs(recs, "GET /orders")[:2], Capped: true, From: from})
	if !ok || op.Traces != 2 || op.Matched != 2 || !op.Capped || op.Cap != AggCap || !op.From.Equal(from) {
		t.Fatalf("ok=%v %+v", ok, op)
	}
	if n := op.Nodes[0]; n.Calls != 2 {
		t.Errorf("n0 calls %d; want 2", n.Calls)
	}
}

func TestAggregateJSONShape(t *testing.T) {
	op, _ := fixtureOp(t)
	b, err := json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for _, k := range []string{"name", "app", "traces", "matched", "capped", "cap", "opTotalMs", "outsideSpans", "incompleteTraces", "truncatedTraces", "nodesTruncated", "nodes"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing %q", k)
		}
	}
	for _, k := range []string{"from", "to"} {
		if _, ok := m[k]; ok {
			t.Errorf("zero %q not omitted", k)
		}
	}
}

func BenchmarkAggregate(b *testing.B) {
	base := time.Date(2026, 11, 17, 17, 0, 0, 0, time.UTC)
	var recs []record.Record
	seq := 0
	add := func(r record.Record) {
		seq++
		r.Seq = seq
		recs = append(recs, r)
	}
	for k := 0; k < 1000; k++ {
		tid := fmt.Sprintf("%032x", k+1)
		start := base.Add(time.Duration(k) * time.Second)
		for j := 0; j < 50; j++ {
			f := map[string]any{"trace_id": tid, "span_id": fmt.Sprintf("%08x%08x", k+1, j+1), "name": "GET /orders",
				"duration_ms": json.Number("100"), "service.name": "api-server"}
			if j > 0 {
				f["name"] = "SELECT orders " + strconv.Itoa(j%7)
				f["parent_span_id"] = fmt.Sprintf("%08x%08x", k+1, 1+(j-1)/7)
				f["duration_ms"] = json.Number("5")
			}
			add(record.Record{Time: start.Add(time.Duration(j) * time.Millisecond), Source: record.SourceOtel, Fields: f})
		}
		for j := 0; j < 200; j++ {
			add(record.Record{Time: start, Source: record.SourceLog, Fields: map[string]any{"message": "hello"}})
		}
	}
	var ids []string
	for k := 0; k < 1000; k++ {
		ids = append(ids, fmt.Sprintf("%032x", k+1))
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if op, ok := Aggregate(recs, AggOptions{TraceIDs: ids}); !ok || op.Traces != 1000 {
			b.Fatalf("ok=%v traces=%d", ok, op.Traces)
		}
	}
}

// pspan is span in trace tid.
func pspan(tid string, seq int, id, parent, name string, startMs, endMs int) record.Record {
	r := span(seq, id, parent, name, startMs, endMs)
	r.Fields["trace_id"] = tid
	return r
}

const (
	pt1 = "b1000000000000000000000000000000"
	pt2 = "b2000000000000000000000000000000"
	pt3 = "b3000000000000000000000000000000"
)

func names(op Operation) []string {
	var out []string
	for _, n := range op.Nodes {
		out = append(out, fmt.Sprintf("%d:%s", n.Depth, n.Name))
	}
	return out
}

func TestAggregateSameName(t *testing.T) {
	recs := []record.Record{
		pspan(pt1, 1, "r1", "", "GET /x", 0, 40),
		pspan(pt1, 2, "c1", "r1", "db", 5, 15),
		pspan(pt2, 3, "r2", "", "GET /x", 100, 160),
	}
	op, ok := Aggregate(recs, AggOptions{TraceIDs: []string{pt1, strings.ToUpper(pt2)}})
	if !ok || op.Traces != 2 || op.Name != "GET /x" || len(op.Missing) != 0 ||
		!reflect.DeepEqual(op.TraceIDs, []string{pt1, pt2}) {
		t.Fatalf("ok=%v %+v", ok, op)
	}
	if got := names(op); !reflect.DeepEqual(got, []string{"0:GET /x", "1:db"}) {
		t.Errorf("nodes %v", got)
	}
	if n := op.Nodes[0]; n.Traces != 2 || n.Calls != 2 || !near(n.TotalMs, 100) || !near(op.OpTotalMs, 100) || n.Parent != "" {
		t.Errorf("root %+v opTotal %v", n, op.OpTotalMs)
	}
}

func TestAggregateEveryRoot(t *testing.T) {
	recs := []record.Record{
		pspan(pt1, 1, "a1", "", "a", 0, 30),
		pspan(pt1, 2, "k1", "a1", "kid", 5, 10),
		pspan(pt1, 3, "b1", "", "b", 50, 100),
		pspan(pt2, 4, "a2", "", "a", 0, 20),
	}
	op, ok := Aggregate(recs, AggOptions{TraceIDs: []string{pt1, pt2}})
	if !ok || op.Traces != 2 || op.Name != "selected traces" {
		t.Fatalf("ok=%v %+v", ok, op)
	}
	if got := names(op); !reflect.DeepEqual(got, []string{"0:selected traces", "1:a", "2:kid", "1:b"}) {
		t.Fatalf("nodes %v", got)
	}
	s, a, b := op.Nodes[0], op.Nodes[1], op.Nodes[3]
	// Extents: pt1 0–100, pt2 0–20.
	if s.Parent != "" || s.Type != "span" || s.Traces != 2 || s.Calls != 2 || s.Children != 2 ||
		!near(s.TotalMs, 120) || !near(s.P50Ms, 20) || !near(s.P95Ms, 100) || !near(s.TotalPct, 100) || s.SelfPct != 0 ||
		s.Slowest.TraceID != pt1 || s.Slowest.SpanID != "a1" {
		t.Errorf("synthetic %+v", s)
	}
	if !near(op.OpTotalMs, 120) {
		t.Errorf("opTotalMs %v", op.OpTotalMs)
	}
	if a.Parent != "n0" || a.Traces != 2 || b.Parent != "n0" || b.Traces != 1 || op.Nodes[2].Parent != a.ID {
		t.Errorf("a %+v b %+v", a, b)
	}
	if !near(b.TotalPct, 50.0/120*100) {
		t.Errorf("b pct %v", b.TotalPct)
	}
}

func TestAggregateSecondRootSameName(t *testing.T) {
	recs := []record.Record{
		pspan(pt1, 1, "a1", "", "a", 0, 10),
		pspan(pt1, 2, "a2", "", "a", 20, 50),
	}
	op, ok := Aggregate(recs, AggOptions{TraceIDs: []string{pt1}})
	if !ok || len(op.Nodes) != 1 || op.Nodes[0].Traces != 1 || op.Nodes[0].Calls != 2 || !near(op.OpTotalMs, 40) || op.OutsideSpans != 0 {
		t.Fatalf("ok=%v %+v", ok, op)
	}
}

func TestAggregateOrphanRoot(t *testing.T) {
	recs := []record.Record{
		pspan(pt1, 1, "o1", "gone", "first", 0, 30),
		pspan(pt1, 2, "o2", "gone", "second", 40, 60),
		pspan(pt1, 3, "k1", "o1", "kid", 5, 10),
	}
	op, ok := Aggregate(recs, AggOptions{TraceIDs: []string{pt1}})
	if !ok || op.Name != "first" {
		t.Fatalf("ok=%v %+v", ok, op)
	}
	if got := names(op); !reflect.DeepEqual(got, []string{"0:first", "1:kid"}) || op.OutsideSpans != 1 {
		t.Errorf("nodes %v outside %d", got, op.OutsideSpans)
	}
}

func TestAggregateUnknown(t *testing.T) {
	recs := []record.Record{pspan(pt1, 1, "a1", "", "a", 0, 30)}
	op, ok := Aggregate(recs, AggOptions{TraceIDs: []string{pt1, pt3, " ", pt1}})
	if !ok || !reflect.DeepEqual(op.Missing, []string{pt3}) || !reflect.DeepEqual(op.TraceIDs, []string{pt1}) {
		t.Fatalf("ok=%v %+v", ok, op)
	}
	if _, ok := Aggregate(recs, AggOptions{TraceIDs: []string{pt2, pt3}}); ok {
		t.Error("all unknown merged")
	}
}

func TestAggregateZeroDuration(t *testing.T) {
	recs := []record.Record{
		pspan(pt1, 1, "a1", "", "a", 0, 0),
		pspan(pt1, 2, "b1", "", "b", 0, 0),
	}
	op, ok := Aggregate(recs, AggOptions{TraceIDs: []string{pt1}})
	if !ok || op.OpTotalMs != 0 || op.Nodes[0].TotalPct != 0 {
		t.Fatalf("ok=%v %+v", ok, op)
	}
	if _, err := json.Marshal(op); err != nil {
		t.Error(err)
	}
}
