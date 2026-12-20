package ghjob

import (
	"strings"
	"time"
)

// Marks are the lines of a job's log, as CleanLog writes them, that explain
// its failure: GitHub's ##[error] lines and, in a failed job, Go's failure
// lines (GoFailure). -filter prints them along with what its general rule
// finds, which knows neither (issue #25).
type Marks map[string]bool

// FailureLines finds a log's Marks. Each line is matched as GitHub wrote it,
// after its timestamp: GoFailure needs the tab CleanText turns into a space.
// Go's lines count only when failed is set, as in LogEntries.
func FailureLines(log []byte, failed bool) Marks {
	m := Marks{}
	EachLine(log, func(raw []byte) {
		line := string(raw)
		if stamp, rest, ok := strings.Cut(line, " "); ok {
			if _, err := time.Parse(time.RFC3339Nano, stamp); err == nil && strings.HasSuffix(stamp, "Z") {
				line = rest
			}
		}
		if strings.HasPrefix(line, "##[error]") || failed && GoFailure(line) {
			m[CleanText(string(raw))] = true
		}
	})
	return m
}

// Has reports whether any line of rec, a record framed from CleanLog's
// output (a stack trace joins several lines), is one of the marks.
func (m Marks) Has(rec []byte) bool {
	if len(m) == 0 {
		return false
	}
	found := false
	EachLine(rec, func(line []byte) {
		found = found || m[string(line)]
	})
	return found
}
