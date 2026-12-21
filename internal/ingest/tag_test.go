package ingest

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTagRecordAttrs(t *testing.T) {
	attrs := map[string]string{"host.name": "laptop"}
	for in, want := range map[string]string{
		`{"msg":"x"}`:                           `{"host.name":"laptop","msg":"x"}`,
		`{"otel.resource":{"host.name":"box"}}`: `{"otel.resource":{"host.name":"box"}}`,
		`{"otel.resource.host.name":"box"}`:     `{"otel.resource.host.name":"box"}`,
		`{"host.name":"box"}`:                   `{"host.name":"box"}`,
		`plain text`:                            `plain text`,
		`{"msg":"x","otel.resource":{"a":"b"}}`: `{"host.name":"laptop","msg":"x","otel.resource":{"a":"b"}}`,
	} {
		if got := string(TagRecord([]byte(in), "", "", attrs)); got != want {
			t.Errorf("TagRecord(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestTagRecordActionsPrefix(t *testing.T) {
	const prefix = "2026-11-17T17:00:30.0000000Z "
	got := string(TagRecord([]byte(prefix+`{"msg":"x"}`), "", "R", map[string]string{"gh.job": "t"}))
	if !strings.HasPrefix(got, prefix+"{") {
		t.Fatalf("prefix lost: %s", got)
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(got, prefix)), &m); err != nil {
		t.Fatalf("not an object behind the prefix: %s: %v", got, err)
	}
	if m["msg"] != "x" || m["gh.job"] != "t" || m["loghorn.run.id"] != "R" {
		t.Errorf("tagged = %v", m)
	}
	plain := prefix + "go test ./..."
	if got := string(TagRecord([]byte(plain), "", "R", map[string]string{"gh.job": "t"})); got != plain {
		t.Errorf("prefixed text changed: %q", got)
	}
}
