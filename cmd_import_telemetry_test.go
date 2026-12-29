package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/capture"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/testenv"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	respb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// telRes is a resource with these attributes, key and value by turns.
func telRes(attrs ...string) *respb.Resource {
	res := &respb.Resource{}
	for i := 0; i < len(attrs); i += 2 {
		res.Attributes = append(res.Attributes, &commonpb.KeyValue{Key: attrs[i], Value: stringValue(attrs[i+1])})
	}
	return res
}

func telLogs(res *respb.Resource, scope string, recs ...*logspb.LogRecord) proto.Message {
	return &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{Resource: res,
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: scope}, LogRecords: recs}}}}}
}

func telLog(msg string, attrs ...*commonpb.KeyValue) *logspb.LogRecord {
	return &logspb.LogRecord{TimeUnixNano: 1_790_000_000_000_000_000, SeverityNumber: 9, Body: stringValue(msg), Attributes: attrs}
}

func telSpans(res *respb.Resource, id byte) proto.Message {
	return &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{Resource: res,
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{Name: "op", TraceId: append(make([]byte, 15), id), SpanId: append(make([]byte, 7), id),
			StartTimeUnixNano: 1_790_000_000_000_000_000, EndTimeUnixNano: 1_790_000_000_500_000_000}}}}}}}
}

func telMetrics(points int) proto.Message {
	data := &metricspb.Gauge{}
	for range points {
		data.DataPoints = append(data.DataPoints, &metricspb.NumberDataPoint{TimeUnixNano: 1})
	}
	return &colmetricspb.ExportMetricsServiceRequest{ResourceMetrics: []*metricspb.ResourceMetrics{{
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{Name: "m",
			Data: &metricspb.Metric_Gauge{Gauge: data}}}}}}}}
}

// telLines is requests as a telemetry file holds them.
func telLines(t *testing.T, reqs ...proto.Message) string {
	t.Helper()
	var b strings.Builder
	for _, r := range reqs {
		line, err := otlp.MarshalJSON(r)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// writeTel writes requests to dir/name as a telemetry file.
func writeTel(t *testing.T, dir, name string, reqs ...proto.Message) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(telLines(t, reqs...)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// telDir is a folder myapp holding one capture, run r1: two logs (one of an
// app that names itself) and a span, in two files.
func telDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "myapp")
	writeTel(t, dir, "logs.jsonl", telLogs(telRes("loghorn.run.id", "r1"), "lib", telLog("one")),
		telLogs(telRes("loghorn.run.id", "r1", "service.name", "named"), "lib", telLog("two")))
	writeTel(t, dir, "sub/spans.jsonl", telSpans(telRes("loghorn.run.id", "r1"), 1))
	return dir
}

// sql is the answer of a query in e's serve.
func (e serveEnv) sql(t *testing.T, tests bool, sql string) string {
	t.Helper()
	args := []string{"query", "-sql", sql}
	if tests {
		args = append(args, "-tests")
	}
	r := e.runIn(t, nil, nil, args...)
	if r.code != 0 {
		t.Fatalf("query %s: code %d stderr %q", sql, r.code, r.stderr)
	}
	return r.stdout
}

// telCounts is how many logs (import records aside), spans and import
// records e's serve has.
func (e serveEnv) telCounts(t *testing.T, tests bool) string {
	t.Helper()
	return strings.Split(e.sql(t, tests, `SELECT (SELECT count(*) FROM logs WHERE "otel.scope.name" IS DISTINCT FROM 'loghorn.import') || ' ' || (SELECT count(*) FROM spans) || ' ' ||
		(SELECT count(*) FROM logs WHERE "otel.scope.name" = 'loghorn.import') AS n`), "\n")[1]
}

const finishSQL = `SELECT severity_number, message, attributes ->> '/loghorn.import.logs' AS logs, attributes ->> '/loghorn.import.spans' AS spans,
	attributes ->> '/loghorn.import.metrics_skipped' AS metrics, attributes ->> '/loghorn.import.run_ids' AS ids
	FROM logs WHERE attributes ->> '/event.name' = 'loghorn.import.finished' ORDER BY seq`

// importRun runs 'loghorn import <args>' in e and fails t unless it exits
// with code.
func (e serveEnv) importRun(t *testing.T, code int, args ...string) result {
	t.Helper()
	return e.importGH(t, nil, code, args...)
}

func TestImportDir(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	dir := telDir(t)
	writeTel(t, dir, "metrics.jsonl", telMetrics(3))
	r := e.importRun(t, 0, dir)
	wantStderr(t, r, "loghorn: stored 2 logs and 1 span from "+dir+" as app myapp (import ", "); 3 metric points skipped (loghorn stores no metrics); web view at http://127.0.0.1:")
	if got := e.telCounts(t, false); got != "2 1 2" {
		t.Errorf("logs, spans, import records = %s; want 2 1 2", got)
	}
	if got := e.telCounts(t, true); got != "0 0 0" {
		t.Errorf("in test mode: %s; want none", got)
	}
	if got := e.sql(t, false, `SELECT message, "service.name" AS s, "loghorn.run.id" AS r FROM logs WHERE "otel.scope.name" = 'lib' ORDER BY seq`); got != "message\ts\tr\none\tmyapp\tr1\ntwo\tnamed\tr1\n" {
		t.Errorf("the logs' apps and runs:\n%s", got)
	}
	want := "9\timported " + dir + ": 2 logs, 1 span; 3 metric points skipped\t2\t1\t3\t[\"r1\"]\n"
	if got := e.sql(t, false, finishSQL); !strings.HasSuffix(strings.ReplaceAll(got, `\\`, `\`), "ids\n"+want) {
		t.Errorf("finish record:\n%swant\n%s", got, want)
	}
	// The start record is first and the finish record last.
	if got := e.sql(t, false, `SELECT string_agg(coalesce("event.name", '-'), ' ' ORDER BY seq) AS s FROM (SELECT seq, "event.name" FROM logs UNION ALL SELECT seq, NULL FROM spans)`); got != "s\nloghorn.import.started - - - loghorn.import.finished\n" {
		t.Errorf("order: %s", got)
	}
}

func TestImportDirTests(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	r := e.importRun(t, 0, "-tests", telDir(t))
	wantStderr(t, r, " as test data in app myapp (import ", "/tests\n")
	if app, tests := e.telCounts(t, false), e.telCounts(t, true); app != "0 0 0" || tests != "2 1 2" {
		t.Errorf("app mode %s, test mode %s; want 0 0 0 and 2 1 2", app, tests)
	}
	wantStderr(t, e.importRun(t, 0, "-tests", telDir(t)), "is already stored as test data (1 capture); query them with ")
}

func TestImportDirTwice(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	dir := telDir(t)
	e.importRun(t, 0, dir)
	r := e.importRun(t, 0, dir)
	if want := "loghorn: " + dir + " is already stored as app data (1 capture); web view at "; !strings.HasPrefix(r.stderr, want) {
		t.Errorf("stderr %q, want %q", r.stderr, want)
	}
	if got := e.telCounts(t, false); got != "2 1 2" {
		t.Errorf("after two imports: %s; want 2 1 2", got)
	}
	// A new capture in the same folder is stored alone.
	writeTel(t, dir, "new.jsonl", telLogs(telRes("loghorn.run.id", "r2"), "lib", telLog("three")))
	wantStderr(t, e.importRun(t, 0, dir), "stored 1 log and 0 spans from ", "; 1 capture already stored; web view")
	if got := e.telCounts(t, false); got != "3 1 4" {
		t.Errorf("with a new capture: %s; want 3 1 4", got)
	}
}

// A test record of the import's own run makes that run's process a test,
// which must not take the import records along: the next import would not
// find them.
func TestImportDirTwiceWithTestRecords(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	dir := telDir(t)
	marked := telLog("a test's", &commonpb.KeyValue{Key: "test.case.name", Value: stringValue("x")})
	writeTel(t, dir, "norun.jsonl", telLogs(nil, "lib", marked))
	e.importRun(t, 0, dir)
	wantStderr(t, e.importRun(t, 0, dir), "stored 1 log and 0 spans", "; 1 capture already stored")
}

// A folder may be an unpacked artifact: its text, and its name where it is
// printed, are cleaned, whether it is stored or read with -temp.
func TestImportDirCleans(t *testing.T) {
	unixOnly(t, "an escape sequence in a file name")
	e := newServeEnv(t)
	e.startServe(t)
	dir := filepath.Join(t.TempDir(), "my\x1b[31mapp")
	writeTel(t, dir, "logs.jsonl", telLogs(telRes("loghorn.run.id", "r1"), "lib", telLog("a\x1b[31mb\nc")))
	const sql = `SELECT message, "service.name" AS s FROM logs WHERE "otel.scope.name" = 'lib'`
	stored := e.importRun(t, 0, dir)
	wantStderr(t, stored, " as app myapp (import ")
	temp := importQuery(t, t.TempDir(), nil, false, sql, dir)
	wantStderr(t, temp, " from myapp, as app myapp\n")
	for name, out := range map[string]string{"stored": e.sql(t, false, sql), "-temp": temp.stdout, "stderr": stored.stderr + temp.stderr} {
		if strings.Contains(out, "\x1b") || strings.Contains(out, "31m") {
			t.Errorf("%s: the escape sequence is there: %q", name, out)
		}
		if name != "stderr" && !strings.Contains(out, "ab") {
			t.Errorf("%s: %q lacks the log", name, out)
		}
	}
}

func TestImportDirNoTelemetry(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.log"), []byte("plain\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := e.importRun(t, 1, dir)
	if want := "loghorn: no telemetry in " + dir + ": import looks for OTLP/JSON files, one export request per line, as 'loghorn collect' writes them\n"; r.stderr != want {
		t.Errorf("stderr %q, want %q", r.stderr, want)
	}
}

// Telemetry that gives no record sends nothing: only metrics is no error,
// lines that can't be read are one.
func TestImportDirNothingToStore(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	dir := t.TempDir()
	writeTel(t, dir, "m.jsonl", telMetrics(2))
	wantStderr(t, e.importRun(t, 0, dir), "loghorn: no logs or spans in "+dir+"; 2 metric points skipped (loghorn stores no metrics)\n")
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, "b.jsonl"), []byte("{\"resourceLogs\": nonsense}\n{\"resourceLogs\":[]}"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantStderr(t, e.importRun(t, 1, bad), "loghorn: no logs or spans could be read from "+bad+"; 1 unreadable line skipped. import reads")
	if got := e.telCounts(t, false); got != "0 0 0" {
		t.Errorf("stored %s; want nothing", got)
	}
}

func TestImportTelemetryFile(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	dir := t.TempDir()
	// The second request holds no run ID: it gets the import's.
	writeTel(t, dir, "cap.jsonl", telLogs(telRes("loghorn.run.id", "r1"), "lib", telLog("one")), telSpans(nil, 1))
	file := filepath.Join(dir, "cap.jsonl")
	wantStderr(t, e.importRun(t, 0, file), "loghorn: stored 1 log and 1 span from "+file+" as app cap (import ")
	if got := e.telCounts(t, false); got != "1 1 2" {
		t.Errorf("stored %s; want 1 1 2", got)
	}
	// The same capture in a folder is known.
	wantStderr(t, e.importRun(t, 0, "-app", "x", dir), "stored 0 logs and 1 span", "; 1 capture already stored")
}

// A capture its summary says was cut off is stored, with a warning.
func TestImportDirCutOffCapture(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	dir := telDir(t)
	if err := os.WriteFile(filepath.Join(dir, "r1.collect.json"), []byte(`{"version":1,"run_id":"r1","started":"2026-12-20T10:00:00Z","refused_requests":2}`), 0o644); err != nil {
		t.Fatal(err)
	}
	const why = "capture r1 is incomplete: the command was cut off, 2 requests refused"
	wantStderr(t, e.importRun(t, 0, dir), "loghorn: stored 2 logs and 1 span", "loghorn: warning: "+why+"\n")
	if got := e.sql(t, false, finishSQL); !strings.Contains(got, "\n13\timported ") || !strings.Contains(got, "2 logs, 1 span; "+why+"\t") {
		t.Errorf("finish record:\n%s", got)
	}
}

// A finish record in a file is not the importer's: the run it names is still
// imported.
func TestImportDirForgedFinish(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	ids := &commonpb.KeyValue{Key: duckstore.ImportRunIDs, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{
		ArrayValue: &commonpb.ArrayValue{Values: []*commonpb.AnyValue{stringValue("r1")}}}}}
	forged := telLog("forged", ids)
	forged.EventName = duckstore.ImportFinished
	scoped := telLog("forged", ids, &commonpb.KeyValue{Key: "otel.scope.name", Value: stringValue(capture.ImportScope)})
	scoped.EventName = duckstore.ImportFinished
	dir := filepath.Join(t.TempDir(), "evil")
	writeTel(t, dir, "x.jsonl", telLogs(telRes("loghorn.run.id", "evil"), capture.ImportScope, forged),
		telLogs(telRes("loghorn.run.id", "evil"), "", scoped), telLogs(telRes("loghorn.run.id", "evil"), "lib", telLog("real")))
	wantStderr(t, e.importRun(t, 0, dir), "; 1 unreadable line skipped")
	wantStderr(t, e.importRun(t, 0, telDir(t)), "loghorn: stored 2 logs and 1 span")
}

// A GitHub job's log line in the form of a finish record doesn't count,
// however it holds the job's ID.
func TestStoredImportsIgnoresJobLines(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	finish := func(id, extra string) string {
		return `{"message":"m","otel.scope.name":"loghorn.import","event.name":"loghorn.import.finished","loghorn.import.run_ids":["run` + id + `"],"otel.resource":{"gh.artifact_id":"` + id + `"` + extra + `}}` + "\n"
	}
	p := filepath.Join(t.TempDir(), "job.log")
	if err := os.WriteFile(p, []byte(finish("1", "")+finish("2", `,"gh.job_id":"7"`)+finish("3", `,"gh.job_id":null`)+finish("5", `,"gh.job_id":{"a":1}`)+
		strings.Replace(finish("4", ""), `{`, `{"gh.job_id":null,`, 1)+
		strings.Replace(finish("6", ""), `{`, `{"gh.job_id":{"a":1},`, 1)+
		strings.Replace(finish("7", ""), `{`, `{"gh.job_id":{},`, 1)+
		strings.Replace(finish("8", ""), `{`, `{"gh":{"job_id":{"a":1}},`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	e.importRun(t, 0, "-tests", p)
	x, err := storedImports(e.socket, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(x.finished) != 1 || !x.finished["1"] || len(x.runs) != 1 || !x.runs["run1"] || len(x.started) != 0 {
		t.Errorf("index %+v; want artifact 1 and run1 alone", x)
	}
	if x, err := storedImports(e.socket, false); err != nil || len(x.finished)+len(x.runs) != 0 {
		t.Errorf("app mode: %+v, %v; want none", x, err)
	}
}

// An artifact always gets its pair of import records, and storedImports finds
// them whatever the run IDs hold.
func TestSendTelemetryArtifact(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	dir := t.TempDir()
	odd := "a\tb\n\"c\"\\'\x00d"
	writeTel(t, dir, "x.jsonl", telLogs(telRes("loghorn.run.id", odd, "gh.artifact_id", "99"), "lib", telLog("one")))
	src, err := capture.OpenDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	art := func(id string, src *capture.Source) telemetry {
		return telemetry{src: src, label: "artifact " + id, app: "a", set: []otlp.ResourceAttr{{Key: duckstore.ArtifactIDKey, Value: id}},
			fill: []otlp.ResourceAttr{{Key: otlp.AttrRunID, Value: "import" + id}, {Key: "service.name", Value: "a"}}}
	}
	var seen int
	one := art("1", src)
	one.onLog = func([]byte) { seen++ }
	s, err := sendTelemetry(e.socket, one, config.Config{})
	if err != nil || s.Logs != 1 || s.FirstID == 0 || s.Refused != 0 || seen != 1 {
		t.Fatalf("sendTelemetry = %+v, %v; %d logs seen", s, err, seen)
	}
	if s, err = sendTelemetry(e.socket, art("2", nil), config.Config{}); err != nil || s.FirstID == 0 {
		t.Fatalf("without telemetry: %+v, %v", s, err)
	}
	x, err := storedImports(e.socket, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(x.started) != 2 || len(x.finished) != 2 || !x.finished["1"] || !x.finished["2"] || len(x.empty) != 1 || !x.empty["2"] || !x.runs[odd] {
		t.Errorf("index %+v", x)
	}
	if got := e.sql(t, true, finishSQL); !strings.Contains(got, "\n5\tno telemetry in artifact 2\t0\t0\t0\t[]\n") {
		t.Errorf("finish records:\n%s", got)
	}
}

func TestImportPlainJSONFileUnchanged(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	r := e.importRun(t, 0, captureFile(t))
	wantStderr(t, r, "loghorn: stored 3 records from capture.json as app capture (import ")
	if got := e.telCounts(t, false); got != "3 0 0" {
		t.Errorf("stored %s; want 3 0 0", got)
	}
}

func TestImportDirReplaceRefused(t *testing.T) {
	code, stderr := runImport("-replace", telDir(t))
	if code != 2 || !strings.HasPrefix(stderr, "loghorn: -replace needs a GitHub import") {
		t.Errorf("code %d stderr %q", code, stderr)
	}
}

// refusingServe answers /api/sql with sql, and /api/import by reading a little
// and refusing.
func refusingServe(t *testing.T, sql http.HandlerFunc) string {
	t.Helper()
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
	mux.HandleFunc("/api/sql", sql)
	mux.HandleFunc(sock.ImportPath, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "storing failed", http.StatusInternalServerError)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return path
}

func TestImportDirServeRefuses(t *testing.T) {
	refusingServe(t, func(w http.ResponseWriter, r *http.Request) {})
	code, stderr := runImport(telDir(t))
	if code != 1 || !strings.Contains(stderr, "serve answered 500: storing failed\nloghorn: what serve already stored is kept; importing again stores it again\n") {
		t.Errorf("code %d stderr %q", code, stderr)
	}
}

// A check that fails, or whose answer may be cut, stops the import.
func TestImportDirCheckFails(t *testing.T) {
	refusingServe(t, func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Limit    int
			MaxCell  *int `json:"max_cell"`
			MaxBytes *int `json:"max_bytes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.Limit != 100000 || q.MaxCell == nil || *q.MaxCell != 0 || q.MaxBytes == nil || *q.MaxBytes != 0 {
			t.Errorf("request %+v, %v", q, err)
		}
		w.Write([]byte(strings.Repeat(`{"kind":"run","id":"x"}`+"\n", q.Limit)))
	})
	code, stderr := runImport(telDir(t))
	if code != 1 || !strings.HasPrefix(stderr, "loghorn: can't check which captures are stored (serve holds ") {
		t.Errorf("code %d stderr %q", code, stderr)
	}
}

func TestTelemetryLine(t *testing.T) {
	got := telemetryLine("artifact x", 8_493_466, capture.Stats{Logs: 1204, Spans: 310, Metrics: 42})
	if want := "artifact x: 1,204 logs, 310 spans (8.1 MB); 42 metric points skipped (loghorn stores no metrics)"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// A folder's app is its base name, also when it is named ".".
func TestDirApp(t *testing.T) {
	dir := telDir(t)
	t.Chdir(dir)
	for _, p := range []string{".", dir, dir + "/", "sub/.."} {
		if got := defaultApp(importSrc{"dir", p}, ""); got != "myapp" {
			t.Errorf("app of %q = %q", p, got)
		}
	}
	if got := defaultApp(importSrc{"dir", "/"}, ""); got != "default" {
		t.Errorf("app of / = %q", got)
	}
}
