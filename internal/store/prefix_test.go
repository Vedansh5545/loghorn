package store

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// TestMatchTracePrefixes: matches come from every mode, sorted, at most 4; a
// full ID matches itself; a span ID with the prefix matches nothing.
func TestMatchTracePrefixes(t *testing.T) {
	s := New(ModeHistorical)
	pad := func(p string) string { return p + strings.Repeat("0", 32-len(p)) }
	add := func(tid, sid, env string) {
		line := fmt.Sprintf(`{"trace_id":%q,"span_id":%q,"name":"GET /cart","start":"2026-01-01T00:00:00Z","end":"2026-01-01T00:00:01Z","duration_ms":1000,"kind":"server","service.name":"shop-api","deployment.environment.name":%q}`, tid, sid, env)
		r, ok := record.NormalizeSpan([]byte(line))
		if !ok {
			t.Fatalf("bad span %s", line)
		}
		s.Add(r, t0)
	}
	a, b, c := pad("4bf9a1c2"), pad("4bf9a1d0"), pad("77e0d3")
	add(a, "0000000000000001", "prod")
	add(a, "0000000000000002", "prod") // the same trace twice
	add(b, "0000000000000003", "test") // test mode
	add(c, "4bf9a1ffffffffff", "prod") // a span ID, not a trace ID
	add(pad("77e0d3a"), "0000000000000005", "prod")

	got, err := s.MatchTracePrefixes(context.Background(), []string{"4bf9a1", "4bf9a1c2", a, "77e0d3", "4bf9a1ff", "ffffff"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"4bf9a1":   {a, b},
		"4bf9a1c2": {a},
		a:          {a},
		"77e0d3":   {c, pad("77e0d3a")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("matches = %v\nwant %v", got, want)
	}

	for i := 0; i < 6; i++ {
		add(pad(fmt.Sprintf("aaaaaa%d", i)), "0000000000000009", "prod")
	}
	got, err = s.MatchTracePrefixes(context.Background(), []string{"aaaaaa"})
	if err != nil || len(got["aaaaaa"]) != 4 {
		t.Fatalf("cap: %v, %v", got, err)
	}
}
