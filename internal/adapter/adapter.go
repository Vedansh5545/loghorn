// Package adapter turns raw log lines into normalized entry.Entry values.
package adapter

import (
	"bytes"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/entry"
	"github.com/jimbeveridge/loghorn/internal/severity"
	"github.com/jimbeveridge/loghorn/internal/textformat"
)

// Adapter detects and parses one log format. Detect must be cheap.
type Adapter interface {
	Detect(line []byte) bool
	Parse(line []byte) (entry.Entry, error)
}

// Parser normalizes records under one input configuration — which spelling of
// a LogEntry field name it accepts, and which encoding of a severity.
type Parser struct {
	logEntry  LogEntryAdapter
	yamlEntry YAMLAdapter
	rawText   RawTextAdapter
	loc       *time.Location // of a printed time that names no zone
}

// New returns a Parser for in. A zero-value in behaves as if every setting
// were "auto".
func New(in config.Input) *Parser {
	return &Parser{
		logEntry:  LogEntryAdapter{In: in},
		yamlEntry: YAMLAdapter{In: in},
		loc:       time.Local,
	}
}

// In is a copy of p that reads printed times without a zone in loc rather
// than in local time.
func (p *Parser) In(loc *time.Location) *Parser {
	q := *p
	q.loc = loc
	return &q
}

// defaultParser serves ParseLine, for the callers and tests that configure
// nothing.
var defaultParser = New(config.Default().Input)

// ParseLine normalizes a single record with the default configuration.
func ParseLine(line []byte) entry.Entry { return defaultParser.ParseLine(line) }

// ParseLine is ParseLineAt with no reference.
func (p *Parser) ParseLine(line []byte) entry.Entry {
	return p.ParseLineAt(line, textformat.Reference{})
}

// ParseLineAt normalizes a single record — usually one line, but one whole
// document when ingest.Records has split a gcloud `--format=yaml` stream on
// "---", or one whole object from a `--json` array. It never returns an error:
// a record that looks like JSON or YAML but fails to parse falls back to raw
// text, flagged Malformed.
//
// A line from a GitHub Actions job log carries a timestamp prefix
// (`2026-11-17T17:00:30.3832868Z `) in front of whatever the step printed.
// When what follows the prefix parses as a JSON LogEntry, the entry is that
// LogEntry: Raw starts at the JSON, and the prefix's time stands in for a
// missing log timestamp. Any other prefixed line is raw text and keeps its
// prefix in Raw.
//
// A raw text line in a format textformat knows gets its level, time and
// fields (Text), and a stack trace of several lines its exception.* fields. ref completes a time the line prints only in part; behind an
// Actions prefix, the prefix's time does. An exact ref is the time of a
// stored record, whose line lost its prefix when it was stored, so none is
// looked for.
func (p *Parser) ParseLineAt(line []byte, ref textformat.Reference) entry.Entry {
	if !ref.Exact {
		if rest, ts, ok := StripActionsPrefix(line); ok && p.logEntry.Detect(rest) {
			if e, err := p.logEntry.Parse(rest); err == nil {
				if e.Timestamp.IsZero() {
					e.Timestamp = ts
				}
				return e
			}
		}
	}
	switch {
	case p.logEntry.Detect(line):
		if e, err := p.logEntry.Parse(line); err == nil {
			return e
		}
	case p.yamlEntry.Detect(line):
		if e, err := p.yamlEntry.Parse(line); err == nil {
			return e
		}
	default:
		return p.text(line, ref)
	}
	e := p.text(line, ref)
	e.Malformed = true
	return e
}

// unprefixRest is rec without the Actions prefix of each line after the
// first: a joined record keeps them, also once it is stored.
func unprefixRest(rec []byte) []byte {
	if bytes.IndexByte(rec, '\n') < 0 {
		return rec
	}
	lines := bytes.Split(rec, []byte("\n"))
	for i, l := range lines[1:] {
		if !textformat.SpringBoot(bytes.TrimSuffix(l, []byte("\r"))) { // its own time looks like a prefix
			lines[i+1], _, _ = StripActionsPrefix(l)
		}
	}
	return bytes.Join(lines, []byte("\n"))
}

// text is the entry of a line that is neither JSON nor YAML.
func (p *Parser) text(line []byte, ref textformat.Reference) entry.Entry {
	e, _ := p.rawText.Parse(line)
	// A plain-text record is stored without the blanks around it, and must
	// read the same from there.
	body := unprefixRest(bytes.TrimSpace(line))
	e.Unprefixed = ref.Exact
	// The whole line first: Spring Boot's time, in UTC, looks like a prefix.
	r, ok := textformat.Parse(body)
	if ok {
		e.Unprefixed = true
	} else if !ref.Exact {
		if rest, ts, cut := StripActionsPrefix(body); cut {
			ref = textformat.Reference{Time: ts, Exact: true}
			body = bytes.TrimSpace(rest)
			r, ok = textformat.Parse(body)
		}
	}
	if !ok {
		r, ok = textformat.ParseStack(body)
	}
	if ok {
		e.Severity = textSeverity(r.SeverityNumber)
		e.SeverityText, e.SeverityNumber = r.SeverityText, r.SeverityNumber
		e.Timestamp = r.Clock.Resolve(ref, p.loc)
		e.Text = r.Fields
		e.Text["message"] = r.Message
	}
	if e.Timestamp.IsZero() && ref.Exact {
		e.Timestamp = ref.Time
	}
	return e
}

// textSeverity is the entry.Severity of a text line's severity number.
func textSeverity(n int) entry.Severity {
	switch {
	case n == 0:
		return entry.SevDefault
	case n < 9:
		return entry.SevDebug
	case n == 10:
		return entry.SevNotice
	case n < 13:
		return entry.SevInfo
	case n < severity.Error:
		return entry.SevWarning
	case n == severity.Error:
		return entry.SevError
	case n == 19:
		return entry.SevAlert
	}
	return entry.SevCritical
}
