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

func opFixture() trace.Operation {
	return trace.Operation{
		Name: "GET /cart", From: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
		Traces: 3, Matched: 5, Capped: true, Cap: 3, IncompleteTraces: 1, TruncatedTraces: 2, OutsideSpans: 4, NodesTruncated: true,
		TraceIDs: []string{"aaaa", "bbbb"}, Missing: []string{"cccc"},
		Nodes: []trace.OpNode{
			{ID: "n0", Name: "GET /cart", Type: "http", Apps: []string{"shop-api", "db"}, Traces: 3, Calls: 3, CallsPerTrace: 1, P50Ms: 10, P95Ms: 20, TotalMs: 33, TotalPct: 100, SelfMs: 3, SelfPct: 9, Slowest: trace.Slowest{TraceID: "aaaa", SpanID: "s1", DurationMs: 20}},
			{ID: "n1", Parent: "n0", Depth: 1, Name: "query", Type: "db", Apps: []string{"db"}, Traces: 3, Calls: 6, CallsPerTrace: 2, P50Ms: 4, P95Ms: 5, TotalMs: 30, TotalPct: 91, SelfMs: 30, SelfPct: 91, Errors: 1, SerialCalls: 3, SerialPct: 50},
		},
	}
}

func TestWriteOperationFlat(t *testing.T) {
	op := opFixture()
	var buf bytes.Buffer
	if err := WriteOperation(&buf, TSV, op); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 3 || lines[0] != strings.Join(OperationColumns, "\t") {
		t.Fatalf("output:\n%s", buf.String())
	}
	cells := strings.Split(lines[1], "\t")
	if cells[1] != "GET /cart" || cells[3] != "shop-api,db" || cells[7] != "10" || cells[8] != "20" || cells[16] != "aaaa" {
		t.Errorf("row 1 = %q", cells)
	}
	if !strings.HasPrefix(lines[2], "1\tquery\t") {
		t.Errorf("row 2 = %q", lines[2])
	}
	for _, f := range []Format{CSV, JSONL} {
		buf.Reset()
		if err := WriteOperation(&buf, f, op); err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(buf.String(), "\n"); (f == CSV && n != 3) || (f == JSONL && n != 2) {
			t.Errorf("%s: %d lines", f, n)
		}
	}
}

func TestWriteOperationOneTrace(t *testing.T) {
	op := opFixture()
	op.Traces = 1
	op.Nodes = op.Nodes[:1]
	op.Nodes[0].Calls = 3
	op.Nodes[0].TotalMs = 30
	var buf bytes.Buffer
	if err := WriteOperation(&buf, TSV, op); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(buf.String(), "\n")
	if strings.Contains(lines[0], "p50_ms") || strings.Contains(lines[0], "p95_ms") || !strings.Contains(lines[0], "\tduration_ms\t") {
		t.Errorf("header = %q", lines[0])
	}
	if cells := strings.Split(lines[1], "\t"); cells[7] != "10" || len(cells) != len(OperationColumns)-1 {
		t.Errorf("row = %q", cells)
	}
}

func TestWriteOperationMD(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteOperation(&buf, MD, opFixture()); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"## Aggregate GET /cart\n", "- range: 2026-01-02T00:00:00Z to open", "- traces: 3 of 5",
		"- capped: true", "- trace IDs: aaaa, bbbb", "\u00a0\u00a0query"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	op := opFixture()
	op.Name = ""
	buf.Reset()
	WriteOperation(&buf, MD, op)
	if !strings.HasPrefix(buf.String(), "## Aggregate selected traces\n") {
		t.Errorf("title: %q", buf.String()[:40])
	}
	op.Name = "a|b\r\n## forged"
	buf.Reset()
	WriteOperation(&buf, MD, op)
	for _, want := range []string{"## Aggregate a\\|b<br>## forged\n", "- name: a\\|b<br>## forged\n"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("missing %q in:\n%s", want, buf.String())
		}
	}
}

func TestWriteOperationJSON(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteOperation(&buf, JSON, opFixture()); err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"name", "from", "to", "traces", "matched", "capped", "cap", "incomplete_traces", "truncated_traces", "outside_spans", "nodes_truncated", "trace_ids", "missing", "nodes"} {
		if _, ok := got[k]; !ok {
			t.Errorf("missing key %s", k)
		}
	}
	if string(got["to"]) != "null" {
		t.Errorf("to = %s", got["to"])
	}
	var nodes []map[string]any
	json.Unmarshal(got["nodes"], &nodes)
	if len(nodes) != 2 || nodes[1]["name"] != "query" {
		t.Errorf("nodes = %v", nodes)
	}
}

func TestWriteOperationUnsupported(t *testing.T) {
	for _, f := range []Format{YAML, TOON, SQL} {
		if err := WriteOperation(&bytes.Buffer{}, f, opFixture()); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: err = %v", f, err)
		}
	}
}

func TestOperationNotes(t *testing.T) {
	want := []string{
		"merged the newest 3 traces; more matched (at most 3)",
		"1 traces incomplete",
		"2 traces truncated at 10000 records",
		"4 spans outside the operation's root left out",
		"the merged tree was cut at 2 nodes",
		"no root found in cccc",
	}
	got := OperationNotes(opFixture())
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("notes = %q", got)
	}
	if n := OperationNotes(trace.Operation{}); len(n) != 0 {
		t.Errorf("clean operation notes = %q", n)
	}
}
