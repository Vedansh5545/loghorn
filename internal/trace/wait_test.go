package trace

import "testing"

func TestWaitsShapes(t *testing.T) {
	tr := Trace{Nodes: []Node{
		{ID: "p", Kind: KindSpan, StartMs: 0, DurationMs: 100},
		{ID: "a", Parent: "p", Kind: KindSpan, StartMs: 10, DurationMs: 20},
		{ID: "b", Parent: "p", Kind: KindSpan, StartMs: 10, DurationMs: 10},
		{ID: "log:1", Parent: "p", Kind: KindLog, StartMs: 12},
		{ID: "event:p:0", Parent: "p", Kind: KindEvent, StartMs: 13},
		{ID: "c", Parent: "p", Kind: KindSpan, StartMs: 50, DurationMs: 10},
		{ID: "d", Parent: "p", Kind: KindSpan, StartMs: 55, DurationMs: 15},
		{ID: "missing:x", Kind: KindMissing, StartMs: 200, DurationMs: 50},
		{ID: "k", Parent: "missing:x", Kind: KindSpan, StartMs: 210, DurationMs: 5},
	}}
	w := Waits(&tr)
	want := map[string]float64{"p": 0, "a": 10, "b": 0, "c": 20, "d": 0, "k": 10}
	if len(w) != len(want) {
		t.Fatalf("waits = %v, want %v", w, want)
	}
	for id, v := range want {
		if got, ok := w[id]; !ok || got != v {
			t.Errorf("wait[%s] = %v (present %v), want %v", id, got, ok, v)
		}
	}
	top := Trace{Nodes: []Node{{ID: "top", Kind: KindSpan, StartMs: 5, DurationMs: 1}}}
	if got := Waits(&top)["top"]; got != 5 {
		t.Errorf("top-level wait = %v, want 5", got)
	}
	if sum := w["a"] + w["b"] + w["c"] + w["d"]; sum != 30 {
		t.Errorf("sibling sum = %v, want 30", sum)
	}
}

func TestWaitsLogsOnly(t *testing.T) {
	tr := Trace{Nodes: []Node{{ID: "log:1", Kind: KindLog, StartMs: 1}, {ID: "event:x:0", Kind: KindEvent}}}
	if w := Waits(&tr); len(w) != 0 {
		t.Errorf("waits = %v, want none", w)
	}
}
