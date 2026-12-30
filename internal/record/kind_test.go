package record

import "testing"

func spanOf(t *testing.T, line string) Record {
	t.Helper()
	r, ok := NormalizeSpan([]byte(line))
	if !ok {
		t.Fatalf("not a span: %s", line)
	}
	return r
}

// span.type is no longer a field: an attribute of that name is the span's own.
func TestSpanTypeAttributeKept(t *testing.T) {
	r := spanOf(t, `{"span_id":"a","start":"2026-11-17T17:00:00Z","kind":"internal","name":"n","attributes":{"span.type":"mine"}}`)
	if r.Fields["span.type"] != "mine" {
		t.Errorf("fields = %v", r.Fields)
	}
}

func TestAppKey(t *testing.T) {
	const pre = `{"span_id":"a","start":"2026-11-17T17:00:00Z","name":"n",`
	if got := spanOf(t, pre+`"service.name":"shop-api"}`).AppKey; got != "shop-api" {
		t.Errorf("service.name: %q", got)
	}
	if got := spanOf(t, pre+`"otel.resource.service.namespace":"mail","service.name":"mail-worker"}`).AppKey; got != "mail" {
		t.Errorf("namespace: %q", got)
	}
	cases := []struct{ name, line, want string }{
		{"otlp log", `{"service.name":"api","labels":{"schema":"db"},"msg":"x"}`, "api"},
		{"gcp", `{"labels":{"schema":"db"},"resource":{"labels":{"service_name":"web"}},"jsonPayload":{"a":1}}`, "web"},
		{"pino", `{"labels":{"schema":"db"},"level":30,"msg":"x"}`, ""},
	}
	for _, c := range cases {
		r, ok := norm(t, c.line, auto)
		if !ok || r.AppKey != c.want {
			t.Errorf("%s: ok=%v app=%q, want %q", c.name, ok, r.AppKey, c.want)
		}
	}
}

func TestIsSpanAttribute(t *testing.T) {
	for p, want := range map[string]bool{
		"db.query.text": true, "http.route": true, "attributes.name": true, "attributes.kind.x": true,
		"_nested.attributes.name": true, "_nested.4.attributes.name": true,
		"_nested.http.route": true, "_nested.service.name": false, "_nested._nested.timestamp": false,
		"_nested.4.otel.resource.host.name": false, "_nested.12.http.route": true,
		"name": false, "kind": false, "span_id": false, "trace_id": false, "parent_span_id": false,
		"start": false, "end": false, "duration_ms": false, "status": false, "status_message": false,
		"events": false, "links": false, "service.name": false, "loghorn.run.id": false, "span.event_count": false,
		"timestamp": false, "severity": true, "severity_text": false, "severity_number": false, "otel.resource.host.name": false, "otel.scope.name": false,
		"otel.scope.version": false, "attributes": false,
	} {
		if got := IsSpanAttribute(p); got != want {
			t.Errorf("IsSpanAttribute(%q)=%v want %v", p, got, want)
		}
	}
}
