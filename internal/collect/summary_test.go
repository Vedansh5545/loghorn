package collect

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// writeSummary writes s to a fresh directory and returns it as JSON, failing
// if anything but the summary is left there.
func writeSummary(t *testing.T, s summary) map[string]any {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "run.collect.json")
	// Written twice, as at the start and at the end of a run.
	for range 2 {
		if err := s.write(path); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "run.collect.json" {
		t.Fatalf("directory holds %v, want only the summary", entries)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func startedSummary() summary {
	return summary{
		Version: 1,
		RunID:   "20261221T194500Z-4821a9f3",
		Started: time.Date(2026, 12, 21, 19, 45, 0, 0, time.UTC),
		Resource: map[string]string{
			"vcs.repository.url.full": "https://github.com/o/r",
		},
	}
}

func startedJSON() map[string]any {
	return map[string]any{
		"version": 1.0, "run_id": "20261221T194500Z-4821a9f3",
		"started":     "2026-12-21T19:45:00Z",
		"log_records": 0.0, "spans": 0.0, "metrics": 0.0,
		"refused_requests": 0.0, "cut_off_requests": 0.0, "spans_missing_parent": 0.0, "failed_writes": 0.0,
		"resource": map[string]any{"vcs.repository.url.full": "https://github.com/o/r"},
	}
}

func TestSummaryWithoutEnd(t *testing.T) {
	if got, want := writeSummary(t, startedSummary()), startedJSON(); !reflect.DeepEqual(got, want) {
		t.Errorf("summary = %v, want %v", got, want)
	}
}

func TestSummaryEnded(t *testing.T) {
	s := startedSummary()
	status := 0
	s.Ended, s.ExitStatus = s.Started.Add(430*time.Second), &status
	s.LogRecords, s.Spans, s.Metrics = 1204, 8310, 96
	s.RefusedRequests, s.CutOffRequests, s.SpansMissingParent, s.FailedWrites = 2, 4, 5, 3
	want := startedJSON()
	want["ended"], want["exit_status"] = "2026-12-21T19:52:10Z", 0.0
	want["log_records"], want["spans"], want["metrics"] = 1204.0, 8310.0, 96.0
	want["refused_requests"], want["cut_off_requests"], want["failed_writes"] = 2.0, 4.0, 3.0
	want["spans_missing_parent"] = 5.0
	if got := writeSummary(t, s); !reflect.DeepEqual(got, want) {
		t.Errorf("summary = %v, want %v", got, want)
	}
}

func TestSummaryNoResource(t *testing.T) {
	got := writeSummary(t, summary{Version: 1})
	if res, ok := got["resource"].(map[string]any); !ok || len(res) != 0 {
		t.Errorf("resource = %#v, want {}", got["resource"])
	}
}

func TestSummaryWriteFails(t *testing.T) {
	dir := t.TempDir()
	// A directory in the way makes the rename fail after the temporary file.
	path := filepath.Join(dir, "run.collect.json")
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := startedSummary().write(path); err == nil {
		t.Fatal("write over a directory returned nil")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("directory holds %v, want no temporary file", entries)
	}
}
