package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/sock/socktest"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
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
