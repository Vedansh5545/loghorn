package trace

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParsePrefixes(t *testing.T) {
	got, err := ParsePrefixes([]string{" 4BF9A1, 4bf9a1c2\n", "projects/p/traces/77E0D3", "4bf9a1"})
	want := []string{"4bf9a1", "4bf9a1c2", "77e0d3"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParsePrefixes = %v, %v; want %v", got, err, want)
	}
	for _, in := range []string{"4bf9", "zzzzzz"} {
		_, err := ParsePrefixes([]string{in})
		var pe *PrefixError
		if !errors.As(err, &pe) || pe.Kind != PrefixShort || pe.Prefix != in {
			t.Fatalf("%q: err = %v", in, err)
		}
		if want := `trace ID prefix "` + in + `": give at least 6 hex digits`; err.Error() != want {
			t.Errorf("text %q, want %q", err.Error(), want)
		}
	}
	for _, in := range []string{"", ",", " , \n"} {
		if got, err := ParsePrefixes([]string{in}); err != nil || len(got) != 0 {
			t.Errorf("%q: %v, %v; want none", in, got, err)
		}
	}
}

func TestResolveErrors(t *testing.T) {
	ids := []string{"4bf9a1" + strings.Repeat("0", 26), "4bf9a1" + strings.Repeat("1", 26),
		"4bf9a1" + strings.Repeat("2", 26), "4bf9a1" + strings.Repeat("3", 26)}
	_, err := Resolve([]string{"4bf9a1"}, map[string][]string{"4bf9a1": ids})
	want := `trace ID prefix "4bf9a1" matches several traces (` + strings.Join(ids[:3], ", ") + `, …); give more digits`
	var pe *PrefixError
	if !errors.As(err, &pe) || pe.Kind != PrefixAmbiguous || err.Error() != want || !pe.Usage() {
		t.Fatalf("4 matches: %v", err)
	}
	_, err = Resolve([]string{"4bf9a1"}, map[string][]string{"4bf9a1": ids[:2]})
	want = `trace ID prefix "4bf9a1" matches several traces (` + ids[0] + ", " + ids[1] + `); give more digits`
	if err == nil || err.Error() != want {
		t.Fatalf("2 matches: %v", err)
	}
	_, err = Resolve([]string{"4bf9a1"}, nil)
	if !errors.As(err, &pe) || pe.Kind != PrefixNone || pe.Usage() || err.Error() != `no trace ID starts with "4bf9a1"` {
		t.Fatalf("none: %v", err)
	}
	if err := (&PrefixError{Kind: PrefixShort}); !err.Usage() {
		t.Error("short is a usage error")
	}
}

// TestResolveTracePrefixesMessy: two prefixes of one trace are one trace.
func TestResolveTracePrefixesMessy(t *testing.T) {
	id := "4bf9a1c2" + strings.Repeat("0", 24)
	ps, err := ParsePrefixes([]string{" 4BF9A1, 4bf9a1c2,\n"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Resolve(ps, map[string][]string{"4bf9a1": {id}, "4bf9a1c2": {id}})
	if err != nil || !reflect.DeepEqual(got, []string{id}) {
		t.Fatalf("Resolve = %v, %v", got, err)
	}
}

// An all-zero piece is a prefix like any other: never dropped, which would
// shrink the set the user named without saying so.
func TestParsePrefixesZeros(t *testing.T) {
	got, err := ParsePrefixes([]string{"000000,4bf9a1"})
	if want := []string{"000000", "4bf9a1"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParsePrefixes = %v, %v; want %v", got, err, want)
	}
	for _, in := range []string{"0", "000", "projects/p/traces/"} {
		_, err := ParsePrefixes([]string{in + ",4bf9a1"})
		var pe *PrefixError
		if !errors.As(err, &pe) || pe.Kind != PrefixShort || pe.Prefix != in {
			t.Errorf("%q: err = %v", in, err)
		}
	}
}
