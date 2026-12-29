// Package entry defines the normalized log record every loghorn stage speaks.
package entry

import "time"

type Format int

const (
	FormatRawText Format = iota
	FormatLogEntry
)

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
