package ghtrace

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/ghjob"
)

func testJobs() []ghjob.Job {
	return []ghjob.Job{
		{
			ID: 11, Name: "build", Workflow: "ci", RunID: 900, RunAttempt: 2, Branch: "main",
			Conclusion: "success", HTMLURL: "https://github.com/o/r/actions/runs/900/job/11",
			StartedAt: "2026-11-16T20:00:00Z", CompletedAt: "2026-11-16T20:01:00Z",
			Steps: []ghjob.Step{
				{Number: 1, Name: "Set up job", Conclusion: "success", StartedAt: "2026-11-16T20:00:00Z", CompletedAt: "2026-11-16T20:00:05Z"},
				{Number: 2, Name: "go build", Conclusion: "success", StartedAt: "2026-11-16T20:00:05Z", CompletedAt: "2026-11-16T20:01:00Z"},
			},
		},
		{
			ID: 12, Name: "test", Workflow: "ci", RunID: 900, RunAttempt: 2, Branch: "main",
			Conclusion: "failure", HTMLURL: "https://github.com/o/r/actions/runs/900/job/12",
			StartedAt: "2026-11-16T20:00:10Z", CompletedAt: "2026-11-16T20:03:00Z",
			Steps: []ghjob.Step{
				{Number: 1, Name: "Set up job", Conclusion: "success", StartedAt: "2026-11-16T20:00:10Z", CompletedAt: "2026-11-16T20:00:15Z"},
				{Number: 2, Name: "go test", Conclusion: "failure", StartedAt: "2026-11-16T20:00:15Z", CompletedAt: "2026-11-16T20:02:59Z"},
				{Number: 3, Name: "Upload", Conclusion: "skipped"},
			},
		},
		{ID: 13, Name: "deploy", Workflow: "ci", RunID: 900, RunAttempt: 2, Conclusion: "skipped"},
	}
}

const testLog = "2026-11-16T20:00:12.5000000Z setting up\r\n" +
	"2026-11-16T20:01:00.1000000Z --- FAIL: TestX (0.01s)\n" +
	"2026-11-16T20:02:59.9000000Z ##[error]Process completed with exit code 1.\n" +
	"2026-11-16T20:02:00.0000000Z ##[warning]slow \x1b[31mtest\n" +
	"2026-11-16T20:03:00.0000000Z ##[error]post-job cleanup failed\n" +
	"no timestamp ##[error]ignored\n"

func decode(t *testing.T, lines [][]byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range lines {
		var m map[string]any
		if err := json.Unmarshal(l, &m); err != nil {
			t.Fatalf("bad span line %s: %v", l, err)
		}
		out = append(out, m)
	}
	return out
}

func byName(t *testing.T, spans []map[string]any, name, job string) map[string]any {
	t.Helper()
	for _, s := range spans {
		attrs, _ := s["attributes"].(map[string]any)
		if s["name"] == name && (job == "" || attrs["gh.job"] == job) {
			return s
		}
	}
	t.Fatalf("no span %q (job %q)", name, job)
	return nil
}

func TestSpansBuildsARunJobStepTree(t *testing.T) {
	lines, st, failures := Spans(testJobs(), map[int64][]byte{12: []byte(testLog)}, Options{})
	spans := decode(t, lines)
	// root + 2 started jobs + 2 + 2 timed steps; the skipped job and step have no span
	if len(spans) != 7 || st.Spans != 7 || st.Jobs != 2 || st.Steps != 4 {
		t.Fatalf("spans = %d, stats = %+v", len(spans), st)
	}
	root := spans[0]
	if root["name"] != "ci" || root["parent_span_id"] != nil || root["status"] != "error" {
		t.Fatalf("root = %v", root)
	}
	if root["start"] != "2026-11-16T20:00:00Z" || root["end"] != "2026-11-16T20:03:00Z" || root["duration_ms"] != 180000.0 {
		t.Fatalf("root times = %v %v %v", root["start"], root["end"], root["duration_ms"])
	}
	test := byName(t, spans, "test", "")
	if test["parent_span_id"] != root["span_id"] || test["service.name"] != "o/r" {
		t.Fatalf("job span = %v", test)
	}
	goTest := byName(t, spans, "go test", "test")
	if goTest["parent_span_id"] != test["span_id"] || goTest["status"] != "error" || goTest["status_message"] != "failure" {
		t.Fatalf("step span = %v", goTest)
	}
	attrs := goTest["attributes"].(map[string]any)
	if attrs["url.full"] != "https://github.com/o/r/actions/runs/900/job/12#step:2:1" || attrs["cicd.pipeline.task.run.result"] != "failure" {
		t.Fatalf("step attributes = %v", attrs)
	}
	for _, s := range spans {
		if s["trace_id"] != root["trace_id"] {
			t.Fatalf("span %v is in another trace", s["name"])
		}
	}
	if len(failures) != 1 || failures[0].Step != "go test" || failures[0].Messages[0] != "Process completed with exit code 1." {
		t.Fatalf("failures = %+v", failures)
	}
}

// Annotations land on the step whose second they fall in; one after every
// step lands on the job; lines that aren't annotations are only counted.
func TestAnnotationsBecomeEventsOnTheirStep(t *testing.T) {
	lines, st, _ := Spans(testJobs(), map[int64][]byte{12: []byte(testLog)}, Options{})
	spans := decode(t, lines)
	goTest := byName(t, spans, "go test", "test")
	evs := goTest["events"].([]any)
	if len(evs) != 2 {
		t.Fatalf("go test events = %v", evs)
	}
	e0 := evs[0].(map[string]any)
	if e0["name"] != "error" || e0["attributes"].(map[string]any)["message"] != "Process completed with exit code 1." {
		t.Fatalf("event = %v", e0)
	}
	if msg := evs[1].(map[string]any)["attributes"].(map[string]any)["message"]; msg != "slow [31mtest" {
		t.Fatalf("control characters survived: %q", msg)
	}
	job := byName(t, spans, "test", "")
	if evs, _ := job["events"].([]any); len(evs) != 1 {
		t.Fatalf("job events = %v", evs)
	}
	if st.Events != 3 || st.LogJobs != 1 || st.LogLines != 6 || st.LogBytes != len(testLog) {
		t.Fatalf("stats = %+v", st)
	}
	if build := byName(t, spans, "go build", "build"); build["events"] != nil {
		t.Fatalf("a job with no log got events: %v", build["events"])
	}
}

func TestEventsAreCappedAndCounted(t *testing.T) {
	log := strings.Repeat("2026-11-16T20:01:00Z ##[error]boom\n", 5)
	lines, _, _ := Spans(testJobs(), map[int64][]byte{12: []byte(log)}, Options{MaxEvents: 2})
	goTest := byName(t, decode(t, lines), "go test", "test")
	if evs := goTest["events"].([]any); len(evs) != 2 {
		t.Fatalf("events = %d, want 2", len(evs))
	}
	if n := goTest["attributes"].(map[string]any)["gh.events_dropped"]; n != 3.0 {
		t.Fatalf("gh.events_dropped = %v, want 3", n)
	}
}

// The same run gives the same IDs; another attempt is another trace.
func TestIDsAreStableAndPerAttempt(t *testing.T) {
	a, _, _ := Spans(testJobs(), nil, Options{})
	b, _, _ := Spans(testJobs(), nil, Options{})
	for i := range a {
		if string(a[i]) != string(b[i]) {
			t.Fatalf("span %d differs between reads", i)
		}
	}
	jobs := testJobs()
	for i := range jobs {
		jobs[i].RunAttempt = 3
	}
	c, _, _ := Spans(jobs, nil, Options{})
	ta := decode(t, a)[0]["trace_id"].(string)
	tc := decode(t, c)[0]["trace_id"].(string)
	if ta == tc || len(ta) != 32 || len(decode(t, a)[0]["span_id"].(string)) != 16 {
		t.Fatalf("trace IDs %s and %s", ta, tc)
	}
}

// The repository's spelling comes from GitHub's URLs, not from how the run
// was named, so the trace is the same whatever case the user typed.
func TestRepoComesFromTheJobURLs(t *testing.T) {
	a, _, _ := Spans(testJobs(), nil, Options{Repo: "O/R"})
	b, _, _ := Spans(testJobs(), nil, Options{})
	if string(a[0]) != string(b[0]) || decode(t, a)[0]["service.name"] != "o/r" {
		t.Fatalf("root spans differ:\n%s\n%s", a[0], b[0])
	}
	jobs := testJobs()
	for i := range jobs {
		jobs[i].HTMLURL = ""
	}
	c, _, _ := Spans(jobs, nil, Options{Repo: "O/R"})
	if decode(t, c)[0]["service.name"] != "O/R" {
		t.Fatalf("with no URLs the option should name the repo: %s", c[0])
	}
}

func TestNoStartedJobsMeansNoSpans(t *testing.T) {
	jobs := []ghjob.Job{{ID: 1, Name: "queued", RunID: 5, Status: "queued"}}
	if lines, _, _ := Spans(jobs, nil, Options{}); lines != nil {
		t.Fatalf("lines = %s", lines)
	}
	if lines, _, _ := Spans(nil, nil, Options{}); lines != nil {
		t.Fatalf("lines = %s", lines)
	}
}
