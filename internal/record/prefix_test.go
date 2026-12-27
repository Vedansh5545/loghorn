package record

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/entry"
)

// wide is an object of n small members.
func wide(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, `,"k%d":%d`, i, i)
	}
	return "{" + b.String()[1:] + "}"
}

func normalizeJSON(t *testing.T, raw string) Record {
	t.Helper()
	if !json.Valid([]byte(raw)) {
		t.Fatal("not JSON")
	}
	r, ok := Normalize(entry.Entry{Raw: []byte(raw)}, config.Input{})
	if !ok {
		t.Fatal("no record")
	}
	return r
}

// TestFlattenBounded: every leaf of an object repeats the path above it, so
// a small line could flatten to very much. What would cost too much stays
// whole, as an array does, and nothing is dropped.
func TestFlattenBounded(t *testing.T) {
	long := strings.Repeat("x", 10_000)
	deep := strings.Repeat(`{"deeper":`, 5000) + "1" + strings.Repeat("}", 5000)
	const span = `{"span_id":"00000000000000a1","start":"2026-12-01T00:00:00Z","name":"n",`
	for name, c := range map[string]struct{ raw, whole string }{
		"log field":       {`{"message":"m","` + long + `":` + wide(5000) + `}`, long},
		"payload field":   {`{"jsonPayload":{"message":"m","` + long + `":` + wide(5000) + `}}`, long},
		"promoted field":  {`{"message":"m","labels":{"` + long + `":` + wide(5000) + `}}`, "labels." + long},
		"span field":      {span + `"` + long + `":` + wide(5000) + `}`, long},
		"span attribute":  {span + `"attributes":{"` + long + `":` + wide(5000) + `}}`, long},
		"colliding":       {span + `"` + long + `":1,"attributes":{"` + long + `":` + wide(5000) + `}}`, "attributes." + long},
		"deep":            {`{"message":"m","a":` + deep + `}`, ""},
		"deep attribute":  {span + `"attributes":{"a":` + deep + `}}`, ""},
		"many long names": {`{"message":"m","a":{"` + long + `1":` + wide(2000) + `,"` + long + `2":` + wide(2000) + `}}`, "a." + long + "2"},
	} {
		t.Run(name, func(t *testing.T) {
			r := normalizeJSON(t, c.raw)
			names := 0
			for k := range r.Fields {
				names += len(k)
			}
			if names > 40*len(c.raw) {
				t.Errorf("%d bytes of field names from a line of %d", names, len(c.raw))
			}
			if c.whole != "" {
				if m, _ := r.Fields[c.whole].(map[string]any); len(m) < 2000 {
					t.Errorf("the object is not kept whole: %d members", len(m))
				}
			}
		})
	}
}

// TestFlattenShortPathsAlways: names near the root are always flattened,
// whatever else the line holds: serve tells tests, artifacts and import
// records by such names.
func TestFlattenShortPathsAlways(t *testing.T) {
	long := strings.Repeat("x", 1000)
	var b strings.Builder
	for i := range 200 { // uses up what long names may cost
		fmt.Fprintf(&b, `"a%d%s":%s,`, i, long, wide(100))
	}
	r := normalizeJSON(t, `{`+b.String()+`"otel":{"resource":{"gh":{"artifact_id":"21"},"many":`+wide(20_000)+`}},"message":"m"}`)
	if r.Fields["otel.resource.gh.artifact_id"] != "21" {
		t.Error("the artifact's ID is not a field")
	}
	if r.Fields["otel.resource.many.k19999"] != json.Number("19999") {
		t.Error("a wide object under a short name is not flattened")
	}
}
