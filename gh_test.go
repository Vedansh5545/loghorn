package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/ghtrace"
)

func TestPrintFailures(t *testing.T) {
	var b strings.Builder
	printFailures(&b, []ghtrace.Failure{
		{Job: "test", Step: "go test", Result: "failure", Duration: 164400 * time.Millisecond, Messages: []string{"exit code 1", "second"}},
		{Job: "deploy", Result: "timed_out", Duration: time.Hour},
	})
	want := "FAILED test / go test (2m44s, failure)\n" +
		"    exit code 1\n" +
		"    second\n" +
		"FAILED deploy (1h0m0s, timed_out)\n"
	if b.String() != want {
		t.Errorf("printFailures =\n%s\nwant\n%s", b.String(), want)
	}
}

// A job whose log was already tried and failed is left out of the replay,
// so it isn't fetched or warned about a second time; a job with its log
// in hand needs no fetch.
func TestJobLogsSkipsUnfetchable(t *testing.T) {
	jobs := []ghjob.Job{
		{ID: 1, Name: "a", Conclusion: "failure"},
		{ID: 2, Name: "b", Conclusion: "failure"},
		{ID: 3, Name: "c", Conclusion: "skipped"},
	}
	logs := jobLogs(ghjob.RunRef{Repo: "o/r", Run: "9"}, jobs, map[int64][]byte{2: []byte("log")}, map[int64]bool{1: true}, nil, io.Discard)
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
		r := runLoghorn(t, t.TempDir(), nil, "open", "-gh-job", "5", flag)
		if want := flag + " needs a GitHub Actions run"; r.code != 2 || !strings.Contains(r.stderr, want) {
			t.Errorf("%s: code %d stderr %q, want 2 and %q", flag, r.code, r.stderr, want)
		}
	}
}

// stubJobs is run 900 of o/r: "build" passed, "test" failed in "go test".
const stubJobs = `{"total_count":2,"jobs":[
{"id":11,"name":"build","workflow_name":"ci","run_id":900,"run_attempt":1,"head_branch":"main","status":"completed","conclusion":"success",
 "html_url":"https://github.com/o/r/actions/runs/900/job/11","started_at":"2026-11-16T20:00:00Z","completed_at":"2026-11-16T20:01:00Z",
 "steps":[{"number":1,"name":"Set up job","status":"completed","conclusion":"success","started_at":"2026-11-16T20:00:00Z","completed_at":"2026-11-16T20:00:05Z"},
          {"number":2,"name":"go build","status":"completed","conclusion":"success","started_at":"2026-11-16T20:00:05Z","completed_at":"2026-11-16T20:01:00Z"}]},
{"id":12,"name":"test","workflow_name":"ci","run_id":900,"run_attempt":1,"head_branch":"main","status":"completed","conclusion":"failure",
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

// withStubGH puts a gh on PATH that answers run 900's job list, job 12's
// record and the job logs from files; any other call fails. files replaces
// the default files (jobs.json, job12.json, log11.txt, log12.txt); an empty
// body removes one, so a request for it fails as a missing log does. Each
// request's path is appended to <dir>/calls. It returns the environment to
// run loghorn with, and the stub's directory.
func withStubGH(t *testing.T, files map[string]string) ([]string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stub gh is a shell script")
	}
	dir := t.TempDir()
	all := map[string]string{"jobs.json": stubJobs, "job12.json": stubJob12, "log11.txt": stubLog11, "log12.txt": stubLog12}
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
for a; do last=$a; done
d=$(dirname "$0")
echo "$last" >> "$d/calls"
case "$last" in
  *"/actions/runs/900/jobs?"*) cat "$d/jobs.json" ;;
  *"/actions/jobs/12") cat "$d/job12.json" ;;
  *"/actions/jobs/11/logs") cat "$d/log11.txt" ;;
  *"/actions/jobs/12/logs") cat "$d/log12.txt" ;;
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

// -gh-trace prints the failed step and its error line, reads only the failed
// job's log, and reports the spans it built.
func TestGHTraceFilter(t *testing.T) {
	env, dir := withStubGH(t, nil)
	r := runWithEnv(t, env, "open", "-filter", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	want := "FAILED test / go test (2m44s, failure)\n    panic: boom\n    Process completed with exit code 1.\n"
	if r.stdout != want {
		t.Errorf("stdout =\n%s\nwant\n%s", r.stdout, want)
	}
	if !strings.Contains(r.stderr, "loghorn: run 900 as a trace: 7 spans") || !strings.Contains(r.stderr, "kept 2 error or warning lines from 1 job log (2 lines") {
		t.Errorf("stderr %q", r.stderr)
	}
	if n := stubCalls(t, dir, "/jobs/11/logs"); n != 0 {
		t.Errorf("a passing job's log was fetched %d times", n)
	}
}

// -gh-all-jobs replays every job, each announced before its failures.
func TestGHAllJobsFilter(t *testing.T) {
	env, _ := withStubGH(t, nil)
	r := runWithEnv(t, env, "open", "-filter", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-all-jobs")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	for _, want := range []string{"reading all of them", `loghorn: job 11 "build" (38 B):`, `loghorn: job 12 "test" (`, "loghorn: read 2 job logs ("} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, r.stderr)
		}
	}
	if !strings.Contains(r.stdout, "panic: boom") || strings.Contains(r.stdout, "ok build") {
		t.Errorf("stdout %q", r.stdout)
	}
}

// openView starts loghorn with args and the stub's env, waits for its web
// view, and returns its base URL; the process is stopped when the test ends.
func openView(t *testing.T, env []string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := loghornCmd(t, ctx, t.TempDir(), args...)
	cmd.Env = append(cmd.Env, env...)
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { devNull.Close() })
	cmd.Stdin = devNull
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
	})
	base, seen := "", []string{}
	sc := bufio.NewScanner(stderr)
	for sc.Scan() {
		line := sc.Text()
		seen = append(seen, line)
		if _, url, ok := strings.Cut(line, "web view at "); ok {
			base = strings.TrimSpace(url)
			break
		}
	}
	if base == "" {
		t.Fatalf("no web view address; stderr:\n%s", strings.Join(seen, "\n"))
	}
	go func() { // keep draining, so the process never blocks on stderr
		for sc.Scan() {
		}
	}()
	return base
}

// viewMatches counts the log records of app o/r in the view at base that
// match filters (a JSON list, "" for none).
// viewMatches counts the matches in both modes: a GitHub import's records
// that carry gh.job_id are test data, its other lines app data.
func viewMatches(t *testing.T, base, filters string) int {
	t.Helper()
	return viewMatchesIn(t, base, filters, "") + viewMatchesIn(t, base, filters, `"tests":true`)
}

func viewMatchesIn(t *testing.T, base, filters, focus string) int {
	t.Helper()
	body := `{"source":"log","app":"o/r","range":{"from":"all"},"focus":{` + focus + `}`
	if filters != "" {
		body += `,"filters":` + filters
	}
	body += "}"
	resp, err := http.Post(base+"api/query", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var res struct{ Matched int }
	if resp.StatusCode != http.StatusOK || json.Unmarshal(b, &res) != nil {
		t.Fatalf("query %s = %s %s", body, resp.Status, b)
	}
	return res.Matched
}

// In the view, -gh-trace with -gh-all-jobs puts the run's spans and its
// jobs' log lines in one app, the repository.
func TestGHTraceViewSharesTheRepoApp(t *testing.T) {
	env, _ := withStubGH(t, nil)
	base := openView(t, env, "open", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace", "-gh-all-jobs")

	type apps struct {
		Apps []struct {
			Key   string `json:"key"`
			Count int    `json:"count"`
		} `json:"apps"`
	}
	get := func(source string) apps {
		t.Helper()
		resp, err := http.Get(base + "api/apps?source=" + source + "&tests=1&from=2026-11-16T00:00:00Z&to=2026-11-17T00:00:00Z")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("/api/apps?source=%s: %s", source, resp.Status)
		}
		var a apps
		if err := json.NewDecoder(resp.Body).Decode(&a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	for _, source := range []string{"log", "otel"} {
		a := get(source)
		if len(a.Apps) != 1 || a.Apps[0].Key != "o/r" || a.Apps[0].Count == 0 {
			t.Errorf("source %s apps = %+v, want only o/r", source, a.Apps)
		}
	}
	if a := get("otel"); len(a.Apps) == 1 && a.Apps[0].Count != 7 {
		t.Errorf("spans = %d, want 7", a.Apps[0].Count)
	}
	resp, err := http.Get(base + "api/session")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var session struct{ Mode string }
	if err := json.NewDecoder(resp.Body).Decode(&session); err != nil || session.Mode != "gh-run" {
		t.Errorf("session mode = %q (%v), want gh-run", session.Mode, err)
	}
}

// A failed job whose log can't be fetched is warned about once and not
// fetched again for -gh-all-jobs; the rest are still read.
func TestGHTraceAllJobsUnfetchableLog(t *testing.T) {
	env, dir := withStubGH(t, map[string]string{"log12.txt": ""})
	r := runWithEnv(t, env, "open", "-filter", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace", "-gh-all-jobs")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if n := strings.Count(r.stderr, "skipping job 12"); n != 1 {
		t.Errorf("job 12 warned about %d times, want once: %q", n, r.stderr)
	}
	if n := stubCalls(t, dir, "/jobs/12/logs"); n != 1 {
		t.Errorf("job 12's log fetched %d times, want once", n)
	}
	if !strings.Contains(r.stderr, `loghorn: job 11 "build" (38 B):`) {
		t.Errorf("job 11 wasn't read: %q", r.stderr)
	}
}

// With no log fetchable, -gh-all-jobs fails.
func TestGHAllJobsNoLogFetchable(t *testing.T) {
	env, _ := withStubGH(t, map[string]string{"log11.txt": "", "log12.txt": ""})
	r := runWithEnv(t, env, "open", "-filter", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-all-jobs")
	if r.code != 1 || !strings.Contains(r.stderr, "no job log of run 900 could be fetched") {
		t.Errorf("code %d stderr %q", r.code, r.stderr)
	}
}

// A run none of whose jobs ran has no trace.
func TestGHTraceAllJobsSkipped(t *testing.T) {
	env, _ := withStubGH(t, map[string]string{"jobs.json": `{"total_count":1,"jobs":[{"id":11,"name":"build","run_id":900,"conclusion":"skipped","html_url":"https://github.com/o/r/actions/runs/900/job/11"}]}`})
	r := runWithEnv(t, env, "open", "-filter", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace")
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
	r := runWithEnv(t, env, "open", "-filter", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-all-jobs", "-gh-max-mb", "1")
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

// -gh-max-mb needs -gh-all-jobs or -gh-trace, and refuses a value whose
// bytes overflow an int (issue #29).
func TestGHMaxMBUsage(t *testing.T) {
	env, _ := withStubGH(t, nil)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-gh-max-mb", "5"}, "-gh-max-mb needs -gh-all-jobs or -gh-trace"},
		{[]string{"-gh-trace", "-gh-max-mb", "-1"}, "-gh-max-mb wants 0 (no limit) to"},
		{[]string{"-gh-trace", "-gh-max-mb", "9000000000000"}, "-gh-max-mb wants 0 (no limit) to"},
	} {
		r := runWithEnv(t, env, append([]string{"open", "-filter", "-gh-run", "900"}, c.args...)...)
		if r.code != 2 || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%q: code %d stderr %q, want 2 and %q", c.args, r.code, r.stderr, c.want)
		}
	}
}

// -gh-max-mb bounds -gh-trace's downloads too (issue #29): once it is
// reached, the other failed jobs' logs aren't downloaded, and their spans
// carry no error lines.
func TestGHTraceMaxMB(t *testing.T) {
	jobs := strings.Replace(stubJobs, `"conclusion":"success",`, `"conclusion":"failure",`, 1) // job 11 failed too
	env, dir := withStubGH(t, map[string]string{"jobs.json": jobs, "log11.txt": bigLog})
	r := runWithEnv(t, env, "open", "-filter", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace", "-gh-max-mb", "1")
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
	r = runWithEnv(t, env, "open", "-filter", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace", "-gh-max-mb", "0")
	if r.code != 0 || strings.Contains(r.stderr, "-gh-max-mb limit") || !strings.Contains(r.stdout, "panic: boom") {
		t.Errorf("-gh-max-mb 0: code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
}

// With -gh-trace -gh-all-jobs one limit counts the trace's downloads and the
// rest: a log the trace kept is still read, but nothing more is downloaded.
func TestGHTraceAllJobsShareTheLimit(t *testing.T) {
	env, dir := withStubGH(t, map[string]string{"log12.txt": stubLog12 + bigLog})
	r := runWithEnv(t, env, "open", "-filter", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace", "-gh-all-jobs", "-gh-max-mb", "1")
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

// -filter on a GitHub job's log prints GitHub's ##[error] lines and, in a
// failed job, Go's failure lines, which its general rule misses (issue #25);
// another tool's FAIL and an indented subtest's are left out.
func TestGHJobFilterPrintsFailureLines(t *testing.T) {
	log := "2026-11-16T20:00:15.0000000Z ##[group]Run go test ./...\n" +
		"2026-11-16T20:00:16.0000000Z === RUN   TestX\n" +
		"2026-11-16T20:00:16.1000000Z     --- FAIL: TestX/sub (0.00s)\n" +
		"2026-11-16T20:00:16.2000000Z --- FAIL: TestX (0.00s)\n" +
		"2026-11-16T20:00:16.3000000Z FAIL\n" +
		"2026-11-16T20:00:16.4000000Z FAIL\tgithub.com/o/r/pkg\t1.234s\n" +
		"2026-11-16T20:00:16.5000000Z FAIL src/app.test.js\n" +
		"2026-11-16T20:00:17.0000000Z ##[endgroup]\n" +
		"2026-11-16T20:02:59.5000000Z ##[error]Process completed with exit code 1.\n"
	env, _ := withStubGH(t, map[string]string{"log12.txt": log})
	r := runWithEnv(t, env, "open", "-filter", "-gh-job", "https://github.com/o/r/actions/runs/900/job/12")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	want := "2026-11-16T20:00:16.2000000Z --- FAIL: TestX (0.00s)\n" +
		"2026-11-16T20:00:16.3000000Z FAIL\n" +
		"2026-11-16T20:00:16.4000000Z FAIL github.com/o/r/pkg 1.234s\n" +
		"2026-11-16T20:02:59.5000000Z ##[error]Process completed with exit code 1.\n"
	if r.stdout != want {
		t.Errorf("stdout =\n%s\nwant\n%s", r.stdout, want)
	}
}

// In a job that passed, Go's failure lines aren't failures (a step with
// continue-on-error), so -filter -gh-all-jobs leaves them out; its
// ##[error] lines still print.
func TestGHAllJobsFilterPassingJob(t *testing.T) {
	log := "2026-11-16T20:00:30.0000000Z --- FAIL: TestFlaky (0.00s)\n" +
		"2026-11-16T20:00:31.0000000Z ##[error]lint found 1 problem\n"
	env, _ := withStubGH(t, map[string]string{"log11.txt": log})
	r := runWithEnv(t, env, "open", "-filter", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-all-jobs")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if strings.Contains(r.stdout, "TestFlaky") || !strings.Contains(r.stdout, "##[error]lint found 1 problem") {
		t.Errorf("stdout %q", r.stdout)
	}
	if !strings.Contains(r.stdout, "##[error]Process completed with exit code 1.") {
		t.Errorf("the failed job's ##[error] line is missing: %q", r.stdout)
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
	logs, _, _ := fetchGHTrace(run, jobs, true, budget, io.Discard)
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
	logs, _, _ = fetchGHTrace(run, jobs, true, nil, io.Discard)
	for i := range logs {
		logs[i].take()
	}
	if n := stubCalls(t, dir, "/jobs/12/logs"); n != 1 {
		t.Errorf("under the limit, job 12's log fetched %d times, want once", n)
	}
}

// A single job in the view (D-040) is stored as github-actions records, with
// GitHub's markers and, in a failed job, Go's failure lines as severities,
// the step group, and the repository as the app.
func TestGHJobView(t *testing.T) {
	log := "2026-11-16T20:00:15.0000000Z ##[group]Run go test ./...\n" +
		"2026-11-16T20:00:16.0000000Z panic: boom\n" +
		"2026-11-16T20:00:17.0000000Z ##[endgroup]\n" +
		"2026-11-16T20:02:59.5000000Z ##[error]Process completed with exit code 1.\n" +
		"2026-11-16T20:02:59.6000000Z ##[warning]cache not saved\n"
	env, _ := withStubGH(t, map[string]string{"log12.txt": log})
	base := openView(t, env, "open", "-gh-job", "https://github.com/o/r/actions/runs/900/job/12")
	for filters, want := range map[string]int{
		"": 3,
		`[{"field":"severity","op":"=","values":["ERROR"]}]`:               2,
		`[{"field":"severity","op":"=","values":["WARNING"]}]`:             1,
		`[{"field":"gh.group","op":"=","values":["Run go test ./..."]}]`:   1,
		`[{"field":"labels.schema","op":"=","values":["github-actions"]}]`: 3,
	} {
		if n := viewMatches(t, base, filters); n != want {
			t.Errorf("filters %s: %d records, want %d", filters, n, want)
		}
	}
}

// -filter -view with a run keeps the lines plain text, each tagged with its
// job.
func TestGHAllJobsFilterView(t *testing.T) {
	env, _ := withStubGH(t, nil)
	base := openView(t, env, "open", "-filter", "-view", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-all-jobs")
	for filters, want := range map[string]int{
		`[{"field":"gh.job","op":"=","values":["build"]}]`:                 1,
		`[{"field":"gh.job","op":"=","values":["test"]}]`:                  2,
		`[{"field":"gh.job_id","op":"=","values":["12"]}]`:                 2,
		`[{"field":"labels.schema","op":"=","values":["github-actions"]}]`: 0,
	} {
		if n := viewMatches(t, base, filters); n != want {
			t.Errorf("filters %s: %d records, want %d", filters, n, want)
		}
	}
}
