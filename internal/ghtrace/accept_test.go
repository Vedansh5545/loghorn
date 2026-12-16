package ghtrace

import (
	"testing"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// Every span line is one the store accepts as a span, in the repo's app.
func TestSpansAreAcceptedAsSpans(t *testing.T) {
	lines, _, _ := Spans(testJobs(), readLogs(map[int64][]byte{12: []byte(testLog)}), Options{})
	for _, l := range lines {
		r, ok := record.NormalizeSpan(l)
		if !ok {
			t.Fatalf("not a span: %s", l)
		}
		if r.Source != record.SourceOtel || r.AppKey != "o/r" || r.Time.IsZero() {
			t.Fatalf("record = %+v", r)
		}
		if tid, sid := record.TraceRef(r.Fields); tid == "" || sid == "" {
			t.Fatalf("no trace ref in %v", r.Fields)
		}
	}
	r, _ := record.NormalizeSpan(lines[0])
	t.Logf("root: app=%s severity=%v fields=%d", r.AppKey, r.Fields["severity"], len(r.Fields))
}
