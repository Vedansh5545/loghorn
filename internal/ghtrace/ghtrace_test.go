package ghtrace

import (
	"encoding/json"
	"fmt"
	"slices"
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

// errorEvents is the messages of the error events of the span byName finds,
// joined by "|".
func errorEvents(t *testing.T, spans []map[string]any, name, job string) string {
	t.Helper()
	var msgs []string
	evs, _ := byName(t, spans, name, job)["events"].([]any)
	for _, e := range evs {
		ev := e.(map[string]any)
		if ev["name"] == "error" {
			msgs = append(msgs, fmt.Sprint(ev["attributes"].(map[string]any)["message"]))
		}
	}
	return strings.Join(msgs, "|")
}

func TestSpansBuildsARunJobStepTree(t *testing.T) {
	lines, st := Spans(testJobs(), readLogs(map[int64][]byte{12: []byte(testLog)}), Options{})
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
	if attrs["gh.job"] != "test" || attrs["gh.step.number"] != 2.0 || attrs["cicd.pipeline.task.run.result"] != "failure" {
		t.Fatalf("step attributes = %v", attrs)
	}
	for _, s := range spans {
		if s["trace_id"] != root["trace_id"] {
			t.Fatalf("span %v is in another trace", s["name"])
		}
	}
	if got := errorEvents(t, spans, "go test", "test"); got != "--- FAIL: TestX (0.01s)|Process completed with exit code 1." {
		t.Fatalf("go test errors = %q", got)
	}
}

// Annotations land on the step whose second they fall in; one after every
// step lands on the job; lines that aren't annotations are only counted.
func TestAnnotationsBecomeEventsOnTheirStep(t *testing.T) {
	lines, st := Spans(testJobs(), readLogs(map[int64][]byte{12: []byte(testLog)}), Options{})
	spans := decode(t, lines)
	goTest := byName(t, spans, "go test", "test")
	evs := goTest["events"].([]any)
	if len(evs) != 3 {
		t.Fatalf("go test events = %v", evs)
	}
	e0 := evs[0].(map[string]any)
	if a := e0["attributes"].(map[string]any); e0["name"] != "error" || a["message"] != "--- FAIL: TestX (0.01s)" || a["gh.source"] != "go" {
		t.Fatalf("event = %v", e0)
	}
	e1 := evs[1].(map[string]any)
	if a := e1["attributes"].(map[string]any); e1["name"] != "error" || a["message"] != "Process completed with exit code 1." || a["gh.source"] != nil {
		t.Fatalf("event = %v", e1)
	}
	if msg := evs[2].(map[string]any)["attributes"].(map[string]any)["message"]; msg != "slow test" {
		t.Fatalf("control characters survived: %q", msg)
	}
	job := byName(t, spans, "test", "")
	if evs, _ := job["events"].([]any); len(evs) != 1 {
		t.Fatalf("job events = %v", evs)
	}
	if st.Events != 4 || st.LogJobs != 1 || st.LogLines != 6 || st.LogBytes != len(testLog) {
		t.Fatalf("stats = %+v", st)
	}
	if build := byName(t, spans, "go build", "build"); build["events"] != nil {
		t.Fatalf("a job with no log got events: %v", build["events"])
	}
}

func TestEventsAreCappedAndCounted(t *testing.T) {
	log := strings.Repeat("2026-11-16T20:01:00Z ##[error]boom\n", 5)
	lines, _ := Spans(testJobs(), readLogs(map[int64][]byte{12: []byte(log)}), Options{MaxEvents: 2})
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
	a, _ := Spans(testJobs(), nil, Options{})
	b, _ := Spans(testJobs(), nil, Options{})
	for i := range a {
		if string(a[i]) != string(b[i]) {
			t.Fatalf("span %d differs between reads", i)
		}
	}
	jobs := testJobs()
	for i := range jobs {
		jobs[i].RunAttempt = 3
	}
	c, _ := Spans(jobs, nil, Options{})
	ta := decode(t, a)[0]["trace_id"].(string)
	tc := decode(t, c)[0]["trace_id"].(string)
	if ta == tc || len(ta) != 32 || len(decode(t, a)[0]["span_id"].(string)) != 16 {
		t.Fatalf("trace IDs %s and %s", ta, tc)
	}
}

// The repository's spelling comes from GitHub's URLs, not from how the run
// was named, so the trace is the same whatever case the user typed.
func TestRepoComesFromTheJobURLs(t *testing.T) {
	a, _ := Spans(testJobs(), nil, Options{Repo: "O/R"})
	b, _ := Spans(testJobs(), nil, Options{})
	if string(a[0]) != string(b[0]) || decode(t, a)[0]["service.name"] != "o/r" {
		t.Fatalf("root spans differ:\n%s\n%s", a[0], b[0])
	}
	jobs := testJobs()
	for i := range jobs {
		jobs[i].HTMLURL = ""
	}
	c, _ := Spans(jobs, nil, Options{Repo: "O/R"})
	if decode(t, c)[0]["service.name"] != "O/R" {
		t.Fatalf("with no URLs the option should name the repo: %s", c[0])
	}
}

func TestNoStartedJobsMeansNoSpans(t *testing.T) {
	jobs := []ghjob.Job{{ID: 1, Name: "queued", RunID: 5, Status: "queued"}}
	if lines, _ := Spans(jobs, nil, Options{}); lines != nil {
		t.Fatalf("lines = %s", lines)
	}
	if lines, _ := Spans(nil, nil, Options{}); lines != nil {
		t.Fatalf("lines = %s", lines)
	}
}

// A step that fails within a second starts in the second the step before it
// ended; its error line belongs to it, not to the step before.
func TestErrorOfAFastFailingStep(t *testing.T) {
	jobs := []ghjob.Job{{
		ID: 1, Name: "test", RunID: 9, Conclusion: "failure",
		StartedAt: "2026-11-16T20:00:00Z", CompletedAt: "2026-11-16T20:00:06Z",
		Steps: []ghjob.Step{
			{Number: 1, Name: "Set up job", Conclusion: "success", StartedAt: "2026-11-16T20:00:00Z", CompletedAt: "2026-11-16T20:00:05Z"},
			{Number: 2, Name: "lint", Conclusion: "failure", StartedAt: "2026-11-16T20:00:05Z", CompletedAt: "2026-11-16T20:00:05Z"},
			{Number: 3, Name: "Post", Conclusion: "success", StartedAt: "2026-11-16T20:00:05Z", CompletedAt: "2026-11-16T20:00:06Z"},
		},
	}}
	log := "2026-11-16T20:00:05.4Z ##[error]Process completed with exit code 127.\n" +
		"2026-11-16T20:00:05.9Z ##[warning]cache not saved\n"
	lines, _ := Spans(jobs, readLogs(map[int64][]byte{1: []byte(log)}), Options{Repo: "o/r"})
	spans := decode(t, lines)
	if got := errorEvents(t, spans, "lint", ""); got != "Process completed with exit code 127." {
		t.Fatalf("lint errors = %q", got)
	}
	if post := byName(t, spans, "Post", ""); post["events"] == nil {
		t.Errorf("the warning in the shared second should go to the latest step: %v", post)
	}
}

// A run is failed if a job failed, else cancelled if one was; with a job
// unfinished it has no conclusion and no end.
func TestRootStatus(t *testing.T) {
	job := func(id int64, conclusion, end string) ghjob.Job {
		return ghjob.Job{ID: id, Name: fmt.Sprint("j", id), RunID: 9, Conclusion: conclusion,
			StartedAt: "2026-11-16T20:00:00Z", CompletedAt: end}
	}
	const end = "2026-11-16T20:00:10Z"
	for _, tc := range []struct {
		name        string
		jobs        []ghjob.Job
		status, res string
		hasEnd      bool
	}{
		{"success", []ghjob.Job{job(1, "success", end)}, "ok", "success", true},
		{"failed", []ghjob.Job{job(1, "success", end), job(2, "failure", end), job(3, "cancelled", end)}, "error", "failure", true},
		{"cancelled", []ghjob.Job{job(1, "success", end), job(2, "cancelled", end)}, "", "cancellation", true},
		{"running", []ghjob.Job{job(1, "success", end), job(2, "", "")}, "", "", false},
		{"queued", []ghjob.Job{job(1, "success", end), {ID: 2, Name: "q", RunID: 9, Status: "queued"}}, "", "", false},
	} {
		lines, _ := Spans(tc.jobs, nil, Options{Repo: "o/r"})
		root := decode(t, lines)[0]
		attrs := root["attributes"].(map[string]any)
		status, _ := root["status"].(string)
		res, _ := attrs["cicd.pipeline.task.run.result"].(string)
		_, hasEnd := root["end"]
		if status != tc.status || res != tc.res || hasEnd != tc.hasEnd {
			t.Errorf("%s: status %q result %q end %v, want %q %q %v", tc.name, status, res, hasEnd, tc.status, tc.res, tc.hasEnd)
		}
	}
}

// After "re-run failed jobs" the list mixes attempts: the trace is the latest
// attempt, and each job span keeps its own.
func TestMixedAttempts(t *testing.T) {
	jobs := []ghjob.Job{
		{ID: 1, Name: "a-build", RunID: 9, RunAttempt: 1, Conclusion: "success", StartedAt: "2026-11-16T20:00:00Z", CompletedAt: "2026-11-16T20:00:10Z"},
		{ID: 2, Name: "b-test", RunID: 9, RunAttempt: 2, Conclusion: "success", StartedAt: "2026-11-16T21:00:00Z", CompletedAt: "2026-11-16T21:00:10Z"},
	}
	lines, _ := Spans(jobs, nil, Options{Repo: "o/r"})
	spans := decode(t, lines)
	if a := spans[0]["attributes"].(map[string]any)["gh.run_attempt"]; a != 2.0 {
		t.Errorf("root attempt = %v, want 2", a)
	}
	if a := byName(t, spans, "a-build", "")["attributes"].(map[string]any)["gh.run_attempt"]; a != 1.0 {
		t.Errorf("a-build attempt = %v, want 1", a)
	}
	if a := byName(t, spans, "b-test", "")["attributes"].(map[string]any)["gh.run_attempt"]; a != 2.0 {
		t.Errorf("b-test attempt = %v, want 2", a)
	}
	jobs[0].Name, jobs[1].Name = "z-build", "a-test" // sort order must not change the trace
	renamed, _ := Spans([]ghjob.Job{jobs[1], jobs[0]}, nil, Options{Repo: "o/r"})
	if decode(t, renamed)[0]["trace_id"] != spans[0]["trace_id"] {
		t.Errorf("the trace ID depends on job order")
	}
}

// A skipped job or step never ran, so it has no span.
func TestSkippedHasNoSpan(t *testing.T) {
	jobs := testJobs()
	jobs[2].StartedAt, jobs[2].CompletedAt = "2026-11-16T20:03:01Z", "2026-11-16T20:03:00Z" // as GitHub stamps a skipped job
	jobs[1].Steps[2].StartedAt, jobs[1].Steps[2].CompletedAt = "2026-11-16T20:02:59Z", "2026-11-16T20:02:59Z"
	lines, st := Spans(jobs, nil, Options{})
	for _, s := range decode(t, lines) {
		if s["name"] == "deploy" || s["name"] == "Upload" {
			t.Errorf("skipped %v has a span", s["name"])
		}
	}
	if st.Jobs != 2 || st.Steps != 4 {
		t.Errorf("stats = %+v", st)
	}
}

func TestAnnotationTabsAndHugeLines(t *testing.T) {
	log := "2026-11-16T20:01:00Z ##[error]a\tb\n" +
		"2026-11-16T20:01:01Z " + strings.Repeat("x", 17<<20) + "\n" +
		"2026-11-16T20:01:02Z ##[error]after\n"
	lines, st := Spans(testJobs(), readLogs(map[int64][]byte{12: []byte(log)}), Options{})
	if got := errorEvents(t, decode(t, lines), "go test", "test"); st.LogLines != 3 || got != "a b|after" {
		t.Fatalf("stats %+v, go test errors %q", st, got)
	}
}

// Warnings are capped apart from errors, so the error that failed a step is
// kept, and printed, even after a flood of warnings.
func TestWarningsDontCrowdOutErrors(t *testing.T) {
	log := strings.Repeat("2026-11-16T20:01:00Z ##[warning]deprecated\n", 25) +
		"2026-11-16T20:02:00Z ##[error]Process completed with exit code 1.\n"
	lines, _ := Spans(testJobs(), readLogs(map[int64][]byte{12: []byte(log)}), Options{})
	spans := decode(t, lines)
	goTest := byName(t, spans, "go test", "test")
	if n := goTest["attributes"].(map[string]any)["gh.events_dropped"]; n != 5.0 {
		t.Errorf("gh.events_dropped = %v, want the 5 warnings past 20", n)
	}
	if got := errorEvents(t, spans, "go test", "test"); got != "Process completed with exit code 1." {
		t.Fatalf("go test errors = %q", got)
	}
}

// A job that fails outside any failed step (a timeout cancels the running
// step) still keeps the error lines its steps hold.
func TestFailedJobWithoutAFailedStepKeepsItsErrors(t *testing.T) {
	jobs := testJobs()
	jobs[1].Steps[1].Conclusion = "cancelled"
	log := "2026-11-16T20:02:30Z ##[error]The job has exceeded the maximum execution time of 2m0s\n"
	lines, _ := Spans(jobs, readLogs(map[int64][]byte{12: []byte(log)}), Options{})
	if got := errorEvents(t, decode(t, lines), "go test", "test"); got != "The job has exceeded the maximum execution time of 2m0s" {
		t.Fatalf("go test errors = %q", got)
	}
}

// The Go toolchain's failure lines on a failed step become events, shaped
// like prometheus/prometheus run 49301398523's Windows test job: the noise
// around them (expected-failure output, "panic" inside other words, passing
// subtests named after panics, indented subtest failures) does not.
func TestGoFailureLinesOnTheFailedStep(t *testing.T) {
	log := "2026-11-16T20:01:00.1Z   FAILED: too long scrape interval found, data point will be marked as stale\n" +
		"2026-11-16T20:01:00.2Z parser panic: runtime error: index out of range [123] with length 0\n" +
		"2026-11-16T20:01:00.3Z     --- PASS: TestMatcher_Helpers/panic_on_invalid_regex (0.00s)\n" +
		"2026-11-16T20:01:00.4Z         level=ERROR msg=\"Fatal error\" err=\"opening storage failed\"\n" +
		"2026-11-16T20:01:00.5Z     --- FAIL: TestSub/case (0.00s)\n" +
		"2026-11-16T20:01:00.6Z FAILED\n" +
		"2026-11-16T20:02:00.1Z panic: test timed out after 10m0s\n" +
		"2026-11-16T20:02:00.2Z FAIL\tgithub.com/o/r/storage/remote\t600.058s\n" +
		"2026-11-16T20:02:58.0Z FAIL\n" +
		"2026-11-16T20:02:59.9Z ##[error]Process completed with exit code 1.\n"
	// The passing build job prints a FAIL line too (a test of the reporter, say).
	buildLog := "2026-11-16T20:00:30Z FAIL\tgithub.com/o/r/fake\t0.01s\n"
	lines, _ := Spans(testJobs(), readLogs(map[int64][]byte{11: []byte(buildLog), 12: []byte(log)}), Options{})
	spans := decode(t, lines)
	var got []string
	for _, e := range byName(t, spans, "go test", "test")["events"].([]any) {
		a := e.(map[string]any)["attributes"].(map[string]any)
		got = append(got, fmt.Sprint(a["gh.source"], " ", a["message"]))
	}
	want := []string{
		"go panic: test timed out after 10m0s",
		"go FAIL github.com/o/r/storage/remote 600.058s",
		"go FAIL",
		"<nil> Process completed with exit code 1.",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, s := range spans {
		if s["events"] != nil && s["name"] != "go test" {
			t.Errorf("span %v got events: %v", s["name"], s["events"])
		}
	}
}

// A Go failure line on a passing step of a job with a failed step is not
// what failed it, so it is dropped; in a failed job none of whose steps
// failed (a timeout cancels the running step) it is kept wherever it falls.
func TestGoFailureLinesOnlyWhereTheyExplainAFailure(t *testing.T) {
	log := "2026-11-16T20:00:12Z --- FAIL: TestSetup (0.00s)\n"
	lines, _ := Spans(testJobs(), readLogs(map[int64][]byte{12: []byte(log)}), Options{})
	if setup := byName(t, decode(t, lines), "Set up job", "test"); setup["events"] != nil {
		t.Fatalf("passing step got events: %v", setup["events"])
	}

	jobs := testJobs()
	jobs[1].Steps[1].Conclusion = "cancelled"
	log = "2026-11-16T20:02:30Z panic: test timed out after 2m0s\n"
	lines, _ = Spans(jobs, readLogs(map[int64][]byte{12: []byte(log)}), Options{})
	if got := errorEvents(t, decode(t, lines), "go test", "test"); got != "panic: test timed out after 2m0s" {
		t.Fatalf("go test errors = %q", got)
	}
}

// A passing step's span leaves out what its parent or its status already
// says; the job span keeps the log link, and a step carries only its job's ID.
func TestPassingStepSpansStaySmall(t *testing.T) {
	lines, _ := Spans(testJobs(), nil, Options{})
	spans := decode(t, lines)
	build := byName(t, spans, "go build", "build")
	attrs := build["attributes"].(map[string]any)
	for _, k := range []string{"url.full", "cicd.pipeline.task.run.result"} {
		if _, ok := attrs[k]; ok {
			t.Errorf("passing step span carries %s: %v", k, attrs)
		}
	}
	if attrs["gh.job_id"] != "11" {
		t.Errorf("step gh.job_id = %v", attrs["gh.job_id"])
	}
	job := byName(t, spans, "build", "")["attributes"].(map[string]any)
	if job["gh.job_id"] != "11" || job["cicd.pipeline.task.run.url.full"] != "https://github.com/o/r/actions/runs/900/job/11" {
		t.Errorf("job span attributes = %v", job)
	}
}

// readLogs reads each job's log as a caller of Spans does.
func readLogs(logs map[int64][]byte) map[int64]Log {
	out := map[int64]Log{}
	for id, l := range logs {
		out[id] = ReadLog(l)
	}
	return out
}

// In the second two steps share, a line goes to the later step, and an error
// line to the failed one, whichever of the two that is: here the earlier.
func TestSharedSecondPrefersTheFailedStep(t *testing.T) {
	jobs := []ghjob.Job{{
		ID: 1, Name: "test", RunID: 9, Conclusion: "failure",
		StartedAt: "2026-11-16T20:00:00Z", CompletedAt: "2026-11-16T20:00:09Z",
		Steps: []ghjob.Step{
			{Number: 1, Name: "lint", Conclusion: "failure", StartedAt: "2026-11-16T20:00:00Z", CompletedAt: "2026-11-16T20:00:05Z"},
			{Number: 2, Name: "report", Conclusion: "success", StartedAt: "2026-11-16T20:00:05Z", CompletedAt: "2026-11-16T20:00:09Z"},
		},
	}}
	log := "2026-11-16T20:00:05.4Z ##[error]lint failed\n" +
		"2026-11-16T20:00:05.5Z ##[warning]report is partial\n"
	lines, _ := Spans(jobs, readLogs(map[int64][]byte{1: []byte(log)}), Options{Repo: "o/r"})
	spans := decode(t, lines)
	events := func(name string) string {
		var names []string
		evs, _ := byName(t, spans, name, "")["events"].([]any)
		for _, e := range evs {
			names = append(names, e.(map[string]any)["name"].(string))
		}
		return strings.Join(names, ",")
	}
	if got := events("lint"); got != "error" {
		t.Errorf("lint events = %q, want the error", got)
	}
	if got := events("report"); got != "warning" {
		t.Errorf("report events = %q, want the warning", got)
	}
}

// A job still running: its running step and the job have no end, and so has
// the run's root.
func TestUnfinishedJobHasNoEnd(t *testing.T) {
	jobs := []ghjob.Job{{
		ID: 1, Name: "test", RunID: 9, Status: "in_progress",
		StartedAt: "2026-11-16T20:00:00Z",
		Steps: []ghjob.Step{
			{Number: 1, Name: "Set up job", Conclusion: "success", StartedAt: "2026-11-16T20:00:00Z", CompletedAt: "2026-11-16T20:00:05Z"},
			{Number: 2, Name: "go test", Status: "in_progress", StartedAt: "2026-11-16T20:00:05Z"},
		},
	}}
	lines, _ := Spans(jobs, nil, Options{Repo: "o/r"})
	spans := decode(t, lines)
	for _, name := range []string{"run 9", "test", "go test"} {
		s := byName(t, spans, name, "")
		if s["end"] != nil || s["duration_ms"] != nil || s["status"] != nil {
			t.Errorf("%s: end %v, duration %v, status %v; want none", name, s["end"], s["duration_ms"], s["status"])
		}
	}
	if s := byName(t, spans, "Set up job", ""); s["end"] == nil {
		t.Errorf("a finished step lost its end: %v", s)
	}
}

// A job with no steps (the API lists none for some failures) keeps its log
// lines as events on the job span, capped like a step's.
func TestJobWithoutStepsTakesTheEvents(t *testing.T) {
	jobs := []ghjob.Job{{ID: 1, Name: "test", RunID: 9, Conclusion: "failure",
		StartedAt: "2026-11-16T20:00:00Z", CompletedAt: "2026-11-16T20:00:09Z"}}
	log := "2026-11-16T20:00:01Z ##[error]one\n2026-11-16T20:00:02Z ##[error]two\n" +
		"2026-11-16T20:00:03Z ##[error]three\n2026-11-16T20:00:04Z ##[warning]careful\n"
	lines, _ := Spans(jobs, readLogs(map[int64][]byte{1: []byte(log)}), Options{Repo: "o/r", MaxEvents: 2})
	spans := decode(t, lines)
	job := byName(t, spans, "test", "")
	evs, _ := job["events"].([]any)
	attrs := job["attributes"].(map[string]any)
	if len(evs) != 3 || attrs["gh.events_dropped"] != float64(1) {
		t.Errorf("job span: %d events, %v dropped; want 3 (2 errors, 1 warning) and 1", len(evs), attrs["gh.events_dropped"])
	}
	if got := errorEvents(t, spans, "test", ""); got != "one|two" {
		t.Errorf("job errors = %q", got)
	}
}

// Odd times from the API: a step whose end is before its start has no end
// or duration, and a job with no run_attempt is attempt 1.
func TestOddAPITimes(t *testing.T) {
	jobs := []ghjob.Job{{ID: 1, Name: "test", RunID: 9, Conclusion: "success",
		StartedAt: "2026-11-16T20:00:00Z", CompletedAt: "2026-11-16T20:00:09Z",
		Steps: []ghjob.Step{{Number: 1, Name: "backwards", Conclusion: "success",
			StartedAt: "2026-11-16T20:00:05Z", CompletedAt: "2026-11-16T20:00:04Z"}}}}
	lines, _ := Spans(jobs, nil, Options{Repo: "o/r"})
	spans := decode(t, lines)
	if s := byName(t, spans, "backwards", ""); s["end"] != nil || s["duration_ms"] != nil {
		t.Errorf("backwards step: end %v, duration %v; want none", s["end"], s["duration_ms"])
	}
	for _, name := range []string{"run 9", "test"} {
		if a := byName(t, spans, name, "")["attributes"].(map[string]any); a["gh.run_attempt"] != float64(1) {
			t.Errorf("%s: gh.run_attempt %v, want 1", name, a["gh.run_attempt"])
		}
	}
}

// In a job that failed outside any failed step, each error line stays on the
// step that held it: the cancelled step keeps the timeout, and a
// continue-on-error step that passed keeps its own error.
func TestContinueOnErrorStepKeepsItsError(t *testing.T) {
	jobs := []ghjob.Job{{
		ID: 1, Name: "test", RunID: 9, Conclusion: "failure",
		StartedAt: "2026-11-16T20:00:00Z", CompletedAt: "2026-11-16T20:01:00Z",
		Steps: []ghjob.Step{
			{Number: 1, Name: "optional lint", Conclusion: "success", StartedAt: "2026-11-16T20:00:00Z", CompletedAt: "2026-11-16T20:00:10Z"},
			{Number: 2, Name: "go test", Conclusion: "cancelled", StartedAt: "2026-11-16T20:00:10Z", CompletedAt: "2026-11-16T20:00:59Z"},
		},
	}}
	log := "2026-11-16T20:00:05Z ##[error]lint found 3 issues\n" +
		"2026-11-16T20:00:58Z ##[error]The job has exceeded the maximum execution time\n"
	lines, _ := Spans(jobs, readLogs(map[int64][]byte{1: []byte(log)}), Options{Repo: "o/r"})
	spans := decode(t, lines)
	if got := errorEvents(t, spans, "go test", ""); got != "The job has exceeded the maximum execution time" {
		t.Fatalf("go test errors = %q", got)
	}
	if got := errorEvents(t, spans, "optional lint", ""); got != "lint found 3 issues" {
		t.Errorf("the passing step's errors = %q, want its own", got)
	}
}

func spanIDs(t *testing.T, lines [][]byte) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for _, s := range decode(t, lines) {
		attrs, _ := s["attributes"].(map[string]any)
		ids[fmt.Sprint(attrs["gh.job"], "/", s["name"])] = s["span_id"].(string)
	}
	return ids
}

func TestJobSpanIDSameAcrossAttempts(t *testing.T) {
	one, two := testJobs(), testJobs()
	for i := range one {
		one[i].RunAttempt, two[i].RunAttempt = 1, 2
	}
	a, _ := Spans(one, nil, Options{})
	b, _ := Spans(two, nil, Options{})
	ia, ib := spanIDs(t, a), spanIDs(t, b)
	for k, id := range ia {
		if k == "<nil>/ci" {
			continue // the root is per attempt
		}
		if id != ib[k] {
			t.Errorf("span %s: %s in attempt 1, %s in attempt 2", k, id, ib[k])
		}
	}
	if JobSpanID("o/r", 11) != ia["build/build"] {
		t.Errorf("JobSpanID = %s, span = %s", JobSpanID("o/r", 11), ia["build/build"])
	}
	ta := decode(t, a)[0]["trace_id"]
	tb := decode(t, b)[0]["trace_id"]
	if ta == tb || RootSpanID(one, Options{}) == RootSpanID(two, Options{}) {
		t.Errorf("trace and root IDs should differ by attempt: %v %v", ta, tb)
	}
}

// The root, job and step spans all carry their job's identity (Job.VCS), on
// the run's own server.
func TestSpansCarryVCS(t *testing.T) {
	for _, host := range []string{"", "ghe.example.com"} {
		jobs := testJobs()
		for i := range jobs {
			jobs[i].HeadSHA = "abc"
		}
		lines, _ := Spans(jobs, nil, Options{Host: host})
		want := jobs[0].VCS(host, "o/r")
		if len(want) != 3 {
			t.Fatalf("VCS = %v, want the repository, branch and revision", want)
		}
		for _, s := range decode(t, lines) {
			attrs := s["attributes"].(map[string]any)
			for k, v := range want {
				if attrs[k] != v {
					t.Errorf("host %q: span %v: %s = %v, want %s", host, s["name"], k, attrs[k], v)
				}
			}
		}
	}
}

func TestStepSpansCarryJobID(t *testing.T) {
	lines, _ := Spans(testJobs(), nil, Options{})
	for _, s := range decode(t, lines) {
		attrs := s["attributes"].(map[string]any)
		if _, isStep := attrs["gh.step.number"]; isStep && attrs["gh.job_id"] == nil {
			t.Errorf("step %v lacks gh.job_id", s["name"])
		}
	}
}

func TestServiceOverridesRepo(t *testing.T) {
	a, _ := Spans(testJobs(), nil, Options{Repo: "o/r", Service: "r"})
	b, _ := Spans(testJobs(), nil, Options{Repo: "o/r"})
	for _, s := range decode(t, a) {
		if s["service.name"] != "r" {
			t.Errorf("service.name = %v", s["service.name"])
		}
	}
	ia, ib := spanIDs(t, a), spanIDs(t, b)
	for k, id := range ia {
		if ib[k] != id {
			t.Errorf("span %s: ID changed with Service", k)
		}
	}
}

func TestJobSpansMatchSpans(t *testing.T) {
	jobs := testJobs()
	logs := map[int64][]byte{12: []byte(testLog)}
	all, _ := Spans(jobs, readLogs(logs), Options{})
	var got []string
	root, ok := RootSpan(jobs, Options{})
	if !ok {
		t.Fatal("finished run has no root")
	}
	got = append(got, string(root))
	rl := readLogs(logs)
	for _, j := range jobs {
		var lp *Log
		if l, ok := rl[j.ID]; ok {
			lp = &l
		}
		lines := JobSpans(jobs, j, lp, Options{})
		if j.ID == 13 && lines != nil {
			t.Errorf("skipped job has spans")
		}
		for _, l := range lines {
			got = append(got, string(l))
		}
	}
	var want []string
	for _, l := range all {
		want = append(want, string(l))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("JobSpans+RootSpan differ from Spans:\n%q\n%q", got, want)
	}
	js := JobSpans(jobs, jobs[0], nil, Options{})
	if last := decode(t, js)[len(js)-1]; last["name"] != "build" || last["parent_span_id"] != RootSpanID(jobs, Options{}) {
		t.Errorf("job span should be last under the root: %v", last)
	}
}

func TestRootSpanUnfinished(t *testing.T) {
	jobs := testJobs()
	jobs[1].Conclusion = ""
	if _, ok := RootSpan(jobs, Options{}); ok {
		t.Error("an unfinished run has no root yet")
	}
}
