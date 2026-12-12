package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/testtmp"
)

// uiRun runs ui -print against serve's socket at path, from cwd.
func uiRun(t *testing.T, path, cwd string) (int, string, string) {
	t.Helper()
	t.Setenv("LOGHORN_SOCKET", path)
	var out, errb bytes.Buffer
	code := runUI(true, false, cliEnv{stdout: &out, stderr: &errb}, cwd)
	return code, out.String(), errb.String()
}

func TestUIPrintInRepo(t *testing.T) {
	f := newFakeServe(t)
	dir := namedRepo(t, "shop", "fix-bids")
	code, out, errs := uiRun(t, f.path, dir)
	want := "http://127.0.0.1:4380/?app=shop&branch=fix-bids\n"
	if code != 0 || out != want || errs != "" {
		t.Errorf("exit %d, out %q, want %q; stderr %q", code, out, want, errs)
	}
	// Nothing from the checkout yet: a note names the app opened.
	f.step = "none"
	if code, _, errs := uiRun(t, f.path, dir); code != 0 || !strings.Contains(errs, "nothing from this checkout yet; opening shop") {
		t.Errorf("step none: exit %d, stderr %q", code, errs)
	}
}

func TestUIPrintOutsideRepo(t *testing.T) {
	f := newFakeServe(t)
	code, out, _ := uiRun(t, f.path, nonGitDir(t))
	if code != 0 || out != "http://127.0.0.1:4380/\n" || len(f.locates()) != 0 {
		t.Errorf("exit %d, out %q, locates %v", code, out, f.locates())
	}
}

func TestUILocateFailureFallsBack(t *testing.T) {
	f := newFakeServe(t)
	f.locateStatus = 404
	code, out, errs := uiRun(t, f.path, namedRepo(t, "shop", "main"))
	if code != 0 || out != "http://127.0.0.1:4380/\n" || !strings.Contains(errs, "without a focus") {
		t.Errorf("exit %d, out %q, stderr %q", code, out, errs)
	}
}

func TestUIServeDownInRepo(t *testing.T) {
	path := noSocket()
	code, out, errs := uiRun(t, path, namedRepo(t, "shop", "main"))
	if code != 1 || out != "" || !strings.Contains(errs, downMessage(path)) {
		t.Errorf("exit %d, out %q, stderr %q", code, out, errs)
	}
}

// nonGitDir is an existing directory outside any repository.
func nonGitDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp(testtmp.Root(), "nogit")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// TestUIHelp: ui's help names the app, the environment and the worktree, and
// no machine or runs.
func TestUIHelp(t *testing.T) {
	if !strings.Contains(uiUsage, "its app, its environment,\nthis worktree.") {
		t.Errorf("ui help:\n%s", uiUsage)
	}
	for _, bad := range []string{"this machine", "all runs"} {
		if strings.Contains(uiUsage, bad) {
			t.Errorf("ui help still says %q", bad)
		}
	}
}

// TestUITests: ui -tests asks locate for the test-mode focus and opens a
// page URL in test mode; outside git it opens the page in test mode alone.
func TestUITests(t *testing.T) {
	f := newFakeServe(t)
	dir := namedRepo(t, "shop", "fix-bids")
	t.Setenv("LOGHORN_SOCKET", f.path)
	var out, errb bytes.Buffer
	code := runUI(true, true, cliEnv{stdout: &out, stderr: &errb}, dir)
	want := "http://127.0.0.1:4380/?app=shop&branch=fix-bids&mode=tests\n"
	if code != 0 || out.String() != want {
		t.Errorf("exit %d, out %q, want %q; stderr %q", code, out.String(), want, errb.String())
	}
	if ls := f.locates(); len(ls) != 1 || ls[0].Get("tests") != "1" {
		t.Errorf("locates %v", ls)
	}
	out.Reset()
	code = runUI(true, true, cliEnv{stdout: &out, stderr: &errb}, nonGitDir(t))
	if code != 0 || out.String() != "http://127.0.0.1:4380/?mode=tests\n" {
		t.Errorf("outside git: exit %d, out %q", code, out.String())
	}
}
