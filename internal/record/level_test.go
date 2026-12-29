package record

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/config"
)

// levelFields are r's fields but the message.
func levelFields(r Record) map[string]any {
	f := maps.Clone(r.Fields)
	delete(f, "message")
	return f
}

func TestJSONLevel(t *testing.T) {
	num := func(s string) json.Number { return json.Number(s) }
	type fields = map[string]any
	for _, c := range []struct {
		name, line string
		want       fields // all but the message
	}{
		{"none", `{"message":"m"}`, fields{}},
		{"a name", `{"severity":"WARN","message":"m"}`, fields{"severity": "DEFAULT", "severity_text": "WARN", "severity_number": num("13")}},
		{"DEFAULT", `{"severity":"DEFAULT","message":"m"}`, fields{"severity": "DEFAULT", "severity_text": "DEFAULT"}},
		{"a gcloud code", `{"severity":200,"message":"m"}`, fields{"severity": "INFO", "severity_text": "INFO", "severity_number": num("9")}},
		{"a gcloud code, YAML", "---\nseverity: 200\nmessage: m", fields{"severity": "INFO", "severity_text": "INFO", "severity_number": num("9")}},
		{"empty", `{"severity":"","message":"m"}`, fields{"severity": ""}},

		{"severity_text", `{"severity_text":"warn","message":"m"}`, fields{"severity_text": "warn", "severity_number": num("13")}},
		{"both", `{"severity_text":"x","severity_number":18,"message":"m"}`, fields{"severity_text": "x", "severity_number": num("18")}},
		{"both, YAML", "---\nseverity_text: x\nseverity_number: 18\nmessage: m", fields{"severity_text": "x", "severity_number": num("18")}},
		{"a number alone", `{"severity_number":18.0,"message":"m"}`, fields{"severity_number": num("18")}},
		{"a number and severity", `{"severity_number":18,"severity":"INFO","message":"m"}`,
			fields{"severity": "INFO", "severity_text": "INFO", "severity_number": num("18")}},
		{"severity_text and severity", `{"severity_text":"warn","severity":"ERROR","message":"m"}`,
			fields{"severity": "ERROR", "severity_text": "warn", "severity_number": num("13")}},

		// Values that are no level: kept, and none takes a level's name.
		{"severity is an object", `{"severity":{"a":"ERROR","b":17},"message":"m"}`, fields{"severity.a": "ERROR", "severity.b": num("17")}},
		{"severity is a fraction", `{"severity":17.5,"message":"m"}`, fields{"severity": "DEFAULT", "severity_text": "17.5"}},
		{"severity is 1e19", `{"severity":1e19,"message":"m"}`, fields{"severity": "EMERGENCY", "severity_text": "1e19"}},
		{"severity is 1e400", `{"severity":1e400,"message":"m"}`, fields{"severity": "DEFAULT", "severity_text": "1e400"}},
		{"severity_text is an object", `{"severity_text":{"a":1},"severity":"ERROR","message":"m"}`,
			fields{"severity": "ERROR", "severity_text": "ERROR", "severity_number": num("17"), "jsonPayload.severity_text.a": num("1")}},
		{"severity_text is a fraction", `{"severity_text":1.5,"message":"m"}`, fields{"jsonPayload.severity_text": num("1.5")}},
		{"severity_number is an object", `{"severity_text":"warn","severity_number":{"a":1},"message":"m"}`,
			fields{"severity_text": "warn", "severity_number": num("13"), "jsonPayload.severity_number.a": num("1")}},
		{"severity_number is a fraction", `{"severity_number":17.5,"message":"m"}`, fields{"jsonPayload.severity_number": num("17.5")}},
		{"severity_number is 1e19", `{"severity_number":1e19,"message":"m"}`, fields{"jsonPayload.severity_number": num("1e19")}},
		{"severity_number is out of range", `{"severity_number":25,"message":"m"}`, fields{"jsonPayload.severity_number": num("25")}},
		{"dotted keys", `{"severity_text.a":1,"severity_number.b":2,"message":"m"}`,
			fields{"jsonPayload.severity_text.a": num("1"), "jsonPayload.severity_number.b": num("2")}},

		// A payload's are the application's own.
		{"in the payload", `{"jsonPayload":{"severity_text":"ERROR","severity_number":17,"message":"m"}}`,
			fields{"jsonPayload.severity_text": "ERROR", "jsonPayload.severity_number": num("17")}},
		{"in the payload and invalid at the root", `{"jsonPayload":{"severity_text":"ERROR","message":"m"},"severity_text":7}`,
			fields{"jsonPayload.severity_text": "ERROR", "_nested.jsonPayload.severity_text": num("7")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, ok := norm(t, c.line, auto)
			if !ok {
				t.Fatal("no record")
			}
			if got := levelFields(r); !reflect.DeepEqual(got, c.want) || r.Fields["message"] != "m" {
				t.Errorf("fields %v\n want %v", got, c.want)
			}
		})
	}
}

// TestRefusedSeverity: [input] severity limits what is read as a level; what
// it refuses is text.
func TestRefusedSeverity(t *testing.T) {
	for _, c := range []struct {
		mode       config.SeverityMode
		line, text string
	}{
		{config.SeverityString, `{"severity":200,"message":"m"}`, "200"},
		{config.SeverityNumeric, `{"severity":"ERROR","message":"m"}`, "ERROR"},
	} {
		in := auto
		in.Severity = c.mode
		r, _ := norm(t, c.line, in)
		want := map[string]any{"severity": "DEFAULT", "severity_text": c.text}
		if got := levelFields(r); !reflect.DeepEqual(got, want) {
			t.Errorf("%s under %s: fields %v, want %v", c.line, c.mode, got, want)
		}
	}
}

// TestNoLevel: an ordinary line has neither field.
func TestNoLevel(t *testing.T) {
	for _, line := range []string{"plain", "ERROR: x", "error=5 while reading", "Traceback (most recent call last):\n  x\nE: y"} {
		r, ok := norm(t, line, auto)
		if !ok {
			t.Fatal("no record")
		}
		for k := range r.Fields {
			if strings.HasPrefix(k, "severity") {
				t.Errorf("%q: %s = %v", line, k, r.Fields[k])
			}
		}
	}
}
