package trace

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// MinPrefix is the fewest hex digits of a trace ID that can name a trace.
const MinPrefix = 6

// PrefixKind says why a trace ID prefix does not name one trace.
type PrefixKind int

const (
	PrefixShort     PrefixKind = iota // too short, or not hex
	PrefixAmbiguous                   // starts several traces
	PrefixNone                        // starts no trace
)

// PrefixError is a trace ID prefix that does not name exactly one trace.
// Matches holds the trace IDs an ambiguous prefix starts (sorted).
type PrefixError struct {
	Prefix  string
	Kind    PrefixKind
	Matches []string
}

func (e *PrefixError) Error() string {
	switch e.Kind {
	case PrefixShort:
		return fmt.Sprintf("trace ID prefix %q: give at least %d hex digits", e.Prefix, MinPrefix)
	case PrefixAmbiguous:
		shown := e.Matches
		more := ""
		if len(shown) > 3 {
			shown = shown[:3]
			more = ", …"
		}
		return fmt.Sprintf("trace ID prefix %q matches several traces (%s%s); give more digits",
			e.Prefix, strings.Join(shown, ", "), more)
	}
	return fmt.Sprintf("no trace ID starts with %q", e.Prefix)
}

// Usage reports whether the prefix is the caller's mistake (short or
// ambiguous), as opposed to a trace that is not stored.
func (e *PrefixError) Usage() bool { return e.Kind != PrefixNone }

var prefixRE = regexp.MustCompile(`^[0-9a-f]{6,}$`)

// ParsePrefixes splits each entry on commas and whitespace, normalizes each
// piece (record.BareTraceID: zeros are digits of a prefix like any other),
// drops duplicates, and keeps first-seen order. A piece that is not at least
// MinPrefix hex digits is a *PrefixError of kind PrefixShort.
func ParsePrefixes(entries []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, e := range entries {
		for _, p := range strings.FieldsFunc(e, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
		}) {
			given := p
			p = record.BareTraceID(p)
			if !prefixRE.MatchString(p) {
				if p == "" {
					p = given
				}
				return nil, &PrefixError{Prefix: p, Kind: PrefixShort}
			}
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// Resolve turns each prefix's matches (trace IDs that start with it) into the
// set of traces: the first prefix, in order, that matches none or several is
// the error; else the matched IDs, deduped and sorted.
func Resolve(prefixes []string, matches map[string][]string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, p := range prefixes {
		m := matches[p]
		switch {
		case len(m) == 0:
			return nil, &PrefixError{Prefix: p, Kind: PrefixNone}
		case len(m) > 1:
			s := append([]string(nil), m...)
			sort.Strings(s)
			return nil, &PrefixError{Prefix: p, Kind: PrefixAmbiguous, Matches: s}
		}
		if !seen[m[0]] {
			seen[m[0]] = true
			out = append(out, m[0])
		}
	}
	sort.Strings(out)
	return out, nil
}
