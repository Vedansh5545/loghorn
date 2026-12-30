package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// hereRunCmd runs here against serve's socket at path, from cwd.
func hereRunCmd(t *testing.T, path, cwd string, asJSON bool) (int, string, string) {
	t.Helper()
	t.Setenv("LOGHORN_SOCKET", path)
	var out, errb bytes.Buffer
	code := runHere(asJSON, false, cliEnv{stdout: &out, stderr: &errb}, cwd)
	return code, out.String(), errb.String()
}

func withCands(f *fakeServe) {
	f.cands = []any{map[string]any{
		"app": "shop", "repo": "https://example.com/acme/shop.git", "branch": "main",
		"last": time.Now().Add(-5 * time.Minute).Format(time.RFC3339), "active": true,
	}}
}

func TestHereText(t *testing.T) {
	f := newFakeServe(t)
	f.step = "repo+branch"
	f.env = "local/dev"
	withCands(f)
	dir := namedRepo(t, "shop", "fix-bids")
	code, out, errs := hereRunCmd(t, f.path, dir, false)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	var prefixes []string
	for _, ln := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if ln[0] != ' ' {
			prefixes = append(prefixes, strings.Fields(ln)[0])
		}
	}
	want := []string{"git", "app", "env", "worktree", "match", "others", "url"}
	if strings.Join(prefixes, ",") != strings.Join(want, ",") {
		t.Errorf("lines %v, want %v\n%s", prefixes, want, out)
	}
	for _, s := range []string{
		"app      shop\n",
		"env      local/dev\n",
		"match    repo + branch\n",
		"others   main · shop (active 5m ago)\n",
		"url      http://127.0.0.1:4380/app/shop?env=local/dev&branch=fix-bids\n",
		"         branch fix-bids\n",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q in\n%s", s, out)
		}
	}
	if strings.Contains(out, "host") || strings.Contains(out, "this run") || strings.Contains(out, "runs") {
		t.Errorf("a run line is listed:\n%s", out)
	}
}

func TestHereJSON(t *testing.T) {
	f := newFakeServe(t)
	f.step = "repo+branch"
	withCands(f)
	dir := namedRepo(t, "shop", "fix-bids")
	code, out, errs := hereRunCmd(t, f.path, dir, true)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, k := range []string{"git", "app", "env", "match", "focus", "others", "url"} {
		if _, ok := got[k]; !ok {
			t.Errorf("key %q missing:\n%s", k, out)
		}
	}
	if _, ok := got["thisRun"]; ok {
		t.Errorf("thisRun is still listed:\n%s", out)
	}
	if strings.Contains(string(got["focus"]), `"run"`) {
		t.Errorf("focus has a run: %s", got["focus"])
	}
	var g map[string]any
	_ = json.Unmarshal(got["git"], &g)
	if g["branch"] != "fix-bids" || g["repo"] != nil {
		t.Errorf("git = %v", g)
	}
	var o []any
	if json.Unmarshal(got["others"], &o); len(o) != 1 {
		t.Errorf("others = %s", got["others"])
	}
}

// TestHereTextShowsEnvAndWorktree: a located focus {env, repo, branch} prints
// its environment and worktree, and no host or run line.
func TestHereTextShowsEnvAndWorktree(t *testing.T) {
	f := newFakeServe(t)
	f.step = "repo+branch"
	f.env = "local/dev"
	dir := namedRepo(t, "shop", "main")
	gitIn(t, dir, "remote", "add", "origin", "https://example.com/acme/shop.git")
	_, out, _ := hereRunCmd(t, f.path, dir, false)
	for _, s := range []string{"env      local/dev\n", "worktree main · shop\n"} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q in\n%s", s, out)
		}
	}
	for _, ln := range strings.Split(out, "\n") {
		if strings.HasPrefix(ln, "host") || strings.HasPrefix(ln, "this run") {
			t.Errorf("unexpected line %q", ln)
		}
	}
}

// TestHereNoWorktree: a focus with no branch says so.
func TestHereNoWorktree(t *testing.T) {
	f := newFakeServe(t)
	f.env = "local/dev"
	dir := namedRepo(t, "shop", "main")
	gitIn(t, dir, "checkout", "-q", "--detach")
	_, out, _ := hereRunCmd(t, f.path, dir, false)
	if !strings.Contains(out, "worktree (no worktree)\n") {
		t.Errorf("no worktree line in\n%s", out)
	}
}

// TestHereJSONNoRunsOrHost: -json has app and env, and no host or thisRun.
func TestHereJSONNoRunsOrHost(t *testing.T) {
	f := newFakeServe(t)
	f.env = "local/dev"
	dir := namedRepo(t, "shop", "main")
	_, out, _ := hereRunCmd(t, f.path, dir, true)
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if string(got["app"]) != `"shop"` || string(got["env"]) != `"local/dev"` {
		t.Errorf("app %s env %s", got["app"], got["env"])
	}
	for _, k := range []string{"host", "thisRun"} {
		if _, ok := got[k]; ok {
			t.Errorf("%q is still listed:\n%s", k, out)
		}
	}
}

func TestHereNothingYet(t *testing.T) {
	f := newFakeServe(t)
	f.step = "none"
	dir := namedRepo(t, "shop", "fix-bids")
	_, out, _ := hereRunCmd(t, f.path, dir, false)
	if want := "match    nothing from fix-bids yet\n"; !strings.Contains(out, want) {
		t.Errorf("missing %q in\n%s", want, out)
	}
}

func TestHereOutsideRepo(t *testing.T) {
	f := newFakeServe(t)
	code, out, _ := hereRunCmd(t, f.path, nonGitDir(t), false)
	if code != 0 || !strings.Contains(out, "git      not in a git repo\n") ||
		!strings.Contains(out, "focus    default: most recently active environment, all branches\n") || len(f.locates()) != 0 {
		t.Errorf("exit %d, locates %v, out:\n%s", code, f.locates(), out)
	}
	var tout, terr bytes.Buffer
	runHere(false, true, cliEnv{stdout: &tout, stderr: &terr}, nonGitDir(t))
	if !strings.Contains(tout.String(), "focus    default: most recently active test environment, all branches (tests)\n") {
		t.Errorf("test mode out:\n%s", tout.String())
	}
	_, out, _ = hereRunCmd(t, f.path, nonGitDir(t), true)
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &got); err != nil || string(got["git"]) != "null" || got["thisRun"] != nil {
		t.Errorf("json outside repo: %v\n%s", err, out)
	}
}

func TestHereServeDown(t *testing.T) {
	path := noSocket()
	code, out, errs := hereRunCmd(t, path, namedRepo(t, "shop", "main"), false)
	if code != 1 || out != "" || !strings.Contains(errs, notRunningMessage(path)) {
		t.Errorf("exit %d, out %q, stderr %q", code, out, errs)
	}
}

func TestHereUsageError(t *testing.T) {
	var out, errb bytes.Buffer
	if code := cmdHere([]string{"extra"}, cliEnv{stdout: &out, stderr: &errb}); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
}

// TestHereTests: here -tests shows the test-mode focus: the locate asks for
// it, the app line says (tests), the URL is under /tests and -json has
// "tests": true.
func TestHereTests(t *testing.T) {
	f := newFakeServe(t)
	f.env = "local/dev"
	dir := namedRepo(t, "shop", "fix-bids")
	t.Setenv("LOGHORN_SOCKET", f.path)
	var out, errb bytes.Buffer
	if code := runHere(false, true, cliEnv{stdout: &out, stderr: &errb}, dir); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	for _, s := range []string{"app      shop (tests)\n", "/tests/shop?env=local/dev&branch=fix-bids\n"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("missing %q in\n%s", s, out.String())
		}
	}
	if ls := f.locates(); len(ls) != 1 || ls[0].Get("tests") != "1" {
		t.Errorf("locates %v", ls)
	}
	out.Reset()
	if code := runHere(true, true, cliEnv{stdout: &out, stderr: &errb}, dir); code != 0 {
		t.Fatalf("-json: exit %d, stderr %q", code, errb.String())
	}
	var m struct {
		Tests bool `json:"tests"`
		Focus struct {
			Tests bool `json:"tests"`
		} `json:"focus"`
	}
	if err := json.Unmarshal(out.Bytes(), &m); err != nil || !m.Tests || !m.Focus.Tests {
		t.Errorf("-json %v: %s", err, out.String())
	}
	out.Reset()
	if code := runHere(false, true, cliEnv{stdout: &out, stderr: &errb}, nonGitDir(t)); code != 0 || !strings.Contains(out.String(), "url      http://127.0.0.1:4380/tests\n") {
		t.Errorf("outside git: exit %d\n%s", code, out.String())
	}
}
