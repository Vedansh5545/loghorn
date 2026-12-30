package otlp

import (
	"maps"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestNewRunID(t *testing.T) {
	re := regexp.MustCompile(`^20261119T204012Z-[0-9a-f]{4}$`)
	if got := NewRunID(time.Date(2026, 11, 19, 20, 40, 12, 0, time.UTC)); !re.MatchString(got) {
		t.Errorf("NewRunID = %q", got)
	}
	zone := time.FixedZone("x", -5*3600)
	if got := NewRunID(time.Date(2026, 11, 19, 15, 40, 12, 0, zone)); !re.MatchString(got) {
		t.Errorf("non-UTC NewRunID = %q", got)
	}
}

func envMap(t *testing.T, env []string) map[string]string {
	t.Helper()
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if _, dup := m[k]; dup {
			t.Errorf("key %s appears twice in %q", k, env)
		}
		m[k] = v
	}
	return m
}

func TestChildEnvFresh(t *testing.T) {
	got := ChildEnv([]string{"PATH=/bin"}, "http://127.0.0.1:4000", "R", nil, false)
	want := []string{
		"PATH=/bin",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=http://127.0.0.1:4000/v1/logs",
		"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL=http/protobuf",
		"OTEL_LOGS_EXPORTER=otlp",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://127.0.0.1:4000/v1/traces",
		"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=http/protobuf",
		"OTEL_TRACES_EXPORTER=otlp",
		"OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4000",
		"OTEL_RESOURCE_ATTRIBUTES=loghorn.run.id=R",
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestChildEnvKeepsResourceAttributes(t *testing.T) {
	m := envMap(t, ChildEnv([]string{"OTEL_RESOURCE_ATTRIBUTES=service.name=api,team=x"}, "http://127.0.0.1:1", "R", nil, false))
	if got, want := m["OTEL_RESOURCE_ATTRIBUTES"], "service.name=api,team=x,loghorn.run.id=R"; got != want {
		t.Errorf("OTEL_RESOURCE_ATTRIBUTES = %q, want %q", got, want)
	}
}

func TestChildEnvLeavesGenericEndpoint(t *testing.T) {
	m := envMap(t, ChildEnv([]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=http://x/v1/logs",
	}, "http://127.0.0.1:1", "R", nil, false))
	if got := m["OTEL_EXPORTER_OTLP_ENDPOINT"]; got != "http://collector:4318" {
		t.Errorf("generic endpoint = %q, want kept", got)
	}
	if got := m["OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"]; got != "http://127.0.0.1:1/v1/logs" {
		t.Errorf("logs endpoint = %q, want replaced", got)
	}
	m = envMap(t, ChildEnv([]string{"OTEL_EXPORTER_OTLP_ENDPOINT="}, "http://127.0.0.1:1", "R", nil, false))
	if got := m["OTEL_EXPORTER_OTLP_ENDPOINT"]; got != "http://127.0.0.1:1" {
		t.Errorf("empty generic endpoint = %q, want replaced", got)
	}
}

func TestChildEnvTraces(t *testing.T) {
	in := []string{
		"PATH=/bin",
		"OTEL_TRACES_EXPORTER=none",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://collector:4318/v1/traces",
		"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=grpc",
	}
	got := ChildEnv(in, "http://127.0.0.1:9", "R", nil, false)
	m := envMap(t, got)
	for k, want := range map[string]string{
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://127.0.0.1:9/v1/traces",
		"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL": "http/protobuf",
		"OTEL_TRACES_EXPORTER":               "otlp",
	} {
		if m[k] != want {
			t.Errorf("%s = %q, want %q", k, m[k], want)
		}
	}
	// Replaced in place: the pre-existing keys keep their positions.
	for i, k := range []string{"PATH", "OTEL_TRACES_EXPORTER", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL"} {
		if !strings.HasPrefix(got[i], k+"=") {
			t.Errorf("got[%d] = %q, want key %s", i, got[i], k)
		}
	}
}

func TestChildEnvGRPC(t *testing.T) {
	const ep = "http://127.0.0.1:4317"
	got := ChildEnv([]string{"PATH=/bin"}, ep, "R", nil, true)
	m := envMap(t, got)
	for k, want := range map[string]string{
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT":   ep,
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": ep,
		"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL":   "grpc",
		"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL": "grpc",
		"OTEL_EXPORTER_OTLP_LOGS_INSECURE":   "true",
		"OTEL_EXPORTER_OTLP_TRACES_INSECURE": "true",
		"OTEL_EXPORTER_OTLP_ENDPOINT":        ep,
		"OTEL_EXPORTER_OTLP_INSECURE":        "true",
		"OTEL_LOGS_EXPORTER":                 "otlp",
		"OTEL_TRACES_EXPORTER":               "otlp",
		"OTEL_RESOURCE_ATTRIBUTES":           "loghorn.run.id=R",
	} {
		if m[k] != want {
			t.Errorf("%s = %q, want %q", k, m[k], want)
		}
	}
	if len(got) != 12 {
		t.Errorf("got %d entries, want 12: %q", len(got), got)
	}
}

func TestChildEnvGRPCKeepsUserGenericEndpoint(t *testing.T) {
	m := envMap(t, ChildEnv([]string{"OTEL_EXPORTER_OTLP_ENDPOINT=https://collector:4317"}, "http://127.0.0.1:4317", "R", nil, true))
	if got := m["OTEL_EXPORTER_OTLP_ENDPOINT"]; got != "https://collector:4317" {
		t.Errorf("generic endpoint = %q, want kept", got)
	}
	if v, ok := m["OTEL_EXPORTER_OTLP_INSECURE"]; ok {
		t.Errorf("generic INSECURE = %q, want absent", v)
	}
	for _, k := range []string{"OTEL_EXPORTER_OTLP_LOGS_INSECURE", "OTEL_EXPORTER_OTLP_TRACES_INSECURE"} {
		if m[k] != "true" {
			t.Errorf("%s = %q, want true", k, m[k])
		}
	}
}

func TestChildEnvGRPCOverridesUserInsecure(t *testing.T) {
	got := ChildEnv([]string{"A=1", "OTEL_EXPORTER_OTLP_TRACES_INSECURE=false"}, "http://127.0.0.1:4317", "R", nil, true)
	m := envMap(t, got)
	if m["OTEL_EXPORTER_OTLP_TRACES_INSECURE"] != "true" {
		t.Errorf("traces INSECURE = %q, want true", m["OTEL_EXPORTER_OTLP_TRACES_INSECURE"])
	}
	if got[1] != "OTEL_EXPORTER_OTLP_TRACES_INSECURE=true" {
		t.Errorf("not replaced in place: %q", got)
	}
}

func TestChildEnvIdentity(t *testing.T) {
	attrs := []ResourceAttr{
		{"host.name", "laptop"},
		{"vcs.repository.url.full", "git@github.com:me/a,b.git"},
		{"vcs.ref.head.name", "fix=1"},
	}
	m := envMap(t, ChildEnv([]string{"PATH=/bin"}, "http://127.0.0.1:1", "R", attrs, false))
	want := "loghorn.run.id=R,host.name=laptop,vcs.repository.url.full=git@github.com:me/a%2Cb.git,vcs.ref.head.name=fix%3D1"
	if got := m["OTEL_RESOURCE_ATTRIBUTES"]; got != want {
		t.Errorf("OTEL_RESOURCE_ATTRIBUTES = %q, want %q", got, want)
	}

	m = envMap(t, ChildEnv([]string{"OTEL_RESOURCE_ATTRIBUTES=host.name=box,service.namespace=shop"},
		"http://127.0.0.1:1", "R", append(attrs, ResourceAttr{"service.namespace", "shop"}), false))
	want = "host.name=box,service.namespace=shop,loghorn.run.id=R,vcs.repository.url.full=git@github.com:me/a%2Cb.git,vcs.ref.head.name=fix%3D1"
	if got := m["OTEL_RESOURCE_ATTRIBUTES"]; got != want {
		t.Errorf("with the user's attrs, OTEL_RESOURCE_ATTRIBUTES = %q, want %q", got, want)
	}
}

func TestEncodeResourceValue(t *testing.T) {
	for in, want := range map[string]string{
		"plain/path-1.0": "plain/path-1.0",
		"a b%c":          "a%20b%25c",
		"é":              "%C3%A9",
	} {
		if got := encodeResourceValue(in); got != want {
			t.Errorf("encodeResourceValue(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseResourceAttrs(t *testing.T) {
	got := ParseResourceAttrs(" host.name = box ,service.namespace=old,service.namespace=a%2Cb,bad,empty=,raw=100%")
	want := map[string]string{"host.name": "box", "service.namespace": "a,b", "empty": "", "raw": "100%"}
	if !maps.Equal(got, want) {
		t.Fatalf("ParseResourceAttrs = %v, want %v", got, want)
	}
}

// Some SDKs drop the whole variable over a raw backslash or semicolon, and Git
// Bash on Windows turns raw backslashes into slashes.
func TestResourceValueEncoding(t *testing.T) {
	for v, want := range map[string]string{
		`C:\x`:         `C:%5Cx`,
		`a;b`:          `a%3Bb`,
		`{"r":"a\"b"}`: `{%22r%22:%22a%5C%22b%22}`,
	} {
		got := encodeResourceValue(v)
		if got != want {
			t.Errorf("encodeResourceValue(%q) = %q, want %q", v, got, want)
		}
		if back := ParseResourceAttrs("k=" + got)["k"]; back != v {
			t.Errorf("%q decodes to %q, want %q", got, back, v)
		}
	}
}

func TestCollectEnv(t *testing.T) {
	in := []string{
		"OTEL_EXPORTER_OTLP_ENDPOINT=https://backend",
		"OTEL_TRACES_EXPORTER=console",
		"OTEL_SDK_DISABLED=true",
		"PATH=/bin",
	}
	// Every name CollectEnv removes.
	for _, name := range []string{
		"ENDPOINT", "PROTOCOL", "INSECURE",
	} {
		for _, signal := range []string{"LOGS", "TRACES", "METRICS"} {
			in = append(in, "OTEL_EXPORTER_OTLP_"+signal+"_"+name+"=x")
		}
	}
	for _, name := range []string{"CERTIFICATE", "CLIENT_CERTIFICATE", "CLIENT_KEY"} {
		for _, signal := range []string{"", "LOGS_", "TRACES_", "METRICS_"} {
			in = append(in, "OTEL_EXPORTER_OTLP_"+signal+name+"=/tls.pem")
		}
	}
	const ep = "http://127.0.0.1:9"
	for grpc, protocol := range map[bool]string{false: "http/protobuf", true: "grpc"} {
		m := envMap(t, CollectEnv(in, ep, "R", nil, grpc))
		want := map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": ep,
			"OTEL_EXPORTER_OTLP_PROTOCOL": protocol,
			"OTEL_EXPORTER_OTLP_INSECURE": "true",
			"OTEL_LOGS_EXPORTER":          "otlp",
			"OTEL_TRACES_EXPORTER":        "otlp",
			"OTEL_METRICS_EXPORTER":       "otlp",
			"OTEL_RESOURCE_ATTRIBUTES":    "loghorn.run.id=R",
			"OTEL_SDK_DISABLED":           "true",
			"PATH":                        "/bin",
		}
		// Nothing else, so none of the per-signal or TLS variables.
		if !maps.Equal(m, want) {
			t.Errorf("grpc %v: CollectEnv = %v\nwant %v", grpc, m, want)
		}
	}
}

func TestCollectEnvResourceAttributes(t *testing.T) {
	attrs := []ResourceAttr{
		{"host.name", "laptop"},
		{"vcs.ref.head.name", "fix=1"},
		{"service.namespace", "shop"},
	}
	m := envMap(t, CollectEnv([]string{"OTEL_RESOURCE_ATTRIBUTES=host.name=box,service.namespace=shop"},
		"http://127.0.0.1:1", "R", attrs, false))
	want := "host.name=box,service.namespace=shop,loghorn.run.id=R,vcs.ref.head.name=fix%3D1"
	if got := m["OTEL_RESOURCE_ATTRIBUTES"]; got != want {
		t.Errorf("OTEL_RESOURCE_ATTRIBUTES = %q, want %q", got, want)
	}
}
