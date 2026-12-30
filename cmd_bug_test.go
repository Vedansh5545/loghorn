package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/crash"
	"github.com/jimbeveridge/loghorn/internal/sock"
)

// writeCrash leaves a crashed serve's output in dataDir, as the runtime
// would, with a panic message that must not reach the issue.
func writeCrash(t *testing.T, dataDir string, at time.Time) {
	t.Helper()
	dir := filepath.Join(dataDir, crash.Dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := "panic: open /Users/someone/secret.log: denied\n\ngoroutine 12 [running]:\n" +
		"github.com/jimbeveridge/loghorn/internal/store.(*Store).add(0x1400, {0x2})\n" +
		"\t/Users/someone/code/loghorn/internal/store/store.go:42 +0x1d\n"
	p := filepath.Join(dir, "running-123.out")
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

func stubBrowser(t *testing.T, err error) *string {
	t.Helper()
	var opened string
	prev := openBrowser
	openBrowser = func(u string) error { opened = u; return err }
	t.Cleanup(func() { openBrowser = prev })
	return &opened
}

func issueBody(t *testing.T, u string) (title, body string) {
	t.Helper()
	parsed, err := url.Parse(u)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u, issuesURL+"?") {
		t.Fatalf("URL %s isn't a new issue", u)
	}
	return parsed.Query().Get("title"), parsed.Query().Get("body")
}

func TestBugWithoutACrash(t *testing.T) {
	t.Setenv("LOGHORN_DATA_DIR", t.TempDir())
	t.Setenv("LOGHORN_SOCKET", filepath.Join(t.TempDir(), "none.sock")) // never the real serve
	opened := stubBrowser(t, nil)
	var out, errb bytes.Buffer
	if code := cmdBug(nil, cliEnv{stdout: &out, stderr: &errb}); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	title, body := issueBody(t, *opened)
	if title != "" || !strings.Contains(body, "- loghorn: ") || strings.Contains(body, "Crash") {
		t.Errorf("title %q body:\n%s", title, body)
	}
	if !strings.Contains(out.String(), "nothing is sent") {
		t.Errorf("stdout: %s", out.String())
	}
}

func TestBugCarriesTheStackNotTheMessage(t *testing.T) {
	data := t.TempDir()
	writeCrash(t, data, time.Now().Add(-time.Hour))
	opened := stubBrowser(t, nil)
	var out, errb bytes.Buffer
	if code := cmdBug([]string{"-data", data}, cliEnv{stdout: &out, stderr: &errb}); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	title, body := issueBody(t, *opened)
	if title != "serve crashed: panic" {
		t.Errorf("title %q", title)
	}
	if !strings.Contains(body, "internal/store.(*Store).add\n\tstore.go:42") {
		t.Errorf("body lacks the frame:\n%s", body)
	}
	for _, leak := range []string{"someone", "secret", "0x"} {
		if strings.Contains(title+body, leak) {
			t.Errorf("issue leaks %q:\n%s", leak, body)
		}
	}
	// The local path is for the person at the terminal, not the issue.
	if !strings.Contains(out.String(), filepath.Join(data, crash.Dir)) {
		t.Errorf("stdout doesn't name the full output: %s", out.String())
	}
}

func TestBugPrint(t *testing.T) {
	data := t.TempDir()
	writeCrash(t, data, time.Now())
	opened := stubBrowser(t, nil)
	var out, errb bytes.Buffer
	if code := cmdBug([]string{"-print", "-data", data}, cliEnv{stdout: &out, stderr: &errb}); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if *opened != "" {
		t.Error("-print opened a browser")
	}
	if !strings.Contains(out.String(), "### Crash") || !strings.Contains(out.String(), issuesURL+"?") {
		t.Errorf("stdout:\n%s", out.String())
	}
}

func TestBugBrowserFails(t *testing.T) {
	t.Setenv("LOGHORN_DATA_DIR", t.TempDir())
	t.Setenv("LOGHORN_SOCKET", filepath.Join(t.TempDir(), "none.sock")) // never the real serve
	stubBrowser(t, errors.New("no display"))
	var out, errb bytes.Buffer
	if code := cmdBug(nil, cliEnv{stdout: &out, stderr: &errb}); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errb.String(), issuesURL) {
		t.Errorf("stderr should carry the URL: %s", errb.String())
	}
}

func TestBugIssueFitsAURL(t *testing.T) {
	var s crash.Summary
	s.Headline = "panic: runtime error: index out of range [3] with length 2"
	for range 500 {
		s.Frames = append(s.Frames, crash.Frame{
			Func: "github.com/jimbeveridge/loghorn/internal/some/long/package/path.(*Type).Method",
			File: "file_with_a_long_name.go:1234",
		})
	}
	_, body, u := bugIssue("v1.2.3", &crashInfo{at: time.Now(), summary: s})
	if len(u) > maxIssueURL {
		t.Fatalf("URL is %d bytes", len(u))
	}
	if !strings.Contains(body, "more frames") || !strings.Contains(body, "(*Type).Method") {
		t.Errorf("body:\n%s", body)
	}
}

func TestStatusCrashLine(t *testing.T) {
	data := t.TempDir()
	now := time.Now()
	if got := crashSummary(data, now); got != "" {
		t.Errorf("no crash: %q", got)
	}
	writeCrash(t, data, now.Add(-time.Hour))
	if got := crashSummary(data, now); !strings.Contains(got, "'loghorn bug'") {
		t.Errorf("recent crash: %q", got)
	}
	if got := crashSummary(data, now.Add(8*24*time.Hour)); got != "" {
		t.Errorf("old crash: %q", got)
	}
}

// TestBugReadsServesDataFolder: with no -data, bug reads the folder the
// running serve reports, not $LOGHORN_DATA_DIR (a service may use another).
func TestBugReadsServesDataFolder(t *testing.T) {
	e := newServeEnv(t)
	served := t.TempDir()
	writeCrash(t, served, time.Now().Add(-time.Hour))
	t.Setenv("LOGHORN_DATA_DIR", e.data) // holds no crash
	t.Setenv("LOGHORN_SOCKET", e.socket)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(sock.Session{PID: 7, Started: time.Now(), Version: "test",
			DataDir: served, Socket: e.socket, Port: 1, OTLPPort: 2})
	})
	l, err := sock.Listen(e.socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })

	var out, errb bytes.Buffer
	if code := cmdBug([]string{"-print"}, cliEnv{stdout: &out, stderr: &errb}); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "### Crash (") {
		t.Errorf("no crash from serve's folder:\n%s", out.String())
	}
}
