package ghtrace

import (
	"bytes"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// Every span line is one the store accepts as a span, in the repo's app.
func TestSpansAreAcceptedAsSpans(t *testing.T) {
	lines, _ := Spans(testJobs(), readLogs(map[int64][]byte{12: []byte(testLog)}), Options{})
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
}

// TestSpansHaveNoSeverity: a span says that it failed by its status alone.
func TestSpansHaveNoSeverity(t *testing.T) {
	lines, _ := Spans(testJobs(), readLogs(map[int64][]byte{12: []byte(testLog)}), Options{})
	failed := 0
	for _, l := range lines {
		r, _ := record.NormalizeSpan(l)
		if r.Fields["status"] == "error" {
			failed++
		}
		for _, k := range []string{"severity", "severity_text", "severity_number"} {
			if v, ok := r.Fields[k]; ok {
				t.Errorf("%s = %v in %s", k, v, l)
			}
		}
	}
	if failed == 0 {
		t.Error("no failed span to check")
	}
}

// TestLogLineLevels: a job log's line has a level in the store only from its
// marker, or the number alone when it is one of Go's failure lines.
func TestLogLineLevels(t *testing.T) {
	log := "2026-11-16T20:00:12Z plain\n2026-11-16T20:00:13Z --- FAIL: TestX (0.01s)\n2026-11-16T20:00:14Z ##[warning]slow\n"
	in := config.Default().Input
	want := []struct {
		text   string
		number int
	}{{"", 0}, {"", 17}, {"WARNING", 13}}
	lines := bytes.Split(bytes.TrimSpace(ghjob.LogEntries([]byte(log), ghjob.EntryOptions{Failed: true})), []byte("\n"))
	if len(lines) != len(want) {
		t.Fatalf("%d lines, want %d", len(lines), len(want))
	}
	for i, l := range lines {
		r, ok := record.Normalize(adapter.New(in).ParseLine(l), in)
		if text, n := record.Level(r.Fields); !ok || text != want[i].text || n != want[i].number || r.Fields["severity"] != nil {
			t.Errorf("%s: ok=%v fields %v, want the level %v", l, ok, r.Fields, want[i])
		}
	}
}
