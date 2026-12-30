package store

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// TestYAMLBinaryStored: DuckDB refuses a row with text that isn't UTF-8, and a
// !!binary value or key can decode to such text. The record must be stored.
func TestYAMLBinaryStored(t *testing.T) {
	const bad = "\uFFFD"
	twoKeys := "---\nmessage: x\n!!binary \"/w==\": 1\n!!binary \"/g==\": 2"
	for name, c := range map[string]struct {
		raw  string
		want map[string]any
	}{
		"message":   {`message: !!binary "/w=="`, map[string]any{"message": bad}},
		"each byte": {`message: !!binary "Yf/+Yg=="`, map[string]any{"message": "a" + bad + bad + "b"}},
		"key":       {"message: x\n!!binary \"/w==\": 1", map[string]any{"message": "x", bad: json.Number("1")}},
		"nested":    {"message: x\nm: {!!binary \"/w==\": [!!binary \"/w==\"]}", map[string]any{"message": "x", "m." + bad: []any{bad}}},
		"alias":     {"message: &a !!binary \"/w==\"\nb: *a\n*a : c", map[string]any{"message": bad, "b": bad, bad: "c"}},
		"valid":     {`message: !!binary "w6kA"`, map[string]any{"message": "é\x00"}},
		// Two keys that become one would lose a value, so the line is text.
		"equal keys": {twoKeys[len("---\n"):], map[string]any{"message": twoKeys}},
	} {
		t.Run(name, func(t *testing.T) {
			r, ok := record.Normalize(adapter.ParseLine([]byte("---\n"+c.raw)), config.Input{})
			if !ok {
				t.Fatal("no record")
			}
			s := New(ModeHistorical)
			defer s.Close()
			s.Add(r, time.Time{})
			recs := s.Records()
			if len(recs) != 1 {
				t.Fatalf("%d records stored, want 1", len(recs))
			}
			if got, want := fmt.Sprintf("%#v", recs[0].Fields), fmt.Sprintf("%#v", c.want); got != want {
				t.Errorf("fields = %s\nwant %s", got, want)
			}
			if string(recs[0].Raw) != "---\n"+c.raw {
				t.Errorf("raw = %q", recs[0].Raw)
			}
		})
	}
}
