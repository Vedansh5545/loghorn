package export

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/trace"
)

func exportFixture() []trace.Trace {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	a := trace.Trace{
		TraceID: "bbbb", Start: t0.Add(time.Second), DurationMs: 10, SpanCount: 1, Apps: []string{"shop-api"},
		Nodes:      []trace.Node{{ID: "s9", Kind: trace.KindSpan, Name: "GET /x", App: "shop-api", DurationMs: 10, SelfMs: 10}},
		SerialRuns: []trace.SerialRun{}, SelfTime: []trace.NameTime{},
	}
	b := trace.Trace{
		TraceID: "aaaa", Start: t0, DurationMs: 100.5, SpanCount: 3, LogCount: 1, Apps: []string{"shop-api", "db"}, Truncated: true,
		Nodes: []trace.Node{
			{ID: "s1", Kind: trace.KindSpan, Name: "GET /cart", App: "shop-api", DurationMs: 100.5, SelfMs: 20, Critical: true, Children: 3},
			{ID: "s2", Parent: "s1", Depth: 1, Kind: trace.KindSpan, Name: "query", App: "db", StartMs: 10, DurationMs: 10, SelfMs: 10},
			{ID: "log:1", Parent: "s1", Depth: 1, Kind: trace.KindLog, App: "shop-api", StartMs: 15, SeverityText: "warn", SeverityNumber: 14, Message: "slow|pipe"},
			{ID: "missing:s7", Parent: "s1", Depth: 1, Kind: trace.KindMissing, Name: "s7", StartMs: 30, DurationMs: 5},
			{ID: "s3", Parent: "missing:s7", Depth: 2, Kind: trace.KindSpan, Name: "child", StartMs: 31, DurationMs: 2, SelfMs: 2, Error: true},
		},
		SerialRuns: []trace.SerialRun{{Parent: "s1", First: "s2", Spans: []string{"s2"}, Count: 3, WallMs: 12}},
		SelfTime:   []trace.NameTime{{Name: "GET /cart", Count: 1, TotalMs: 100.5, SelfMs: 20}},
	}
	return []trace.Trace{a, b}
}

func TestWriteTracesFlat(t *testing.T) {
	ts := exportFixture()
	var buf bytes.Buffer
	if err := WriteTraces(&buf, TSV, ts); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if lines[0] != strings.Join(TraceColumns, "\t") {
		t.Fatalf("header = %q", lines[0])
	}
	if len(lines) != 1+5+1 {
		t.Fatalf("%d lines, want 7:\n%s", len(lines), buf.String())
	}
	col := func(line, name string) string {
		cells := strings.Split(line, "\t")
		for i, c := range TraceColumns {
			if c == name {
				return cells[i]
			}
		}
		t.Fatalf("no column %s", name)
		return ""
	}
	// trace aaaa sorts first (earlier start); rows follow Nodes order.
	if got := col(lines[1], "trace_id"); got != "aaaa" {
		t.Errorf("first trace_id = %q", got)
	}
	if got := col(lines[6], "trace_id"); got != "bbbb" {
		t.Errorf("last trace_id = %q", got)
	}
	if got := col(lines[1], "start"); got != "2026-01-02T03:04:05Z" {
		t.Errorf("start = %q", got)
	}
	if got := col(lines[3], "end"); got != "" {
		t.Errorf("log end = %q, want empty", got)
	}
	if got := col(lines[3], "wait_ms"); got != "" {
		t.Errorf("log wait = %q", got)
	}
	if got := col(lines[3], "span_id"); got != "" {
		t.Errorf("log span_id = %q", got)
	}
	for i, want := range map[int][3]string{2: {"", "", ""}, 3: {"warn", "14", "slow|pipe"}} {
		if got := [3]string{col(lines[i], "severity_text"), col(lines[i], "severity_number"), col(lines[i], "message")}; got != want {
			t.Errorf("line %d level and message = %q, want %q", i, got, want)
		}
	}
	if strings.Contains(lines[0]+"\t", "\tseverity\t") {
		t.Errorf("a severity column: %q", lines[0])
	}
	if got := col(lines[2], "serial"); got != "1" {
		t.Errorf("serial = %q, want 1", got)
	}
	if got := col(lines[1], "serial"); got != "" {
		t.Errorf("serial of s1 = %q", got)
	}
	if got := col(lines[4], "span_id"); got != "s7" {
		t.Errorf("missing span_id = %q", got)
	}
	if got := col(lines[5], "parent_id"); got != "s7" {
		t.Errorf("child parent_id = %q", got)
	}
	if got := col(lines[2], "wait_ms"); got != "10" {
		t.Errorf("wait = %q, want 10", got)
	}
	for _, f := range []Format{CSV, JSONL} {
		buf.Reset()
		if err := WriteTraces(&buf, f, ts); err != nil {
			t.Fatal(err)
		}
		n := strings.Count(buf.String(), "\n")
		if (f == CSV && n != 7) || (f == JSONL && n != 6) {
			t.Errorf("%s: %d lines", f, n)
		}
	}
}

func TestWriteTracesMD(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteTraces(&buf, MD, exportFixture()); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"## Trace aaaa\n", "## Trace bbbb\n", "- truncated: true", "- apps: shop-api, db",
		"\u00a0\u00a0\u00a0\u00a0child", "### Serial runs", "### Self time by name", "slow\\|pipe"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, "### Serial runs") != 1 || strings.Count(out, "### Self time by name") != 1 {
		t.Errorf("empty sections must be left out:\n%s", out)
	}
	ts := exportFixture()
	ts[0].Apps = []string{"shop\n## forged"}
	buf.Reset()
	if err := WriteTraces(&buf, MD, ts); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "- apps: shop<br>## forged\n") {
		t.Errorf("apps not escaped:\n%s", buf.String())
	}
}

func TestWriteTracesJSON(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteTraces(&buf, JSON, exportFixture()); err != nil {
		t.Fatal(err)
	}
	var got []map[string]json.RawMessage
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%d elements", len(got))
	}
	for _, k := range []string{"trace_id", "start", "duration_ms", "span_count", "log_count", "event_count", "apps", "truncated", "nodes", "serial_runs", "self_time"} {
		if _, ok := got[0][k]; !ok {
			t.Errorf("missing key %s", k)
		}
	}
	var nodes []map[string]any
	if err := json.Unmarshal(got[0]["nodes"], &nodes); err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 5 || len(nodes[0]) != len(TraceColumns)-1 {
		t.Fatalf("nodes = %d, keys = %d", len(nodes), len(nodes[0]))
	}
	if _, ok := nodes[0]["trace_id"]; ok {
		t.Error("a node must not repeat trace_id")
	}
}

func TestWriteTracesUnsupported(t *testing.T) {
	for _, f := range []Format{YAML, TOON, SQL} {
		if err := WriteTraces(&bytes.Buffer{}, f, exportFixture()); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: err = %v", f, err)
		}
	}
}

func TestTraceNotes(t *testing.T) {
	notes := TraceNotes(exportFixture())
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "trace aaaa has more than 10000 records;") {
		t.Errorf("notes = %q", notes)
	}
}
