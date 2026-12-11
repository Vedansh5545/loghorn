package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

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
		r := runLoghorn(t, t.TempDir(), nil, "-web", flag)
		if want := "loghorn: " + flag + " needs -gh-run"; r.code != 2 || !strings.Contains(r.stderr, want) {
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

// withStubGH puts a gh on PATH that answers run 900's job list and job logs
// from files; any other call fails. With logs11 false, a request for job 11's
// log fails, so a test can check it is never made.
func withStubGH(t *testing.T, logs11 bool) []string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stub gh is a shell script")
	}
	dir := t.TempDir()
	files := map[string]string{"jobs.json": stubJobs, "log12.txt": stubLog12}
	if logs11 {
		files["log11.txt"] = stubLog11
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
for a; do last=$a; done
d=$(dirname "$0")
case "$last" in
  *"/actions/runs/900/jobs?"*) cat "$d/jobs.json" ;;
  *"/actions/jobs/11/logs") cat "$d/log11.txt" ;;
  *"/actions/jobs/12/logs") cat "$d/log12.txt" ;;
  *) echo "HTTP 404: unexpected $last" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}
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
	env := withStubGH(t, false)
	r := runWithEnv(t, env, "-filter", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-trace")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	want := "FAILED test / go test (2m44s, failure)\n    Process completed with exit code 1.\n"
	if r.stdout != want {
		t.Errorf("stdout =\n%s\nwant\n%s", r.stdout, want)
	}
	if !strings.Contains(r.stderr, "loghorn: run 900 as a trace: 7 spans") || !strings.Contains(r.stderr, "kept 1 error or warning line from 1 job log (2 lines") {
		t.Errorf("stderr %q", r.stderr)
	}
	if strings.Contains(r.stderr, "skipping job") {
		t.Errorf("a passing job's log was fetched: %q", r.stderr)
	}
}

// -gh-all-jobs replays every job, each announced before its failures.
func TestGHAllJobsFilter(t *testing.T) {
	env := withStubGH(t, true)
	r := runWithEnv(t, env, "-filter", "-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-all-jobs")
	if r.code != 0 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	for _, want := range []string{"replaying all of them", `loghorn: job 11 "build":`, `loghorn: job 12 "test":`} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, r.stderr)
		}
	}
	if !strings.Contains(r.stdout, "panic: boom") || strings.Contains(r.stdout, "ok build") {
		t.Errorf("stdout %q", r.stdout)
	}
}
