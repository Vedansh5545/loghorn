package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/ghjob"
)

// A job whose log was already tried and failed is left out of the replay,
// so it isn't fetched or warned about a second time; a job with its log
// in hand needs no fetch.
func TestJobLogsSkipsUnfetchable(t *testing.T) {
	jobs := []ghjob.Job{
		{ID: 1, Name: "a", Conclusion: "failure"},
		{ID: 2, Name: "b", Conclusion: "failure"},
		{ID: 3, Name: "c", Conclusion: "skipped"},
	}
	logs, _ := jobLogs(ghjob.RunRef{Repo: "o/r", Run: "9"}, jobs, map[int64][]byte{2: []byte("log")}, map[int64]bool{1: true}, nil, io.Discard)
	if len(logs) != 1 || logs[0].name != "b" || !logs[0].fetched || !logs[0].failed {
		t.Fatalf("logs = %+v", logs)
	}
}

func TestByteSizeAndPlural(t *testing.T) {
	for n, want := range map[int]string{0: "0 B", 1023: "1023 B", 1536: "1.5 KB", 3 << 20: "3.0 MB"} {
		if got := byteSize(n); got != want {
			t.Errorf("byteSize(%d) = %q, want %q", n, got, want)
		}
	}
	if got := plural(1, "job log"); got != "1 job log" {
		t.Errorf("plural(1) = %q", got)
	}
	if got := plural(0, "span"); got != "0 spans" {
		t.Errorf("plural(0) = %q", got)
	}
}

func TestGHRunOnlyFlagsNeedGHRun(t *testing.T) {
	for _, flag := range []string{"-gh-all-jobs", "-gh-trace"} {
		r := runLoghorn(t, t.TempDir(), nil, "import", "-temp", "-gh-job", "5", flag, "--", "true")
		if want := flag + " needs a GitHub Actions run"; r.code != 2 || !strings.Contains(r.stderr, want) {
			t.Errorf("%s: code %d stderr %q, want 2 and %q", flag, r.code, r.stderr, want)
		}
	}
}

// stubJobs is run 900 of o/r: "build" passed, "test" failed in "go test".
const stubJobs = `{"total_count":2,"jobs":[
{"id":11,"name":"build","workflow_name":"ci","run_id":900,"run_attempt":1,"head_branch":"main","head_sha":"aaaa","status":"completed","conclusion":"success",
 "html_url":"https://github.com/o/r/actions/runs/900/job/11","started_at":"2026-11-16T20:00:00Z","completed_at":"2026-11-16T20:01:00Z",
 "steps":[{"number":1,"name":"Set up job","status":"completed","conclusion":"success","started_at":"2026-11-16T20:00:00Z","completed_at":"2026-11-16T20:00:05Z"},
          {"number":2,"name":"go build","status":"completed","conclusion":"success","started_at":"2026-11-16T20:00:05Z","completed_at":"2026-11-16T20:01:00Z"}]},
{"id":12,"name":"test","workflow_name":"ci","run_id":900,"run_attempt":1,"head_branch":"main","head_sha":"aaaa","status":"completed","conclusion":"failure",
 "html_url":"https://github.com/o/r/actions/runs/900/job/12","started_at":"2026-11-16T20:00:10Z","completed_at":"2026-11-16T20:03:00Z",
 "steps":[{"number":1,"name":"Set up job","status":"completed","conclusion":"success","started_at":"2026-11-16T20:00:10Z","completed_at":"2026-11-16T20:00:15Z"},
          {"number":2,"name":"go test","status":"completed","conclusion":"failure","started_at":"2026-11-16T20:00:15Z","completed_at":"2026-11-16T20:02:59Z"},
          {"number":3,"name":"Upload","status":"completed","conclusion":"skipped","started_at":null,"completed_at":null}]}]}`

const stubLog12 = "2026-11-16T20:00:20.0000000Z panic: boom\n" +
	"2026-11-16T20:02:59.5000000Z ##[error]Process completed with exit code 1.\n"

const stubLog11 = "2026-11-16T20:00:30.0000000Z ok build\n"

// stubJob12 is job 12 of run 900 alone, as the jobs API answers for it.
const stubJob12 = `{"id":12,"name":"test","workflow_name":"ci","run_id":900,"run_attempt":1,"head_branch":"main","status":"completed","conclusion":"failure",
 "html_url":"https://github.com/o/r/actions/runs/900/job/12","started_at":"2026-11-16T20:00:10Z","completed_at":"2026-11-16T20:03:00Z","steps":[]}`

// stubRuns is the completed runs of o/r the stub lists for -gh-since, newest
// first: run 900 (stubJobs) and run 901 (stubJobs901).
const stubRuns = `{"total_count":2,"workflow_runs":[
{"id":900,"name":"ci","head_branch":"main","head_sha":"aaaa","status":"completed","conclusion":"failure","created_at":"2026-11-16T19:59:00Z","run_attempt":1},
{"id":901,"name":"ci","head_branch":"main","head_sha":"bbbb","status":"completed","conclusion":"success","created_at":"2026-11-15T19:59:00Z","run_attempt":1}]}`

// stubWorkflows is the repository's workflows, for a -gh-workflow given by name.
const stubWorkflows = `{"total_count":1,"workflows":[{"id":77,"name":"ci"}]}`

// stubJobs901 is run 901 of o/r: two jobs that passed.
const stubJobs901 = `{"total_count":2,"jobs":[
{"id":21,"name":"lint","workflow_name":"ci","run_id":901,"run_attempt":1,"head_branch":"main","status":"completed","conclusion":"success",
 "html_url":"https://github.com/o/r/actions/runs/901/job/21","started_at":"2026-11-15T20:00:00Z","completed_at":"2026-11-15T20:01:00Z","steps":[]},
{"id":22,"name":"unit","workflow_name":"ci","run_id":901,"run_attempt":1,"head_branch":"main","status":"completed","conclusion":"success",
 "html_url":"https://github.com/o/r/actions/runs/901/job/22","started_at":"2026-11-15T20:00:10Z","completed_at":"2026-11-15T20:02:00Z","steps":[]}]}`

// withStubGH puts a gh on PATH that answers run 900's job list, job 12's
// record and the job logs from files (log<id>.txt); it also lists the runs
// (runs.json, for the runs and the workflow's runs requests), the workflows
// (workflows.json) and run 901's jobs (jobs901.json, logs of jobs 21 and 22);
// any other call fails.
// files replaces the default files (jobs.json, job12.json, log11.txt,
// log12.txt) or adds others (log13.txt, say); an empty body removes one, so a
// request for it fails as a missing log does. A file ratelimit<id> makes the
// request for that job's log fail as GitHub's rate limit does; a file
// hold<id> makes it touch held<id> and wait (up to 10s) for a file release.
// A run's artifact list is artifacts<run>.json, else empty (ratelimitlist<run>
// makes it fail as the rate limit does), and an artifact's zip artifact<id>.zip,
// or the bytes a Range header names (all of it with a file norange).
// Each request's path is appended to <dir>/calls, and a range on a line of its
// own. It returns the environment to
// run loghorn with, and the stub's directory.
func withStubGH(t *testing.T, files map[string]string) ([]string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stub gh is a shell script")
	}
	dir := t.TempDir()
	all := map[string]string{"jobs.json": stubJobs, "job12.json": stubJob12, "log11.txt": stubLog11, "log12.txt": stubLog12,
		"runs.json": stubRuns, "workflows.json": stubWorkflows, "jobs901.json": stubJobs901,
		"log21.txt": "2026-11-15T20:00:30.0000000Z ok lint\n", "log22.txt": "2026-11-15T20:00:40.0000000Z ok unit\n"}
	for name, body := range files {
		all[name] = body
	}
	for name, body := range all {
		if body == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
range=
for a; do last=$a; case "$a" in "Range: bytes="*) range=${a#Range: bytes=} ;; esac; done
d=$(dirname "$0")
echo "$last" >> "$d/calls"
case "$last" in
  *"/actions/runs/900/jobs?"*) cat "$d/jobs.json" ;;
  *"/actions/runs/901/jobs?"*) cat "$d/jobs901.json" ;;
  *"/actions/runs?"*|*"/actions/workflows/"*"/runs?"*) cat "$d/runs.json" ;;
  *"/actions/workflows?"*) cat "$d/workflows.json" ;;
  *"/actions/jobs/"*"/logs")
    id=${last%/logs}; id=${id##*/}
    if [ -f "$d/ratelimit$id" ]; then echo "API rate limit exceeded for user ID 1. (HTTP 403)" >&2; exit 1; fi
    if [ -f "$d/hold$id" ]; then touch "$d/held$id"; i=0; while [ ! -f "$d/release" ] && [ $i -lt 100 ]; do sleep 0.1; i=$((i+1)); done; fi
    if [ -f "$d/log$id.txt" ]; then cat "$d/log$id.txt"; else echo "HTTP 404: no log $id" >&2; exit 1; fi ;;
  *"/actions/runs/"*"/artifacts?"*)
    id=${last%/artifacts*}; id=${id##*/}
    if [ -f "$d/ratelimitlist$id" ]; then echo "API rate limit exceeded for user ID 1. (HTTP 403)" >&2; exit 1; fi
    if [ -f "$d/artifacts$id.json" ]; then cat "$d/artifacts$id.json"; else echo '{"total_count":0,"artifacts":[]}'; fi ;;
  *"/actions/artifacts/"*"/zip")
    id=${last%/zip}; id=${id##*/}; f="$d/artifact$id.zip"
    if [ -n "$range" ]; then echo "range $range" >> "$d/calls"; fi
    if [ -f "$d/ratelimit$id" ]; then echo "API rate limit exceeded for user ID 1. (HTTP 403)" >&2; exit 1; fi
    if [ ! -f "$f" ]; then echo "HTTP 404: no artifact $id" >&2; exit 1; fi
    if [ -z "$range" ] || [ -f "$d/norange" ]; then cat "$f"; else
      from=${range%-*}; to=${range#*-}
      tail -c +$((from+1)) "$f" | head -c $((to-from+1)); fi ;;
  *"/actions/jobs/12") cat "$d/job12.json" ;;
  *) echo "HTTP 404: unexpected $last" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}, dir
}

// stubCalls counts the requests the stub gh in dir answered (or failed)
// whose path ends with suffix.
func stubCalls(t *testing.T, dir, suffix string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	n := 0
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" && strings.HasSuffix(l, suffix) {
			n++
		}
	}
	return n
}

// runWithEnv runs loghorn like runLoghorn, with extra environment entries
// (later entries win) and stdin from /dev/null.
func runWithEnv(t *testing.T, env []string, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := loghornCmd(t, ctx, t.TempDir(), args...)
	cmd.Env = append(cmd.Env, env...)
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	cmd.Stdin = devNull
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("loghorn %q timed out; stderr:\n%s", args, stderr.String())
	}
	if cmd.ProcessState == nil {
		t.Fatalf("running loghorn %q: %v", args, err)
	}
	return result{stdout: stdout.String(), stderr: stderr.String(), code: cmd.ProcessState.ExitCode()}
}

// ghTemp runs 'loghorn import -temp <args> -- loghorn query -sql -tests
// <sql>' with the stub's env: the query reads the temporary store.
// A GitHub import's records are test data (gh.job_id, gh.run_attempt), so a
// check on a view must count both modes.
func ghTemp(t *testing.T, env []string, sql string, args ...string) result {
	t.Helper()
	argv := append(append([]string{"import", "-temp"}, args...), "--", buildLoghorn(t), "query", "-sql", sql, "-tests")
	return runWithEnv(t, env, argv...)
}

// ghTempOnly runs 'loghorn import -temp <args> -- true': for what import
// itself prints and fetches.
func ghTempOnly(t *testing.T, env []string, args ...string) result {
	t.Helper()
	return runWithEnv(t, env, append(append([]string{"import", "-temp"}, args...), "--", "true")...)
}

// -gh-trace builds the run's spans, with the failed step's error lines,
// reading only the failed job's log.
func TestGHTraceTemp(t *testing.T) {
	env, dir := withStubGH(t, nil)
	r := ghTemp(t, env, "SELECT name, status FROM spans WHERE status = 'error' ORDER BY name",
		"-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "go test\terror") {
		t.Errorf("stdout %q, want the failed step", r.stdout)
	}
	if !strings.Contains(r.stderr, "loghorn: run 900 as a trace: 7 spans") || !strings.Contains(r.stderr, "kept 2 error or warning lines from 1 job log (2 lines") {
		t.Errorf("stderr %q", r.stderr)
	}
	if n := stubCalls(t, dir, "/jobs/11/logs"); n != 0 {
		t.Errorf("a passing job's log was fetched %d times", n)
	}
}

// -gh-all-jobs reads every job, each announced, each record tagged with its
// job.
func TestGHAllJobsTemp(t *testing.T) {
	env, _ := withStubGH(t, nil)
	r := ghTemp(t, env, `SELECT loghorn.attr(attributes, 'gh.job') AS job, loghorn.attr(attributes, 'gh.job_id') AS id, count(*) AS n FROM logs GROUP BY ALL ORDER BY job`,
		"-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-all-jobs")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	for _, want := range []string{"reading all of them", `loghorn: job 11 "build" (38 B)`, `loghorn: job 12 "test" (`, "loghorn: read 2 job logs ("} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, r.stderr)
		}
	}
	if want := "job\tid\tn\nbuild\t11\t1\ntest\t12\t2\n"; r.stdout != want {
		t.Errorf("stdout %q, want %q", r.stdout, want)
	}
}

// -gh-trace with -gh-all-jobs puts the run's spans and its jobs' log lines
// in one app, the repository's name.
func TestGHTraceSharesTheApp(t *testing.T) {
	env, _ := withStubGH(t, nil)
	r := ghTemp(t, env, "SELECT 'log' AS src, app_key, count(*) AS n FROM logs GROUP BY ALL UNION ALL SELECT 'span', app_key, count(*) FROM spans GROUP BY ALL ORDER BY src",
		"-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace", "-gh-all-jobs")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if want := "src\tapp_key\tn\nlog\tr\t3\nspan\tr\t7\n"; r.stdout != want {
		t.Errorf("stdout %q, want %q", r.stdout, want)
	}
}

// A failed job whose log can't be fetched is warned about once and not
// fetched again for -gh-all-jobs; the rest are still read.
func TestGHTraceAllJobsUnfetchableLog(t *testing.T) {
	env, dir := withStubGH(t, map[string]string{"log12.txt": ""})
	r := ghTempOnly(t, env, "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace", "-gh-all-jobs")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if n := strings.Count(r.stderr, "skipping job 12"); n != 1 {
		t.Errorf("job 12 warned about %d times, want once: %q", n, r.stderr)
	}
	if n := stubCalls(t, dir, "/jobs/12/logs"); n != 1 {
		t.Errorf("job 12's log fetched %d times, want once", n)
	}
	if !strings.Contains(r.stderr, `loghorn: job 11 "build" (38 B)`) {
		t.Errorf("job 11 wasn't read: %q", r.stderr)
	}
}

// With no log fetchable, -gh-all-jobs fails.
func TestGHAllJobsNoLogFetchable(t *testing.T) {
	env, _ := withStubGH(t, map[string]string{"log11.txt": "", "log12.txt": ""})
	r := ghTempOnly(t, env, "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-all-jobs")
	if r.code != 1 || !strings.Contains(r.stderr, "no job log of run 900 could be fetched") {
		t.Errorf("code %d stderr %q", r.code, r.stderr)
	}
}

// A run none of whose jobs ran has no trace.
func TestGHTraceAllJobsSkipped(t *testing.T) {
	env, _ := withStubGH(t, map[string]string{"jobs.json": `{"total_count":1,"jobs":[{"id":11,"name":"build","run_id":900,"conclusion":"skipped","html_url":"https://github.com/o/r/actions/runs/900/job/11"}]}`})
	r := ghTempOnly(t, env, "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace")
	if r.code != 1 || !strings.Contains(r.stderr, "no job of run 900 ran") {
		t.Errorf("code %d stderr %q", r.code, r.stderr)
	}
}

// bigLog is a job log of about 1.1 MB, past a -gh-max-mb of 1.
var bigLog = strings.Repeat("2026-11-16T20:00:30.0000000Z filler line of a large log\n", 20000)

// -gh-max-mb stops -gh-all-jobs once the logs downloaded reach it (here at
// once, with a limit below the first log).
func TestGHMaxMB(t *testing.T) {
	env, dir := withStubGH(t, map[string]string{"log11.txt": bigLog})
	r := ghTempOnly(t, env, "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-all-jobs", "-gh-max-mb", "1")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if !strings.Contains(r.stderr, "1 job log not read: 1.1 MB of job logs were downloaded, the -gh-max-mb limit") {
		t.Errorf("stderr %q", r.stderr)
	}
	if n := stubCalls(t, dir, "/jobs/12/logs"); n != 0 {
		t.Errorf("job 12's log was fetched past the limit")
	}
}

// -gh-max-mb needs -gh-run or -gh-since, and refuses a value
// whose bytes overflow an int (issue #29).
func TestGHMaxMBUsage(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-gh-job", "12", "-gh-max-mb", "5"}, "-gh-max-mb needs -gh-run or -gh-since"},
		{[]string{"-temp", "-gh-run", "900", "-gh-trace", "-gh-max-mb", "-1", "--", "true"}, "-gh-max-mb wants 0 (no limit) to"},
		{[]string{"-temp", "-gh-run", "900", "-gh-trace", "-gh-max-mb", "9000000000000", "--", "true"}, "-gh-max-mb wants 0 (no limit) to"},
	} {
		code, stderr := runImport(c.args...)
		if code != 2 || !strings.Contains(stderr, c.want) {
			t.Errorf("%q: code %d stderr %q, want 2 and %q", c.args, code, stderr, c.want)
		}
	}
}

// -gh-max-mb bounds -gh-trace's downloads too (issue #29): once it is
// reached, the other failed jobs' logs aren't downloaded, and their spans
// carry no error lines.
func TestGHTraceMaxMB(t *testing.T) {
	jobs := strings.Replace(stubJobs, `"conclusion":"success",`, `"conclusion":"failure",`, 1) // job 11 failed too
	env, dir := withStubGH(t, map[string]string{"jobs.json": jobs, "log11.txt": bigLog})
	r := ghTempOnly(t, env, "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace", "-gh-max-mb", "1")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if !strings.Contains(r.stderr, "the trace has no error lines for 1 failed job: 1.1 MB of job logs were downloaded, the -gh-max-mb limit") {
		t.Errorf("stderr %q", r.stderr)
	}
	if n := stubCalls(t, dir, "/jobs/12/logs"); n != 0 {
		t.Errorf("job 12's log was fetched past the limit")
	}

	// With 0 there is no limit.
	r = ghTempOnly(t, env, "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace", "-gh-max-mb", "0")
	if r.code != 0 || strings.Contains(r.stderr, "-gh-max-mb limit") {
		t.Errorf("-gh-max-mb 0: code %d stderr %q", r.code, r.stderr)
	}
	if n := stubCalls(t, dir, "/jobs/12/logs"); n != 1 {
		t.Errorf("with no limit, job 12's log fetched %d times, want once", n)
	}
}

// With -gh-trace -gh-all-jobs one limit counts the trace's downloads and the
// rest: a log the trace kept is still read, but nothing more is downloaded.
func TestGHTraceAllJobsShareTheLimit(t *testing.T) {
	env, dir := withStubGH(t, map[string]string{"log12.txt": stubLog12 + bigLog})
	r := ghTempOnly(t, env, "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace", "-gh-all-jobs", "-gh-max-mb", "1")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	for _, want := range []string{`loghorn: job 12 "test" (`, "1 job log not read", "loghorn: read 1 job log ("} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, r.stderr)
		}
	}
	if n := stubCalls(t, dir, "/jobs/11/logs"); n != 0 {
		t.Errorf("job 11's log was fetched past the limit")
	}
	if n := stubCalls(t, dir, "/jobs/12/logs"); n != 1 {
		t.Errorf("job 12's log fetched %d times, want once", n)
	}
}

// A failed job's log past maxHeldLogBytes isn't kept from the trace; it is
// fetched again at its turn.
func TestGHTraceRefetchesPastTheHeldLimit(t *testing.T) {
	env, dir := withStubGH(t, nil)
	t.Setenv("PATH", strings.TrimPrefix(env[0], "PATH="))
	old := maxHeldLogBytes
	maxHeldLogBytes = 10 // below log12's size
	t.Cleanup(func() { maxHeldLogBytes = old })
	_, jobs := runJobs("https://github.com/o/r/actions/runs/900", io.Discard)
	run := ghjob.RunRef{Repo: "o/r", Run: "900"}
	budget := &ghBudget{}
	logs, _, _ := fetchGHTrace(run, jobs, true, budget, "r", io.Discard)
	for i := range logs {
		if _, ok := logs[i].take(); !ok {
			t.Fatalf("log %s not read", logs[i].id)
		}
	}
	if n := stubCalls(t, dir, "/jobs/12/logs"); n != 2 {
		t.Errorf("job 12's log fetched %d times, want 2 (trace, then read)", n)
	}
	// -gh-max-mb counts every download, the second fetch of job 12 too.
	if want := 2*len(stubLog12) + len(stubLog11); budget.used != want {
		t.Errorf("budget counted %d bytes, want %d", budget.used, want)
	}

	maxHeldLogBytes = 1 << 20
	if err := os.Remove(filepath.Join(dir, "calls")); err != nil {
		t.Fatal(err)
	}
	logs, _, _ = fetchGHTrace(run, jobs, true, nil, "r", io.Discard)
	for i := range logs {
		logs[i].take()
	}
	if n := stubCalls(t, dir, "/jobs/12/logs"); n != 1 {
		t.Errorf("under the limit, job 12's log fetched %d times, want once", n)
	}
}

// A single job (D-040) is stored as github-actions records, with GitHub's
// markers and, in a failed job, Go's failure lines as severities, and the
// step group.
func TestGHJobTemp(t *testing.T) {
	log := "2026-11-16T20:00:15.0000000Z ##[group]Run go test ./...\n" +
		"2026-11-16T20:00:16.0000000Z panic: boom\n" +
		"2026-11-16T20:00:17.0000000Z ##[endgroup]\n" +
		"2026-11-16T20:02:59.5000000Z ##[error]Process completed with exit code 1.\n" +
		"2026-11-16T20:02:59.6000000Z ##[warning]cache not saved\n"
	env, _ := withStubGH(t, map[string]string{"log12.txt": log})
	r := ghTemp(t, env, `SELECT count(*) AS n,
	count(*) FILTER (WHERE severity_number = 17) AS e,
	count(*) FILTER (WHERE severity_number = 13) AS w,
	count(*) FILTER (WHERE loghorn.attr(attributes, 'gh.group') = 'Run go test ./...') AS g,
	count(*) FILTER (WHERE loghorn.attr(attributes, 'labels.schema') = 'github-actions') AS s,
	count(*) FILTER (WHERE loghorn.attr(attributes, 'gh.job_id') = '12') AS j,
	min(app_key) AS app FROM logs`, "-gh-job", "https://github.com/o/r/actions/runs/900/job/12")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if want := "n\te\tw\tg\ts\tj\tapp\n3\t2\t1\t1\t3\t3\tr\n"; r.stdout != want {
		t.Errorf("stdout %q, want %q", r.stdout, want)
	}
	if want := "loghorn: loaded 3 records from job 12, as test data (add -tests to query them)"; !strings.Contains(r.stderr, want) {
		t.Errorf("stderr %q lacks %q", r.stderr, want)
	}
}

// stubJobsAttempt2 is run 900 listed again after "re-run failed jobs": job 11
// carried over from attempt 1, and "test" re-run in attempt 2 as job 13.
const stubJobsAttempt2 = `{"total_count":2,"jobs":[
{"id":11,"name":"build","workflow_name":"ci","run_id":900,"run_attempt":1,"head_branch":"main","status":"completed","conclusion":"success",
 "html_url":"https://github.com/o/r/actions/runs/900/job/11","started_at":"2026-11-16T20:00:00Z","completed_at":"2026-11-16T20:01:00Z",
 "steps":[{"number":1,"name":"Set up job","status":"completed","conclusion":"success","started_at":"2026-11-16T20:00:00Z","completed_at":"2026-11-16T20:00:05Z"},
          {"number":2,"name":"go build","status":"completed","conclusion":"success","started_at":"2026-11-16T20:00:05Z","completed_at":"2026-11-16T20:01:00Z"}]},
{"id":13,"name":"test","workflow_name":"ci","run_id":900,"run_attempt":2,"head_branch":"main","status":"completed","conclusion":"success",
 "html_url":"https://github.com/o/r/actions/runs/900/job/13","started_at":"2026-11-16T21:00:00Z","completed_at":"2026-11-16T21:02:00Z",
 "steps":[{"number":1,"name":"go test","status":"completed","conclusion":"success","started_at":"2026-11-16T21:00:00Z","completed_at":"2026-11-16T21:02:00Z"}]}]}`

const stubLog13 = "2026-11-16T21:00:30.0000000Z ok test\n"

// stubJobsRunning is run 900 while job 12 "test" still runs.
var stubJobsRunning = strings.Replace(stubJobs,
	`"status":"completed","conclusion":"failure",
 "html_url":"https://github.com/o/r/actions/runs/900/job/12","started_at":"2026-11-16T20:00:10Z","completed_at":"2026-11-16T20:03:00Z",`,
	`"status":"in_progress","conclusion":null,
 "html_url":"https://github.com/o/r/actions/runs/900/job/12","started_at":"2026-11-16T20:00:10Z","completed_at":null,`, 1)

// stubJobsNeverStarted is run 900 with job 12 cancelled while queued: it
// completed without ever starting.
var stubJobsNeverStarted = strings.Replace(stubJobs,
	`"status":"completed","conclusion":"failure",
 "html_url":"https://github.com/o/r/actions/runs/900/job/12","started_at":"2026-11-16T20:00:10Z","completed_at":"2026-11-16T20:03:00Z",`,
	`"status":"completed","conclusion":"cancelled",
 "html_url":"https://github.com/o/r/actions/runs/900/job/12","started_at":null,"completed_at":"2026-11-16T20:03:00Z",`, 1)
