package adapter

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
	_ "time/tzdata" // America/Los_Angeles without relying on the host's zoneinfo

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/entry"
	"github.com/jimbeveridge/loghorn/internal/severity"
	"github.com/jimbeveridge/loghorn/internal/textformat"
)

func TestParseLineAtTextFormats(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	p := New(config.Default().Input).In(la)
	arrival := textformat.Reference{Time: time.Date(2026, 12, 27, 16, 0, 0, 0, la)}
	stored := textformat.Reference{Time: time.Date(2026, 3, 4, 5, 6, 7, 8, time.UTC), Exact: true}
	prefix := time.Date(2026, 12, 28, 0, 0, 0, 5e8, time.UTC)
	for _, c := range []struct {
		name, line string
		ref        textformat.Reference
		sev        entry.Severity
		level      string
		at         time.Time
		text       map[string]any // nil: plain text
		unprefixed bool
	}{
		{"glog", "W1227 15:59:01.000250 42 server.go:10] slow", arrival, entry.SevWarning, "WARNING",
			time.Date(2026, 12, 27, 15, 59, 1, 250e3, la),
			map[string]any{"message": "slow", "thread.id": json.Number("42"), "code.file.path": "server.go", "code.line.number": json.Number("10")}, true},
		{"glog, no reference", "I1227 15:59:01.000250 42 server.go:10] ok", textformat.Reference{}, entry.SevInfo, "INFO", time.Time{},
			map[string]any{"message": "ok", "thread.id": json.Number("42"), "code.file.path": "server.go", "code.line.number": json.Number("10")}, true},
		{"glog, indented", "  I1227 15:59:01.000250 42 server.go:10] ok\r\n", stored, entry.SevInfo, "INFO", stored.Time,
			map[string]any{"message": "ok", "thread.id": json.Number("42"), "code.file.path": "server.go", "code.line.number": json.Number("10")}, true},
		{"glog behind a prefix", "2026-12-28T00:00:00.5Z E1227 15:59:01.000250 42 server.go:10] bad", arrival, entry.SevError, "ERROR", prefix,
			map[string]any{"message": "bad", "thread.id": json.Number("42"), "code.file.path": "server.go", "code.line.number": json.Number("10")}, false},
		{"logfmt", `time=2026-12-27T15:59:01.5-08:00 level=ERROR msg="it broke" n=3`, arrival, entry.SevError, "ERROR",
			time.Date(2026, 12, 27, 15, 59, 1, 5e8, la), map[string]any{"message": "it broke", "n": json.Number("3")}, true},
		{"Logback", "15:59:01.123 [main] DEBUG com.example.App -- hi", arrival, entry.SevDebug, "DEBUG",
			time.Date(2026, 12, 27, 15, 59, 1, 123e6, la), map[string]any{"message": "hi", "thread.name": "main", "logger": "com.example.App"}, true},
		{"Spring Boot in UTC, like a prefix", "2026-12-27T15:59:01.123Z  INFO 1234 --- [main] c.e.App : msg", arrival, entry.SevInfo, "INFO",
			time.Date(2026, 12, 27, 15, 59, 1, 123e6, time.UTC),
			map[string]any{"message": "msg", "pid": json.Number("1234"), "thread.name": "main", "logger": "c.e.App"}, true},
		{"Spring Boot behind a prefix", "2026-12-28T00:00:00.5Z 2026-12-27T15:59:01.123Z  INFO 1234 --- [main] c.e.App : msg", arrival, entry.SevInfo, "INFO",
			time.Date(2026, 12, 27, 15, 59, 1, 123e6, time.UTC),
			map[string]any{"message": "msg", "pid": json.Number("1234"), "thread.name": "main", "logger": "c.e.App"}, false},

		{"stack behind prefixes", "2026-12-28T00:00:00.5Z start\n2026-12-28T00:00:01Z Error: x\n2026-12-28T00:00:01Z     at f (/a.js:1:2)", arrival, entry.SevDefault, "", prefix,
			map[string]any{"message": "start", "exception.type": "Error", "exception.message": "x", "exception.stacktrace": "Error: x\n    at f (/a.js:1:2)"}, false},
		{"stack led by a Spring Boot line in UTC", "start\n2026-12-27T15:59:01.123Z  INFO 1234 --- [main] c.e.App : failed\n\tat a.B.c(D.java:1)", stored, entry.SevDefault, "", stored.Time,
			map[string]any{"message": "start\n2026-12-27T15:59:01.123Z  INFO 1234 --- [main] c.e.App : failed", "exception.stacktrace": "\tat a.B.c(D.java:1)"}, true},
		{"stack, stored", "Error: x\n2026-12-28T00:00:01Z     at f (/a.js:1:2)", stored, entry.SevDefault, "", stored.Time,
			map[string]any{"message": "Error: x", "exception.type": "Error", "exception.message": "x", "exception.stacktrace": "Error: x\n    at f (/a.js:1:2)"}, true},
		{"plain", "error=5 while reading", arrival, entry.SevDefault, "", time.Time{}, nil, false},
		{"plain, stored", "plain", stored, entry.SevDefault, "", stored.Time, nil, true},
		{"plain behind a prefix", "2026-12-28T00:00:00.5Z plain", arrival, entry.SevDefault, "", prefix, nil, false},
		{"a stored line that starts like a prefix", "2026-12-28T00:00:00.5Z plain", stored, entry.SevDefault, "", stored.Time, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := p.ParseLineAt([]byte(c.line), c.ref)
			if e.Severity != c.sev || !e.Timestamp.Equal(c.at) || e.Unprefixed != c.unprefixed {
				t.Errorf("severity %v, time %v, unprefixed %v; want %v, %v, %v", e.Severity, e.Timestamp, e.Unprefixed, c.sev, c.at, c.unprefixed)
			}
			if e.SeverityText != c.level || e.SeverityNumber != severity.Number(c.level) {
				t.Errorf("level %q, %d; want %q", e.SeverityText, e.SeverityNumber, c.level)
			}
			if !reflect.DeepEqual(e.Text, c.text) {
				t.Errorf("text %v, want %v", e.Text, c.text)
			}
			if e.Format != entry.FormatRawText || e.JSON != nil || e.Malformed || string(e.Raw) != c.line {
				t.Errorf("entry %+v", e)
			}
			if want, _ := p.rawText.Parse([]byte(c.line)); e.Message != want.Message {
				t.Errorf("message %q, want the whole line", e.Message)
			}
		})
	}
}

// TestParseLineAtOtherRecords: a reference changes nothing for JSON and YAML,
// and a malformed line is still raw text.
func TestParseLineAtOtherRecords(t *testing.T) {
	ref := textformat.Reference{Time: time.Date(2026, 3, 4, 5, 6, 7, 8, time.UTC)}
	exact := textformat.Reference{Time: ref.Time, Exact: true}
	for _, line := range []string{
		`{"severity":"INFO","message":"level=error msg=x"}`,
		"---\nseverity: INFO\nmessage: x",
	} {
		want := ParseLine([]byte(line))
		for _, ref := range []textformat.Reference{ref, exact} {
			if e := defaultParser.ParseLineAt([]byte(line), ref); !reflect.DeepEqual(e, want) || e.JSON == nil || e.Text != nil {
				t.Errorf("%q: %+v, want %+v", line, e, want)
			}
		}
	}
	e := defaultParser.ParseLineAt([]byte(`{"level": broken`), ref)
	if !e.Malformed || e.Format != entry.FormatRawText || e.Text != nil || !e.Timestamp.IsZero() {
		t.Errorf("malformed: %+v", e)
	}
}

// ordinary are lines that look a little like a known format and are none.
var ordinary = []string{"Compiling foo v1.2", "error: something failed", "12:30:00 lunch"}

func BenchmarkParseLineOrdinary(b *testing.B) {
	for _, line := range ordinary {
		b.Run(line, func(b *testing.B) {
			rec := []byte(line)
			b.ReportAllocs()
			for b.Loop() {
				ParseLine(rec)
			}
		})
	}
}
