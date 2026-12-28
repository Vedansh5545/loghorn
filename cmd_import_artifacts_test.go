package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
)

// zipOf is a zip of files, name and body by turns.
func zipOf(t *testing.T, files ...string) string {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i := 0; i < len(files); i += 2 {
		w, err := z.Create(files[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(files[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// noise is n bytes that don't compress.
func noise(n int) string {
	r := rand.New(rand.NewPCG(1, 2))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return string(b)
}

// stubArt is an artifact the stub gh lists and serves.
type stubArt struct {
	id      int64
	name    string
	body    string // the zip
	expired bool
}

// artFiles adds the stub's files for run's artifacts to files.
func artFiles(t *testing.T, files map[string]string, run string, arts ...stubArt) map[string]string {
	t.Helper()
	if files == nil {
		files = map[string]string{}
	}
	list := []ghjob.Artifact{}
	for _, a := range arts {
		list = append(list, ghjob.Artifact{ID: a.id, Name: a.name, Size: int64(len(a.body)), Expired: a.expired, CreatedAt: "2026-11-16T20:03:00Z"})
		if !a.expired {
			files[fmt.Sprintf("artifact%d.zip", a.id)] = a.body
		}
	}
	b, err := json.Marshal(map[string]any{"total_count": len(list), "artifacts": list})
	if err != nil {
		t.Fatal(err)
	}
	files["artifacts"+run+".json"] = string(b)
	return files
}

// captureZip is an artifact's zip holding one capture: a log and a span.
func captureZip(t *testing.T, runID string) string {
	t.Helper()
	return zipOf(t, "../logs.jsonl", telLines(t, telLogs(telRes("loghorn.run.id", runID), "lib", telLog("from "+runID))),
		"spans.jsonl", telLines(t, telSpans(telRes("loghorn.run.id", runID), 1)), "notes.txt", "plain")
}

func TestImportGHRunArtifacts(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	// The file claims another artifact's ID and branch, and has an escape
	// sequence in its text.
	res := telRes("loghorn.run.id", "r1", "gh.artifact_id", "77", "vcs.ref.head.name", "own")
	body := zipOf(t, "logs.jsonl", telLines(t, telLogs(res, "lib", telLog("a\x1b[31mb\nc")), telLogs(telRes("service.name", "named"), "lib", telLog("two")), telMetrics(3)),
		"spans.jsonl", telLines(t, telSpans(telRes("loghorn.run.id", "r1"), 1)))
	env, _ := withStubGH(t, artFiles(t, nil, "900", stubArt{id: 501, name: "tel\x1b[31memetry", body: body}))
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	wantStderr(t, r, "loghorn: artifact telemetry: 2 logs, 1 span (", "); 3 metric points skipped (loghorn stores no metrics)\n",
		"loghorn: run 900: stored 2 jobs (", " B, 3 records, 7 spans) and 1 artifact (2 logs, 1 span)\n", "loghorn: stored as test data in app r (")
	if app, tests := e.telCounts(t, false), e.telCounts(t, true); app != "0 0 0" || tests != "5 8 2" {
		t.Errorf("app mode %s, test mode %s; want 0 0 0 and 5 8 2", app, tests)
	}
	const cols = `"service.name" AS s, "vcs.repository.url.full" AS repo, "vcs.ref.head.name" AS branch, "vcs.ref.head.revision" AS rev,
		attributes ->> '/otel.resource.gh.artifact_id' AS art, attributes ->> '/otel.resource.gh.artifact_name' AS name, attributes ->> '/otel.resource.cicd.pipeline.run.id' AS run`
	got := e.sql(t, true, `SELECT message, `+cols+` FROM logs WHERE "otel.scope.name" = 'lib' ORDER BY seq`)
	for _, want := range []string{"\tr\thttps://github.com/o/r\town\taaaa\t501\ttelemetry\t900\n", "two\tnamed\thttps://github.com/o/r\tmain\taaaa\t501\ttelemetry\t900\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("logs lack %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "31m") {
		t.Errorf("the escape sequence was stored:\n%s", got)
	}
	if got := e.sql(t, true, `SELECT name, `+cols+` FROM spans WHERE name = 'op'`); !strings.HasSuffix(got, "\nop\tr\thttps://github.com/o/r\tmain\taaaa\t501\ttelemetry\t900\n") {
		t.Errorf("span:\n%s", got)
	}
	// Artifacts are sent before the job logs.
	if got := e.sql(t, true, `SELECT max(seq) FILTER (WHERE "otel.scope.name" IS NOT NULL) < min(seq) FILTER (WHERE "otel.scope.name" IS NULL) AS first FROM logs`); got != "first\ntrue\n" {
		t.Errorf("artifacts before job logs: %q", got)
	}
}

// One job of a run, and the first failed job: a run's artifacts come with the
// latter only.
func TestImportGHOneJobArtifacts(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, artFiles(t, nil, "900", stubArt{id: 501, name: "tel", body: captureZip(t, "r1")}))
	e.importGH(t, env, 0, "-gh-job", stubRunURL+"/job/12")
	if stubCalled(t, dir, "/artifacts") {
		t.Error("-gh-job asked for artifacts")
	}
	wantStderr(t, e.importGH(t, env, 0, "-gh-run", stubRunURL), "loghorn: run 900: stored 0 jobs and 1 artifact (1 log, 1 span); 1 already stored\n",
		"loghorn: stored as test data in app r (")
}

func TestImportGHArtifactsTwice(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, artFiles(t, nil, "900", stubArt{id: 501, name: "tel", body: captureZip(t, "r1")},
		stubArt{id: 502, name: "other", body: captureZip(t, "r2")}, stubArt{id: 503, name: "none", body: zipOf(t, "a.txt", "plain")}))
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	if strings.Contains(r.stderr, "artifact none") {
		t.Errorf("an artifact without telemetry is named: %s", r.stderr)
	}
	resetCalls(t, dir)
	r = e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	if n := stubCalls(t, dir, "/zip"); n != 0 {
		t.Errorf("%d artifact requests, want none", n)
	}
	wantStderr(t, r, "loghorn: run 900: stored 0 jobs; 2 already stored; 2 artifacts already stored\n")
	if got := e.telCounts(t, true); got != "5 9 6" {
		t.Errorf("stored %s; want 5 9 6", got)
	}
}

func TestImportGHArtifactNoTelemetry(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, artFiles(t, nil, "900", stubArt{id: 501, name: "build", body: zipOf(t, "app.bin", noise(3<<20))}))
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	if strings.Contains(r.stderr, "artifact") {
		t.Errorf("stderr speaks of artifacts: %s", r.stderr)
	}
	calls := readFile(t, filepath.Join(dir, "calls"))
	if n, ranges := stubCalls(t, dir, "/zip"), strings.Count(calls, "range "); n == 0 || n != ranges {
		t.Errorf("%d zip requests, %d of them for a range:\n%s", n, ranges, calls)
	}
	resetCalls(t, dir)
	r = e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	if n := stubCalls(t, dir, "/zip"); n != 0 || strings.Contains(r.stderr, "artifact") {
		t.Errorf("second import: %d zip requests, stderr %s", n, r.stderr)
	}
}

// An artifact over 1 MB with telemetry is downloaded, also when ranges aren't
// answered as asked.
func TestImportGHArtifactLarge(t *testing.T) {
	for _, norange := range []string{"", "x"} {
		e := newServeEnv(t)
		e.startServe(t)
		body := zipOf(t, "app.bin", noise(2<<20), "sub/x.jsonl", telLines(t, telLogs(telRes("loghorn.run.id", "r1"), "lib", telLog("one"))))
		env, dir := withStubGH(t, artFiles(t, map[string]string{"norange": norange}, "900", stubArt{id: 501, name: "big", body: body}))
		wantStderr(t, e.importGH(t, env, 0, "-gh-run", stubRunURL), "loghorn: artifact big: 1 log, 0 spans (")
		calls := readFile(t, filepath.Join(dir, "calls"))
		if n, ranges := stubCalls(t, dir, "/zip"), strings.Count(calls, "range "); ranges == 0 || n != ranges+1 {
			t.Errorf("norange %q: %d zip requests, %d of them for a range; want one whole download", norange, n, ranges)
		}
	}
}

func TestImportGHArtifactExpired(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, artFiles(t, nil, "900", stubArt{id: 501, name: "a", expired: true}, stubArt{id: 502, name: "b", expired: true}))
	wantStderr(t, e.importGH(t, env, 0, "-gh-run", stubRunURL), "loghorn: 2 artifacts have expired and can't be imported\n", "loghorn: run 900: stored 1 job (")
	if n := stubCalls(t, dir, "/zip"); n != 0 {
		t.Errorf("%d requests for expired artifacts", n)
	}
}

// An artifact that isn't a zip or can't be downloaded, and a list that fails,
// are warnings; the jobs are stored.
func TestImportGHArtifactCorrupt(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	files := artFiles(t, nil, "900", stubArt{id: 501, name: "bad", body: "not a zip"}, stubArt{id: 502, name: "gone", body: "xx"}, stubArt{id: 503, name: "good", body: captureZip(t, "r1")})
	files["artifact502.zip"] = ""
	files["artifacts901.json"] = "nonsense"
	env, _ := withStubGH(t, files)
	wantStderr(t, e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs"), "loghorn: warning: skipping artifact bad: ", "loghorn: warning: skipping artifact gone: ",
		"loghorn: run 900: stored 2 jobs (", " and 1 artifact (1 log, 1 span)\n")
	wantStderr(t, e.importGH(t, env, 0, "-gh-run", "https://github.com/o/r/actions/runs/901", "-gh-all-jobs"),
		"loghorn: warning: can't list run 901's artifacts (", "loghorn: run 901: stored 2 jobs (")
}

func TestImportGHArtifactLimit(t *testing.T) {
	// logsOf is telemetry of about n bytes.
	logsOf := func(id string, n int) string {
		return telLines(t, telLogs(telRes("loghorn.run.id", id), "lib", telLog(strings.Repeat("x", n))))
	}
	t.Run("nothing left for the download", func(t *testing.T) {
		e := newServeEnv(t)
		e.startServe(t)
		env, dir := withStubGH(t, artFiles(t, map[string]string{"log11.txt": bigLog}, "900", stubArt{id: 501, name: "tel", body: captureZip(t, "r1")}))
		r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs", "-gh-max-mb", "1")
		wantStderr(t, r, "loghorn: warning: 1 job log not read: 1.1 MB of job logs were downloaded, the -gh-max-mb limit",
			"loghorn: warning: artifact tel (", ") not read: 1.1 MB of job logs were downloaded, and it would pass the -gh-max-mb limit (raise it, or 0 for no limit); import again to continue\n")
		if n := stubCalls(t, dir, "/zip"); n != 0 {
			t.Errorf("%d artifact requests past the limit", n)
		}
		wantStderr(t, e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs", "-gh-max-mb", "1"), "stored 1 job (", " and 1 artifact (1 log, 1 span); 1 already stored\n")
	})
	t.Run("telemetry that doesn't fit", func(t *testing.T) {
		e := newServeEnv(t)
		e.startServe(t)
		env, _ := withStubGH(t, artFiles(t, nil, "900", stubArt{id: 501, name: "one", body: zipOf(t, "l.jsonl", logsOf("r1", 600<<10))},
			stubArt{id: 502, name: "two", body: zipOf(t, "l.jsonl", logsOf("r2", 600<<10), "z", "")}))
		r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-max-mb", "1")
		wantStderr(t, r, "loghorn: artifact one: 1 log", "loghorn: warning: artifact two (600.", " KB unzipped) not read: ",
			" of job logs and artifacts were downloaded, and it would pass the -gh-max-mb limit (raise it, or 0 for no limit); import again to continue\n")
		wantStderr(t, e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-max-mb", "1"), "loghorn: artifact two: 1 log", "; 1 artifact already stored\n")
	})
	t.Run("larger than the whole limit", func(t *testing.T) {
		e := newServeEnv(t)
		e.startServe(t)
		env, dir := withStubGH(t, artFiles(t, nil, "900", stubArt{id: 501, name: "bomb", body: zipOf(t, "l.jsonl", logsOf("r1", 3<<19))},
			stubArt{id: 502, name: "wide", body: zipOf(t, "app.bin", noise(3<<19))}))
		r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-max-mb", "1")
		const whole = ") not read: it is larger than the whole -gh-max-mb limit of 1 MB; raise it, or 0 for no limit\n"
		wantStderr(t, r, "loghorn: warning: artifact bomb (1.5 MB unzipped"+whole, "loghorn: warning: artifact wide (1.5 MB"+whole)
		if n := stubCalls(t, dir, "/502/zip"); n != 0 {
			t.Errorf("%d requests for an artifact over the limit", n)
		}
		if got := e.telCounts(t, true); !strings.HasSuffix(got, " 0") {
			t.Errorf("stored %s; want no import records", got)
		}
		wantStderr(t, e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-max-mb", "0"), "loghorn: artifact bomb: 1 log")
	})
}

// What looking into an artifact downloads counts too.
func TestImportGHArtifactProbeCounts(t *testing.T) {
	plain := zipOf(t, "app.bin", noise(3<<19))
	tel := zipOf(t, "app.bin", noise(3<<19), "l.jsonl", telLines(t, telLogs(nil, "lib", telLog("one"))))
	env, dir := withStubGH(t, artFiles(t, nil, "900", stubArt{id: 501, name: "plain", body: plain}, stubArt{id: 502, name: "tel", body: tel}))
	t.Setenv("PATH", strings.TrimPrefix(env[0], "PATH="))
	run := ghjob.RunRef{Host: "github.com", Repo: "o/r", Run: "900"}
	b := &ghBudget{max: 100 << 20}
	f, err := fetchArtifact(run, ghjob.Artifact{ID: 501, Name: "plain", Size: int64(len(plain))}, t.TempDir(), b)
	if err != nil || f.path != "" {
		t.Fatalf("without telemetry: %+v, %v", f, err)
	}
	probe := b.used
	if probe < 64<<10 || probe > 256<<10 || b.what() != "job logs and artifacts" {
		t.Errorf("%d bytes of %s counted for the look inside", probe, b.what())
	}
	// It fits before the look inside and not after it, now or ever.
	a := ghjob.Artifact{ID: 502, Name: "tel", Size: int64(len(tel))}
	b = &ghBudget{max: len(tel) + 1000}
	resetCalls(t, dir)
	_, err = fetchArtifact(run, a, t.TempDir(), b)
	var over overLimit
	if !errors.As(err, &over) || b.used > b.max {
		t.Fatalf("err %v, %d bytes used of %d; want an overLimit", err, b.used, b.max)
	}
	if n, ranges := stubCalls(t, dir, "/zip"), strings.Count(readFile(t, filepath.Join(dir, "calls")), "range "); n != ranges {
		t.Errorf("downloaded past the limit: %d requests, %d for a range", n, ranges)
	}
	if w := artifactLimitWarning(a.Name, over, b, continueHint(false)); !strings.Contains(w, "it is larger than the whole -gh-max-mb limit") {
		t.Errorf("warning %q; importing again would not help", w)
	}
	b = &ghBudget{max: 100 << 20}
	if f, err = fetchArtifact(run, a, t.TempDir(), b); err != nil || f.path == "" || b.used <= len(tel) {
		t.Errorf("with room: %+v, %v, %d bytes counted", f, err, b.used)
	}
}

// GitHub's rate limit at an artifact keeps what was fetched and says what is
// left.
func TestImportGHArtifactRateLimit(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	files := artFiles(t, map[string]string{"ratelimit502": "x", "ratelimitlist901": "x"}, "900",
		stubArt{id: 501, name: "one", body: captureZip(t, "r1")}, stubArt{id: 502, name: "two", body: captureZip(t, "r2") + "x"})
	env, dir := withStubGH(t, files)
	r := e.importGH(t, env, 1, "-gh-run", stubRunURL, "-gh-all-jobs")
	wantStderr(t, r, "loghorn: GitHub's API rate limit is used up; stored 2 jobs and 1 artifact, 1 artifact left. Import again after it resets (gh api rate_limit shows when); jobs and artifacts already stored are skipped.\n")
	r = e.importGH(t, env, 1, "-gh-run", "https://github.com/o/r/actions/runs/901", "-gh-all-jobs")
	wantStderr(t, r, "stored 2 jobs, the run's artifacts not listed. Import again")
	if err := os.Remove(filepath.Join(dir, "ratelimit502")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "artifact502.zip"), []byte(captureZip(t, "r2")+"x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantStderr(t, e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs"), "2 already stored; 1 artifact already stored\n")
}

// An import killed after serve committed a batch of its artifact leaves a
// partial copy: importing again stores every record once and deletes it.
func TestImportGHArtifactCutOff(t *testing.T) {
	const perLine = 1000
	// artifact returns the stub's files, artifact 501 holding lines*perLine logs.
	artifact := func(lines int) map[string]string {
		var body strings.Builder
		for i := range lines {
			recs := make([]*logspb.LogRecord, perLine)
			for j := range recs {
				recs[j] = telLog(fmt.Sprintf("m%d", i*perLine+j))
			}
			body.WriteString(telLines(t, telLogs(telRes("loghorn.run.id", "r1"), "lib", recs...)))
		}
		return artFiles(t, nil, "900", stubArt{id: 501, name: "tel", body: zipOf(t, "l.jsonl", body.String())})
	}
	e := newServeEnv(t)
	e.startServe(t)
	// Several batches, so that the kill lands between the first and the last.
	env, dir := withStubGH(t, artifact(8*duckstore.MaxBatch/perLine))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := e.cmd(t, ctx, "import", "-gh-run", stubRunURL)
	cmd.Env = append(cmd.Env, env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for {
		x, err := storedImports(e.socket, true)
		if err != nil {
			t.Fatal(err)
		}
		if x.finished["501"] {
			t.Fatal("the import finished before it could be killed; give it more records")
		}
		if x.started["501"] {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("no batch was committed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	x, err := storedImports(e.socket, true)
	if err != nil || x.finished["501"] || !x.started["501"] {
		t.Fatalf("after the kill: %+v, %v; want artifact 501 started only", x, err)
	}
	// Only the kill needs a large artifact. All of it again can
	// outlast importGH's time limit on a busy CI runner.
	for name, body := range artifact(1) {
		writeStub(t, dir, name, body)
	}
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL)
	wantStderr(t, r, "loghorn: deleting the earlier copy…\n")
	want := fmt.Sprintf("n\td\tmarks\n%d\t%[1]d\t2\n", perLine)
	if got := e.sql(t, true, `SELECT count(*) FILTER (WHERE "otel.scope.name" = 'lib') AS n, count(DISTINCT message) FILTER (WHERE "otel.scope.name" = 'lib') AS d,
		count(*) FILTER (WHERE "otel.scope.name" = 'loghorn.import') AS marks FROM logs`); got != want {
		t.Errorf("stored %q, want %q", got, want)
	}
	wantStderr(t, e.importGH(t, env, 0, "-gh-run", stubRunURL), "; 1 artifact already stored\n")
}

func TestImportGHReplaceArtifacts(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	arts := []stubArt{{id: 501, name: "one", body: captureZip(t, "r1")}, {id: 502, name: "two", body: captureZip(t, "r2")}, {id: 503, name: "none", body: zipOf(t, "a.txt", "plain")}}
	env, dir := withStubGH(t, artFiles(t, nil, "900", arts...))
	e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	const copies = `SELECT attributes ->> '/otel.resource.gh.artifact_id' AS art, count(*) AS n, min(seq) AS first FROM logs WHERE "otel.scope.name" IS NOT NULL GROUP BY art ORDER BY art`
	before := strings.Split(e.sql(t, true, copies), "\n")
	arts[1].expired = true
	writeStub(t, dir, "artifacts900.json", artFiles(t, nil, "900", arts...)["artifacts900.json"])
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs", "-replace")
	wantStderr(t, r, "loghorn: 1 artifact has expired and can't be imported\n", " and 1 artifact (1 log, 1 span); replaced 2 already stored\n")
	if got := e.telCounts(t, true); got != "5 9 6" {
		t.Errorf("stored %s; want one copy of each, 5 9 6", got)
	}
	after := strings.Split(e.sql(t, true, copies), "\n")
	if len(before) != 5 || len(after) != 5 || before[1] == after[1] || before[2] != after[2] || before[3] == after[3] {
		t.Errorf("want 501 and 503 stored anew and 502 left:\n%q\n%q", before, after)
	}
}

func TestImportGHNoArtifacts(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	env, dir := withStubGH(t, artFiles(t, nil, "900", stubArt{id: 501, name: "tel", body: captureZip(t, "r1")}))
	e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-no-artifacts")
	e.importGH(t, env, 0, "-gh-since", "3d", "-gh-no-artifacts", "https://github.com/o/r")
	if stubCalled(t, dir, "/artifacts") {
		t.Error("the artifacts were asked for")
	}
}

func TestImportSinceArtifacts(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	files := artFiles(t, nil, "900", stubArt{id: 501, name: "new", body: captureZip(t, "r1")}, stubArt{id: 502, name: "old", expired: true})
	env, dir := withStubGH(t, artFiles(t, files, "901", stubArt{id: 503, name: "older", body: captureZip(t, "r2")}, stubArt{id: 504, name: "old", expired: true}))
	r := e.importGH(t, env, 0, "-gh-since", "3d", "https://github.com/o/r")
	wantStderr(t, r, "loghorn: artifact new: 1 log, 1 span (", "loghorn: artifact older: 1 log, 1 span (",
		"loghorn: 2 artifacts have expired and can't be imported\n", "loghorn: stored 4 jobs and 2 artifacts of 2 runs since ")
	resetCalls(t, dir)
	r = e.importGH(t, env, 0, "-gh-since", "3d", "https://github.com/o/r")
	wantStderr(t, r, "loghorn: stored 0 jobs of 0 runs since ", "; 4 already stored; 2 artifacts already stored\n")
	if n := stubCalls(t, dir, "/zip"); n != 0 {
		t.Errorf("%d artifact requests on the second import", n)
	}
}

// A capture stored from a folder isn't stored again from the artifact it came
// from; the artifact is finished all the same.
func TestImportArtifactAfterFolder(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	dir := t.TempDir()
	writeTel(t, dir, "logs.jsonl", telLogs(telRes("loghorn.run.id", "r1"), "lib", telLog("from r1")))
	writeTel(t, dir, "spans.jsonl", telSpans(telRes("loghorn.run.id", "r1"), 1))
	e.importRun(t, 0, "-tests", dir)
	env, stub := withStubGH(t, artFiles(t, nil, "900", stubArt{id: 501, name: "tel", body: captureZip(t, "r1")}))
	wantStderr(t, e.importGH(t, env, 0, "-gh-run", stubRunURL), "loghorn: artifact tel: 0 logs, 0 spans (", "; 1 capture already stored\n", "; 1 artifact already stored\n")
	if got := e.sql(t, true, `SELECT count(*) AS n FROM logs WHERE "otel.scope.name" = 'lib'`); got != "n\n1\n" {
		t.Errorf("the capture's log is stored %q times", got)
	}
	resetCalls(t, stub)
	e.importGH(t, env, 0, "-gh-run", stubRunURL)
	if n := stubCalls(t, stub, "/zip"); n != 0 {
		t.Errorf("%d artifact requests once it is finished", n)
	}
}

// A capture in two artifacts, of one run or of two runs of a window, is stored
// once for each: the run ID is the file's word, so it can't have another
// artifact's records left out. A folder with it is then known.
func TestImportGHCaptureInTwoArtifacts(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	files := artFiles(t, nil, "900", stubArt{id: 501, name: "one", body: captureZip(t, "r1")}, stubArt{id: 502, name: "merged", body: captureZip(t, "r1")})
	env, _ := withStubGH(t, artFiles(t, files, "901", stubArt{id: 503, name: "older", body: captureZip(t, "r1")}))
	r := e.importGH(t, env, 0, "-gh-since", "3d", "https://github.com/o/r")
	wantStderr(t, r, "loghorn: artifact one: 1 log, 1 span (", "loghorn: artifact merged: 1 log, 1 span (", "loghorn: artifact older: 1 log, 1 span (",
		"loghorn: stored 4 jobs and 3 artifacts of 2 runs since ")
	const copies = `SELECT count(*) AS n FROM logs WHERE "otel.scope.name" = 'lib'`
	want := func(when string) {
		t.Helper()
		if got := e.sql(t, true, copies); got != "n\n3\n" {
			t.Errorf("%s: %q, want the copies of 501, 502 and 503", when, got)
		}
	}
	want("first import")
	wantStderr(t, e.importGH(t, env, 0, "-gh-since", "3d", "https://github.com/o/r"), "; 3 artifacts already stored\n")
	want("second import")
	e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs", "-replace")
	want("-replace")
	dir := t.TempDir()
	writeTel(t, dir, "logs.jsonl", telLogs(telRes("loghorn.run.id", "r1"), "lib", telLog("from r1")))
	wantStderr(t, e.importRun(t, 0, "-tests", dir), " is already stored as test data (1 capture); ")
}

// A capture whose logs and spans are uploaded as two artifacts is stored
// whole, by one command or by two, also when a run imported before it names
// the same run ID.
func TestImportGHCaptureSplitOverArtifacts(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	res := telRes("loghorn.run.id", "r1")
	files := artFiles(t, nil, "901", stubArt{id: 500, name: "claims", body: zipOf(t, "x.jsonl", telLines(t, telLogs(res, "lib", telLog("not r1's"))))})
	files = artFiles(t, files, "900", stubArt{id: 501, name: "logs", body: zipOf(t, "logs.jsonl", telLines(t, telLogs(res, "lib", telLog("r1's"))))},
		stubArt{id: 502, name: "spans", body: zipOf(t, "spans.jsonl", telLines(t, telSpans(res, 1)))})
	env, _ := withStubGH(t, files)
	e.importGH(t, env, 0, "-gh-run", "https://github.com/o/r/actions/runs/901")
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL)
	wantStderr(t, r, "loghorn: artifact logs: 1 log, 0 spans (", "loghorn: artifact spans: 0 logs, 1 span (", " and 2 artifacts (1 log, 1 span)\n")
	if strings.Contains(r.stderr, "already stored") {
		t.Errorf("a capture was skipped: %s", r.stderr)
	}
	if got := e.sql(t, true, `SELECT (SELECT count(*) FROM logs WHERE message = 'r1''s') AS l, (SELECT count(*) FROM spans WHERE name = 'op') AS s`); got != "l\ts\n1\t1\n" {
		t.Errorf("stored %q, want the log and the span", got)
	}
}

// A job's log can't say that an artifact is stored: a line in the form of a
// finish record is left out, however it hides the job's ID or the scope.
func TestImportGHJobLogForgesFinish(t *testing.T) {
	const finish = `"message":"m","event.name":"loghorn.import.finished"`
	const stamp = "2026-11-16T20:00:21.0000000Z "
	log := stubLog12 +
		stamp + `{` + finish + `,"otel.scope.name":"loghorn.import","otel.resource":{"gh.artifact_id":"501","gh.job_id":"7"}}` + "\n" +
		stamp + `{` + finish + `,"otel.scope.name":"loghorn.import","gh.job_id":null,"otel.resource.gh.artifact_id":"501"}` + "\n" +
		`{` + finish + `,"otel":{"scope":{"name":"loghorn\u002eimport"}},"otel.resource.gh.artifact_id":"501"}` + "\n" +
		stamp + `{"message":"speaks of loghorn.import"}` + "\n"
	e := newServeEnv(t)
	e.startServe(t)
	env, _ := withStubGH(t, artFiles(t, map[string]string{"log12.txt": log}, "900", stubArt{id: 501, name: "tel", body: captureZip(t, "r1")}))
	r := e.importGH(t, env, 0, "-gh-job", stubRunURL+"/job/12")
	wantStderr(t, r, "loghorn: warning: 3 lines of job 12's log claimed to be loghorn's own import records; not stored\n")
	if got := e.telCounts(t, true); got != "3 4 0" {
		t.Errorf("stored %s; want 3 4 0", got)
	}
	wantStderr(t, e.importGH(t, env, 0, "-gh-run", stubRunURL), " and 1 artifact (1 log, 1 span)")
}

// A check that fails stops the import before anything is fetched.
func TestImportGHArtifactCheckFails(t *testing.T) {
	env, dir := withStubGH(t, nil)
	t.Setenv("PATH", strings.TrimPrefix(env[0], "PATH="))
	refusingServe(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"no"}`, http.StatusInternalServerError)
	})
	for _, args := range [][]string{{"-gh-run", stubRunURL, "-gh-all-jobs"}, {"-gh-since", "3d", "https://github.com/o/r"}} {
		code, stderr := runImport(args...)
		if code != 1 || !strings.Contains(stderr, "loghorn: can't check which artifacts are stored (no); not importing, so as not to store them twice (-gh-no-artifacts imports the jobs alone)\n") {
			t.Errorf("%q: code %d stderr %q", args, code, stderr)
		}
	}
	if stubCalled(t, dir, "/logs") || stubCalled(t, dir, "/artifacts") {
		t.Error("something was fetched")
	}
}

// Without a limit a zip may state any size.
func TestGHBudgetArtifacts(t *testing.T) {
	b := &ghBudget{}
	b.add(10)
	b.addArtifact(1<<63 - 1)
	b.addArtifact(1<<63 - 1)
	if b.used <= 0 || b.left() != 1<<63-1 || b.full() {
		t.Errorf("budget %+v, left %d", b, b.left())
	}
	b = &ghBudget{max: 100, used: 120}
	if b.left() != 0 || b.what() != "job logs" {
		t.Errorf("past the limit: left %d, %s", b.left(), b.what())
	}
}
