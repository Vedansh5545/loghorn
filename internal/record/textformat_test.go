package record

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestPlainTextFields(t *testing.T) {
	num := func(s string) json.Number { return json.Number(s) }
	for _, c := range []struct {
		name, line, raw string
		want            map[string]any
	}{
		{"fields and the short message", `time=2026-12-27T15:59:01Z level=warn msg="disk low" free=3`, "",
			map[string]any{"timestamp": "2026-12-27T15:59:01Z", "severity": "WARNING", "severity_text": "warn", "severity_number": num("13"), "message": "disk low", "free": num("3")}},
		{"CRLF", "level=info msg=hi\r\n", "level=info msg=hi", map[string]any{"severity": "INFO", "severity_text": "info", "severity_number": num("9"), "message": "hi"}},
		{"CRLF inside", "level=info msg=hi\r\n  more\r\n", "level=info msg=hi\r\n  more", map[string]any{"severity": "INFO", "severity_text": "info", "severity_number": num("9"), "message": "hi\n  more"}},
		{"not UTF-8", "level=info msg=\"caf\\xe9\" a=\xff b=\"\xe9\"", "",
			map[string]any{"severity": "INFO", "severity_text": "info", "severity_number": num("9"), "message": "caf\uFFFD", "a": "\uFFFD", "b": "\uFFFD"}},
		{"not UTF-8, Spring Boot", "2026-12-27T15:59:01.123Z  INFO 1234 --- [m\xe9] c.\xe9.App : m\xe9", "",
			map[string]any{"timestamp": "2026-12-27T15:59:01.123Z", "severity": "INFO", "severity_text": "INFO", "severity_number": num("9"), "message": "m\uFFFD",
				"pid": num("1234"), "thread.name": "m\uFFFD", "logger": "c.\uFFFD.App"}},
		{"behind a prefix", "2026-12-28T00:00:00.5Z   level=info msg=hi", "level=info msg=hi",
			map[string]any{"timestamp": "2026-12-28T00:00:00.5Z", "severity": "INFO", "severity_text": "info", "severity_number": num("9"), "message": "hi"}},
		{"loghorn's own names", "level=info msg=hi loghorn.run.id=x otel.scope.name=y gh.job=z message=m", "",
			map[string]any{"severity": "INFO", "severity_text": "info", "severity_number": num("9"), "message": "hi", "logfmt.loghorn.run.id": "x", "logfmt.otel.scope.name": "y",
				"logfmt.gh.job": "z", "logfmt.message": "m"}},
		{"a level that isn't UTF-8", "level=\"\xe9\" msg=hi", "", map[string]any{"severity_text": "\uFFFD", "message": "hi"}},
		{"glog fatal", "F1227 15:59:01.000250 7 a.go:3] gone", "",
			map[string]any{"severity": "CRITICAL", "severity_text": "FATAL", "severity_number": num("21"), "message": "gone",
				"thread.id": num("7"), "code.file.path": "a.go", "code.line.number": num("3")}},
		{"printed level names", "level=weird msg=hi severity=ERROR severity_text=FATAL severity_number=21", "",
			map[string]any{"severity_text": "weird", "message": "hi", "logfmt.severity": "ERROR",
				"logfmt.severity_text": "FATAL", "logfmt.severity_number": num("21")}},
		{"plain", "Info: x", "", map[string]any{"message": "Info: x"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, ok := norm(t, c.line, auto)
			if !ok {
				t.Fatal("no record")
			}
			if !reflect.DeepEqual(r.Fields, c.want) {
				t.Errorf("fields %v\n want %v", r.Fields, c.want)
			}
			raw := c.raw
			if raw == "" {
				raw = c.line
			}
			if string(r.Raw) != raw {
				t.Errorf("raw %q, want %q", r.Raw, raw)
			}
		})
	}
	// The app a logfmt line names is the record's, as in a JSON line.
	if r, _ := norm(t, "level=info msg=hi service.name=shop", auto); r.AppKey != "shop" {
		t.Errorf("app %q, want shop", r.AppKey)
	}
}
