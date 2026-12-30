package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/sock/socktest"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
)

// The binary tests here start no serve, and loghornCmd's LOGHORN_SOCKET
// names a path where nothing listens: a client that reached it instead of
// the temporary socket would fail. They make /tmp/loghorn-*.sock files, so
// none of them calls t.Parallel (TestImportTempFailedLoadLeavesNothing
// compares that set before and after).

// captureLines are a file of two JSON records and a plain line.
const captureLines = `{"severity":"INFO","message":"json one"}
plain line two
{"severity":"ERROR","message":"json three"}
`

// captureFile writes captureLines to capture.json in a temp dir.
func captureFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "capture.json")
	if err := os.WriteFile(p, []byte(captureLines), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// importQuery runs 'loghorn import -temp <args> -- loghorn query -sql
// [-tests] <sql>' in dir.
// The SQL is the value of -sql, so -tests goes after it. strftime on a
// TIMESTAMPTZ uses the local zone: wrap it, timezone('UTC', time).
func importQuery(t *testing.T, dir string, stdin io.Reader, tests bool, sql string, args ...string) result {
	t.Helper()
	q := []string{buildLoghorn(t), "query", "-sql", sql}
	if tests {
		q = append(q, "-tests")
	}
	argv := append(append(append([]string{"import", "-temp"}, args...), "--"), q...)
	return runLoghorn(t, dir, stdin, argv...)
}

func TestImportTempQuery(t *testing.T) {
	unixOnly(t, "the tests run sh")
	dir := t.TempDir()
	p := captureFile(t)
	const sql = "SELECT count(*) AS n FROM logs"
	r := importQuery(t, dir, nil, false, sql, p)
	if r.code != 0 || r.stdout != "n\n3\n" {
		t.Fatalf("code %d stdout %q stderr %q; want the query's output alone", r.code, r.stdout, r.stderr)
	}
	if want := "loghorn: loaded 3 records from capture.json, as app capture\n"; !strings.Contains(r.stderr, want) {
		t.Errorf("stderr %q lacks %q", r.stderr, want)
	}
	if _, err := os.Stat(filepath.Join(dir, ".loghorn")); !os.IsNotExist(err) {
		t.Errorf("import -temp created .loghorn (stat err %v)", err)
	}

	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r = importQuery(t, dir, f, false, "SELECT app_key, count(*) AS n FROM logs GROUP BY ALL", "-")
	if r.code != 0 || r.stdout != "app_key\tn\ndefault\t3\n" {
		t.Fatalf("stdin: code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	if want := "loghorn: loaded 3 records from stdin, as app default"; !strings.Contains(r.stderr, want) {
		t.Errorf("stderr %q lacks %q", r.stderr, want)
	}
}

// -tests marks every record of a file as test data, plain and JSON lines
// alike; a JSON line carries loghorn.test in its own text.
func TestImportTempTests(t *testing.T) {
	unixOnly(t, "the tests run sh")
	p := captureFile(t)
	const sql = `SELECT count(*) AS n, count(*) FILTER (WHERE raw LIKE '%"loghorn.test"%') AS tagged FROM logs`
	r := importQuery(t, t.TempDir(), nil, true, sql, "-tests", p)
	if r.code != 0 || r.stdout != "n\ttagged\n3\t2\n" {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	if want := "loghorn: loaded 3 records from capture.json, as test data in app capture (add -tests to query them)"; !strings.Contains(r.stderr, want) {
		t.Errorf("stderr %q lacks %q", r.stderr, want)
	}
	r = importQuery(t, t.TempDir(), nil, false, sql, "-tests", p)
	if r.code != 0 || r.stdout != "n\ttagged\n0\t0\n" {
		t.Fatalf("app mode: code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
}

// A GitHub run's records and spans are test data; a JSON line behind
// GitHub's timestamp prefix carries the job's attrs and the prefix's time.
func TestImportTempGHRun(t *testing.T) {
	env, _ := withStubGH(t, map[string]string{"log11.txt": stubLog11 + `2026-11-17T17:00:30.0000000Z {"msg":"json line"}` + "\n"})
	args := []string{"-gh-run", "900", "-gh-all-jobs", "-gh-trace"}
	const counts = "SELECT (SELECT count(*) FROM logs) AS l, (SELECT count(*) FROM spans) AS s"
	r := ghTemp(t, env, counts, args...)
	if r.code != 0 || r.stdout != "l\ts\n4\t7\n" {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	if want := "loghorn: loaded 4 records and 7 spans from run 900, as test data (add -tests to query them)"; !strings.Contains(r.stderr, want) {
		t.Errorf("stderr %q lacks %q", r.stderr, want)
	}
	app := runWithEnv(t, env, append(append([]string{"import", "-temp"}, args...), "--", buildLoghorn(t), "query", "-sql", counts)...)
	if app.code != 0 || app.stdout != "l\ts\n0\t0\n" {
		t.Errorf("app mode: code %d stdout %q stderr %q", app.code, app.stdout, app.stderr)
	}
	r = ghTemp(t, env, `SELECT loghorn.attr(attributes, 'gh.job') AS job, loghorn.attr(attributes, 'gh.job_id') AS id,
	loghorn.attr(attributes, 'cicd.pipeline.run.id') AS run, strftime(timezone('UTC', time), '%Y-%m-%dT%H:%M:%S') AS t FROM logs WHERE raw LIKE '%json line%'`, args...)
	if want := "job\tid\trun\tt\nbuild\t11\t900\t2026-11-17T17:00:30\n"; r.code != 0 || r.stdout != want {
		t.Errorf("JSON line: code %d stdout %q, want %q; stderr %q", r.code, r.stdout, want, r.stderr)
	}
}

// -temp -gh-since reads every run of the window into one store, with -gh-trace
// each run's trace too; a -gh-max-mb below the first run's logs leaves the
// other run unread and still runs the command.
func TestImportTempSince(t *testing.T) {
	env, dir := withStubGH(t, nil)
	const counts = "SELECT (SELECT count(*) FROM logs) AS l, (SELECT count(*) FROM spans) AS s"
	args := []string{"-gh-since", "3d", "https://github.com/o/r"}
	r := ghTemp(t, env, counts, args...)
	if r.code != 0 || r.stdout != "l\ts\n5\t0\n" {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	wantStderr(t, r, "loghorn: loaded 5 records from 2 runs since ", ", as test data (add -tests to query them)")
	r = ghTemp(t, env, counts, append([]string{"-gh-trace"}, args...)...)
	if r.code != 0 || r.stdout != "l\ts\n5\t10\n" {
		t.Errorf("with -gh-trace: code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}

	env, dir = withStubGH(t, map[string]string{"log11.txt": bigLog})
	r = ghTemp(t, env, counts, append([]string{"-gh-max-mb", "1"}, args...)...)
	if r.code != 0 || r.stdout != "l\ts\n20000\t0\n" {
		t.Errorf("at the limit: code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	wantStderr(t, r, "loghorn: warning: 1 job log, and 1 run not read: ", "the -gh-max-mb limit (raise it, or 0 for no limit)\n")
	if strings.Contains(r.stderr, "import again to continue") || stubCalled(t, dir, "/runs/901/") {
		t.Errorf("stderr %q, calls for run 901 %v", r.stderr, stubCalled(t, dir, "/runs/901/"))
	}
}

// A window run with no log to read is left out and not counted as loaded;
// so is one whose logs the rate limit kept out, and the rate-limit line counts
// only the runs the store holds.
func TestImportTempSinceLeavesOutRuns(t *testing.T) {
	const counts = "SELECT (SELECT count(*) FROM logs) AS l, (SELECT count(*) FROM spans) AS s"
	args := []string{"-gh-since", "3d", "https://github.com/o/r"}
	env, dir := withStubGH(t, nil)
	for _, f := range []string{"log21.txt", "log22.txt"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	r := ghTemp(t, env, counts, args...)
	if r.code != 0 || r.stdout != "l\ts\n3\t0\n" {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	wantStderr(t, r, "; run 901 left out\n", "loghorn: loaded 3 records from 1 run since ")

	env, dir = withStubGH(t, map[string]string{"ratelimit21": "x"})
	r = ghTemp(t, env, counts, args...)
	if r.code != 0 || r.stdout != "l\ts\n3\t0\n" {
		t.Fatalf("rate limit: code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	wantStderr(t, r, "loghorn: GitHub's API rate limit is used up; the store holds 1 run of the window, not all of it\n",
		"loghorn: loaded 3 records from 1 run since ")
}

// -gh-since accepts -gh-all-jobs, -gh-trace, -tests and -gh-max-mb together.
func TestImportSinceAccepts(t *testing.T) {
	env, _ := withStubGH(t, nil)
	r := runWithEnv(t, env, "import", "-temp", "-gh-since", "3d", "-gh-all-jobs", "-gh-trace", "-tests", "-gh-max-mb", "5", "https://github.com/o/r", "--", "true")
	if r.code != 0 {
		t.Errorf("code %d: %q", r.code, r.stderr)
	}
}

var tempSockRE = regexp.MustCompile(`^/tmp/loghorn-\d{10}\.sock$`)

// The command sees the temporary socket in LOGHORN_SOCKET, status reports
// a temporary store there, and the socket is gone once import exits.
func TestImportTempSocketRemoved(t *testing.T) {
	unixOnly(t, "the tests run sh")
	r := runLoghorn(t, t.TempDir(), nil, "import", "-temp", captureFile(t), "--",
		"sh", "-c", `echo "$LOGHORN_SOCKET"; "$0" status`, buildLoghorn(t))
	if r.code != 0 {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	path, rest, _ := strings.Cut(r.stdout, "\n")
	if !tempSockRE.MatchString(path) {
		t.Fatalf("LOGHORN_SOCKET = %q", path)
	}
	if !strings.Contains(rest, "serve: a temporary store of 'loghorn import -temp'") || !strings.Contains(rest, "socket: "+path) {
		t.Errorf("status = %q", rest)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("socket %s left behind (lstat err %v)", path, err)
	}
}

func TestImportTempExitStatus(t *testing.T) {
	unixOnly(t, "the tests run sh")
	p := captureFile(t)
	for _, c := range []struct {
		cmd  []string
		want int
	}{
		{[]string{"sh", "-c", "exit 3"}, 3},
		{[]string{"no-such-binary-xyz"}, 127},
		{[]string{"sh", "-c", "kill -TERM $$"}, 143},
	} {
		r := runLoghorn(t, t.TempDir(), nil, append([]string{"import", "-temp", p, "--"}, c.cmd...)...)
		if r.code != c.want {
			t.Errorf("%q: code %d, want %d; stderr %q", c.cmd, r.code, c.want, r.stderr)
		}
	}
}

// A SIGTERM to import reaches the command; import then cleans up and exits
// with the command's status.
func TestImportTempSIGTERMForwarded(t *testing.T) {
	unixOnly(t, "SIGTERM")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := loghornCmd(t, ctx, t.TempDir(), "import", "-temp", captureFile(t), "--", "sh", "-c", `echo "$LOGHORN_SOCKET"; exec sleep 30`)
	out := newWatchWriter(".sock\n")
	cmd.Stdout = out
	var stderr lockedBuf
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-out.seen:
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("no socket path; stderr %q", stderr.String())
	}
	path := strings.TrimSpace(out.String())
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("socket %s: %v", path, err)
	}
	if err := terminate(cmd); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if ctx.Err() != nil {
		t.Fatal("import did not exit after SIGTERM")
	}
	if code := cmd.ProcessState.ExitCode(); code != 143 {
		t.Errorf("exit %d, want 143; stderr %q", code, stderr.String())
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("socket %s left behind (lstat err %v)", path, err)
	}
}

// tempSockets lists the temporary sockets in /tmp.
func tempSockets(t *testing.T) []string {
	t.Helper()
	m, err := filepath.Glob("/tmp/loghorn-*.sock")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(m)
	return m
}

// A load that fails exits 1 and leaves no socket behind.
func TestImportTempFailedLoadLeavesNothing(t *testing.T) {
	env, _ := withStubGH(t, map[string]string{"job12.json": "", "jobs.json": ""})
	before := tempSockets(t)
	for _, args := range [][]string{
		{"-gh-job", "https://github.com/o/r/actions/runs/900/job/12"},
		{"-gh-run", "https://github.com/o/r/actions/runs/900", "-gh-all-jobs"},
	} {
		r := ghTempOnly(t, env, args...)
		if r.code != 1 {
			t.Errorf("%q: code %d stderr %q, want 1", args, r.code, r.stderr)
		}
	}
	if after := tempSockets(t); !slices.Equal(before, after) {
		t.Errorf("sockets before %q, after %q", before, after)
	}
}

// run refuses a temporary store before it launches anything.
func TestImportTempRunRefused(t *testing.T) {
	unixOnly(t, "the tests run sh")
	dir := t.TempDir()
	r := runLoghorn(t, dir, nil, "import", "-temp", captureFile(t), "--", buildLoghorn(t), "run", "--", "touch", "f")
	if r.code == 0 {
		t.Errorf("run against a temporary store exited 0; stderr %q", r.stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "f")); !os.IsNotExist(err) {
		t.Errorf("run launched its command (stat err %v)", err)
	}
}

// The socket serves the web handler and answers a stop request with 409
// under '-- <cmd>'; cleanup removes it.
func TestTempStoreSocket(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	path := filepath.Join(socktest.Dir(t, "lt"), "t.sock")
	ts := &tempStore{sockPath: path, command: []string{"sh", "-c", "x"}}
	ts.ws = startView(0, t.TempDir(), "x", store.ModeHistorical, config.Default().Input, path, true)
	if err := ts.listen(); err != nil {
		t.Fatal(err)
	}
	c := sock.Client(path)
	resp, err := c.Post("http://loghorn"+sock.StopPath, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || !bytes.Contains(b, []byte("this store belongs to 'loghorn import -temp -- sh -c x' and ends with that command")) {
		t.Errorf("stop = %s %q", resp.Status, b)
	}
	sess, err := sock.Probe(path)
	if err != nil || !sess.Temp || sess.Socket != path {
		t.Errorf("session %+v, %v", sess, err)
	}
	ts.cleanup()
	ts.cleanup() // once
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("socket left behind (lstat err %v)", err)
	}
}

func TestTempSocketPath(t *testing.T) {
	unixOnly(t, "/tmp")
	p, err := tempSocketPath()
	if err != nil || !tempSockRE.MatchString(p) || len(p) > sock.MaxPath {
		t.Fatalf("tempSocketPath = %q, %v", p, err)
	}
}

// tempServe is a running 'import -temp -serve': stdout and stderr as they
// arrive, with a pipe held open on stdin (a script's, not a terminal's).
type tempServe struct {
	cmd    *exec.Cmd
	out    *watchWriter
	stderr *watchWriter
	path   string
	stdin  io.WriteCloser
}

// startTempServe starts import -temp -serve with args and waits for its last
// stderr line. extraEnv comes after the test environment, so it wins.
func startTempServe(t *testing.T, extraEnv []string, args ...string) *tempServe {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	cmd := loghornCmd(t, ctx, t.TempDir(), append([]string{"import", "-temp", "-serve"}, args...)...)
	cmd.Env = append(cmd.Env, extraEnv...)
	s := &tempServe{cmd: cmd, out: newWatchWriter("\n"), stderr: newWatchWriter("nothing is stored\n")}
	cmd.Stdout, cmd.Stderr = s.out, s.stderr
	var err error
	if s.stdin, err = cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	select {
	case <-s.stderr.seen:
	case <-time.After(20 * time.Second):
		t.Fatalf("not serving; stderr %q", s.stderr.String())
	}
	<-s.out.seen
	s.path = strings.TrimSuffix(s.out.String(), "\n")
	if !tempSockRE.MatchString(s.path) {
		t.Fatalf("stdout %q is not a temporary socket path alone", s.out.String())
	}
	return s
}

// wait expects the exit code 0 within 10 s and the socket gone.
func (s *tempServe) wait(t *testing.T) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("import did not exit; stderr %q", s.stderr.String())
	}
	if c := s.cmd.ProcessState.ExitCode(); c != 0 {
		t.Errorf("exit %d, want 0; stderr %q", c, s.stderr.String())
	}
	if _, err := os.Lstat(s.path); !os.IsNotExist(err) {
		t.Errorf("socket %s left behind (lstat err %v)", s.path, err)
	}
}

func TestImportTempServeStdout(t *testing.T) {
	unixOnly(t, "SIGTERM")
	s := startTempServe(t, nil, captureFile(t))
	if got := s.out.String(); got != s.path+"\n" {
		t.Errorf("stdout while serving %q, want %q", got, s.path+"\n")
	}
	for _, want := range []string{
		"loghorn: loaded 3 records from capture.json, as app capture\n",
		"loghorn: web view at http://127.0.0.1:",
		"loghorn: query it with\n  LOGHORN_SOCKET=" + s.path + " loghorn query -sql 'SELECT count(*) FROM logs'\n",
		"loghorn: serving until Ctrl-C (pid ",
		"); nothing is stored\n",
	} {
		if !strings.Contains(s.stderr.String(), want) {
			t.Errorf("stderr %q lacks %q", s.stderr.String(), want)
		}
	}
	if err := terminate(s.cmd); err != nil {
		t.Fatal(err)
	}
	s.wait(t)
	if got := s.out.String(); got != s.path+"\n" {
		t.Errorf("stdout after exit %q, want %q", got, s.path+"\n")
	}
}

// Under an AI agent import -temp -serve still serves (only serve and
// run -serve refuse), and the printed query line works against it.
func TestImportTempServeUnderAgent(t *testing.T) {
	unixOnly(t, "SIGTERM and sh")
	s := startTempServe(t, []string{"CLAUDECODE=1"}, captureFile(t))
	var line string
	for _, l := range strings.Split(s.stderr.String(), "\n") {
		if strings.HasPrefix(l, "  LOGHORN_SOCKET=") {
			line = strings.TrimSpace(l)
		}
	}
	if line == "" {
		t.Fatalf("no query line in %q", s.stderr.String())
	}
	line = strings.Replace(line, " loghorn query", " '"+buildLoghorn(t)+"' query", 1)
	cmd := exec.Command("sh", "-c", line)
	cmd.Env = append(append(os.Environ(), "CLAUDECODE=1", "LOGHORN_DATA_DIR="+t.TempDir()), testenv.HomeEnv(t.TempDir())...)
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "count_star()\n3\n" && string(out) != "count(*)\n3\n" {
		t.Errorf("query line: %v, %q", err, out)
	}
	sess, err := sock.Probe(s.path)
	if err != nil || !sess.Temp || sess.DataDir != "" || sess.OTLPPort != 0 {
		t.Errorf("session %+v, %v", sess, err)
	}
	if err := terminate(s.cmd); err != nil {
		t.Fatal(err)
	}
	s.wait(t)
}

func TestImportTempServeStop(t *testing.T) {
	unixOnly(t, "unix sockets in /tmp")
	s := startTempServe(t, nil, captureFile(t))
	resp, err := sock.Client(s.path).Post("http://loghorn"+sock.StopPath, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("stop = %s, want 202", resp.Status)
	}
	s.wait(t)
}

func TestImportTempCommandStop409(t *testing.T) {
	unixOnly(t, "sleep")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := loghornCmd(t, ctx, t.TempDir(), "import", "-temp", captureFile(t), "--", "sh", "-c", `echo "$LOGHORN_SOCKET"; exec sleep 30`)
	out := newWatchWriter(".sock\n")
	cmd.Stdout = out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := false
	defer func() {
		if !done {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	select {
	case <-out.seen:
	case <-time.After(10 * time.Second):
		t.Fatal("no socket path")
	}
	resp, err := sock.Client(strings.TrimSpace(out.String())).Post("http://loghorn"+sock.StopPath, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(b), "ends with that command") {
		t.Errorf("stop = %s %q, want 409 with the message", resp.Status, b)
	}
	path := strings.TrimSpace(out.String())
	_ = terminate(cmd)
	_ = cmd.Wait()
	done = true
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("socket %s left behind (lstat err %v)", path, err)
	}
}

// The web URL opens the logs of a load without spans: the page opens in Spans.
func TestTempLink(t *testing.T) {
	const web = "http://127.0.0.1:1/"
	for _, c := range []struct {
		n     duckstore.ModeCount
		tests bool
		want  string
	}{
		{duckstore.ModeCount{Logs: 3}, false, web + "app/*/logs"},
		{duckstore.ModeCount{Logs: 3}, true, web + "tests/*/logs"},
		{duckstore.ModeCount{Logs: 3, Spans: 1}, false, web},
		{duckstore.ModeCount{Logs: 3, Spans: 1}, true, web + "tests"},
		{duckstore.ModeCount{}, false, web},
		{duckstore.ModeCount{}, true, web + "tests"},
	} {
		if got := tempLink(web, c.n, c.tests); got != c.want {
			t.Errorf("tempLink(%+v, tests %v) = %s; want %s", c.n, c.tests, got, c.want)
		}
	}
}

// The web URL opens test mode for a GitHub load and for a file with -tests.
func TestImportTempServeModeTests(t *testing.T) {
	unixOnly(t, "SIGTERM")
	env, _ := withStubGH(t, nil)
	for name, tc := range map[string]struct {
		env  []string
		args []string
		path string
	}{
		"github": {env, []string{"-gh-run", "900", "-gh-all-jobs"}, `/tests/\*/logs`},
		"file":   {nil, []string{"-tests", captureFile(t)}, `/tests/\*/logs`},
	} {
		s := startTempServe(t, tc.env, tc.args...)
		if !regexp.MustCompile(`web view at http://127\.0\.0\.1:\d+`+tc.path+`\n`).MatchString(s.stderr.String()) ||
			!strings.Contains(s.stderr.String(), "loghorn query -sql -tests 'SELECT") {
			t.Errorf("%s: stderr %q lacks %s and -tests", name, s.stderr.String(), tc.path)
		}
		_ = terminate(s.cmd)
		s.wait(t)
	}
}

// tempCounts counts an artifact's and a job's logs, and the spans named op
// that artifacts hold.
const tempCounts = `SELECT (SELECT count(*) FROM logs WHERE "otel.scope.name" = 'lib') AS art,
	(SELECT count(*) FROM logs WHERE "otel.scope.name" IS NULL) AS job, (SELECT count(*) FROM spans WHERE name = 'op') AS op`

// -temp reads a run's artifacts, however the run is read, unless
// -gh-no-artifacts. The downloads are gone before the command runs, and the
// load line counts what they held.
func TestImportTempArtifacts(t *testing.T) {
	files := artFiles(t, nil, "900", stubArt{id: 501, name: "tel", body: captureZip(t, "r1")}, stubArt{id: 502, name: "none", body: zipOf(t, "a.txt", "plain")},
		stubArt{id: 503, name: "same", body: captureZip(t, "r1")}, stubArt{id: 504, name: "old", expired: true})
	env, dir := withStubGH(t, files)
	for _, c := range []struct {
		args      []string
		want, say string
	}{
		{[]string{"-gh-run", "900"}, "2\t2\t2", "loghorn: loaded 4 records and 2 spans from job 12, "},
		{[]string{"-gh-run", "900", "-gh-all-jobs"}, "2\t3\t2", "loghorn: loaded 5 records and 2 spans from run 900, "},
		{[]string{"-gh-run", "900", "-gh-trace"}, "2\t0\t2", " from run 900, "},
		{[]string{"-gh-since", "3d", "https://github.com/o/r"}, "2\t5\t2", "loghorn: loaded 7 records and 2 spans from 2 runs since "},
	} {
		tmp := t.TempDir()
		r := runWithEnv(t, append([]string{"TMPDIR=" + tmp}, env...), append(append([]string{"import", "-temp"}, c.args...), "--",
			"sh", "-c", `ls "$TMPDIR" | grep -c loghorn-import; exec "$0" query -tests -sql "$1"`, buildLoghorn(t), tempCounts)...)
		if want := "0\nart\tjob\top\n" + c.want + "\n"; r.code != 0 || r.stdout != want {
			t.Errorf("%q: code %d stdout %q, want %q; stderr %q", c.args, r.code, r.stdout, want, r.stderr)
		}
		wantStderr(t, r, c.say, "loghorn: artifact tel: 1 log, 1 span (", "loghorn: artifact same: 1 log, 1 span (",
			"loghorn: 1 artifact has expired and can't be imported\n")
	}
	resetCalls(t, dir)
	r := ghTemp(t, env, tempCounts, "-gh-run", "900", "-gh-all-jobs", "-gh-no-artifacts")
	if r.code != 0 || r.stdout != "art\tjob\top\n0\t3\t0\n" || stubCalled(t, dir, "/artifacts") {
		t.Errorf("-gh-no-artifacts: code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
}

// A web port in use ends -temp before it makes a folder for the downloads,
// which nothing would remove.
func TestImportTempPortInUse(t *testing.T) {
	env, _ := withStubGH(t, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	for _, args := range [][]string{{"-gh-run", "900", "-gh-all-jobs"}, {"-gh-since", "3d", "https://github.com/o/r"}} {
		tmp := t.TempDir()
		r := runWithEnv(t, append([]string{"TMPDIR=" + tmp}, env...), append(append([]string{"import", "-temp", "-web-port", port}, args...), "--", "true")...)
		if r.code == 0 || !strings.Contains(r.stderr, port) {
			t.Errorf("%q: code %d stderr %q; want the port in use", args, r.code, r.stderr)
		}
		left, err := filepath.Glob(filepath.Join(tmp, "loghorn-import-*"))
		if err != nil || len(left) > 0 {
			t.Errorf("%q: left %q, %v", args, left, err)
		}
	}
}

// A job-log line an artifact holds too is loaded once.
func TestImportTempArtifactDuplicates(t *testing.T) {
	const span = "0000000000000001"
	rec := telLog("from app")
	rec.SpanId = []byte{0, 0, 0, 0, 0, 0, 0, 1}
	body := zipOf(t, "l.jsonl", telLines(t, telLogs(telRes("loghorn.run.id", "r1"), "lib", rec)))
	line := "2026-11-16T20:00:21.0000000Z " + `{"time":1790000000000,"msg":"from app","span_id":"` + span + `"}` + "\n"
	env, _ := withStubGH(t, artFiles(t, map[string]string{"log12.txt": stubLog12 + line + line}, "900", stubArt{id: 501, name: "tel", body: body}))
	const sql = `SELECT count(*) FILTER (WHERE "otel.scope.name" = 'lib') AS art, count(*) FILTER (WHERE "otel.scope.name" IS NULL) AS job
		FROM logs WHERE message = 'from app' OR attributes ->> '/msg' = 'from app'`
	for _, args := range [][]string{{"-gh-run", "900"}, {"-gh-run", "900", "-gh-all-jobs"}} {
		r := ghTemp(t, env, sql, args...)
		if r.code != 0 || r.stdout != "art\tjob\n1\t1\n" {
			t.Errorf("%q: code %d stdout %q stderr %q", args, r.code, r.stdout, r.stderr)
		}
		wantStderr(t, r, "loghorn: 1 job-log line also in an artifact, not loaded twice\n")
	}
}

// -temp reads a folder or a file of telemetry, as test data only with -tests.
func TestImportTempDir(t *testing.T) {
	unixOnly(t, "the tests run sh")
	dir := telDir(t)
	const sql = `SELECT (SELECT count(*) FROM logs) AS l, (SELECT count(*) FROM spans) AS s`
	for _, c := range []struct {
		tests bool
		args  []string
		want  string
	}{
		{false, []string{dir}, "l\ts\n2\t1\n"},
		{true, []string{"-tests", dir}, "l\ts\n2\t1\n"},
		{true, []string{dir}, "l\ts\n0\t0\n"},
		{false, []string{filepath.Join(dir, "logs.jsonl")}, "l\ts\n2\t0\n"},
	} {
		r := importQuery(t, t.TempDir(), nil, c.tests, sql, c.args...)
		if r.code != 0 || r.stdout != c.want {
			t.Errorf("%q (tests %v): code %d stdout %q, want %q; stderr %q", c.args, c.tests, r.code, r.stdout, c.want, r.stderr)
		}
	}
	r := importQuery(t, t.TempDir(), nil, false, sql, dir)
	wantStderr(t, r, "loghorn: loaded 2 records and 1 span from "+filepath.Base(dir)+", as app "+filepath.Base(dir)+"\n")
	empty := t.TempDir()
	r = importQuery(t, t.TempDir(), nil, false, sql, empty)
	if r.code != 1 || r.stdout != "" {
		t.Errorf("empty folder: code %d stdout %q", r.code, r.stdout)
	}
	wantStderr(t, r, "loghorn: no telemetry in "+empty+": ")
}

// A temporary store holds no import records: it starts empty and nothing
// checks it.
func TestImportTempNoImportRecords(t *testing.T) {
	env, _ := withStubGH(t, artFiles(t, nil, "900", stubArt{id: 501, name: "tel", body: captureZip(t, "r1")}, stubArt{id: 502, name: "none", body: zipOf(t, "a.txt", "plain")}))
	const sql = `SELECT count(*) AS n FROM logs WHERE "otel.scope.name" = 'loghorn.import'`
	r := ghTemp(t, env, sql, "-gh-run", "900", "-gh-all-jobs")
	if r.code != 0 || r.stdout != "n\n0\n" {
		t.Errorf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
}

// -gh-max-mb bounds artifacts and job logs together, after the job logs, and
// nothing says to import again: nothing is stored. GitHub's rate limit at an
// artifact keeps what was loaded.
func TestImportTempArtifactsLimit(t *testing.T) {
	big := zipOf(t, "l.jsonl", telLines(t, telLogs(telRes("loghorn.run.id", "r2"), "lib", telLog(strings.Repeat("x", 3<<19)))))
	env, dir := withStubGH(t, artFiles(t, map[string]string{"log11.txt": bigLog}, "900",
		stubArt{id: 501, name: "tel", body: captureZip(t, "r1")}, stubArt{id: 502, name: "bomb", body: big}))
	r := ghTemp(t, env, tempCounts, "-gh-run", "900", "-gh-all-jobs", "-gh-max-mb", "1")
	if r.code != 0 || r.stdout != "art\tjob\top\n0\t20000\t0\n" {
		t.Errorf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	wantStderr(t, r, "loghorn: warning: artifact tel (", ") not read: 1.1 MB of job logs were downloaded, and it would pass the -gh-max-mb limit (raise it, or 0 for no limit)\n")
	if n := stubCalls(t, dir, "/zip"); n != 0 || strings.Contains(r.stderr, "import again") {
		t.Errorf("%d artifact requests past the limit; stderr %q", n, r.stderr)
	}

	env, _ = withStubGH(t, artFiles(t, map[string]string{"ratelimit502": "x"}, "900",
		stubArt{id: 501, name: "one", body: captureZip(t, "r1")}, stubArt{id: 502, name: "two", body: captureZip(t, "r2") + "x"}))
	r = ghTemp(t, env, tempCounts, "-gh-run", "900", "-gh-all-jobs")
	if r.code != 0 || r.stdout != "art\tjob\top\n1\t3\t1\n" {
		t.Errorf("rate limit: code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	wantStderr(t, r, "loghorn: warning: GitHub's API rate limit is used up; run 900's artifacts were not all read\n")
}

// A run none of whose job logs can be fetched is still read for its artifacts,
// and with -gh-trace its spans.
func TestImportTempArtifactsNoJobLogs(t *testing.T) {
	env, dir := withStubGH(t, artFiles(t, nil, "900", stubArt{id: 501, name: "tel", body: captureZip(t, "r1")}))
	for _, f := range []string{"log11.txt", "log12.txt"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-gh-run", "900", "-gh-all-jobs"}, "art\tjob\top\n1\t0\t1\n"},
		{[]string{"-gh-run", "900", "-gh-all-jobs", "-gh-trace"}, "art\tjob\top\n1\t0\t1\n"},
		{[]string{"-gh-since", "3d", "https://github.com/o/r"}, "art\tjob\top\n1\t2\t1\n"},
	} {
		r := ghTemp(t, env, tempCounts, c.args...)
		if r.code != 0 || r.stdout != c.want {
			t.Errorf("%q: code %d stdout %q, want %q; stderr %q", c.args, r.code, r.stdout, c.want, r.stderr)
		}
		if strings.Contains(r.stderr, "left out") {
			t.Errorf("%q: stderr %q", c.args, r.stderr)
		}
	}
	// The trace's spans stay: 7 of them, and the artifact's one.
	r := ghTemp(t, env, "SELECT count(*) AS n FROM spans", "-gh-run", "900", "-gh-all-jobs", "-gh-trace")
	if r.code != 0 || r.stdout != "n\n8\n" {
		t.Errorf("spans: code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
}

// import -temp takes the year from a glog file's header too.
func TestImportTempGlogHeaderYear(t *testing.T) {
	unixOnly(t, "the tests run sh")
	p, want := editedGlogFile(t)
	r := importQuery(t, t.TempDir(), nil, false, glogTimeSQL, p)
	if r.code != 0 || r.stdout != want {
		t.Errorf("code %d stdout %q stderr %q, want %q", r.code, r.stdout, r.stderr, want)
	}
}

// import -temp dates a time-only line from the file's modification time too,
// with and without -tests.
func TestImportTempFileModTime(t *testing.T) {
	unixOnly(t, "the tests run sh")
	const sql = "SELECT epoch_ms(time) AS ms FROM logs"
	p, want := timeOnlyFile(t)
	for _, tests := range []bool{false, true} {
		args := []string{p}
		if tests {
			args = []string{"-tests", p}
		}
		r := importQuery(t, t.TempDir(), nil, tests, sql, args...)
		if r.code != 0 || r.stdout != want {
			t.Errorf("tests=%v: code %d stdout %q stderr %q, want %q", tests, r.code, r.stdout, r.stderr, want)
		}
	}
}
