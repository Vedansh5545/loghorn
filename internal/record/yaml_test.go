package record

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// TestYAMLAliasBounded: a YAML alias costs a few bytes and stands for all of
// its anchor, which every copy in the record writes out. A document that
// would write too much is stored as text, with its raw line whole.
func TestYAMLAliasBounded(t *testing.T) {
	long := strings.Repeat("x", 5000)
	list := func(item string) string { return "[" + strings.Repeat(item+",", 2000) + "]" }
	for name, doc := range map[string]string{
		"string": `a: &a "` + long + `"` + "\nb: " + list("*a"),
		"binary": `a: &a !!binary "` + strings.Repeat("QUJD", 1250) + `"` + "\nb: " + list("*a"),
		"key":    `a: &a "` + long + `"` + "\nb: " + list("{*a : 1}"),
		"map":    `a: &a {k: "` + long + `"}` + "\nb: " + list("*a"),
		// A YAML key ends at 1024 characters.
		"long name":  `a: &a {"` + long[:1000] + `": 1}` + "\nb: " + list("*a"),
		"merge":      `a: &a {k: "` + long + `"}` + "\nb: " + list("{<<: *a}"),
		"merge list": `a: &a {k: "` + long + `"}` + "\nb: " + list("{<<: [*a]}"),
		"nested":     `a: &a "` + long + `"` + "\nb: &b [*a,*a,*a,*a,*a,*a,*a,*a]\nc: &c [*b,*b,*b,*b,*b,*b,*b,*b]\nd: [*c,*c,*c,*c]",
		"payload":    "jsonPayload:\n  a: &a \"" + long + "\"\n  b: " + list("*a"),
		"itself":     "a: &a [*a]",
		"number":     "b: " + list("1e308,1e308,1e308"),
	} {
		t.Run(name, func(t *testing.T) {
			raw := "---\n" + doc
			r, ok := norm(t, raw, auto)
			if !ok {
				t.Fatal("no record")
			}
			out, err := json.Marshal(r.Fields)
			if err != nil {
				t.Fatal(err)
			}
			if len(out) > 40*len(raw) {
				t.Errorf("%d bytes of fields from a line of %d", len(out), len(raw))
			}
			if r.Fields["message"] != raw || string(r.Raw) != raw {
				t.Error("the line was not kept as text")
			}
		})
	}
}

// TestYAMLAnchorsKept: ordinary use of anchors is decoded, not kept as text.
func TestYAMLAnchorsKept(t *testing.T) {
	r, ok := norm(t, `---
severity: INFO
labels: &l {schema: db, region: "`+strings.Repeat("r", 200)+`"}
jsonPayload:
  message: m
  copies: [*l, *l, *l, *l, *l, *l, *l, *l]
  merged: {<<: *l, region: here}
  big: 1763400000123456789
  small: 1e-30
`, auto)
	if !ok {
		t.Fatal("no record")
	}
	if c, _ := r.Fields["copies"].([]any); len(c) != 8 || !reflect.DeepEqual(c[7], map[string]any{"schema": "db", "region": strings.Repeat("r", 200)}) {
		t.Errorf("copies = %v", r.Fields["copies"])
	}
	for k, want := range map[string]any{
		"message": "m", "labels.schema": "db", "merged.schema": "db", "merged.region": "here",
		"big": json.Number("1763400000123456789"), "small": json.Number("0." + strings.Repeat("0", 29) + "1"),
	} {
		if r.Fields[k] != want {
			t.Errorf("%s = %v, want %v", k, r.Fields[k], want)
		}
	}
}

// TestYAMLWithoutAliasesKept: a document that repeats nothing is decoded
// however many values it holds.
func TestYAMLWithoutAliasesKept(t *testing.T) {
	r, ok := norm(t, "---\nb: ["+strings.Repeat("1,", 50_000)+"]", auto)
	if b, _ := r.Fields["b"].([]any); !ok || len(b) != 50_000 {
		t.Errorf("b has %d values", len(b))
	}
}
