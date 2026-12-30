package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

// runIn runs the binary in e's environment (extra appended to it) with stdin
// (nil = /dev/null) and returns its output.
func (e serveEnv) runIn(t *testing.T, stdin io.Reader, extra []string, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := e.cmd(t, ctx, args...)
	cmd.Env = append(cmd.Env, extra...)
	cmd.Stdin = stdin
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result{stdout: out.String(), stderr: errb.String(), code: code}
}

// count1 returns the number of records 'query -sql' sees in e's serve.
func (e serveEnv) count1(t *testing.T, tests bool) string {
	t.Helper()
	args := []string{"query", "-sql", "SELECT count(*) AS n FROM logs"}
	if tests {
		args = append(args, "-tests")
	}
	r := e.runIn(t, nil, nil, args...)
	if r.code != 0 {
		t.Fatalf("query: code %d stderr %q", r.code, r.stderr)
	}
	return r.stdout
}

func TestImportFileTwice(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	p := captureFile(t)
	for i := 0; i < 2; i++ {
		r := e.runIn(t, nil, nil, "import", p)
		if r.code != 0 || r.stdout != "" {
			t.Fatalf("import %d: code %d stdout %q stderr %q", i, r.code, r.stdout, r.stderr)
		}
		if !strings.Contains(r.stderr, "loghorn: stored 3 records from capture.json as app capture (import ") || !strings.Contains(r.stderr, "); web view at http://127.0.0.1:") {
			t.Errorf("stderr %q lacks the summary", r.stderr)
		}
	}
	if got := e.count1(t, false); got != "n\n6\n" {
		t.Errorf("app count = %q, want 6 after two imports", got)
	}
	if got := e.count1(t, true); got != "n\n0\n" {
		t.Errorf("test count = %q, want 0", got)
	}
}

func TestImportFileTests(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	r := e.runIn(t, nil, nil, "import", "-tests", captureFile(t))
	if r.code != 0 || r.stdout != "" {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, "stored 3 records from capture.json as test data in app capture (import ") || !strings.Contains(r.stderr, "/tests\n") {
		t.Errorf("stderr %q lacks the test-data summary", r.stderr)
	}
	if got := e.count1(t, true); got != "n\n3\n" {
		t.Errorf("test count = %q, want 3", got)
	}
	if got := e.count1(t, false); got != "n\n0\n" {
		t.Errorf("app count = %q, want 0", got)
	}
}

func TestImportStdin(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	r := e.runIn(t, strings.NewReader(captureLines), nil, "import", "-")
	if r.code != 0 || !strings.Contains(r.stderr, "stored 3 records from stdin as app default (import ") {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if got := e.count1(t, false); got != "n\n3\n" {
		t.Errorf("count = %q", got)
	}
}

func TestImportServeDown(t *testing.T) {
	e := newServeEnv(t)
	// A pipe with a byte in it: the import must leave it unread.
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	if _, err := pw.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	r := e.runIn(t, pr, nil, "import", "-")
	if r.code != 1 || r.stdout != "" {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	lines := strings.Split(strings.TrimRight(r.stderr, "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "loghorn: loghorn serve isn't running (no answer on "+e.socket+")") || !strings.HasSuffix(lines[0], ".") ||
		lines[1] != "Not importing. Start serve, or rerun with -temp for a temporary store that stores nothing." {
		t.Errorf("stderr %q is not the two-line serve-down message", r.stderr)
	}
	b := make([]byte, 1)
	if n, _ := pr.Read(b); n != 1 || b[0] != 'x' {
		t.Errorf("stdin was read: got %d bytes %q after the import", n, b)
	}
}

func TestImportTempSessionRefused(t *testing.T) {
	path, _ := tempSession(t)
	code, stderr := runImport(captureFile(t))
	want := "loghorn: " + path + " is a temporary 'loghorn import -temp' store; not importing into it\n"
	if code != 1 || stderr != want {
		t.Errorf("code %d stderr %q, want 1 and %q", code, stderr, want)
	}
}

func TestImportUnderAgent(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	r := e.runIn(t, nil, []string{"CLAUDECODE=1"}, "import", captureFile(t))
	if r.code != 0 || !strings.Contains(r.stderr, "stored 3 records") {
		t.Fatalf("code %d stderr %q; an agent may import", r.code, r.stderr)
	}
}

func TestImportTempWithoutServe(t *testing.T) {
	unixOnly(t, "the test runs true")
	r := runLoghorn(t, t.TempDir(), nil, "import", "-temp", captureFile(t), "--", "true")
	if r.code != 0 || r.stdout != "" || !strings.Contains(r.stderr, "loghorn: loaded 3 records from capture.json") {
		t.Errorf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
}

// A serve that refuses the import ends it with exit 1 and its message, and
// the summary is never printed.
func TestImportServeRefuses(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	t.Setenv("LOGHORN_DATA_DIR", t.TempDir())
	path := sockPath(t)
	t.Setenv("LOGHORN_SOCKET", path)
	ln, err := sock.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"port":4380}`)) })
	mux.HandleFunc(sock.ImportPath, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "serve's store is in memory only", http.StatusServiceUnavailable)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	code, stderr := runImport(captureFile(t))
	if code != 1 || !strings.Contains(stderr, "serve answered 503: serve's store is in memory only") || strings.Contains(stderr, "stored 3") {
		t.Errorf("code %d stderr %q", code, stderr)
	}
}

// A line with a time of day and no date is dated from the file's
// modification time.
func TestImportFileModTime(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	p, want := timeOnlyFile(t)
	r := e.runIn(t, nil, nil, "import", p)
	if r.code != 0 {
		t.Fatalf("import: code %d stderr %q", r.code, r.stderr)
	}
	q := e.runIn(t, nil, nil, "query", "-sql", "SELECT epoch_ms(time) AS ms FROM logs")
	if q.code != 0 || q.stdout != want {
		t.Errorf("query: code %d stdout %q stderr %q, want %q", q.code, q.stdout, q.stderr, want)
	}
}

// A glog file's own creation date gives its lines the year when an edit has
// reset the modification time.
func TestImportGlogHeaderYear(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	p, want := editedGlogFile(t)
	r := e.runIn(t, nil, nil, "import", p)
	if r.code != 0 {
		t.Fatalf("import: code %d stderr %q", r.code, r.stderr)
	}
	q := e.runIn(t, nil, nil, "query", "-sql", glogTimeSQL)
	if q.code != 0 || q.stdout != want {
		t.Errorf("query: code %d stdout %q stderr %q, want %q", q.code, q.stdout, q.stderr, want)
	}
}

const glogTimeSQL = "SELECT epoch_ms(time) AS ms FROM logs WHERE message = 'started'"

// editedGlogFile writes a glog file created in 2014 and modified now, and
// returns it with what glogTimeSQL should print for it.
func editedGlogFile(t *testing.T) (path, want string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "app.INFO.txt")
	const text = "Log file created at: 2014/10/17 15:15:11\r\n" +
		"I1017 15:15:11.000000      server.cpp:42] started\r\n"
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, fmt.Sprintf("ms\n%d\n", time.Date(2014, 10, 17, 15, 15, 11, 0, time.Local).UnixMilli())
}

// timeOnlyFile writes a Logback line with no date to a file last modified 40
// days ago, and returns it with what 'SELECT epoch_ms(time) AS ms' should
// print for it.
func timeOnlyFile(t *testing.T) (path, want string) {
	t.Helper()
	y, m, d := time.Now().AddDate(0, 0, -40).Date()
	mod := time.Date(y, m, d, 12, 0, 0, 0, time.Local)
	path = filepath.Join(t.TempDir(), "app.out")
	if err := os.WriteFile(path, []byte("11:00:00.000 [main] INFO  com.example.App - started\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
	return path, fmt.Sprintf("ms\n%d\n", time.Date(y, m, d, 11, 0, 0, 0, time.Local).UnixMilli())
}
