package schema

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// tallied is the schema of a log stream whose records hold fields, each
// value tallied with Classify as the writer does.
func tallied(fields ...map[string]any) Schema {
	tl := map[string]Tally{}
	for _, f := range fields {
		for path, v := range f {
			t := tl[path]
			t.Count++
			t.Kinds |= Classify(v)
			tl[path] = t
		}
	}
	return FromTallies(record.SourceLog, tl)
}

func typeOf(t *testing.T, s Schema, path string) Type {
	t.Helper()
	f, ok := s.Field(path)
	if !ok {
		t.Fatalf("no field %q", path)
	}
	return f.Type
}

func TestInferTypes(t *testing.T) {
	s := tallied(
		map[string]any{
			"timestamp": "2026-11-17T17:00:01.123Z", "message": "query ok",
			"databaseContext.metadata.rowsAffected": json.Number("0"),
			"databaseContext.metadata.latency":      "0.4ms",
			"ok":                                    true, "whole": map[string]any{"a": "b"}, "tags": []any{"a"}, "ratio": json.Number("1.5"),
		},
		map[string]any{
			"timestamp": "2026-11-17T17:00:02.123Z", "message": "slow",
			"databaseContext.metadata.rowsAffected": json.Number("42"),
			"databaseContext.metadata.latency":      "87ms",
			"ok":                                    false, "tags": []any{}, "ratio": json.Number("2"),
		},
	)
	want := map[string]Type{
		"databaseContext.metadata.rowsAffected": TInt, "databaseContext.metadata.latency": TDuration,
		"timestamp": TTimestamp, "message": TString, "ok": TBool, "tags": TJSON, "whole": TJSON, "ratio": TFloat,
	}
	for p, ty := range want {
		if got := typeOf(t, s, p); got != ty {
			t.Errorf("%s=%s want %s", p, got, ty)
		}
	}
	f, _ := s.Field("databaseContext.metadata.latency")
	if f.Count != 2 || f.Inferred != TDuration || f.Visualizer != VDuration {
		t.Errorf("%+v", f)
	}
	for i := 1; i < len(s.Fields); i++ {
		if s.Fields[i-1].Path >= s.Fields[i].Path {
			t.Fatal("fields not sorted")
		}
	}
}

func TestInferMixedIsString(t *testing.T) {
	s := tallied(
		map[string]any{"rows": json.Number("3")},
		map[string]any{"rows": "n/a"},
	)
	if got := typeOf(t, s, "rows"); got != TString {
		t.Fatalf("rows=%s", got)
	}
}

func TestInferNumberNeverTimestamp(t *testing.T) {
	s := tallied(map[string]any{"at": json.Number("1763400000123"), "bare": "42"})
	if got := typeOf(t, s, "at"); got != TInt {
		t.Errorf("at=%s", got)
	}
	if got := typeOf(t, s, "bare"); got != TString {
		t.Errorf("bare=%s", got)
	}
	// the well-known timestamp fields are timestamps whatever they hold
	s = tallied(map[string]any{"receiveTimestamp": json.Number("1")})
	if got := typeOf(t, s, "receiveTimestamp"); got != TTimestamp {
		t.Errorf("receiveTimestamp=%s", got)
	}
}

func TestInferNullsIgnored(t *testing.T) {
	s := tallied(
		map[string]any{"n": nil}, map[string]any{"n": json.Number("3")}, map[string]any{"n": ""},
	)
	f, _ := s.Field("n")
	if f.Type != TInt || f.Count != 3 {
		t.Errorf("%+v", f)
	}
}

func TestDefaultColumns(t *testing.T) {
	f := map[string]any{"timestamp": "2026-11-17T17:00:01Z", "severity_text": "INFO", "message": "m", "labels.schema": "a", "tags": []any{"x"}}
	for i := 0; i < 10; i++ {
		f[fmt.Sprintf("f%02d", i)] = "v"
	}
	s := tallied(f, map[string]any{"f09": "v", "f08": "v"})
	want := []string{"timestamp", "severity_text", "message", "f08", "f09", "f00", "f01", "f02"}
	if !reflect.DeepEqual(s.Columns, want) {
		t.Fatalf("columns=%v want %v", s.Columns, want)
	}
	// absent well-known columns are skipped
	s = tallied(map[string]any{"x": "1"})
	if !reflect.DeepEqual(s.Columns, []string{"x"}) {
		t.Errorf("columns=%v", s.Columns)
	}
}

func TestDefaultVisualizer(t *testing.T) {
	for _, c := range []struct {
		p string
		t Type
		w string
	}{{"x", TInt, VNumber}, {"x", TFloat, VNumber}, {"x", TDuration, VDuration}, {"x", TTimestamp, VLocalTime}, {"x", TJSON, VJSON}, {"severity_text", TString, VSeverity}, {"x", TString, VRaw}, {"x", TBool, VRaw}} {
		if got := DefaultVisualizer(c.p, c.t); got != c.w {
			t.Errorf("%s/%s=%s want %s", c.p, c.t, got, c.w)
		}
	}
}

func TestDefaultVisualizerLogEntry(t *testing.T) {
	for p, w := range map[string]string{
		"pid": VPlain, "httpRequest.status": VPlain,
		"insertId": VRaw, "trace": VRaw, "spanId": VRaw, "hostname": VRaw, "labels.schema": VRaw,
		"timestamp": VLocalTime, "receiveTimestamp": VLocalTime, "severity_text": VSeverity,
		"httpRequest.latency": VDuration, "httpRequest.requestUrl": VLink,
	} {
		if got := DefaultVisualizer(p, TString); got != w {
			t.Errorf("%s=%s want %s", p, got, w)
		}
	}
	for _, p := range []string{"db.query.text", "db.statement"} {
		if got := DefaultVisualizer(p, TString); got != VSQL {
			t.Errorf("%s=%s want sql", p, got)
		}
	}
	if got := DefaultVisualizer("other", TInt); got != VNumber {
		t.Errorf("int=%s", got)
	}
}

func TestDefaultColumnsSpanLead(t *testing.T) {
	var fs []Field
	for i, p := range []string{"timestamp", "name", "duration_ms", "severity_text", "trace_id"} {
		fs = append(fs, Field{Path: p, Type: TString, Count: 10 - i})
	}
	got := DefaultColumns("otel", fs)
	if !reflect.DeepEqual(got[:3], []string{"timestamp", "name", "duration_ms"}) {
		t.Fatalf("otel lead = %v", got)
	}
	got = DefaultColumns("", fs)
	if got[0] != "timestamp" || got[1] != "severity_text" {
		t.Fatalf("log lead = %v", got)
	}
}

// The always-shown fields are kept regardless of the cap, after the lead and
// before any count-ordered filler; filler only fills up to maxDefaultColumns.
func TestDefaultColumnsAlways(t *testing.T) {
	var fs []Field
	add := func(p string, n int) { fs = append(fs, Field{Path: p, Type: TString, Count: n}) }
	add("timestamp", 100)
	add("severity_text", 100)
	add("message", 100)
	add("otel.resource.host.name", 100)
	add("loghorn.run.id", 100)
	add("latency", 40)
	add("span_id", 30)
	add("duration_ms", 20)
	for _, p := range []string{"otel.attributes.z", "otel.attributes.a.b", "otel.attributes.c", "otel.attributes.d", "otel.attributes.e", "otel.attributes.f"} {
		add(p, 5)
	}
	fs = append(fs, Field{Path: "otel.attributes.hidden", Type: TString, Count: 5, Hidden: true})
	fs = append(fs, Field{Path: "otel.attributes.obj", Type: TJSON, Count: 5})
	got := DefaultColumns("", fs)
	want := []string{"timestamp", "severity_text", "message", "latency", "duration_ms", "span_id",
		"otel.attributes.a.b", "otel.attributes.c", "otel.attributes.d", "otel.attributes.e", "otel.attributes.f", "otel.attributes.z"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("columns=%v\nwant     %v", got, want)
	}

	// Fewer always-shown fields: filler by count tops up to the cap.
	got = DefaultColumns("", []Field{
		{Path: "timestamp", Count: 9}, {Path: "message", Count: 9}, {Path: "otel.attributes.x", Count: 1},
		{Path: "a", Count: 8}, {Path: "b", Count: 7}, {Path: "c", Count: 6}, {Path: "d", Count: 5}, {Path: "e", Count: 4}, {Path: "f", Count: 3},
	})
	want = []string{"timestamp", "message", "otel.attributes.x", "a", "b", "c", "d", "e"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("columns=%v\nwant     %v", got, want)
	}

	// Spans keep their lead, then the always-shown fields.
	got = DefaultColumns("otel", []Field{
		{Path: "timestamp", Count: 9}, {Path: "name", Count: 9}, {Path: "duration_ms", Count: 9},
		{Path: "severity_text", Count: 9}, {Path: "span_id", Count: 9}, {Path: "trace_id", Count: 9},
	})
	want = []string{"timestamp", "name", "duration_ms", "severity_text", "span_id", "trace_id"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("otel columns=%v\nwant     %v", got, want)
	}
}

// Spans always show kind, span_id and every attribute, after the span lead.
func TestDefaultColumnsSpanAttributes(t *testing.T) {
	var fs []Field
	for _, p := range []string{"timestamp", "name", "duration_ms", "severity_text", "trace_id", "parent_span_id",
		"kind", "span_id", "end", "otel.resource.host.name", "otel.scope.name",
		"db.system.name", "db.query.text", "db.namespace", "db.operation.name", "db.collection.name", "db.response.returned_rows", "attributes.name"} {
		fs = append(fs, Field{Path: p, Type: TString, Count: 10})
	}
	got := DefaultColumns("otel", fs)
	want := []string{"timestamp", "name", "duration_ms", "severity_text", "span_id", "kind",
		"attributes.name", "db.collection.name", "db.namespace", "db.operation.name", "db.query.text", "db.response.returned_rows", "db.system.name"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("columns=%v\nwant     %v", got, want)
	}
}

func TestDefaultVisualizerStackPaths(t *testing.T) {
	for _, p := range []string{"stack", "stacktrace", "stack_trace", "stackTrace", "error.stack", "exception.stacktrace", "otel.attributes.exception.stacktrace"} {
		if got := DefaultVisualizer(p, TString); got != VMultiline {
			t.Errorf("%s=%s want multiline", p, got)
		}
	}
	for _, p := range []string{"stacks", "haystack", "stack.depth"} {
		if got := DefaultVisualizer(p, TString); got == VMultiline {
			t.Errorf("%s=multiline, want raw", p)
		}
	}
	if got := DefaultVisualizer("stack", TJSON); got != VJSON {
		t.Errorf("json stack=%s want json", got)
	}
}

func TestInferMultilineStrings(t *testing.T) {
	s := tallied(
		map[string]any{"msg": "one line", "err": "boom\n", "sev": "INFO", "n": json.Number("1")},
		map[string]any{"msg": "panic: x\n\ngoroutine 1 [running]:\nmain.main()", "err": "boom", "sev": "ERROR\n", "n": json.Number("2")},
	)
	vis := func(p string) string {
		f, ok := s.Field(p)
		if !ok {
			t.Fatalf("no field %q", p)
		}
		return f.Visualizer
	}
	if v := vis("msg"); v != VMultiline {
		t.Errorf("msg=%s want multiline", v)
	}
	if v := vis("err"); v != VRaw {
		t.Errorf("err=%s want raw", v)
	}
	if v := vis("n"); v != VNumber {
		t.Errorf("n=%s want number", v)
	}
	// A path with its own visualizer keeps it.
	s = tallied(map[string]any{"severity_text": "ERROR\nmore", "db.statement": "select 1\nfrom t"})
	if v := vis("severity_text"); v != VSeverity {
		t.Errorf("severity_text=%s", v)
	}
	if v := vis("db.statement"); v != VSQL {
		t.Errorf("db.statement=%s", v)
	}
}

func fillPaths(cs []FillCandidate) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Path)
	}
	return out
}

// A non-basic field is a fill candidate only when at least half of the
// matched records hold it; the lead fields are basic and always kept.
func TestFillRankingHalfRule(t *testing.T) {
	fs := []Field{
		{Path: "timestamp", Type: TString, Count: 10}, {Path: "name", Type: TString, Count: 10},
		{Path: "duration_ms", Type: TString, Count: 10}, {Path: "a", Type: TString, Count: 6},
		{Path: "b", Type: TString, Count: 4},
	}
	got := FillRanking("otel", fs, 10)
	paths := fillPaths(got)
	if !slices.Contains(paths, "a") || slices.Contains(paths, "b") {
		t.Fatalf("paths = %v, want a and not b", paths)
	}
	for _, c := range got {
		basic := c.Path == "timestamp" || c.Path == "name" || c.Path == "duration_ms"
		if c.Basic != basic {
			t.Errorf("%s Basic = %v, want %v", c.Path, c.Basic, basic)
		}
	}
}

// A basic field is exempt from the half rule.
func TestFillRankingBasicExempt(t *testing.T) {
	fs := []Field{{Path: "timestamp", Type: TString, Count: 10}, {Path: "severity_text", Type: TString, Count: 1}}
	got := FillRanking("log", fs, 10)
	for _, c := range got {
		if c.Path == "severity_text" {
			if !c.Basic {
				t.Errorf("severity_text not Basic")
			}
			return
		}
	}
	t.Fatalf("severity_text dropped: %v", fillPaths(got))
}

// With every field in every matched record, the ranking starts with
// exactly DefaultColumns' picks: the two share their ordering.
func TestFillRankingOrderMatchesDefault(t *testing.T) {
	all := func(fs []Field) []Field {
		out := make([]Field, len(fs))
		for i, f := range fs {
			f.Count = 100
			out[i] = f
		}
		return out
	}
	str := func(ps ...string) []Field {
		var fs []Field
		for _, p := range ps {
			fs = append(fs, Field{Path: p, Type: TString})
		}
		return fs
	}
	cases := []struct {
		src string
		fs  []Field
	}{
		{"", append(str("timestamp", "severity_text", "message", "otel.resource.host.name", "loghorn.run.id", "latency", "span_id", "duration_ms",
			"otel.attributes.z", "otel.attributes.a.b", "otel.attributes.c", "otel.attributes.d", "otel.attributes.e", "otel.attributes.f"),
			Field{Path: "otel.attributes.hidden", Type: TString, Hidden: true}, Field{Path: "otel.attributes.obj", Type: TJSON})},
		{"", str("timestamp", "message", "otel.attributes.x", "a", "b", "c", "d", "e", "f")},
		{"otel", str("timestamp", "name", "duration_ms", "severity_text", "span_id", "trace_id")},
		{"otel", str("timestamp", "name", "duration_ms", "severity_text", "trace_id", "parent_span_id",
			"kind", "span_id", "end", "otel.resource.host.name", "otel.scope.name",
			"db.system.name", "db.query.text", "db.namespace", "db.operation.name", "db.collection.name", "db.response.returned_rows", "attributes.name")},
		{"", str("timestamp", "severity_text", "message", "labels.schema", "f00", "f01", "f02", "f03", "f04", "f05", "f06", "f07", "f08", "f09")},
	}
	for i, c := range cases {
		fs := all(c.fs)
		want := DefaultColumns(c.src, fs)
		got := fillPaths(FillRanking(c.src, fs, 100))
		n := min(len(want), maxDefaultColumns)
		if len(got) < n || !reflect.DeepEqual(got[:n], want[:n]) {
			t.Errorf("case %d: ranking %v\nwant prefix %v", i, got, want[:n])
		}
	}
}

// A log with a level number and no text holds the severity_text column too,
// which shows the number's name, so the number is never a column of its own
// unless asked for. Spans have no level.
func TestLevelNumberHoldsSeverityText(t *testing.T) {
	fs := []Field{{Path: "timestamp", Count: 10}, {Path: "message", Count: 10}, {Path: "severity_number", Type: TInt, Count: 10}}
	want := []string{"timestamp", "severity_text", "message"}
	if got := DefaultColumns("log", fs); !slices.Equal(got, want) {
		t.Errorf("columns = %v, want %v", got, want)
	}
	if got := fillPaths(FillRanking("log", fs, 10)); !slices.Equal(got, want) {
		t.Errorf("fill = %v, want %v", got, want)
	}
	both := append(slices.Clone(fs), Field{Path: "severity_text", Type: TString, Count: 10})
	if got := DefaultColumns("log", both); !slices.Equal(got, want) {
		t.Errorf("columns with text = %v, want %v", got, want)
	}
	if got := fillPaths(FillRanking("log", both, 10)); !slices.Equal(got, want) {
		t.Errorf("fill with text = %v, want %v", got, want)
	}
	if got := DefaultColumns("otel", fs); slices.Contains(got, "severity_text") {
		t.Errorf("span columns = %v", got)
	}
	counts := map[string]int{"severity_text": 2, "severity_number": 5}
	if got := LevelCounts("log", counts); got["severity_text"] != 5 || counts["severity_text"] != 2 {
		t.Errorf("counts = %v from %v", got, counts)
	}
}

// TestOriginalNeverAutomatic: a log's line as emitted is a column only when
// asked for, however many logs carry the field themselves.
func TestOriginalNeverAutomatic(t *testing.T) {
	fs := []Field{
		{Path: "message", Type: TString, Count: 10},
		{Path: OriginalPath, Type: TString, Count: 100},
	}
	for _, src := range []string{"", "log"} {
		if got := DefaultColumns(src, fs); slices.Contains(got, OriginalPath) {
			t.Errorf("%q: default columns %v", src, got)
		}
		if got := fillPaths(FillRanking(src, fs, 10)); slices.Contains(got, OriginalPath) {
			t.Errorf("%q: fill %v", src, got)
		}
	}
	if got := DefaultColumns("otel", fs); !slices.Contains(got, OriginalPath) {
		t.Errorf("otel: %v", got)
	}
}
