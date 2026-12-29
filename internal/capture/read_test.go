package capture

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/record"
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

var testNow = time.Date(2030, 1, 2, 3, 4, 5, 6, time.UTC)

type kvs = []*commonpb.KeyValue

func str(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: strValue(v)}
}

func strValue(v string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}
}

func mapOf(vs ...*commonpb.KeyValue) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: &commonpb.KeyValueList{Values: vs}}}
}

func nested(k string, vs ...*commonpb.KeyValue) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: mapOf(vs...)}
}

func logsReq(res kvs, scope string, recs ...*logspb.LogRecord) *collogspb.ExportLogsServiceRequest {
	return &collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource:  &respb.Resource{Attributes: res},
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: scope}, LogRecords: recs}},
	}}}
}

func spansReq(res kvs, scope string, spans ...*tracepb.Span) *coltracepb.ExportTraceServiceRequest {
	return &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource:   &respb.Resource{Attributes: res},
		ScopeSpans: []*tracepb.ScopeSpans{{Scope: &commonpb.InstrumentationScope{Name: scope}, Spans: spans}},
	}}}
}

func logRec(msg string, attrs ...*commonpb.KeyValue) *logspb.LogRecord {
	return &logspb.LogRecord{TimeUnixNano: 1_800_000_000_000_000_000, Body: strValue(msg), Attributes: attrs}
}

func span(name string, attrs ...*commonpb.KeyValue) *tracepb.Span {
	return &tracepb.Span{
		TraceId: bytes.Repeat([]byte{1}, 16), SpanId: bytes.Repeat([]byte{2}, 8), Name: name,
		StartTimeUnixNano: 1_800_000_000_000_000_000, EndTimeUnixNano: 1_800_000_000_500_000_000, Attributes: attrs,
	}
}

// line is req as a telemetry file holds it.
func line(t *testing.T, req proto.Message) string {
	t.Helper()
	b, err := otlp.MarshalJSON(req)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

type sunk struct{ logs, spans []string }

func (s *sunk) sink() Sink {
	return Sink{
		Log:  func(l []byte) error { s.logs = append(s.logs, string(l)); return nil },
		Span: func(l []byte) error { s.spans = append(s.spans, string(l)); return nil },
	}
}

func readSource(t *testing.T, s *Source, o Options) (sunk, Stats) {
	t.Helper()
	var got sunk
	o.Now = func() time.Time { return testNow }
	st, err := s.Read(o, got.sink())
	if err != nil {
		t.Fatal(err)
	}
	if st.Logs != len(got.logs) || st.Spans != len(got.spans) {
		t.Errorf("stats %+v for %d logs, %d spans", st, len(got.logs), len(got.spans))
	}
	return got, st
}

func readBody(t *testing.T, body string, o Options) (sunk, Stats) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "t.jsonl")
	writeFile(t, path, body)
	s, err := OpenFile(path)
	return readSource(t, closeAtEnd(t, s, err), o)
}

// messages are the messages of stored log lines.
func messages(t *testing.T, lines []string) []string {
	t.Helper()
	var out []string
	for _, l := range lines {
		m, _ := logFields(t, l)["message"].(string)
		out = append(out, m)
	}
	return out
}

// logFields are the fields a log line is stored with.
func logFields(t *testing.T, line string) map[string]any {
	t.Helper()
	r, ok := record.Normalize(adapter.New(config.Input{}).ParseLine([]byte(line)), config.Input{})
	if !ok {
		t.Fatalf("not a record: %s", line)
	}
	return r.Fields
}

func spanFields(t *testing.T, line string) map[string]any {
	t.Helper()
	r, ok := record.NormalizeSpan([]byte(line))
	if !ok {
		t.Fatalf("not a span: %s", line)
	}
	return r.Fields
}

func toStrings(lines [][]byte) []string {
	var out []string
	for _, l := range lines {
		out = append(out, string(l))
	}
	return out
}

func TestReadMatchesReceiver(t *testing.T) {
	logs := func(extra ...*commonpb.KeyValue) *collogspb.ExportLogsServiceRequest {
		untimed := logRec("two")
		untimed.TimeUnixNano = 0
		return logsReq(append(kvs{str("service.name", "app")}, extra...), "lib",
			logRec("one", str("a.b", "x"), nested("m", str("k", "v"))), untimed)
	}
	spans := func(extra ...*commonpb.KeyValue) *coltracepb.ExportTraceServiceRequest {
		return spansReq(append(kvs{str("service.name", "app")}, extra...), "lib", span("s", str("a", "b")))
	}
	body := line(t, logs(str("k", "old"), str("have", "file's"))) + "\n" +
		line(t, spans(str("k", "old"), str("have", "file's")))
	got, st := readBody(t, body, Options{
		Set:  []otlp.ResourceAttr{{Key: "k", Value: "new"}},
		Fill: []otlp.ResourceAttr{{Key: "have", Value: "ours"}, {Key: "absent", Value: "filled"}, {Key: otlp.AttrRunID, Value: "r1"}},
	})
	attrs := kvs{str("have", "file's"), str("k", "new"), str("absent", "filled"), str(otlp.AttrRunID, "r1")}
	if want := toStrings(otlp.MapLogs(logs(attrs...), testNow)); !slices.Equal(got.logs, want) {
		t.Errorf("logs\n%s\nwant\n%s", got.logs, want)
	}
	if want := toStrings(otlp.MapSpans(spans(attrs...))); !slices.Equal(got.spans, want) {
		t.Errorf("spans\n%s\nwant\n%s", got.spans, want)
	}
	if want := (Stats{Logs: 2, Spans: 1, RunIDs: []string{"r1"}}); !reflect.DeepEqual(st, want) {
		t.Errorf("stats %+v, want %+v", st, want)
	}

	// A request without a resource gets one.
	got, _ = readBody(t, `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"x"}}]}]}]}`+"\n",
		Options{Set: []otlp.ResourceAttr{{Key: "k", Value: "new"}}})
	if len(got.logs) != 1 || logFields(t, got.logs[0])["otel.resource.k"] != "new" {
		t.Errorf("no resource: %s", got.logs)
	}
}

func TestReadCutOffLastLine(t *testing.T) {
	one := line(t, logsReq(nil, "", logRec("one")))
	for _, last := range []string{one[:len(one)/2], strings.TrimSuffix(one, "\n")} {
		got, st := readBody(t, one+last, Options{})
		if st.Logs != 1 || st.LinesSkipped != 0 {
			t.Errorf("%s: %+v, %s", last, st, got.logs)
		}
	}
}

func TestReadBadLineGoesOn(t *testing.T) {
	one, two := line(t, logsReq(nil, "", logRec("one"))), line(t, logsReq(nil, "", logRec("two")))
	bad := []string{
		"not json\n",
		`{"resourceLogs":[{"resourceLogs":[]}` + "\n",
		`{"resourceLogs":7}` + "\n",
		`{"other":[]}` + "\n",
		strings.TrimSuffix(one, "\n") + one, // two requests on a line: neither is trusted
	}
	got, st := readBody(t, one+strings.Join(bad, "")+"\r\n"+strings.TrimSuffix(two, "\n")+"\r\n", Options{})
	if m := messages(t, got.logs); !slices.Equal(m, []string{"one", "two"}) || st.LinesSkipped != len(bad) {
		t.Errorf("%q, %+v", m, st)
	}
}

func setMaxLine(t *testing.T, n int) {
	old := maxLine
	maxLine = n
	t.Cleanup(func() { maxLine = old })
}

func TestReadLongLine(t *testing.T) {
	one := line(t, logsReq(nil, "", logRec("one")))
	exact := line(t, logsReq(nil, "", logRec(strings.Repeat("x", 100_000))))
	long := line(t, logsReq(nil, "", logRec(strings.Repeat("y", 100_001))))
	setMaxLine(t, len(exact)-1)
	got, st := readBody(t, one+long+exact+long+one, Options{})
	if m := messages(t, got.logs); len(m) != 3 || len(m[1]) != 100_000 || m[2] != "one" || st.LinesSkipped != 2 {
		t.Errorf("%d logs, %+v", len(m), st)
	}
	// One that never ends is counted too, once.
	if _, st := readBody(t, one+strings.Repeat("z", 300_000), Options{}); st.Logs != 1 || st.LinesSkipped != 1 {
		t.Errorf("endless: %+v", st)
	}
}

// A line that zips to a few KB must not decode to gigabytes.
func TestReadManyValues(t *testing.T) {
	one := line(t, logsReq(nil, "", logRec("one")))
	nested := strings.Repeat("[", 9000) + strings.Repeat("]", 9000) // json allows 10,000
	for name, bad := range map[string]string{
		"nested lists": `{"resourceMetrics":[],"x":[` + nested + strings.Repeat(","+nested, maxValues/9000) + "]}\n",
		"records":      `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{}` + strings.Repeat(",{}", maxObjects) + "]}]}]}\n",
		"numbers":      `{"resourceMetrics":[],"x":[0` + strings.Repeat(",0", maxValues+1) + "]}\n",
	} {
		got, st := readBody(t, bad+one, Options{})
		if m := messages(t, got.logs); !slices.Equal(m, []string{"one"}) || st.LinesSkipped != 1 {
			t.Errorf("%s: %d logs, %d skipped; want the other line's log alone, 1 skipped", name, st.Logs, st.LinesSkipped)
		}
	}
	many := make([]*logspb.LogRecord, 50_000)
	for i := range many {
		many[i] = &logspb.LogRecord{}
	}
	if _, st := readBody(t, line(t, logsReq(nil, "", many...)), Options{}); st.Logs != len(many) || st.LinesSkipped != 0 {
		t.Errorf("%d records: %+v", len(many), st)
	}
}

// zipStating makes a zip whose one entry holds body but states size bytes and
// the checksum sum.
func zipStating(t *testing.T, body string, size int, sum uint32) *Source {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	f, err := w.CreateRaw(&zip.FileHeader{Name: "t.jsonl", Method: zip.Store, CRC32: sum,
		CompressedSize64: uint64(len(body)), UncompressedSize64: uint64(size)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "a.zip")
	writeFile(t, path, b.String())
	s, err := OpenZip(path)
	return closeAtEnd(t, s, err)
}

func TestReadLyingSize(t *testing.T) {
	one := line(t, logsReq(nil, "", logRec(strings.Repeat("x", 5000))))
	body := strings.Repeat(one, 4)
	sum := crc32.ChecksumIEEE([]byte(body))
	for _, tc := range []struct {
		name          string
		size          int
		sum           uint32
		logs, skipped int
	}{
		{"true", len(body), sum, 4, 0},
		{"ends inside a line", 2*len(one) + 9, sum, 2, 1},
		{"ends at a line", 2 * len(one), sum, 2, 1},
		{"states more", len(body) + 9, sum, 4, 1},
		{"wrong checksum", len(body), sum + 1, 4, 1},
	} {
		if _, st := readSource(t, zipStating(t, body, tc.size, tc.sum), Options{}); st.Logs != tc.logs || st.LinesSkipped != tc.skipped {
			t.Errorf("%s: %+v, want %d logs, %d skipped", tc.name, st, tc.logs, tc.skipped)
		}
	}
}

// Each record is stored with its resource, so a small file can hold very much.
func TestReadManyCopies(t *testing.T) {
	old := copyBase
	copyBase = 1 << 20
	t.Cleanup(func() { copyBase = old })
	big := kvs{str("big", strings.Repeat("x", 100_000))}
	recs := make([]*logspb.LogRecord, 60)
	spans := make([]*tracepb.Span, 60)
	for i := range recs {
		recs[i], spans[i] = &logspb.LogRecord{}, &tracepb.Span{}
	}
	small := line(t, logsReq(nil, "", logRec("one")))
	// 60 copies are 6 MB, of 1 MB and 16 times 100 KB for each line.
	body := line(t, logsReq(big, "", recs...)) + small + line(t, spansReq(big, "", spans...)) + small
	if _, st := readBody(t, body, Options{}); st.Logs != 2 || st.Spans != 0 || st.LinesSkipped != 2 {
		t.Errorf("%+v", st)
	}
	if _, st := readBody(t, line(t, logsReq(big, "", recs[:20]...)), Options{}); st.Logs != 20 || st.LinesSkipped != 0 {
		t.Errorf("20 copies: %+v", st)
	}

	// The lines of one request are never all in memory.
	path := filepath.Join(t.TempDir(), "t.jsonl")
	writeFile(t, path, line(t, logsReq(kvs{str("big", strings.Repeat("x", 1<<20))}, "", recs...)))
	copyBase = old
	s, err := OpenFile(path)
	closeAtEnd(t, s, err)
	most := uint64(0)
	_, err = s.Read(Options{}, Sink{Log: func([]byte) error {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		most = max(most, m.HeapAlloc)
		return nil
	}})
	if err != nil || most == 0 || most > 32<<20 {
		t.Errorf("%v: %d bytes of heap for 60 lines of 1 MB", err, most)
	}
}

func TestReadMetricsCounted(t *testing.T) {
	points := func(run string) string {
		return line(t, &colmetricspb.ExportMetricsServiceRequest{ResourceMetrics: []*metricspb.ResourceMetrics{{
			Resource: &respb.Resource{Attributes: kvs{str(otlp.AttrRunID, run)}},
			ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{Name: "m",
				Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{{}, {}}}}}}}}}}})
	}
	_, st := readBody(t, points("a")+points("b"), Options{SkipRuns: map[string]bool{"b": true}})
	if want := (Stats{Metrics: 2, RunsSkipped: []string{"b"}}); !reflect.DeepEqual(st, want) {
		t.Errorf("%+v, want %+v", st, want)
	}
}

func TestReadCleans(t *testing.T) {
	const esc = "\x1b[31m"
	stack := "boom" + esc + "\n\tat f" + esc + "\r\n  at g"
	sp := span("s"+esc, &commonpb.KeyValue{Key: "list", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{
		ArrayValue: &commonpb.ArrayValue{Values: []*commonpb.AnyValue{strValue("v" + esc), mapOf(str("k"+esc, "v"+esc))}}}}})
	sp.Events = []*tracepb.Span_Event{{Name: "ev" + esc, Attributes: kvs{str("exception.stacktrace", stack)}}}
	sp.Status = &tracepb.Status{Message: "bad" + esc}
	raw := &commonpb.KeyValue{Key: "bytes", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BytesValue{BytesValue: []byte(esc)}}}
	lr := logRec(stack, str("key"+esc, "value"+esc), raw)
	lr.SeverityText = "INFO" + esc
	body := line(t, logsReq(kvs{str("res"+esc, "r"+esc)}, "lib"+esc, lr)) + line(t, spansReq(nil, "lib"+esc, sp))

	got, _ := readBody(t, body, Options{Clean: ghjob.CleanText})
	for _, l := range append(got.logs, got.spans...) {
		if strings.Contains(l, `\u001b`) || strings.Contains(l, "[31m") {
			t.Errorf("escape left: %s", l)
		}
	}
	const clean = "boom\n at f\n  at g"
	f := logFields(t, got.logs[0])
	for k, want := range map[string]any{"message": clean, "key": "value", "otel.resource.res": "r", "otel.scope.name": "lib",
		"severity_text": "INFO", "bytes": "G1szMW0="} {
		if f[k] != want {
			t.Errorf("%s = %q, want %q", k, f[k], want)
		}
	}
	var s struct {
		Name   string
		Status string `json:"status_message"`
		Events []struct {
			Name       string
			Attributes map[string]string
		}
	}
	if err := json.Unmarshal([]byte(got.spans[0]), &s); err != nil {
		t.Fatal(err)
	}
	if s.Name != "s" || s.Status != "bad" || s.Events[0].Name != "ev" || s.Events[0].Attributes["exception.stacktrace"] != clean {
		t.Errorf("%+v", s)
	}

	// Without Clean the text is left alone.
	if got, _ = readBody(t, body, Options{}); logFields(t, got.logs[0])["message"] != stack {
		t.Errorf("changed: %s", got.logs[0])
	}
}

const artifactKey = "gh.artifact_id"

func TestReadForgedArtifactID(t *testing.T) {
	const stored = "otel.resource." + artifactKey
	o := Options{Clean: ghjob.CleanText, Set: []otlp.ResourceAttr{{Key: artifactKey, Value: "77"}}}
	bad := str(artifactKey, "666")
	otel := func() *commonpb.KeyValue {
		return nested("otel", nested("resource", nested("gh", str("artifact_id", "666"))), str("resource."+artifactKey, "666"))
	}
	res := map[string]kvs{
		"none":              nil,
		"attribute":         {bad},
		"twice":             {bad, str("x", "y"), str(artifactKey, "667")},
		"map":               {nested("gh", str("artifact_id", "666"))},
		"map at the key":    {nested(artifactKey, str("x", "666"))},
		"escape in the key": {str("gh.\x1b[0martifact_id", "666"), nested("g\x1b[0mh", str("artifact_id", "666"))},
	}
	recs := map[string]kvs{
		"none":      nil,
		"attribute": {bad, str(stored, "666")},
		"map":       {nested("gh", str("artifact_id", "666")), nested("otel.resource", bad)},
		"otel map":  {otel()},
		// A log line of a span's shape is stored as a span.
		"span shape": {str("start", "2030-01-01T00:00:00Z"), nested("attributes", otel(), str(stored, "666")), otel()},
	}
	for rn, ra := range res {
		for an, attrs := range recs {
			t.Run(rn+"/"+an, func(t *testing.T) {
				withBody := logRec("", attrs...)
				withBody.Body = mapOf(attrs...)
				withBody.SpanId = bytes.Repeat([]byte{2}, 8)
				got, _ := readBody(t, line(t, logsReq(ra, "", logRec("m", attrs...), withBody))+line(t, spansReq(ra, "", span("s", attrs...))), o)
				if len(got.logs) != 2 || len(got.spans) != 1 {
					t.Fatalf("%d logs, %d spans", len(got.logs), len(got.spans))
				}
				for _, f := range []map[string]any{logFields(t, got.logs[0]), logFields(t, got.logs[1]), spanFields(t, got.spans[0])} {
					if f[stored] != "77" {
						t.Errorf("%s = %v in %v", stored, f[stored], f)
					}
				}
			})
		}
	}
}

func TestReadForgedImportScope(t *testing.T) {
	o := Options{Clean: ghjob.CleanText}
	name := str("otel.scope.name", ImportScope)
	otel := nested("otel", nested("scope", str("name", ImportScope)), str("scope.name", ImportScope))
	shaped := logRec("forged", str("start", "2030-01-01T00:00:00Z"), nested("attributes", name))
	shaped.SpanId = bytes.Repeat([]byte{2}, 8)
	mapBody := logRec("")
	mapBody.Body = mapOf(name, otel)

	keep := line(t, logsReq(nil, "lib", logRec("kept"))) + line(t, spansReq(nil, "lib", span("kept", str("a", ImportScope))))
	dropped := line(t, logsReq(nil, ImportScope, logRec("f"), logRec("f"))) +
		line(t, logsReq(nil, "loghorn\x1b[0m.import", logRec("f"))) +
		line(t, spansReq(nil, ImportScope, span("f"))) +
		line(t, spansReq(nil, "", span("f", name), span("f", nested("otel", nested("scope", str("name", ImportScope)))))) +
		line(t, logsReq(nil, "", shaped))
	renamed := line(t, logsReq(nil, "", logRec("m", name, otel), mapBody))

	got, st := readBody(t, keep+dropped+renamed, o)
	if st.Logs != 3 || st.Spans != 1 || st.LinesSkipped != 7 {
		t.Errorf("%+v", st)
	}
	for _, l := range got.logs {
		if f := logFields(t, l); f["otel.scope.name"] == ImportScope {
			t.Errorf("forged: %s", l)
		}
	}
	for _, l := range got.spans {
		if f := spanFields(t, l); f["otel.scope.name"] == ImportScope {
			t.Errorf("forged: %s", l)
		}
	}
}

func TestReadSkipRuns(t *testing.T) {
	run := func(id string) kvs { return kvs{str(otlp.AttrRunID, id)} }
	body := line(t, logsReq(run("b"), "", logRec("b"))) + line(t, logsReq(run("a"), "", logRec("a"))) +
		line(t, spansReq(run("a"), "", span("a"))) + line(t, logsReq(run("c"), "", logRec("c"))) +
		line(t, logsReq(run("empty"), "")) + line(t, logsReq(run(strings.Repeat("x", maxRunID+1)), "", logRec("long")))
	got, st := readBody(t, body, Options{SkipRuns: map[string]bool{"a": true, "z": true}})
	if m := messages(t, got.logs); !slices.Equal(m, []string{"b", "c", "long"}) || len(got.spans) != 0 {
		t.Errorf("%q, %d spans", m, len(got.spans))
	}
	if want := (Stats{Logs: 3, RunIDs: []string{"b", "c"}, RunsSkipped: []string{"a"}}); !reflect.DeepEqual(st, want) {
		t.Errorf("%+v, want %+v", st, want)
	}

	var many strings.Builder
	for i := range maxRuns + 5 {
		many.WriteString(line(t, logsReq(run(fmt.Sprint(i)), "", logRec("m"))))
	}
	if _, st := readBody(t, many.String(), Options{}); len(st.RunIDs) != maxRuns || !slices.IsSorted(st.RunIDs) || st.Logs != maxRuns+5 {
		t.Errorf("%d IDs, %d logs", len(st.RunIDs), st.Logs)
	}
}

func TestReadErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	writeFile(t, path, line(t, logsReq(nil, "", logRec("one"), logRec("two"))))
	s, err := OpenFile(path)
	closeAtEnd(t, s, err)
	full := errors.New("full")
	n := 0
	st, err := s.Read(Options{Fill: []otlp.ResourceAttr{{Key: otlp.AttrRunID, Value: "r"}}}, Sink{Log: func([]byte) error {
		if n++; n == 2 {
			return full
		}
		return nil
	}})
	if !errors.Is(err, full) || st.Logs != 1 || !slices.Equal(st.RunIDs, []string{"r"}) {
		t.Errorf("sink: %v, %+v", err, st)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(Options{}, Sink{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("disk: %v", err)
	}
}
