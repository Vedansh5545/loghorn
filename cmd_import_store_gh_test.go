package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const stubRunURL = "https://github.com/o/r/actions/runs/900"

// countsSQL counts the logs and spans of the mode it is queried in.
const countsSQL = "SELECT (SELECT count(*) FROM logs) AS logs, (SELECT count(*) FROM spans) AS spans"

// ghCounts is countsSQL's answer in e's serve, in test mode or app mode.
func (e serveEnv) ghCounts(t *testing.T, tests bool) string {
	t.Helper()
	args := []string{"query", "-sql", countsSQL}
	if tests {
		args = append(args, "-tests")
	}
	r := e.runIn(t, nil, nil, args...)
	if r.code != 0 {
		t.Fatalf("query: code %d stderr %q", r.code, r.stderr)
	}
	return r.stdout
}

// resetCalls forgets the requests the stub gh in dir has answered.
func resetCalls(t *testing.T, dir string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, "calls")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func writeStub(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// importGH runs a stored 'loghorn import <args>' against e's serve with the
// stub gh, and fails t unless it exits with code.
func (e serveEnv) importGH(t *testing.T, env []string, code int, args ...string) result {
	t.Helper()
	r := e.runIn(t, nil, env, append([]string{"import"}, args...)...)
	if r.code != code || r.stdout != "" {
		t.Fatalf("import %q: code %d (want %d) stdout %q stderr %q", args, r.code, code, r.stdout, r.stderr)
	}
	return r
}

func wantStderr(t *testing.T, r result, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(r.stderr, w) {
			t.Errorf("stderr lacks %q:\n%s", w, r.stderr)
		}
	}
}

// A run with -gh-all-jobs stores every job's records and spans, and the
// run's root, as test data under the repository's name; app mode has none.
func TestImportGHRunAllJobs(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, _ := withStubGH(t, nil)
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	wantStderr(t, r, "loghorn: run 900: stored 2 jobs (", " B, 3 records, 7 spans)\n",
		"loghorn: stored as test data in app r (add -tests to query them); web view at http://127.0.0.1:")
	q := e.runIn(t, nil, nil, "query", "-sql", "SELECT 'log' AS src, app_key, count(*) AS n FROM logs GROUP BY ALL UNION ALL SELECT 'span', app_key, count(*) FROM spans GROUP BY ALL ORDER BY src", "-tests")
	if want := "src\tapp_key\tn\nlog\tr\t3\nspan\tr\t7\n"; q.stdout != want {
		t.Errorf("test mode: %q, want %q (stderr %q)", q.stdout, want, q.stderr)
	}
	if got := e.ghCounts(t, false); got != "logs\tspans\n0\t0\n" {
		t.Errorf("app mode: %q, want none", got)
	}
}

// The same import again at once stores nothing new and fetches no log: the
// first import's last answer came after its commit, so dedup sees it all.
func TestImportGHRunTwiceStoresNothingNew(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, nil)
	e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	resetCalls(t, dir)
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	if n := stubCalls(t, dir, "/logs"); n != 0 {
		t.Errorf("%d log requests, want none", n)
	}
	wantStderr(t, r, "loghorn: run 900: stored 0 jobs; 2 already stored\n")
	if strings.Contains(r.stderr, "add -tests") {
		t.Errorf("nothing stored, yet the test-data line: %q", r.stderr)
	}
	if got := e.ghCounts(t, true); got != "logs\tspans\n3\t7\n" {
		t.Errorf("test mode: %q, want 3 logs and 7 spans", got)
	}
}

// After a re-run, the job carried over from attempt 1 is skipped, the re-run
// job (a new ID) is stored, and so is attempt 2's root, a trace of its own.
func TestImportGHReRun(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, map[string]string{"log13.txt": stubLog13})
	e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	writeStub(t, dir, "jobs.json", stubJobsAttempt2)
	resetCalls(t, dir)
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	for suffix, want := range map[string]int{"/jobs/11/logs": 0, "/jobs/12/logs": 0, "/jobs/13/logs": 1} {
		if n := stubCalls(t, dir, suffix); n != want {
			t.Errorf("%s: %d requests, want %d", suffix, n, want)
		}
	}
	wantStderr(t, r, "loghorn: run 900: stored 1 job (", "1 record, 3 spans); 1 already stored\n")
	q := e.runIn(t, nil, nil, "query", "-sql", "SELECT count(DISTINCT trace_id) AS traces, count(*) FILTER (WHERE parent_span_id IS NULL) AS roots FROM spans", "-tests")
	if want := "traces\troots\n2\t2\n"; q.stdout != want {
		t.Errorf("%q, want two traces with a root each (stderr %q)", q.stdout, q.stderr)
	}
}

// With one job of the run stored (a run's first failed job), importing all
// its jobs fetches only the other's log and stores the root once.
func TestImportGHDedupOneMissing(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, nil)
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL)
	wantStderr(t, r, "importing the first failed one", "loghorn: run 900: stored 1 job (")
	if n := stubCalls(t, dir, "/jobs/11/logs"); n != 0 {
		t.Errorf("job 11's log fetched for a run's first failed job")
	}
	resetCalls(t, dir)
	r = e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	if n, m := stubCalls(t, dir, "/jobs/11/logs"), stubCalls(t, dir, "/jobs/12/logs"); n != 1 || m != 0 {
		t.Errorf("log requests: job 11 %d, job 12 %d; want 1 and 0", n, m)
	}
	wantStderr(t, r, "; 1 already stored\n")
	if got := e.ghCounts(t, true); got != "logs\tspans\n3\t7\n" {
		t.Errorf("test mode: %q, want 3 logs and 7 spans (one root)", got)
	}
}

// GitHub's rate limit stops the import with what was stored kept; once it
// resets, importing again stores only the rest.
func TestImportGHRateLimit(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, map[string]string{"ratelimit12": "x"})
	r := e.importGH(t, env, 1, "-gh-run", stubRunURL, "-gh-all-jobs")
	wantStderr(t, r, "loghorn: GitHub's API rate limit is used up; stored 1 job, 1 left. Import again after it resets (gh api rate_limit shows when); jobs already stored are skipped.\n")
	if got := e.ghCounts(t, true); got != "logs\tspans\n1\t3\n" {
		t.Errorf("after the stop: %q, want job 11's 1 log and 3 spans, and no root", got)
	}
	if err := os.Remove(filepath.Join(dir, "ratelimit12")); err != nil {
		t.Fatal(err)
	}
	resetCalls(t, dir)
	r = e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	if n, m := stubCalls(t, dir, "/jobs/11/logs"), stubCalls(t, dir, "/jobs/12/logs"); n != 0 || m != 1 {
		t.Errorf("log requests: job 11 %d, job 12 %d; want 0 and 1", n, m)
	}
	wantStderr(t, r, "; 1 already stored\n")
	if got := e.ghCounts(t, true); got != "logs\tspans\n3\t7\n" {
		t.Errorf("after the rerun: %q, want 3 logs and 7 spans", got)
	}
}

// A job still running is named, not imported, and keeps the root out.
func TestImportGHUnfinished(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, map[string]string{"jobs.json": stubJobsRunning})
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	wantStderr(t, r, `loghorn: job 12 "test" is still running; not imported (import again once it ends)`,
		"loghorn: run 900: stored 1 job (", "; 1 still running, not imported\n")
	if n := stubCalls(t, dir, "/jobs/12/logs"); n != 0 {
		t.Errorf("the running job's log was fetched")
	}
	if got := e.ghCounts(t, true); got != "logs\tspans\n1\t3\n" {
		t.Errorf("test mode: %q, want job 11's 1 log and 3 spans, and no root", got)
	}
}

// A job that completed without starting (cancelled while queued) is left
// out: its log is never requested.
func TestImportGHNeverStarted(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, map[string]string{"jobs.json": stubJobsNeverStarted})
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	if n := stubCalls(t, dir, "/jobs/12/logs"); n != 0 {
		t.Errorf("the never-started job's log was requested")
	}
	wantStderr(t, r, "loghorn: run 900: stored 1 job (")
}

// A single job's lines carry its gh.job_id, which makes them test data.
func TestImportGHJob(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, nil)
	r := e.importGH(t, env, 0, "-gh-job", stubRunURL+"/job/12")
	wantStderr(t, r, "loghorn: run 900: stored 1 job (", "2 records, 4 spans)")
	if n := stubCalls(t, dir, "/jobs/11/logs"); n != 0 {
		t.Errorf("another job's log was fetched")
	}
	q := e.runIn(t, nil, nil, "query", "-sql", "SELECT count(*) FILTER (WHERE loghorn.attr(attributes, 'gh.job_id') = '12') AS j, count(*) AS n FROM logs", "-tests")
	if want := "j\tn\n2\t2\n"; q.stdout != want {
		t.Errorf("%q, want 2 lines of job 12 (stderr %q)", q.stdout, q.stderr)
	}
	if got := e.ghCounts(t, false); got != "logs\tspans\n0\t0\n" {
		t.Errorf("app mode: %q, want none", got)
	}
}

// A job of an earlier attempt, which the run's listing (its latest attempt)
// lacks, is still imported, by its own record and with no root.
func TestImportGHJobEarlierAttempt(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, _ := withStubGH(t, map[string]string{"jobs.json": stubJobsAttempt2})
	r := e.importGH(t, env, 0, "-gh-job", stubRunURL+"/job/12")
	wantStderr(t, r, "loghorn: run 900: stored 1 job (", "2 records, 1 span)\n")
	if got := e.ghCounts(t, true); got != "logs\tspans\n2\t1\n" {
		t.Errorf("test mode: %q, want job 12's 2 logs and its span, no root", got)
	}
}

// A single job (by ID, URL or a run's first failed job) whose log can't be
// fetched (a 404, or past GitHub's log retention) fails the import, and
// nothing is stored, not even the run's root.
func TestImportGHJobLogMissingFails(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, nil)
	if err := os.Remove(filepath.Join(dir, "log12.txt")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-gh-job", stubRunURL + "/job/12"}, {"-gh-run", stubRunURL}} {
		r := e.importGH(t, env, 1, args...)
		wantStderr(t, r, "loghorn: can't fetch job 12's log (")
		if strings.Contains(r.stderr, "stored") {
			t.Errorf("%q: stderr reports storing: %q", args, r.stderr)
		}
	}
	if got := e.ghCounts(t, true); got != "logs\tspans\n0\t0\n" {
		t.Errorf("test mode: %q, want nothing stored", got)
	}
}

// stubCalled reports whether a request the stub gh in dir answered contains s.
func stubCalled(t *testing.T, dir, s string) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Contains(string(b), s)
}

// -gh-since asks for the window's completed runs (a workflow by file name, a
// branch) and stores every job of both stub runs; again, it stores nothing.
func TestImportSinceRequest(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, nil)
	r := e.importGH(t, env, 0, "-gh-since", "3d", "-gh-workflow", "ci.yml", "-gh-branch", "main", "https://github.com/o/r")
	if !stubCalled(t, dir, "repos/o/r/actions/workflows/ci.yml/runs?created=>=") || !stubCalled(t, dir, "&status=completed&per_page=100&page=1&branch=main") {
		t.Errorf("no runs request as expected:\n%s", readFile(t, filepath.Join(dir, "calls")))
	}
	wantStderr(t, r, "loghorn: stored 4 jobs of 2 runs since ",
		"loghorn: stored as test data in app r (add -tests to query them); web view at http://127.0.0.1:")
	if got := e.ghCounts(t, true); got != "logs\tspans\n5\t10\n" {
		t.Errorf("test mode: %q, want 5 logs and 10 spans", got)
	}
	resetCalls(t, dir)
	r = e.importGH(t, env, 0, "-gh-since", "3d", "https://github.com/o/r")
	if n := stubCalls(t, dir, "/logs"); n != 0 {
		t.Errorf("%d log requests on the second import, want none", n)
	}
	wantStderr(t, r, "loghorn: stored 0 jobs of 0 runs since ", "; 4 already stored\n")
}

// A window past the API's 1,000 runs is imported as far as it goes, with a
// warning.
func TestImportSinceCutWarns(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, _ := withStubGH(t, map[string]string{"runs.json": strings.Replace(stubRuns, `"total_count":2`, `"total_count":1500`, 1)})
	r := e.importGH(t, env, 0, "-gh-since", "3d", "https://github.com/o/r")
	wantStderr(t, r, "loghorn: warning: the window holds more than 1000 runs; importing the newest 1000 (narrow it with a later -gh-since, -gh-workflow or -gh-branch)\n",
		"loghorn: stored 4 jobs of 2 runs since ")
}

// One -gh-max-mb spans the window: once run 900's logs pass it, run 901 is
// not read, its jobs not even listed, and importing again continues.
func TestImportSinceBudgetSpansWindow(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, map[string]string{"log11.txt": bigLog})
	r := e.importGH(t, env, 0, "-gh-since", "3d", "-gh-max-mb", "1", "https://github.com/o/r")
	wantStderr(t, r, "loghorn: warning: 1 job log, and 1 run not read: ", "of job logs were downloaded, the -gh-max-mb limit (raise it, or 0 for no limit); import again to continue\n",
		"loghorn: stored 1 job of 1 run since ")
	for _, s := range []string{"/runs/901/", "/jobs/21/", "/jobs/22/", "/jobs/12/logs"} {
		if stubCalled(t, dir, s) {
			t.Errorf("a request for %s was made", s)
		}
	}
	resetCalls(t, dir)
	r = e.importGH(t, env, 0, "-gh-since", "3d", "https://github.com/o/r")
	if n, m := stubCalls(t, dir, "/jobs/11/logs"), stubCalls(t, dir, "/jobs/21/logs"); n != 0 || m != 1 {
		t.Errorf("log requests: job 11 %d, job 21 %d; want 0 and 1", n, m)
	}
	wantStderr(t, r, "loghorn: stored 3 jobs of 2 runs since ", "; 1 already stored\n")
	if got := e.ghCounts(t, true); got != "logs\tspans\n20004\t10\n" {
		t.Errorf("after the second import: %q", got)
	}
}

// GitHub's rate limit in the middle of a window stops it with the rest counted.
func TestImportSinceRateLimit(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, _ := withStubGH(t, map[string]string{"ratelimit12": "x"})
	r := e.importGH(t, env, 1, "-gh-since", "3d", "https://github.com/o/r")
	wantStderr(t, r, "loghorn: GitHub's API rate limit is used up; stored 1 job, 1 left, and 1 run not reached. Import again after it resets")
}
