package textformat

import (
	"bytes"

	"github.com/jimbeveridge/loghorn/internal/severity"
)

// parseJava reads the console lines Java programs print by default:
//
//	date time LEVEL pid --- [thread] logger : msg    Spring Boot
//	time [thread] LEVEL logger -- msg                Logback
//	time [thread] LEVEL logger - msg                 Logback before 1.4, Log4j 2
func parseJava(s []byte) (Record, bool) {
	if len(s) > 2 && s[2] == ':' {
		return parseLogback(s)
	}
	return parseSpring(s)
}

// SpringBoot reports whether line is a Spring Boot line. In UTC, the time that
// starts it looks like an Actions prefix.
func SpringBoot(line []byte) bool {
	_, ok := parseSpring(line)
	return ok
}

func parseSpring(s []byte) (Record, bool) {
	var r Record
	n, zone := r.Clock.dateTime(s)
	// The layout prints a fraction, after the 19 bytes of date and time.
	if n <= 19 || (s[19] != '.' && s[19] != ',') {
		return Record{}, false
	}
	level, s, ok := column(s[n:])
	if !ok {
		return Record{}, false
	}
	number := severity.Number(string(level))
	if number == 0 {
		return Record{}, false
	}
	sp := bytes.IndexByte(s, ' ')
	if sp < 1 || sp > 19 {
		return Record{}, false
	}
	pid := s[:sp]
	if _, ok := digits(pid); !ok {
		return Record{}, false
	}
	body, ok := bytes.CutPrefix(s[sp:], []byte(" --- ["))
	if !ok {
		return Record{}, false
	}
	// The brackets end at the first "] " that a logger and a colon follow:
	// a thread's name may hold "]", and so may a logger's.
	for from := 0; ; {
		i := bytes.Index(body[from:], []byte("] "))
		if i < 0 {
			return Record{}, false
		}
		i += from
		from = i + 1
		after := bytes.TrimLeft(body[i+2:], " ")
		end := bytes.IndexByte(after, ' ')
		if end < 1 || after[0] == '[' {
			continue
		}
		tail := bytes.TrimLeft(after[end:], " ")
		if len(tail) == 0 || tail[0] != ':' || (len(tail) > 1 && tail[1] != ' ') {
			continue
		}
		thread := springThread(body[:i])
		if len(thread) == 0 {
			return Record{}, false
		}
		if len(tail) > 1 {
			r.Message = string(tail[2:])
		}
		r.SeverityText, r.SeverityNumber = string(level), number
		r.Fields = map[string]any{
			"pid":         integer(pid),
			"thread.name": string(thread),
			"logger":      string(after[:end]),
		}
		r.Clock.Zone = zoneOf(zone)
		return r, true
	}
}

// springThread is the thread's name in b, what is between the first "[" and
// the last "]" before the logger. An application name's bracket may come
// before the thread's, and with tracing on a bracket of IDs, blank outside a
// trace, comes after it.
func springThread(b []byte) []byte {
	i := bytes.LastIndex(b, []byte("] ["))
	if i >= 0 && correlation(b[i+3:]) {
		b = bytes.TrimRight(b[:i], " ")
		i = bytes.LastIndex(b, []byte("] ["))
	}
	if i >= 0 {
		b = b[i+3:]
	}
	return bytes.TrimSpace(b)
}

// correlation reports whether b is what Spring Boot prints of a trace: a
// trace ID, "-" and a span ID, or as many blanks.
func correlation(b []byte) bool {
	if len(b) != 32+1+16 {
		return false
	}
	if len(bytes.TrimLeft(b, " ")) == 0 {
		return true
	}
	for i, c := range b {
		hex := c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
		if (i == 32 && c != '-') || (i != 32 && !hex) {
			return false
		}
	}
	return true
}

func parseLogback(s []byte) (Record, bool) {
	var r Record
	c := &r.Clock
	if !c.timeOfDay(s) || len(s) < 9 || (s[8] != '.' && s[8] != ',') {
		return Record{}, false
	}
	f := c.fraction(s[9:])
	if f == 0 {
		return Record{}, false
	}
	body, ok := bytes.CutPrefix(s[9+f:], []byte(" ["))
	if !ok {
		return Record{}, false
	}
	// The thread's name ends at the first "] " that a level, a logger and a
	// separator follow: a name may hold "]", and a message all of these.
	for from := 0; ; {
		i := bytes.Index(body[from:], []byte("] "))
		if i < 0 {
			return Record{}, false
		}
		i += from
		from = i + 1
		after := body[i+2:]
		end := bytes.IndexByte(after, ' ')
		if end < 1 {
			continue
		}
		level := after[:end]
		number := severity.Number(string(level))
		if number == 0 {
			continue
		}
		tail := bytes.TrimLeft(after[end:], " ")
		end = bytes.IndexByte(tail, ' ')
		if end < 1 {
			continue
		}
		logger := tail[:end]
		msg, ok := separated(bytes.TrimLeft(tail[end:], " "))
		if !ok || i == 0 {
			continue
		}
		r.SeverityText, r.SeverityNumber = string(level), number
		r.Message = string(msg)
		r.Fields = map[string]any{
			"thread.name": string(body[:i]),
			"logger":      string(logger),
		}
		return r, true
	}
}

// separated is the message after the "--" or "-" that starts s.
func separated(s []byte) ([]byte, bool) {
	rest, ok := bytes.CutPrefix(s, []byte("-"))
	if !ok {
		return nil, false
	}
	rest = bytes.TrimPrefix(rest, []byte("-"))
	if len(rest) == 0 {
		return nil, true
	}
	return rest[1:], rest[0] == ' '
}
