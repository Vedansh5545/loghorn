// Package entry defines the normalized log record every loghorn stage speaks.
package entry

import (
	"strings"
	"time"
)

type Format int

const (
	FormatRawText Format = iota
	FormatLogEntry
)

// Severity mirrors GCP LogEntry severity, ordered low->high so comparisons work.
type Severity int

const (
	SevDefault Severity = iota
	SevDebug
	SevInfo
	SevNotice
	SevWarning
	SevError
	SevCritical
	SevAlert
	SevEmergency
)

var sevNames = map[Severity]string{
	SevDefault: "DEFAULT", SevDebug: "DEBUG", SevInfo: "INFO", SevNotice: "NOTICE",
	SevWarning: "WARNING", SevError: "ERROR", SevCritical: "CRITICAL",
	SevAlert: "ALERT", SevEmergency: "EMERGENCY",
}

// SevereNames are the names of the severities ERROR or worse, low to high:
// a failure to the Test failures built-in and to loghorn.test_cases (a case
// with no result fails at one). Each call returns a new slice.
func SevereNames() []string {
	return []string{"ERROR", "CRITICAL", "ALERT", "EMERGENCY"}
}

func (s Severity) String() string {
	if n, ok := sevNames[s]; ok {
		return n
	}
	return "DEFAULT"
}

// ParseSeverity is case-insensitive; unknown/empty input maps to SevDefault.
// Only the full names count: "WARN" is SevDefault, not SevWarning, so a test
// line that must be important needs "ERROR" (or "WARNING").
func ParseSeverity(s string) Severity {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "DEBUG":
		return SevDebug
	case "INFO":
		return SevInfo
	case "NOTICE":
		return SevNotice
	case "WARNING":
		return SevWarning
	case "ERROR":
		return SevError
	case "CRITICAL":
		return SevCritical
	case "ALERT":
		return SevAlert
	case "EMERGENCY":
		return SevEmergency
	default:
		return SevDefault
	}
}

// Entry is the normalized record produced by an Adapter and consumed by every
// downstream stage. Raw is the original line, byte-for-byte. JSON is the parsed
// object for FormatLogEntry (nil for raw text). Text holds the fields of a raw
// text line in a known format (see textformat), its message included; nil for
// any other line. Important is computed by the engine.
type Entry struct {
	Raw       []byte
	Format    Format
	Timestamp time.Time // the log line's own timestamp (may be zero)
	Received  time.Time // wall-clock time loghorn ingested the line
	Seq       int       // ingestion order, 1-based; identifies an entry across a rebuilt row list even after the ring evicts older ones
	Severity  Severity
	// The level as the source wrote it (a glog letter or a gcloud code as its
	// name), "" for none, and OpenTelemetry's number for it, 0 for none.
	SeverityText   string
	SeverityNumber int
	HTTPStatus     int
	Message        string
	CorrelationID  string // first of trace/requestId/…; captured in v0, correlated view is v1
	JSON           map[string]any
	Text           map[string]any
	Unprefixed     bool // raw text: Raw has no GitHub Actions prefix, so none may be looked for or cut, even if it starts like one
	Malformed      bool
	Important      bool
}
