package ghjob

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// stubRunsGH puts a gh on PATH that answers every request by the file named
// for it: runs-page<N>.json for a runs list, workflows.json for the workflow
// list, and fails with fail.txt's text when that file exists. Each request's
// last argument is appended to <dir>/calls.
func stubRunsGH(t *testing.T, files map[string]string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stub gh is a shell script")
	}
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
for a; do last=$a; done
d=$(dirname "$0")
echo "$last" >> "$d/calls"
if [ -f "$d/fail.txt" ]; then cat "$d/fail.txt" >&2; exit 1; fi
case "$last" in
  *"/actions/workflows?"*) cat "$d/workflows.json" ;;
  *"/runs?"*) p=${last##*page=}; p=${p%%&*}; cat "$d/runs-page$p.json" ;;
  *) echo "HTTP 404: unexpected $last" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func stubCallList(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(b))
}

var testSince = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

func TestRunsPathsAndQuery(t *testing.T) {
	dir := stubRunsGH(t, map[string]string{"runs-page1.json": `{"total_count":2,"workflow_runs":[
	  {"id":2,"name":"CI","head_branch":"main","head_sha":"b","status":"completed","conclusion":"success","created_at":"2026-12-18T00:00:00Z","run_attempt":2},
	  {"id":1,"name":"CI\u001b[31m","head_branch":"main","head_sha":"a","status":"completed","conclusion":"failure","created_at":"2026-12-17T11:00:00Z","run_attempt":1}]}`})
	runs, err := Runs(RunFilter{Repo: "o/r", Since: testSince, Workflow: "ci.yml", Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	want := "repos/o/r/actions/workflows/ci.yml/runs?created=>=2026-12-17T10:00:00Z&status=completed&per_page=100&page=1&branch=main"
	if got := stubCallList(t, dir); len(got) != 1 || got[0] != want {
		t.Fatalf("calls = %v, want [%s]", got, want)
	}
	if len(runs) != 2 || runs[0].ID != 2 || runs[0].Attempt != 2 || runs[1].Name != "CI" {
		t.Fatalf("runs = %+v", runs)
	}
	if strings.ContainsRune(runs[1].Name, 0x1b) {
		t.Fatalf("name keeps an escape: %q", runs[1].Name)
	}
	if ref := (RunFilter{Repo: "o/r", Host: "h"}).RunRef(7); ref != (RunRef{Host: "h", Repo: "o/r", Run: "7"}) {
		t.Fatalf("RunRef = %+v", ref)
	}
}

func TestRunsNoWorkflowUsesRepoRuns(t *testing.T) {
	dir := stubRunsGH(t, map[string]string{"runs-page1.json": `{"total_count":0,"workflow_runs":[]}`})
	if _, err := Runs(RunFilter{Repo: "o/r", Since: testSince}); err != nil {
		t.Fatal(err)
	}
	want := "repos/o/r/actions/runs?created=>=2026-12-17T10:00:00Z&status=completed&per_page=100&page=1"
	if got := stubCallList(t, dir); len(got) != 1 || got[0] != want {
		t.Fatalf("calls = %v, want [%s]", got, want)
	}
}

func TestRunsWorkflowByName(t *testing.T) {
	dir := stubRunsGH(t, map[string]string{
		"workflows.json":  `{"workflows":[{"id":77,"name":"CI"},{"id":78,"name":"Release"}]}`,
		"runs-page1.json": `{"total_count":0,"workflow_runs":[]}`,
	})
	if _, err := Runs(RunFilter{Repo: "o/r", Since: testSince, Workflow: "ci"}); err != nil {
		t.Fatal(err)
	}
	calls := stubCallList(t, dir)
	if len(calls) != 2 || calls[0] != "repos/o/r/actions/workflows?per_page=100" ||
		!strings.HasPrefix(calls[1], "repos/o/r/actions/workflows/77/runs?") {
		t.Fatalf("calls = %v", calls)
	}
	_, err := Runs(RunFilter{Repo: "o/r", Since: testSince, Workflow: "nope"})
	if err == nil || !strings.Contains(err.Error(), "CI") || !strings.Contains(err.Error(), "Release") {
		t.Fatalf("unknown name error = %v, want the available names", err)
	}
}

func TestRunsCut(t *testing.T) {
	files := map[string]string{}
	id := 0
	for page := 1; page <= 10; page++ {
		var rs []string
		for i := 0; i < 100; i++ {
			id++
			rs = append(rs, fmt.Sprintf(`{"id":%d,"name":"CI","status":"completed"}`, id))
		}
		files[fmt.Sprintf("runs-page%d.json", page)] = `{"total_count":1500,"workflow_runs":[` + strings.Join(rs, ",") + `]}`
	}
	dir := stubRunsGH(t, files)
	runs, err := Runs(RunFilter{Repo: "o/r", Since: testSince})
	if !errors.Is(err, ErrRunListCut) || len(runs) != 1000 {
		t.Fatalf("got %d runs, err %v; want 1000 and ErrRunListCut", len(runs), err)
	}
	if n := len(stubCallList(t, dir)); n != 10 {
		t.Fatalf("%d requests, want 10", n)
	}
}

func TestRateLimited(t *testing.T) {
	stubRunsGH(t, map[string]string{"fail.txt": "gh: API rate limit exceeded (HTTP 403)\n"})
	_, err := Runs(RunFilter{Repo: "o/r", Since: testSince})
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	if !rateLimited("HTTP 429: secondary rate limit") || rateLimited("HTTP 404: Not Found") || rateLimited("HTTP 403: Resource not accessible") {
		t.Fatal("rateLimited rule is wrong")
	}
}
