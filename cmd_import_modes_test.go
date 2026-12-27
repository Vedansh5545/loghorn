package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jimbeveridge/loghorn/internal/capture"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/testenv"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
)

// modeDir is a folder myapp holding the capture run, of a log and a span for
// each process: one whose resource marks a test ("marked", and "mixed"), and
// one whose doesn't ("plain", and "mixed").
func modeDir(t *testing.T, kind, run string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "myapp")
	if kind != "plain" {
		res := telRes("loghorn.run.id", run, "service.instance.id", run+"-tests", "test.suite.name", "s")
		writeTel(t, dir, "a.jsonl", telLogs(res, "lib", telLog("one")), telSpans(res, 1))
	}
	if kind != "marked" {
		res := telRes("loghorn.run.id", run, "service.instance.id", run+"-app")
		writeTel(t, dir, "b.jsonl", telLogs(res, "lib", telLog("two")), telSpans(res, 2))
	}
	return dir
}

// runCounts is how many logs and spans of the capture run app data and test
// data hold.
func (e serveEnv) runCounts(t *testing.T, run string) string {
	t.Helper()
	var out []string
	for _, tests := range []bool{false, true} {
		where := `WHERE coalesce(attributes ->> '/otel.resource.loghorn.run.id', attributes ->> '/loghorn.run.id') = '` + run + `'`
		out = append(out, strings.Split(e.sql(t, tests, `SELECT (SELECT count(*) FROM logs `+where+`) || ' ' || (SELECT count(*) FROM spans `+where+`) AS n`), "\n")[1])
	}
	return strings.Join(out, ", ")
}

// However import and import -tests of one folder follow each other, no mode
// gets a second copy of a record it holds, and it makes no difference whether
// an import is still in its scratch file or published (as a stop does).
func TestImportDirBothModes(t *testing.T) {
	kinds := []string{"marked", "mixed", "plain"}
	for _, c := range []struct {
		first string
		// The runs' logs and spans in app data, test data, after the first
		// import and after all the others.
		after, end [3]string
	}{
		// Only the copies of a capture that marks no test are apart, and only
		// when the one in app data came first.
		{"", [3]string{"0 0, 1 1", "1 1, 1 1", "1 1, 0 0"}, [3]string{"0 0, 1 1", "1 1, 1 1", "1 1, 1 1"}},
		{"-tests", [3]string{"0 0, 1 1", "0 0, 2 2", "0 0, 1 1"}, [3]string{"0 0, 1 1", "0 0, 2 2", "0 0, 1 1"}},
	} {
		for _, publish := range []bool{false, true} {
			t.Run(fmt.Sprintf("first %q, published %v", c.first, publish), func(t *testing.T) {
				e := newServeEnv(t)
				cmd, _ := e.startServe(t)
				var dirs []string
				for _, k := range kinds {
					dirs = append(dirs, modeDir(t, k, k))
				}
				tests := c.first != ""
				for i := range 4 {
					for j, k := range kinds {
						args := []string{dirs[j]}
						if tests {
							args = append(args, "-tests")
						}
						e.importRun(t, 0, args...)
						want := c.end[j]
						if i == 0 {
							want = c.after[j]
						}
						if got := e.runCounts(t, k); got != want {
							t.Errorf("%s, import %d (-tests %v): %s; want %s", k, i+1, tests, got, want)
						}
					}
					tests = !tests
					if publish {
						stopServe(t, cmd)
						cmd, _ = e.startServe(t)
						for j, k := range kinds {
							want := c.end[j]
							if i == 0 {
								want = c.after[j]
							}
							if got := e.runCounts(t, k); got != want {
								t.Errorf("%s, import %d published: %s; want %s", k, i+1, got, want)
							}
						}
					}
				}
			})
		}
	}
}

// The message and its links name the mode that holds the records, whether or
// not -tests asked for it.
func TestImportDirSaysMode(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	cut := func(r result) string { // without the import's ID and the port
		var out []string
		for _, l := range strings.Split(strings.TrimSuffix(r.stderr, "\n"), "\n") {
			if a, b, ok := strings.Cut(l, "(import "); ok {
				_, b, _ = strings.Cut(b, ")")
				l = a + "(import)" + b
			}
			for strings.Contains(l, "http://127.0.0.1:") {
				a, b, _ := strings.Cut(l, "http://127.0.0.1:")
				l = a + "URL" + strings.TrimLeft(b, "0123456789")
			}
			out = append(out, l)
		}
		return strings.Join(out, "\n")
	}
	dirs := map[string]string{}
	for _, k := range []string{"plain", "marked", "mixed"} {
		dirs[k] = modeDir(t, k, k)
	}
	const (
		tests = "as test data (1 capture); query them with 'loghorn query -tests'; web view at URL/?mode=tests"
		both  = "as app and test data (1 capture); web view at URL/ and URL/?mode=tests"
	)
	for _, c := range []struct{ kind, flag, want string }{
		{"plain", "", "loghorn: stored 1 log and 1 span from DIR as app myapp (import); web view at URL/"},
		{"plain", "", "loghorn: DIR is already stored as app data (1 capture); web view at URL/"},
		{"plain", "-tests", "loghorn: stored 1 log and 1 span from DIR as test data in app myapp (import); query them with 'loghorn query -tests'; web view at URL/?mode=tests"},
		{"plain", "", "loghorn: DIR is already stored " + both},
		{"marked", "", "loghorn: stored 1 log and 1 span from DIR as test data in app myapp (import); query them with 'loghorn query -tests'; web view at URL/?mode=tests"},
		{"marked", "", "loghorn: DIR is already stored " + tests},
		{"marked", "-tests", "loghorn: DIR is already stored " + tests},
		{"mixed", "", "loghorn: stored 2 logs and 2 spans from DIR in app myapp, part of it as test data (import)\n" +
			"loghorn: app data: 1 log and 1 span; web view at URL/\n" +
			"loghorn: test data: 1 log and 1 span; query them with 'loghorn query -tests'; web view at URL/?mode=tests"},
		{"mixed", "-tests", "loghorn: DIR is already stored " + both},
	} {
		args := []string{dirs[c.kind]}
		if c.flag != "" {
			args = append(args, c.flag)
		}
		r := e.importRun(t, 0, args...)
		if got := strings.ReplaceAll(cut(r), dirs[c.kind], "DIR"); got != c.want {
			t.Errorf("%s %s:\n%s\nwant\n%s", c.kind, c.flag, got, c.want)
		}
	}

	// A file of plain log lines, too.
	p := filepath.Join(t.TempDir(), "cap.log")
	if err := os.WriteFile(p, []byte(`{"message":"a","test.case.name":"x","service.instance.id":"i1"}`+"\n"+`{"message":"b","service.instance.id":"i2"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := cut(e.importRun(t, 0, p)), "loghorn: stored 2 records from cap.log in app cap, part of it as test data (import)\n"+
		"loghorn: app data: 1 record; web view at URL/\n"+
		"loghorn: test data: 1 record; query them with 'loghorn query -tests'; web view at URL/?mode=tests"; got != want {
		t.Errorf("a plain file:\n%s\nwant\n%s", got, want)
	}

	// Nothing stored follows the flag.
	empty := filepath.Join(t.TempDir(), "empty.log")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	wantStderr(t, e.importRun(t, 0, "-tests", empty), "stored 0 records from empty.log as test data in app empty ", "/?mode=tests\n")

	// And -temp's load line.
	const n = "SELECT count(*) AS n FROM logs"
	wantStderr(t, importQuery(t, t.TempDir(), nil, true, n, dirs["marked"]), "loaded 1 record and 1 span from myapp, as test data in app myapp (add -tests to query them)\n")
	wantStderr(t, importQuery(t, t.TempDir(), nil, true, n, dirs["mixed"]), "loaded 2 records and 2 spans from myapp, as app myapp, but 1 record and 1 span as test data (add -tests to query them)\n")
}

// An import cut off has a start record alone, so it doesn't count as stored in
// either mode: the next one stores the whole folder beside the partial copy
// (here its log), and the ones after that nothing.
func TestImportDirAfterCutOff(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	dir := modeDir(t, "marked", "r1")
	src, err := capture.OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	tel := localTelemetry(src, importOpts{src: importSrc{"dir", dir}})
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	line := func(l []byte) error { return enc.Encode(map[string]string{"line": string(l)}) }
	if err := enc.Encode(importHeader(tel.app, "cut", config.Input{}, nil)); err != nil {
		t.Fatal(err)
	}
	if err := line(tel.importRecord(duckstore.ImportStarted, "importing", logspb.SeverityNumber_SEVERITY_NUMBER_INFO)); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Read(capture.Options{Fill: tel.fill}, capture.Sink{Log: line, Span: func([]byte) error { return nil }}); err != nil {
		t.Fatal(err)
	}
	resp, err := sock.ClientWait(e.socket, 0).Post("http://loghorn"+sock.ImportPath, "application/x-ndjson",
		io.MultiReader(&body, iotest.ErrReader(errors.New("cut off"))))
	if err == nil {
		resp.Body.Close()
		t.Fatal("the request cut off was answered")
	}
	for deadline := time.Now().Add(10 * time.Second); e.runCounts(t, "r1") != "0 0, 1 0"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the import cut off stored %s; want 0 0, 1 0", e.runCounts(t, "r1"))
		}
	}
	for _, args := range [][]string{{dir}, {"-tests", dir}, {dir}} {
		e.importRun(t, 0, args...)
		if got := e.runCounts(t, "r1"); got != "0 0, 2 1" {
			t.Errorf("after import %q: %s; want 0 0, 2 1", args, got)
		}
	}
}

// An artifact's capture that a folder import stored is skipped when test data
// alone holds it, though the import had no -tests. When app data holds any of
// it, the whole is stored, so that test data has all of the run.
func TestArtifactAfterAppImport(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	for kind, want := range map[string]string{"marked": "0 0, 1 1", "mixed": "1 1, 3 3", "plain": "1 1, 1 1"} {
		dir := modeDir(t, kind, kind)
		e.importRun(t, 0, dir)
		ix, err := artifactIndex(importOpts{}, e.socket)
		if err != nil {
			t.Fatal(err)
		}
		src, err := capture.OpenDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		art, err := artifactTelemetry(ghjob.RunRef{Run: "1"}, fetchedArtifact{a: ghjob.Artifact{ID: 7, Name: "a"}}, artifactSource{app: "a", skip: ix.local})
		if err != nil {
			t.Fatal(err)
		}
		art.src = src
		if _, err := sendTelemetry(e.socket, art, config.Config{}); err != nil {
			t.Fatal(err)
		}
		src.Close()
		if got := e.runCounts(t, kind); got != want {
			t.Errorf("%s: %s; want %s", kind, got, want)
		}
	}
}

// A capture whose test data was deleted to keep the archive's size limit is
// not said to be somewhere, and -tests stores it again.
func TestImportDirRecordsGone(t *testing.T) {
	e := newServeEnv(t)
	cmd, _ := e.startServe(t)
	dir := modeDir(t, "marked", "r1")
	e.importRun(t, 0, dir)
	stopServe(t, cmd)
	files, err := filepath.Glob(filepath.Join(e.data, "duckdb-archive", "*.test.i*.parquet"))
	if err != nil || len(files) != 1 {
		t.Fatalf("test files %v, %v; want one", files, err)
	}
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	e.startServe(t)
	wantStderr(t, e.importRun(t, 0, dir), dir+" is already stored (1 capture); the records of 1 capture have since been deleted, and 'loghorn import -tests' stores them again\n")
	// Beside a capture app data holds, -tests isn't advised: it would store
	// that one a second time.
	kept := modeDir(t, "plain", "r2")
	e.importRun(t, 0, kept)
	if err := os.Rename(filepath.Join(kept, "b.jsonl"), filepath.Join(dir, "b.jsonl")); err != nil {
		t.Fatal(err)
	}
	wantStderr(t, e.importRun(t, 0, dir), " is already stored as app data (2 captures); the records of 1 capture have since been deleted; web view at ")
	if err := os.Remove(filepath.Join(dir, "b.jsonl")); err != nil {
		t.Fatal(err)
	}
	e.importRun(t, 0, "-tests", dir)
	if got := e.runCounts(t, "r1"); got != "0 0, 1 1" {
		t.Errorf("after -tests: %s; want 0 0, 1 1", got)
	}
}

// When serve stored an import but could not count its modes, the command
// warns rather than fails.
func TestImportDirUncounted(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	t.Setenv("LOGHORN_DATA_DIR", t.TempDir())
	path := sockPath(t)
	t.Setenv("LOGHORN_SOCKET", path)
	ln, err := sock.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"port":4380}`)) })
	mux.HandleFunc("/api/sql", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc(sock.ImportPath, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(`{"records":4,"spans":1,"first_id":1,"uncounted":true}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	code, stderr := runImport(telDir(t))
	if code != 0 || !strings.Contains(stderr, "loghorn: stored 2 logs and 1 span") || !strings.HasSuffix(stderr, uncounted) {
		t.Errorf("code %d stderr %q", code, stderr)
	}
}
