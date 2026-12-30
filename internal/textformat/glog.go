package textformat

import (
	"bytes"
	"encoding/json"
	"strconv"

	"github.com/jimbeveridge/loghorn/internal/severity"
)

// glogLevel is the word for the letter that starts a glog or klog line, "" for
// any other byte.
func glogLevel(c byte) string {
	switch c {
	case 'D':
		return "DEBUG"
	case 'I':
		return "INFO"
	case 'W':
		return "WARNING"
	case 'E':
		return "ERROR"
	case 'C':
		return "CRITICAL"
	case 'F':
		return "FATAL"
	}
	return ""
}

// parseGlog reads a glog or klog line:
//
//	Lmmdd hh:mm:ss.uuuuuu threadid file:line] msg
//
// where L is a letter of glogLevel, and the date may also be yyyymmdd. Some
// builds leave the thread out, yet still declare it in the file's "Log line
// format:" line.
func parseGlog(s []byte) (Record, bool) {
	level := glogLevel(s[0])
	r := Record{SeverityText: level, SeverityNumber: severity.Number(level)}
	sp := 1
	for sp < len(s) && sp <= 8 && s[sp] >= '0' && s[sp] <= '9' {
		sp++
	}
	date := s[1:sp]
	if (len(date) != 4 && len(date) != 8) || sp >= len(s) || s[sp] != ' ' {
		return Record{}, false
	}
	c := &r.Clock
	n, _ := digits(date)
	c.Month, c.Day = n/100%100, n%100
	year := 2000 // a leap year: without a year, any year's date will do
	if len(date) == 8 {
		c.Year = n / 10000
		if c.Year == 0 {
			return Record{}, false
		}
		year = c.Year
	}
	if !dateExists(year, c.Month, c.Day) {
		return Record{}, false
	}
	s = s[sp+1:]
	if !c.timeOfDay(s) || len(s) < 9 || s[8] != '.' {
		return Record{}, false
	}
	s = s[9:]
	f := c.fraction(s)
	if f == 0 {
		return Record{}, false
	}
	s = s[f:]
	if len(s) == 0 || s[0] != ' ' {
		return Record{}, false
	}
	thread, rest, ok := column(s)
	if ok {
		_, ok = digits(thread)
	}
	if ok {
		s = rest
	} else {
		thread, s = nil, bytes.TrimLeft(s, " ")
	}
	if len(thread) > 19 {
		return Record{}, false
	}
	end := bytes.IndexByte(s, ']')
	if end < 0 || (end+1 < len(s) && s[end+1] != ' ') {
		return Record{}, false
	}
	src, msg := s[:end], s[end+1:]
	colon := bytes.LastIndexByte(src, ':')
	if colon < 1 || bytes.IndexByte(src, ' ') >= 0 {
		return Record{}, false
	}
	file, line := src[:colon], src[colon+1:]
	if _, ok := digits(line); !ok || len(line) > 9 {
		return Record{}, false
	}
	if len(msg) > 0 {
		msg = msg[1:]
	}
	r.Fields = map[string]any{
		"code.file.path":   string(file),
		"code.line.number": integer(line),
	}
	if thread != nil {
		r.Fields["thread.id"] = integer(thread)
	}
	r.Message = klog(msg, r.Fields)
	return r, true
}

// GlogFatal reports whether line, which has no Actions prefix, is a glog or
// klog fatal line: the program's stacks follow it.
func GlogFatal(line []byte) bool {
	if len(line) == 0 || line[0] != 'F' {
		return false
	}
	_, ok := parseGlog(line)
	return ok
}

// column reads the next space-padded column of s: it must follow a space and
// be followed by one.
func column(s []byte) (col, rest []byte, ok bool) {
	i := 0
	for i < len(s) && s[i] == ' ' {
		i++
	}
	if i == 0 {
		return nil, nil, false
	}
	s = s[i:]
	end := bytes.IndexByte(s, ' ')
	if end < 1 {
		return nil, nil, false
	}
	col, rest = s[:end], s[end:]
	for len(rest) > 0 && rest[0] == ' ' {
		rest = rest[1:]
	}
	return col, rest, true
}

// integer is the number that the digits d spell, without leading zeros,
// which JSON doesn't allow.
func integer(d []byte) json.Number {
	for len(d) > 1 && d[0] == '0' {
		d = d[1:]
	}
	return json.Number(d)
}

// klog reads klog's structured form, "msg" key="value" …, adding the pairs
// to fields, after the line's own (see addField). A msg not of that form is
// returned as it is.
func klog(msg []byte, fields map[string]any) string {
	end := quotedEnd(msg)
	if end == 0 || (end < len(msg) && msg[end] != ' ') {
		return string(msg)
	}
	text, err := strconv.Unquote(string(msg[:end]))
	if err != nil {
		return string(msg)
	}
	rest := msg[end:]
	// "key=<" opens a value on the lines that follow.
	if bytes.HasSuffix(rest, []byte("=<")) {
		return string(msg)
	}
	pairs, ok := pairList(rest)
	if !ok {
		return string(msg)
	}
	for _, p := range pairs {
		addField(fields, p.key, p.value)
	}
	return text
}
