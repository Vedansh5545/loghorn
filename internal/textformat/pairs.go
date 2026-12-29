package textformat

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

type pair struct {
	key   string
	value any
}

// pairList is the pairs of s in order, the first of each key, as scanPairs
// reads them.
func pairList(s []byte) ([]pair, bool) {
	var pairs []pair
	seen := map[string]bool{}
	ok := scanPairs(s, func(key string, v any) {
		if !seen[key] {
			seen[key] = true
			pairs = append(pairs, pair{key, v})
		}
	})
	return pairs, ok
}

// addField adds a printed pair to fields. A printed line can't replace a
// field of the record, pass for its level (as severity would), or name a run or an
// artifact: such a key is stored as "logfmt.<key>". The first of a name wins.
func addField(fields map[string]any, key string, v any) {
	_, taken := fields[key]
	switch key {
	case "timestamp", "severity", "severity_text", "severity_number", "message":
		taken = true
	}
	if taken ||
		strings.HasPrefix(key, "loghorn.") || strings.HasPrefix(key, "otel.") || strings.HasPrefix(key, "gh.") {
		key = "logfmt." + key
	}
	if _, ok := fields[key]; !ok {
		fields[key] = v
	}
}

// scanPairs calls add for each pair when the whole of s is space-separated
// key=value, and reports whether it is; a blank s holds no pairs and is. A
// quoted value is a Go string and stays text. An unquoted one is typed by
// value. No pair is added when the shape is wrong, but a bad escape in a
// quoted value is found only on the way, so drop what was added on false.
func scanPairs(s []byte, add func(key string, value any)) bool {
	// The first pass only looks, so that rejecting a line costs nothing.
	for rest := s; ; {
		key, _, next, ok := nextPair(rest)
		if !ok {
			return false
		}
		if key == nil {
			break
		}
		rest = next
	}
	for {
		key, val, next, _ := nextPair(s)
		if key == nil {
			return true
		}
		s = next
		if len(val) > 0 && val[0] == '"' {
			text, err := strconv.Unquote(string(val))
			if err != nil {
				return false
			}
			add(string(key), text)
			continue
		}
		add(string(key), value(val))
	}
}

// nextPair splits the first pair off s, its value still quoted. A nil key
// with ok means only blanks are left.
func nextPair(s []byte) (key, val, rest []byte, ok bool) {
	for len(s) > 0 && s[0] == ' ' {
		s = s[1:]
	}
	if len(s) == 0 {
		return nil, nil, nil, true
	}
	n := 0
	for n < len(s) && keyByte(s[n], n == 0) {
		n++
	}
	if n == 0 || n == len(s) || s[n] != '=' {
		return nil, nil, nil, false
	}
	key, s = s[:n], s[n+1:]
	end := 0
	if len(s) > 0 && s[0] == '"' {
		if end = quotedEnd(s); end == 0 {
			return nil, nil, nil, false
		}
	} else {
		for end < len(s) && s[end] != ' ' && s[end] != '"' {
			end++
		}
	}
	if end < len(s) && s[end] != ' ' {
		return nil, nil, nil, false
	}
	return key, s[:end], s[end:], true
}

func keyByte(c byte, first bool) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		return true
	case c >= '0' && c <= '9', c == '.', c == '-', c == '/':
		return !first
	}
	return false
}

// quotedEnd is the length of the double-quoted string that starts s, or 0
// when s starts with none or it doesn't close.
func quotedEnd(s []byte) int {
	if len(s) == 0 || s[0] != '"' {
		return 0
	}
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return 0
}

// value types an unquoted value: a plain JSON integer or decimal of at most
// 15 digits is a number, true and false are booleans, anything else is text.
func value(v []byte) any {
	switch {
	case string(v) == "true":
		return true
	case string(v) == "false":
		return false
	case plainNumber(v):
		return json.Number(v)
	}
	return string(v)
}

func plainNumber(v []byte) bool {
	v = bytes.TrimPrefix(v, []byte{'-'})
	whole, frac, dot := bytes.Cut(v, []byte{'.'})
	if len(whole)+len(frac) > 15 || (len(whole) > 1 && whole[0] == '0') {
		return false
	}
	if _, ok := digits(whole); !ok {
		return false
	}
	_, ok := digits(frac)
	return ok || !dot
}
