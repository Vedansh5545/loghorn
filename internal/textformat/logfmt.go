package textformat

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/entry"
)

// parseLogfmt reads a line that is nothing but key=value pairs, at least two,
// one of them a level, message or time key, as Go's slog writes.
func parseLogfmt(s []byte) (Record, bool) {
	if !logfmtShape(s) {
		return Record{}, false
	}
	pairs, ok := pairList(s)
	if !ok {
		return Record{}, false
	}
	r := Record{Message: string(s), Fields: map[string]any{}}
	taken := map[string]bool{}
	// first is the value, as text, of the first of names that the line has.
	first := func(names ...string) (name, value string, ok bool) {
		for _, name := range names {
			for _, p := range pairs {
				if p.key == name {
					return name, text(p.value), true
				}
			}
		}
		return "", "", false
	}
	if key, v, ok := first("msg", "message"); ok {
		r.Message, taken[key] = v, true
	}
	if key, v, ok := first("level", "lvl", "severity"); ok {
		r.Severity, taken[key] = slogSeverity(v)
	}
	if key, v, ok := first("time", "ts", "timestamp", "t"); ok {
		r.Clock, taken[key] = clockValue(v)
	}
	for _, p := range pairs {
		if !taken[p.key] {
			addField(r.Fields, p.key, p.value)
		}
	}
	return r, true
}

// logfmtShape reports whether s can be logfmt, at no cost when it can't.
func logfmtShape(s []byte) bool {
	n, known := 0, false
	for {
		key, _, rest, ok := nextPair(s)
		if !ok {
			return false
		}
		if key == nil {
			return n >= 2 && known
		}
		switch string(key) {
		case "level", "lvl", "severity", "msg", "message", "time", "ts", "timestamp", "t":
			known = true
		}
		n, s = n+1, rest
	}
}

// text is a pair's value as the line wrote it, without its quotes.
func text(v any) string {
	switch v := v.(type) {
	case bool:
		return strconv.FormatBool(v)
	case json.Number:
		return string(v)
	}
	return v.(string)
}

// slogSeverity is the severity of a level's name, which slog may follow with
// an offset ("INFO+2").
func slogSeverity(v string) (entry.Severity, bool) {
	if i := strings.IndexAny(v, "+-"); i >= 0 {
		if _, ok := digits([]byte(v[i+1:])); !ok {
			return entry.SevDefault, false
		}
		v = v[:i]
	}
	return levelSeverity([]byte(v))
}

// clockValue reads a time key's value, which must be a date and a time.
func clockValue(v string) (Clock, bool) {
	var c Clock
	n, zone := c.dateTime([]byte(v))
	if n == 0 || n != len(v) {
		return Clock{}, false
	}
	c.Zone = zoneOf(zone)
	return c, true
}
