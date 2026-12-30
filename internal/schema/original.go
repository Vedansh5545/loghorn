package schema

import "github.com/jimbeveridge/loghorn/internal/record"

// OriginalPath is the field of a log's line as it was emitted, under
// OpenTelemetry's name; OriginalLabel is what the page calls it.
const (
	OriginalPath  = "log.record.original"
	OriginalLabel = "raw"
)

// OriginalSQL is the value of OriginalPath as a SQL expression over a log's
// stored line as text and its attributes JSON, in the columns named: the
// log's own non-empty field of that name; else NULL when the line is a JSON
// object; else the line. The page's column and filters and the exported SQL
// all read it, so the rule is written only here. The expression depends on
// its row alone, and parses a line only if it starts with "{".
func OriginalSQL(text, attributes string) string {
	return "coalesce(nullif(json_extract_string(" + attributes + ", '/" + OriginalPath + "'), ''), " +
		"CASE WHEN NOT starts_with(" + text + ", '{') OR NOT json_valid(" + text + ") THEN " + text + " END)"
}

// IsOriginal reports whether path of source ("" is log) is that field. A
// span's attribute of the name is an ordinary field.
func IsOriginal(source, path string) bool {
	src, _ := record.ParseSource(source)
	return path == OriginalPath && src != record.SourceOtel
}
