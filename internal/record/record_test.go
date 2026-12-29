package record

import (
	"bufio"
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/entry"
)

func norm(t *testing.T, line string, in config.Input) (Record, bool) {
	t.Helper()
	return Normalize(adapter.New(in).ParseLine([]byte(line)), in)
}

func fixture(t *testing.T, name string) []string {
	t.Helper()
	f, err := os.Open("../../testdata/web/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

var auto = config.Default().Input

func TestNormalizePinoDB(t *testing.T) {
	r, ok := norm(t, fixture(t, "pino.log")[0], auto)
	if !ok {
		t.Fatal("not ok")
	}
	if r.Fields["labels.schema"] != "db" {
		t.Errorf("labels.schema = %v", r.Fields["labels.schema"])
	}
	if got := r.Fields["databaseContext.metadata.operation"]; got != "CREATE" {
		t.Errorf("operation = %v", got)
	}
	if _, ok := r.Fields["timestamp"]; !ok {
		t.Error("no timestamp")
	}
	if _, ok := r.Fields["time"]; ok {
		t.Error("time key should be promoted to timestamp")
	}
	if r.Fields["labels.schema"] != "db" || r.Fields["severity_text"] != "INFO" {
		t.Errorf("labels.schema=%v severity_text=%v", r.Fields["labels.schema"], r.Fields["severity_text"])
	}
	if !r.Time.Equal(time.Date(2026, 11, 17, 17, 0, 1, 123e6, time.UTC)) {
		t.Errorf("Time = %v", r.Time)
	}
}

func paths(r Record, skip ...string) []string {
	var out []string
nextKey:
	for k := range r.Fields {
		for _, s := range skip {
			if k == s {
				continue nextKey
			}
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestNormalizeGcloudSameFieldsAsPino(t *testing.T) {
	pino, ok := norm(t, fixture(t, "pino.log")[1], auto)
	if !ok {
		t.Fatal("pino not ok")
	}
	gc, ok := norm(t, fixture(t, "gcloud.json")[0], auto)
	if !ok {
		t.Fatal("gcloud not ok")
	}
	for _, k := range paths(pino, "labels.schema", "timestamp") {
		if !reflect.DeepEqual(pino.Fields[k], gc.Fields[k]) {
			t.Errorf("field %q: pino %v, gcloud %v", k, pino.Fields[k], gc.Fields[k])
		}
	}
	for _, k := range paths(gc) {
		if strings.HasPrefix(k, "jsonPayload.") {
			t.Errorf("unexpected prefixed path %q", k)
		}
	}
	for _, k := range []string{"receiveTimestamp", "insertId", "resource.type", "logName", "resource.labels.service_name"} {
		if _, ok := gc.Fields[k]; !ok {
			t.Errorf("gcloud missing %q", k)
		}
	}
}

func TestNormalizeSnakeCase(t *testing.T) {
	line := fixture(t, "gcloud.json")[2]
	for _, naming := range []config.FieldNaming{config.NamingAuto, config.NamingSnake} {
		in := auto
		in.FieldNaming = naming
		r, ok := norm(t, line, in)
		if !ok {
			t.Fatalf("%s: not ok", naming)
		}
		if r.Fields["message"] != "upstream failed" || r.Fields["httpRequest.status"] != json.Number("503") || r.Fields["insertId"] != "i3" {
			t.Errorf("%s: fields = %v", naming, r.Fields)
		}
	}
	in := auto
	in.FieldNaming = config.NamingCamel
	r, ok := norm(t, line, in)
	if !ok {
		t.Fatal("camel: not ok")
	}
	if _, ok := r.Fields["message"]; ok {
		t.Error("camel: json_payload must not be unwrapped")
	}
	if _, ok := r.Fields["httpRequest.status"]; ok {
		t.Error("camel: http_request must not be promoted")
	}
	// Ruling R2: nothing is dropped; the keys stay payload.
	if r.Fields["json_payload.message"] != "upstream failed" || r.Fields["http_request.status"] != json.Number("503") {
		t.Errorf("camel: data hidden: %v", r.Fields)
	}
}

func TestNormalizeUnlabelled(t *testing.T) {
	for _, line := range []string{
		"> app@1.0.0 start",
		`{"severity":"INFO","message":"no labels"}`,
		`{"labels":{"schema":""},"message":"empty"}`,
	} {
		if r, ok := norm(t, line, auto); !ok || r.Source != SourceLog {
			t.Errorf("%q: source %q ok=%v, want a log record", line, r.Source, ok)
		}
	}
}

func TestNormalizeActionsPrefix(t *testing.T) {
	lines := fixture(t, "actions.log")
	r, ok := norm(t, lines[3], auto)
	if !ok {
		t.Fatal("prefixed pino line not ok")
	}
	if len(r.Raw) == 0 || r.Raw[0] != '{' {
		t.Errorf("Raw = %q", r.Raw)
	}
	if !r.Time.Equal(time.Date(2026, 11, 17, 17, 0, 31, 500e6, time.UTC)) {
		t.Errorf("Time = %v, want the JSON time", r.Time)
	}
	r, ok = norm(t, lines[4], auto)
	if !ok {
		t.Fatal("untimed prefixed line not ok")
	}
	if !r.Time.Equal(time.Date(2026, 11, 17, 17, 0, 32, 400000000, time.UTC)) {
		t.Errorf("Time = %v, want the prefix time", r.Time)
	}
	if r.Fields["severity_text"] != "WARNING" {
		t.Errorf("severity_text = %v (recomputed from stripped bytes)", r.Fields["severity_text"])
	}
	for _, i := range []int{0, 1, 2, 6} {
		if r, ok := norm(t, lines[i], auto); !ok || r.Fields["labels.schema"] != nil {
			t.Errorf("line %d: want an unlabelled record, got %v ok=%v", i, r.Fields, ok)
		}
	}
}

func TestNormalizeActionsSeverityNumeric(t *testing.T) {
	in := auto
	in.Severity = config.SeverityNumeric
	r, ok := norm(t, `2026-11-17T17:00:30.1234567Z {"severity":500,"labels":{"schema":"x"}}`, in)
	if !ok || r.Fields["severity_text"] != "ERROR" {
		t.Errorf("ok=%v severity_text=%v", ok, r.Fields["severity_text"])
	}
}

func TestNormalizeBigInt(t *testing.T) {
	r, ok := norm(t, `{"x":1763400000123456789,"labels":{"schema":"a"}}`, auto)
	if !ok {
		t.Fatal("not ok")
	}
	if got := r.Fields["x"]; got != json.Number("1763400000123456789") {
		t.Errorf("x = %#v", got)
	}
}

func TestNormalizeYAMLEntry(t *testing.T) {
	yaml := "---\nseverity: INFO\nlabels:\n  schema: db\njsonPayload:\n  rows: 3\n  big: 1763400000123456789\n  ratio: 0.5\n"
	r, ok := norm(t, yaml, auto)
	if !ok {
		t.Fatal("not ok")
	}
	if r.Fields["rows"] != json.Number("3") || r.Fields["ratio"] != json.Number("0.5") || r.Fields["big"] != json.Number("1763400000123456789") {
		t.Errorf("fields = %#v", r.Fields)
	}
}

func TestNormalizeArrayNotFlattened(t *testing.T) {
	r, ok := norm(t, fixture(t, "pino.log")[3], auto)
	if !ok {
		t.Fatal("not ok")
	}
	arr, isArr := r.Fields["tags"].([]any)
	if !isArr || len(arr) != 2 {
		t.Errorf("tags = %#v", r.Fields["tags"])
	}
	if _, ok := r.Fields["tags.0"]; ok {
		t.Error("array was flattened")
	}
}

func TestNormalizeCollision(t *testing.T) {
	r, ok := norm(t, `{"severity":"ERROR","labels":{"schema":"a"},"jsonPayload":{"severity":"high","labels":{"x":1},"k":2}}`, auto)
	if !ok {
		t.Fatal("not ok")
	}
	if r.Fields["severity_text"] != "ERROR" || r.Fields["severity"] != nil || r.Fields["jsonPayload.severity"] != "high" {
		t.Errorf("severity_text=%v severity=%v jsonPayload.severity=%v", r.Fields["severity_text"], r.Fields["severity"], r.Fields["jsonPayload.severity"])
	}
	if r.Fields["jsonPayload.labels.x"] != json.Number("1") || r.Fields["k"] != json.Number("2") {
		t.Errorf("fields = %v", r.Fields)
	}
}

func TestNormalizeNoObject(t *testing.T) {
	if r, ok := Normalize(entry.Entry{Raw: []byte("plain"), Message: "plain"}, auto); !ok || r.Fields["message"] != "plain" {
		t.Error("plain text is a text record")
	}
}

// A Cloud Run request log has an httpRequest and nothing else: no payload and
// no labels.schema. It is a record with its httpRequest.* fields, in either
// key spelling.
func TestNormalizeHTTPRequestOnly(t *testing.T) {
	for _, line := range []string{
		`{"insertId":"r1","timestamp":"2026-11-17T17:00:00Z","severity":"INFO","logName":"projects/p/logs/run.googleapis.com%2Frequests","httpRequest":{"requestMethod":"GET","requestUrl":"https://x.run.app/a?b=1","status":200,"latency":"0.0025s"}}`,
		`{"insert_id":"r1","timestamp":"2026-11-17T17:00:00Z","severity":"INFO","log_name":"projects/p/logs/run.googleapis.com%2Frequests","http_request":{"requestMethod":"GET","requestUrl":"https://x.run.app/a?b=1","status":200,"latency":"0.0025s"}}`,
	} {
		r, ok := norm(t, line, auto)
		if !ok {
			t.Fatalf("not ok: %s", line)
		}
		if r.Fields["httpRequest.status"] != json.Number("200") || r.Fields["httpRequest.requestMethod"] != "GET" {
			t.Errorf("fields = %v", r.Fields)
		}
	}
}

// An httpRequest that is not an object is kept as a plain field.
func TestNormalizeHTTPRequestNotObject(t *testing.T) {
	if r, ok := norm(t, `{"httpRequest":"GET /"}`, auto); !ok || r.Fields["httpRequest"] != "GET /" {
		t.Errorf("fields %v ok=%v for a non-object httpRequest", r.Fields, ok)
	}
}

// The api request line as pino writes it locally (httpRequest at the root of
// the line) and as Cloud Logging stores it (promoted to LogEntry.httpRequest,
// beside jsonPayload) gives the same httpRequest.* fields and labels.schema;
// the flat latency stays a separate payload field.
func TestNormalizeHTTPRequestLocalAndCloudSame(t *testing.T) {
	hr := `{"requestMethod":"POST","requestUrl":"http://localhost:3000/api/v1/bids","requestSize":42,"status":201,"responseSize":17,"userAgent":"ua","remoteIp":"","latency":"0.012s"}`
	local := `{"severity":"INFO","time":"2026-11-18T01:05:42.142Z","pid":5978,"hostname":"h","logging.googleapis.com/labels":{"schema":"api"},"message":"API request: POST /api/v1/bids returned 201 in 0.012s","latency":"0.012s","requestId":"r","httpRequest":` + hr + `,"api":{"methodName":"POST /api/v1/bids"}}`
	cloud := `{"insertId":"i","timestamp":"2026-11-18T01:05:42.142Z","severity":"INFO","labels":{"schema":"api","instanceId":"x"},"httpRequest":` + hr + `,"jsonPayload":{"pid":5978,"hostname":"h","message":"API request: POST /api/v1/bids returned 201 in 0.012s","latency":"0.012s","requestId":"r","api":{"methodName":"POST /api/v1/bids"}}}`
	pick := func(r Record) map[string]any {
		out := map[string]any{}
		for k, v := range r.Fields {
			if strings.HasPrefix(k, "httpRequest.") || k == "latency" || k == "api.methodName" {
				out[k] = v
			}
		}
		return out
	}
	var got []map[string]any
	for _, line := range []string{local, cloud} {
		r, ok := norm(t, line, auto)
		if !ok || r.Fields["labels.schema"] != "api" {
			t.Fatalf("ok=%v labels.schema=%v", ok, r.Fields["labels.schema"])
		}
		got = append(got, pick(r))
	}
	if !reflect.DeepEqual(got[0], got[1]) {
		t.Errorf("local %v\ncloud %v", got[0], got[1])
	}
	if len(got[0]) != 10 || got[0]["httpRequest.status"] != json.Number("201") || got[0]["latency"] != "0.012s" {
		t.Errorf("fields = %v", got[0])
	}
}

func TestNormalizePlainText(t *testing.T) {
	e := adapter.RawTextAdapter{}
	ent, _ := e.Parse([]byte("panic: boom\n"))
	r, ok := Normalize(ent, auto)
	if !ok || r.Source != SourceLog || r.Fields["message"] != "panic: boom" || string(r.Raw) != "panic: boom" {
		t.Fatalf("got %+v ok=%v", r, ok)
	}
	if text, n := Level(r.Fields); text != "" || n != 0 {
		t.Errorf("level set without detection: %v", r.Fields)
	}
	ts := time.Date(2026, 11, 17, 16, 59, 3, 0, time.UTC)
	ent.Timestamp = ts
	ent.SeverityText, ent.SeverityNumber = "ERROR", 17
	r, _ = Normalize(ent, auto)
	if !r.Time.Equal(ts) || r.Fields["severity_text"] != "ERROR" || r.Fields["timestamp"] == nil {
		t.Errorf("time/level: %+v", r)
	}
}

func TestNormalizePlainTextBlank(t *testing.T) {
	for _, l := range []string{"", "   ", "\r\n"} {
		ent, _ := adapter.RawTextAdapter{}.Parse([]byte(l))
		if _, ok := Normalize(ent, auto); ok {
			t.Errorf("%q accepted", l)
		}
	}
}

func TestNormalizeUnlabeledJSON(t *testing.T) {
	r, ok := norm(t, `{"msg":"hi","level":"info"}`, auto)
	if !ok || r.Source != SourceLog || r.Fields["msg"] != "hi" {
		t.Fatalf("got %+v ok=%v", r, ok)
	}
}

func TestNormalizeDottedKeyWins(t *testing.T) {
	for _, line := range []string{
		`{"http":{"route":"a"},"http.route":"b","labels":{"schema":"x"}}`,
		`{"labels":{"schema":"x"},"http.route":"b","http":{"route":"a"}}`,
	} {
		r, ok := norm(t, line, auto)
		if !ok || r.Fields["http.route"] != "b" || r.Fields[NestedPrefix+"http.route"] != "a" {
			t.Errorf("%s: %v", line, r.Fields)
		}
	}
	r, _ := norm(t, `{"http":{"route":"a"},"http.route":"a","labels":{"schema":"x"}}`, auto)
	if r.Fields["http.route"] != "a" {
		t.Errorf("equal: %v", r.Fields)
	}
	for k := range r.Fields {
		if len(k) > len(NestedPrefix) && k[:len(NestedPrefix)] == NestedPrefix {
			t.Errorf("equal values left %s", k)
		}
	}
	// Inside jsonPayload too.
	r, _ = norm(t, `{"jsonPayload":{"http":{"route":"a"},"http.route":"b"},"labels":{"schema":"x"}}`, auto)
	if r.Fields["http.route"] != "b" || r.Fields[NestedPrefix+"http.route"] != "a" {
		t.Errorf("jsonPayload: %v", r.Fields)
	}
}

func TestSpanAttributeDottedKeyWins(t *testing.T) {
	r := spanOf(t, `{"span_id":"a","start":"2026-11-17T17:00:00Z","name":"x","attributes":{"db":{"system":"pg"},"db.system":"mysql"}}`)
	if r.Fields["db.system"] != "mysql" || r.Fields[NestedPrefix+"db.system"] != "pg" {
		t.Errorf("%v", r.Fields)
	}
}

func TestNormalizePlainTextActionsPrefix(t *testing.T) {
	r, ok := norm(t, "2026-11-17T16:59:03.3117850Z Current runner version: '2.338.2'", auto)
	if !ok || r.Fields["message"] != "Current runner version: '2.338.2'" || string(r.Raw) != "Current runner version: '2.338.2'" ||
		!r.Time.Equal(time.Date(2026, 11, 17, 16, 59, 3, 311785000, time.UTC)) {
		t.Fatalf("got %+v ok=%v", r, ok)
	}
}

func TestNormalizeCollisionsDropNothing(t *testing.T) {
	r, _ := norm(t, `{"a":{"b":{"c":1}},"a.b":{"c":2},"a.b.c":3,"labels":{"schema":"x"}}`, auto)
	seen := map[any]bool{}
	for k, v := range r.Fields {
		if strings.HasSuffix(k, "a.b.c") {
			seen[v] = true
		}
	}
	for _, want := range []any{json.Number("1"), json.Number("2"), json.Number("3")} {
		if !seen[want] {
			t.Errorf("value %v lost: %v", want, r.Fields)
		}
	}
	r, _ = norm(t, `{"_nested.http.route":"c","http":{"route":"a"},"http.route":"b","labels":{"schema":"x"}}`, auto)
	if r.Fields["http.route"] != "b" || r.Fields["_nested.http.route"] != "c" || r.Fields["_nested._nested.http.route"] != "a" {
		t.Errorf("swap overwrote: %v", r.Fields)
	}
	// A literal key equal to a promoted path is kept under _nested.
	r, _ = norm(t, `{"labels":{"schema":"x"},"labels.schema":"y"}`, auto)
	if r.Fields["labels.schema"] != "x" || r.Fields["_nested.labels.schema"] != "y" {
		t.Errorf("protected: %v", r.Fields)
	}
	// Literal in jsonPayload, nested at the root.
	r, _ = norm(t, `{"http":{"route":"a"},"jsonPayload":{"http.route":"b"},"labels":{"schema":"x"}}`, auto)
	if r.Fields["http.route"] != "b" || r.Fields["_nested.http.route"] != "a" {
		t.Errorf("literal first: %v", r.Fields)
	}
}

// TestPromotedClash: promoted values that meet at one path all stay. The last
// one keeps the path, and the others take names no other field has.
func TestPromotedClash(t *testing.T) {
	n := func(s string) json.Number { return json.Number(s) }
	for line, want := range map[string]map[string]any{
		`{"labels":{"a":{"b":1},"a.b":2}}`:                           {"labels.a.b": n("2"), "_nested.labels.a.b": n("1")},
		`{"labels":{"a":{"b":1},"a.b":1}}`:                           {"labels.a.b": n("1")},
		`{"labels":{"a":1},"logging.googleapis.com/labels":{"a":2}}`: {"labels.a": n("2"), "_nested.labels.a": n("1")},
		`{"logging.googleapis.com/trace":"x","trace":"y"}`:           {"trace": "y", "_nested.trace": "x"},
		// The name is taken: the line's own field keeps it.
		`{"labels":{"a":{"b":1},"a.b":2},"_nested.labels.a.b":3}`: {"labels.a.b": n("2"), "_nested.labels.a.b": n("3"), "_nested._nested.labels.a.b": n("1")},
		`{"labels":{"a":{"b":1},"a.b":2},"labels.a.b":4}`:         {"labels.a.b": n("2"), "_nested.labels.a.b": n("4"), "_nested._nested.labels.a.b": n("1")},
	} {
		if r := normalizeJSON(t, line); !reflect.DeepEqual(r.Fields, want) {
			t.Errorf("%s:\n got %v\nwant %v", line, r.Fields, want)
		}
	}
}
