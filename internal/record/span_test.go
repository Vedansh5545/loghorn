package record

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
)

func spanLines(t *testing.T) [][]byte {
	t.Helper()
	f, err := os.Open("../../testdata/web/spans.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out [][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		out = append(out, append([]byte(nil), sc.Bytes()...))
	}
	return out
}

func TestNormalizeSpanFixture(t *testing.T) {
	want := []string{"chat example-model", "send task", "Lookup", "SELECT items", "db open", "GET /items/{id}", "GET", "job.run", "SELECT orders"}
	lines := spanLines(t)
	if len(lines) != len(want) {
		t.Fatalf("fixture has %d lines, want %d", len(lines), len(want))
	}
	for i, l := range lines {
		r, ok := NormalizeSpan(l)
		if !ok || r.Source != SourceOtel || r.Fields["name"] != want[i] {
			t.Errorf("line %d: ok=%v source=%q name=%v, want %q", i+1, ok, r.Source, r.Fields["name"], want[i])
		}
	}
}

func TestNormalizeSpanFields(t *testing.T) {
	lines := spanLines(t)
	r, _ := NormalizeSpan(lines[3])
	f := r.Fields
	if f["db.query.text"] != "select id from items where id = ?" {
		t.Errorf("db.query.text = %v", f["db.query.text"])
	}
	if _, ok := f["attributes.db.query.text"]; ok {
		t.Error("attribute key duplicated under attributes.")
	}
	if f["db.response.returned_rows"] != json.Number("3") || f["duration_ms"] != json.Number("8") {
		t.Errorf("numbers: %v %v", f["db.response.returned_rows"], f["duration_ms"])
	}
	if f["timestamp"] != "2026-11-17T17:01:05.000Z" {
		t.Errorf("timestamp: %v", f["timestamp"])
	}
	if !r.Time.Equal(time.Date(2026, 11, 17, 17, 1, 5, 0, time.UTC)) {
		t.Errorf("Time = %v", r.Time)
	}
	if string(r.Raw) != string(lines[3]) {
		t.Errorf("Raw = %s", r.Raw)
	}
	r1, _ := NormalizeSpan(lines[0])
	if r1.Fields["otel.resource.host.name"] != "host-1" || r1.Fields["service.name"] != "demo-svc" {
		t.Errorf("line 1 fields: %v", r1.Fields)
	}
	r8, _ := NormalizeSpan(lines[7])
	if ev, ok := r8.Fields["events"].([]any); !ok || len(ev) != 1 {
		t.Errorf("events = %#v", r8.Fields["events"])
	}
	if r8.Fields["span.event_count"] != json.Number("1") || f["span.event_count"] != json.Number("0") {
		t.Errorf("span.event_count = %v, %v", r8.Fields["span.event_count"], f["span.event_count"])
	}
}

func TestNormalizeSpanAttributeCollision(t *testing.T) {
	r, _ := NormalizeSpan(spanLines(t)[7])
	if r.Fields["name"] != "job.run" || r.Fields["attributes.name"] != "collide" {
		t.Errorf("name=%v attributes.name=%v", r.Fields["name"], r.Fields["attributes.name"])
	}
	line := `{"span_id":"s1","start":"2026-11-17T17:01:00Z","service.name":"svc","attributes":{"service.name":"x","timestamp":"t"}}`
	r, ok := NormalizeSpan([]byte(line))
	if !ok {
		t.Fatal("not a span")
	}
	f := r.Fields
	if f["service.name"] != "svc" || f["timestamp"] != "2026-11-17T17:01:00Z" {
		t.Errorf("top-level overwritten: %v", f)
	}
	if f["attributes.service.name"] != "x" || f["attributes.timestamp"] != "t" {
		t.Errorf("attributes not kept: %v", f)
	}
}

// TestSpansHaveNoSeverity: loghorn gives a span no level of its own, failed or
// not; its status says whether it failed.
func TestSpansHaveNoSeverity(t *testing.T) {
	for _, status := range []string{"error", "ok", "unset"} {
		r, ok := NormalizeSpan([]byte(`{"span_id":"s1","start":"2026-11-17T17:01:00Z","status":"` + status + `"}`))
		if !ok || r.Fields["status"] != status {
			t.Fatalf("ok=%v fields %v", ok, r.Fields)
		}
		for _, k := range []string{"severity", "severity_text", "severity_number"} {
			if v, ok := r.Fields[k]; ok {
				t.Errorf("status %s: %s = %v", status, k, v)
			}
		}
	}
}

// A span has no level: a value named like a log's level, of the line or of its
// attributes, goes under attributes., and none is lost.
func TestNormalizeSpanLevelNames(t *testing.T) {
	line := `{"span_id":"s1","start":"2026-11-17T17:01:00Z","severity_text":"top","severity_number":{"a":1},` +
		`"attributes":{"severity_text":"attr","severity_number":21,"severity_text.b":"c","severity_texts":"plain"}}`
	r, ok := NormalizeSpan([]byte(line))
	if !ok {
		t.Fatal("not a span")
	}
	var values []string
	for k, v := range r.Fields {
		if reservedLevel(k) {
			t.Errorf("the span has %s = %v", k, v)
		}
		if strings.Contains(k, "severity_") {
			values = append(values, fmt.Sprint(v))
			if !IsSpanAttribute(k) {
				t.Errorf("%s is not an attribute", k)
			}
		}
	}
	sort.Strings(values)
	if got := strings.Join(values, " "); got != "1 21 attr c plain top" {
		t.Errorf("values %s in %v", got, r.Fields)
	}
	if r.Fields["attributes.severity_text"] != "top" || r.Fields["severity_texts"] != "plain" {
		t.Errorf("fields %v", r.Fields)
	}
	if IsSpanAttribute("severity_text") || IsSpanAttribute("severity_number") {
		t.Error("the level's own names count as span attributes")
	}
}

func TestNormalizeSpanMapAttributeCollision(t *testing.T) {
	line := `{"span_id":"s1","start":"2026-11-17T17:01:00Z","service.name":"svc","otel":{"resource":"r"},"attributes":{"service":{"name":"x"},"otel":{"resource":{"a":"b"}},"ok":{"n":1}}}`
	r, ok := NormalizeSpan([]byte(line))
	if !ok {
		t.Fatal("not a span")
	}
	f := r.Fields
	if f["service.name"] != "svc" || f["otel.resource"] != "r" {
		t.Errorf("top-level overwritten: %v", f)
	}
	if f["attributes.service.name"] != "x" || f["attributes.otel.resource.a"] != "b" || f["ok.n"] == nil {
		t.Errorf("attributes not kept: %v", f)
	}
}

// An attribute moved off one of the span's own fields never replaces another
// own field that already has the moved name: both values stay.
func TestNormalizeSpanMovedNameTaken(t *testing.T) {
	type vals map[string]any
	n := func(s string) json.Number { return json.Number(s) }
	for name, c := range map[string]struct {
		line string
		want vals // every field but those of the span itself
	}{
		"moved name": {`"attributes.name":77,"attributes":{"name":78}`,
			vals{"attributes.name": n("77"), "_nested.attributes.name": n("78")}},
		"equal values": {`"attributes.name":77,"attributes":{"name":77}`,
			vals{"attributes.name": n("77")}},
		"nested in the attribute": {`"attributes.name.x.y":1,"name.x":0,"attributes":{"name":{"x":{"y":2,"z":3}}}`,
			vals{"name.x": n("0"), "attributes.name.x.y": n("1"), "_nested.attributes.name.x.y": n("2"), "attributes.name.x.z": n("3")}},
		"nested in the own field": {`"attributes.name":{"x":1},"attributes":{"name.x":2}`,
			vals{"attributes.name.x": n("1"), "_nested.attributes.name.x": n("2")}},
		"equal attributes": {`"attributes.name.x":1,"attributes":{"name":{"x":2},"name.x":2}`,
			vals{"attributes.name.x": n("1"), "_nested.attributes.name.x": n("2")}},
		"attributes that differ": {`"attributes.name.x":1,"attributes":{"name":{"x":2},"name.x":3}`,
			vals{"attributes.name.x": n("1"), "_nested.attributes.name.x": n("2"), "_nested._nested.attributes.name.x": n("3")}},
		"above an own field": {`"attributes.name.x":1,"attributes":{"name":2}`,
			vals{"attributes.name.x": n("1"), "attributes.name": n("2")}},
		"beneath an own field": {`"attributes.name":1,"attributes":{"name":{"x":2}}`,
			vals{"attributes.name": n("1"), "attributes.name.x": n("2")}},
		"new name is an attribute's": {`"attributes.name":1,"attributes":{"name":2,"_nested.attributes.name":3}`,
			vals{"attributes.name": n("1"), "_nested.attributes.name": n("3"), "_nested._nested.attributes.name": n("2")}},
		"new name is an own field's": {`"attributes.name":1,"_nested.attributes.name":2,"attributes":{"name":3}`,
			vals{"attributes.name": n("1"), "_nested.attributes.name": n("2"), "_nested._nested.attributes.name": n("3")}},
		"nested name is an own field's": {`"_nested.a.b":1,"attributes":{"a":{"b":2},"a.b":3}`,
			vals{"_nested.a.b": n("1"), "a.b": n("3"), "_nested._nested.a.b": n("2")}},
		// Members of one attribute that meet names already given out: the
		// result must not follow the order of a map.
		"order": {`"attributes":{"A":{"b":1},"A.b":2,"_nested":{"A":{"b":3},"_nested":{"A":{"b":4}}}}`,
			vals{"A.b": n("2"), "_nested.A.b": n("1"), "_nested._nested.A.b": n("3"), "_nested._nested._nested.A.b": n("4")}},
	} {
		t.Run(name, func(t *testing.T) {
			r, ok := NormalizeSpan([]byte(`{"span_id":"a1","start":"2026-12-01T00:00:00Z","name":"n",` + c.line + `}`))
			if !ok {
				t.Fatal("not a span")
			}
			got := vals{}
			for k, v := range r.Fields {
				if !spanOwnFields[k] {
					got[k] = v
				}
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got  %v\nwant %v", got, c.want)
			}
			if r.Fields["name"] != "n" {
				t.Errorf("name = %v", r.Fields["name"])
			}
		})
	}
}

// Values of the span line itself that meet at one path all stay: the one that
// had the name before keeps it, whatever else the line holds.
func TestNormalizeSpanOwnFieldsClash(t *testing.T) {
	n := func(s string) json.Number { return json.Number(s) }
	for name, c := range map[string]struct {
		line string
		want map[string]any // every field but the span's identity
	}{
		"dotted key beats nested": {`"a.b":1,"a":{"b":2}`,
			map[string]any{"a.b": n("1"), "_nested.a.b": n("2")}},
		"equal values": {`"a.b":1,"a":{"b":1}`,
			map[string]any{"a.b": n("1")}},
		"the longer key wins": {`"a":{"b":{"c":1},"b.c":2},"a.b":{"c":3},"a.b.c":4`,
			map[string]any{"a.b.c": n("4"), "_nested.a.b.c": n("1"), "_nested._nested.a.b.c": n("2"), "_nested._nested._nested.a.b.c": n("3")}},
		"timestamp": {`"timestamp":"t"`,
			map[string]any{"_nested.timestamp": "t"}},
		"timestamp equal to start": {`"timestamp":"2026-12-01T00:00:00Z"`, map[string]any{}},
		"severity is an ordinary name": {`"severity":"WARN"`,
			map[string]any{"severity": "WARN"}},
		"event count": {`"span":{"event_count":5},"span.event_count":7`,
			map[string]any{"_nested.span.event_count": n("5"), "_nested._nested.span.event_count": n("7")}},
		"service.name": {`"service":{"name":"nested"},"service.name":"dotted"`,
			map[string]any{"service.name": "dotted", "_nested.service.name": "nested"}},
		"attributes that is no object": {`"attributes":5,"attributes.x":1`,
			map[string]any{"attributes": n("5"), "attributes.x": n("1")}},
		// What a span has now keeps its name: only the value that was lost
		// takes a new one.
		"new name is an own field's": {`"a.b":1,"a":{"b":2},"_nested.a.b":3`,
			map[string]any{"a.b": n("1"), "_nested.a.b": n("3"), "_nested._nested.a.b": n("2")}},
		"new name is an attribute's": {`"a.b":1,"a":{"b":2},"attributes":{"_nested":{"a.b":3}}`,
			map[string]any{"a.b": n("1"), "_nested.a.b": n("3"), "_nested._nested.a.b": n("2")}},
		"attribute of the same name": {`"a.b":1,"a":{"b":2},"attributes":{"a.b":3}`,
			map[string]any{"a.b": n("1"), "_nested.a.b": n("2"), "attributes.a.b": n("3")}},
		// The names that tell an import's records apart.
		"markers": {`"otel":{"scope":{"name":"x"},"resource":{"gh":{"artifact_id":"9"}},"resource.gh.artifact_id":"8"},` +
			`"otel.scope.name":"s","otel.resource":{"gh":{"artifact_id":"7"},"gh.artifact_id":"21"},` +
			`"gh":{"job_id":1},"gh.job_id":2,"loghorn":{"run":{"id":"x"},"run.id":"y"},"loghorn.run.id":"r"`,
			map[string]any{"otel.scope.name": "s", "_nested.otel.scope.name": "x",
				"otel.resource.gh.artifact_id": "21", "_nested.otel.resource.gh.artifact_id": "9",
				"_nested._nested.otel.resource.gh.artifact_id":         "8",
				"_nested._nested._nested.otel.resource.gh.artifact_id": "7",
				"gh.job_id": n("2"), "_nested.gh.job_id": n("1"),
				"loghorn.run.id": "r", "_nested.loghorn.run.id": "x", "_nested._nested.loghorn.run.id": "y"}},
	} {
		t.Run(name, func(t *testing.T) {
			r, ok := NormalizeSpan([]byte(`{"span_id":"a1","start":"2026-12-01T00:00:00Z","name":"n",` + c.line + `}`))
			if !ok {
				t.Fatal("not a span")
			}
			want := map[string]any{"span_id": r.Fields["span_id"], "start": "2026-12-01T00:00:00Z", "name": "n",
				"timestamp": "2026-12-01T00:00:00Z", "span.event_count": n("0")}
			for k, v := range c.want {
				want[k] = v
			}
			if !reflect.DeepEqual(r.Fields, want) {
				t.Errorf("got  %v\nwant %v", r.Fields, want)
			}
		})
	}
}

func TestNormalizeRoutesSpans(t *testing.T) {
	in := config.Default().Input
	line := spanLines(t)[3]
	want, _ := NormalizeSpan(line)
	got, ok := Normalize(adapter.New(in).ParseLine(line), in)
	if !ok || got.Source != want.Source || !reflect.DeepEqual(got.Fields, want.Fields) {
		t.Errorf("Normalize = %+v ok=%v, want %+v", got, ok, want)
	}
}

func TestNormalizeLogLineWithSpanIDStaysLog(t *testing.T) {
	in := config.Default().Input
	line := []byte(`{"time":"2026-11-17T17:00:00Z","trace_id":"t","span_id":"s","labels":{"schema":"api"},"message":"m"}`)
	r, ok := Normalize(adapter.New(in).ParseLine(line), in)
	if !ok || r.Fields["labels.schema"] != "api" || r.Source != SourceLog {
		t.Errorf("got %v %q ok=%v", r.Fields["labels.schema"], r.Source, ok)
	}
	line = []byte(`{"time":"2026-11-17T17:00:00Z","trace_id":"t","span_id":"s","message":"m"}`)
	if r, ok := Normalize(adapter.New(in).ParseLine(line), in); !ok || r.Source != SourceLog {
		t.Errorf("log line without a stream: %q ok=%v", r.Source, ok)
	}
}

func TestNormalizeSpanShapeWithLabelsSchemaIsLog(t *testing.T) {
	in := config.Default().Input
	for _, extra := range []string{
		`"logging.googleapis.com/labels":{"schema":"db"}`,
		`"labels":{"schema":"db"}`,
	} {
		line := []byte(`{"span_id":"s","start":"2026-11-17T17:00:00Z","time":"2026-11-17T17:00:00Z",` + extra + `}`)
		r, ok := Normalize(adapter.New(in).ParseLine(line), in)
		if !ok || r.Source != SourceLog {
			t.Errorf("%s: got %q ok=%v", extra, r.Source, ok)
		}
		if _, ok := NormalizeSpan(line); ok {
			t.Errorf("%s: NormalizeSpan accepted a log line", extra)
		}
	}
	for _, bad := range []string{`not json`, `[]`, `{"span_id":1,"start":"x"}`} {
		if _, ok := NormalizeSpan([]byte(bad)); ok {
			t.Errorf("NormalizeSpan(%q) = ok", bad)
		}
	}
}

func TestSourceOrLogAndParseSource(t *testing.T) {
	if s := (Record{}).SourceOrLog(); s != SourceLog {
		t.Errorf("SourceOrLog = %q", s)
	}
	if s := (Record{Source: SourceOtel}).SourceOrLog(); s != SourceOtel {
		t.Errorf("SourceOrLog = %q", s)
	}
	for in, want := range map[string]string{"": SourceLog, "log": SourceLog, "otel": SourceOtel} {
		if got, ok := ParseSource(in); !ok || got != want {
			t.Errorf("ParseSource(%q) = %q,%v", in, got, ok)
		}
	}
	if got, ok := ParseSource("x"); ok || got != "" {
		t.Errorf("ParseSource(x) = %q,%v", got, ok)
	}
}

// Collisions are found through an index, not by reading every other attribute:
// 200,000 of them took minutes.
func TestNormalizeSpanManyAttributes(t *testing.T) {
	const n = 200_000
	var b strings.Builder
	b.WriteString(`{"trace_id":"01","span_id":"02","name":"s","start":"2030-01-01T00:00:00Z","otel.resource":{"r":1},"attributes":{`)
	for i := range n {
		fmt.Fprintf(&b, `"k%d.x":1,`, i)
	}
	b.WriteString(`"k7":2,"k7.x.y":3,"otel":4}}`)
	done := make(chan Record, 1)
	go func() {
		r, _ := NormalizeSpan([]byte(b.String()))
		done <- r
	}()
	select {
	case r := <-done:
		// k7 comes before k7.x, and k7.x is beneath it.
		for k, want := range map[string]string{"k7": "2", "attributes.k7.x": "1", "attributes.otel": "4", "k9.x": "1"} {
			if r.Fields[k] != json.Number(want) {
				t.Errorf("%s = %v, want %s", k, r.Fields[k], want)
			}
		}
	case <-time.After(30 * time.Second):
		t.Fatal("still running after 30 s")
	}
}
