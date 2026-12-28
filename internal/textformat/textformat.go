// Package textformat reads one line of a common text log format with
// hand-written scanners, chosen by the line's first bytes. A line that fits
// no format is left to the caller as plain text.
package textformat

import (
	"bytes"
	"time"

	"github.com/jimbeveridge/loghorn/internal/entry"
)

// Reference is the time a partial Clock is resolved against.
type Reference struct {
	Time  time.Time // zero: none
	Exact bool      // Time is the record's own time: a partial Clock takes it as it is
}

// Record is what a line in a known format says.
type Record struct {
	Severity entry.Severity
	Message  string
	Fields   map[string]any // all but timestamp, severity and message
	Clock    Clock
}

// Parse reads line, which has no Actions prefix. Of a record of several
// lines only the first is matched; the others are appended to the message.
func Parse(line []byte) (Record, bool) {
	first, rest, joined := bytes.Cut(line, []byte{'\n'})
	first = bytes.TrimSuffix(first, []byte{'\r'})
	if len(first) == 0 {
		return Record{}, false
	}
	var r Record
	var ok bool
	switch first[0] {
	case 'I', 'W', 'E', 'F':
		r, ok = parseGlog(first)
	}
	if !ok {
		return Record{}, false
	}
	if joined {
		r.Message += "\n" + string(rest)
	}
	return r, true
}

// digits reads s, which must be all ASCII digits and not empty.
func digits(s []byte) (int, bool) {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, len(s) > 0
}
