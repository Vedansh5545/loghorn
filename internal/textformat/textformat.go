// Package textformat reads one line of a common text log format with
// hand-written scanners, chosen by the line's first bytes. A line that fits
// no format is left to the caller as plain text.
//
// What the glog and Java formats accept follows the glog_log.json and
// java_log.json definitions of lnav (https://github.com/tstack/lnav,
// BSD-2-Clause, licenses/lnav.txt).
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
// lines only the first is matched. A stack trace after it goes to the
// exception.* fields, and the other lines to the message.
func Parse(line []byte) (Record, bool) {
	if s, ok := cutStack(line); ok {
		r, ok := parseLines(s.head)
		if !ok {
			return Record{}, false
		}
		if _, has := r.Fields[excStack]; !has {
			s.addTo(&r)
			return r, true
		}
	}
	return parseLines(line)
}

// parseLines is Parse, with every line after the first in the message.
func parseLines(line []byte) (Record, bool) {
	first, rest, joined := bytes.Cut(line, []byte{'\n'})
	first = bytes.TrimSuffix(first, []byte{'\r'})
	if len(first) == 0 {
		return Record{}, false
	}
	var r Record
	var ok bool
	switch c := first[0]; {
	case c == 'I' || c == 'W' || c == 'E' || c == 'F':
		r, ok = parseGlog(first)
	case c >= '0' && c <= '9':
		r, ok = parseJava(first)
	}
	// Every logfmt line starts with a key, which may start as glog's do.
	if !ok && keyByte(first[0], true) {
		r, ok = parseLogfmt(first)
	}
	if !ok {
		return Record{}, false
	}
	if joined {
		r.Message += "\n" + string(rest)
	}
	return r, true
}

// levelSeverity is the severity of a format's level name, in any case.
func levelSeverity(name []byte) (entry.Severity, bool) {
	var buf [8]byte // the longest name
	if len(name) > len(buf) {
		return entry.SevDefault, false
	}
	for i, c := range name {
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		buf[i] = c
	}
	switch string(buf[:len(name)]) {
	case "TRACE", "DEBUG":
		return entry.SevDebug, true
	case "INFO":
		return entry.SevInfo, true
	case "NOTICE":
		return entry.SevNotice, true
	case "WARN", "WARNING":
		return entry.SevWarning, true
	case "ERR", "ERROR":
		return entry.SevError, true
	case "FATAL", "CRITICAL", "PANIC", "DPANIC":
		return entry.SevCritical, true
	}
	return entry.SevDefault, false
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
