package store

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// TestOddLinesAreStored: DuckDB refuses a whole row for text that isn't UTF-8
// or attributes that aren't JSON, and the record is lost. Each line is stored
// with the fields given, and reads back from _raw as the same record.
func TestOddLinesAreStored(t *testing.T) {
	num := func(s string) json.Number { return json.Number(s) }
	in := config.Default().Input
	for _, c := range []struct {
		line string
		want map[string]any
	}{
		{"caf\xe9 latin1", map[string]any{"message": "caf\uFFFD latin1"}},
		{"\xff\xfe two bytes", map[string]any{"message": "\uFFFD\uFFFD two bytes"}},
		{"cut \xe2\x82", map[string]any{"message": "cut \uFFFD\uFFFD"}},
		{"nul \x00 \xff", map[string]any{"message": "nul \x00 \uFFFD"}},
		{"{\"broken\": \"\xe9\"", map[string]any{"message": "{\"broken\": \"\uFFFD\""}},
		{"---\nmessage: caf\xe9", map[string]any{"message": "---\nmessage: caf\uFFFD"}},
		{"{\"message\":\"caf\xe9\"}", map[string]any{"message": "caf\uFFFD"}},

		{"---\nmessage: x\nm: {true: a}", map[string]any{"message": "x", "m.true": "a"}},
		{"---\nmessage: x\nm: {1.5: a}", map[string]any{"message": "x", "m.1.5": "a"}},
		{"---\nmessage: x\nm: {~: a}", map[string]any{"message": "x", "m.~": "a"}},
		{"---\nmessage: x\nm: {? : a}", map[string]any{"message": "x", "m.": "a"}},
		{"---\nmessage: x\nm: {2026-12-01: a}", map[string]any{"message": "x", "m.2026-12-01": "a"}},
		{"---\nmessage: x\nm: [{true: a}]", map[string]any{"message": "x", "m": []any{map[string]any{"true": "a"}}}},
		{"---\nmessage: x\nm: {1: a}", map[string]any{"message": "x", "m.1": "a"}},
		{"---\nmessage: x\nm: {1: .inf, b: -.inf, c: .nan}", map[string]any{"message": "x", "m.1": "+Inf", "m.b": "-Inf", "m.c": "NaN"}},
		{"---\nmessage: x\nm: 2026-12-01T01:02:03+24:00", map[string]any{"message": "x", "m": "2026-12-01T01:02:03+24:00"}},
		{"---\nmessage: x\nm: 2026-12-01", map[string]any{"message": "x", "m": "2026-12-01T00:00:00Z"}},

		{"---\nmessage: x\nm: {1: a, 0x1: b}", map[string]any{"message": "x", "m.1": "a", "m.0x1": "b"}},
		{"---\nmessage: x\nm: {1.0: a, 1e0: b}", map[string]any{"message": "x", "m.1.0": "a", "m.1e0": "b"}},
		{"---\nmessage: x\n~: 1", map[string]any{"message": "x", "~": num("1")}},
		{"---\nmessage: x\nm: {true: a, \"true\": b}", map[string]any{"message": "---\nmessage: x\nm: {true: a, \"true\": b}"}},

		{`{"message":"m","labels":{"a":{"b":1},"a.b":2}}`, map[string]any{"message": "m", "labels.a.b": num("2"), "_nested.labels.a.b": num("1")}},
	} {
		s := New(ModeHistorical)
		r, ok := record.Normalize(adapter.New(in).ParseLine([]byte(c.line)), in)
		if !ok {
			t.Fatalf("%q: no record", c.line)
		}
		if !reflect.DeepEqual(r.Fields, c.want) {
			t.Errorf("%q:\n fields %v\n   want %v", c.line, r.Fields, c.want)
		}
		if string(r.Raw) != c.line {
			t.Errorf("%q: raw is %q", c.line, r.Raw)
		}
		s.Add(r, time.Time{})
		s.Flush()
		if recs := s.Records(); len(recs) != 1 {
			t.Errorf("%q: %d records stored, want 1", c.line, len(recs))
		} else if !reflect.DeepEqual(recs[0].Fields, c.want) || string(recs[0].Raw) != c.line {
			t.Errorf("%q: read back as %v, %q", c.line, recs[0].Fields, recs[0].Raw)
		}
		s.Close()
	}
}
