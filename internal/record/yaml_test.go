package record

import (
	"encoding/json"
	"fmt"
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

// flowMap is a flow mapping of n keys that begin with prefix.
func flowMap(prefix string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%s%05d: ,", prefix, i)
	}
	return "{" + b.String() + "}"
}

// TestYAMLKeyPairsBounded: yaml.v3 compares every two keys of a mapping, so
// 60,000 keys took seconds. A document with too many pairs is stored as text.
func TestYAMLKeyPairsBounded(t *testing.T) {
	// Aliases as keys: short to write, compared by the text they stand for.
	var anchors, aliases strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&anchors, "&a%d %s%05d,", i, strings.Repeat("p", 900), i)
		fmt.Fprintf(&aliases, "*a%d : 1,", i)
	}
	for name, doc := range map[string]string{
		"one map":    "m: " + flowMap("k", 10_000),
		"root":       strings.NewReplacer("{", "", ",", "\n", "}", "").Replace(flowMap("k", 10_000)),
		"many maps":  "m: [" + strings.Repeat(flowMap("k", 4000)+",", 5) + "]",
		"aliases":    "a: &a " + flowMap("k", 6000) + "\nb: [*a, *a]",
		"merges":     "a: &a " + flowMap("k", 6000) + "\nb: {<<: *a}\nc: {<<: [*a]}",
		"long keys":  "m: " + flowMap(strings.Repeat("p", 900), 3000),
		"alias keys": "l: [" + anchors.String() + "]\nm: {" + aliases.String() + "}",
		"equal keys": "m: {" + strings.Repeat("k: ,", 3000) + "}",
	} {
		t.Run(name, func(t *testing.T) {
			raw := strings.TrimSpace("---\n" + doc)
			r, ok := norm(t, raw, auto)
			if !ok || r.Fields["message"] != raw {
				t.Errorf("stored as %d fields, not as text", len(r.Fields))
			}
		})
	}
	// Thousands of keys are still fields.
	if r, _ := norm(t, "---\nm: "+flowMap("k", 5000), auto); len(r.Fields) != 5000 {
		t.Errorf("%d fields, want 5000", len(r.Fields))
	}
}

// TestYAMLListAsKey: yaml.v3 refuses a list or an object as a key, but in a
// merged mapping it panicked.
func TestYAMLListAsKey(t *testing.T) {
	for _, doc := range []string{"x: {1: 2, <<: {[a]: 1}}", "a: &a [b]\nx: {1: 2, <<: {*a : 1}}", "x: {{a: 1}: 1}"} {
		raw := "---\n" + doc
		if r, _ := norm(t, raw, auto); r.Fields["message"] != raw {
			t.Errorf("%q: fields = %v", raw, r.Fields)
		}
	}
}

// TestYAMLKeysAreText: a key that is no string is its text at any depth, and
// making it one leaves alone what shares its node, or a merge.
func TestYAMLKeysAreText(t *testing.T) {
	for doc, want := range map[string]map[string]any{
		"m: {&k 1: a}\nn: *k":                    {"m.1": "a", "n": json.Number("1")},
		"n: &k 1\nm: {*k : a}":                   {"m.1": "a", "n": json.Number("1")},
		"a: &a {1: x, 2: y}\nm: {<<: *a, 1: z}":  {"a.1": "x", "a.2": "y", "m.1": "z", "m.2": "y"},
		"a: &a {1: x}\nm: {<<: [*a], 0x1: z}":    {"a.1": "x", "m.1": "x", "m.0x1": "z"},
		"m: {\"<<\": {1: x}}":                    {"m.<<.1": "x"},
		"m: {!!binary QUJD: 1}":                  {"m.ABC": json.Number("1")},
		"m: {1: {true: {~: a}}}":                 {"m.1.true.~": "a"},
		"labels: {1: a}\njsonPayload: {2: b}":    {"labels.1": "a", "2": "b"},
		"timestamp: 2026-12-01T00:00:00Z\nm: &m": {"timestamp": "2026-12-01T00:00:00Z", "m": nil},
	} {
		r, ok := norm(t, "---\n"+doc, auto)
		if !ok || !reflect.DeepEqual(r.Fields, want) {
			t.Errorf("%s:\n got %v\nwant %v", doc, r.Fields, want)
		}
	}
}
