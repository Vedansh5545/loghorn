package ghjob

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// EntriesStream is the stream (labels.schema) of the records LogEntries makes.
const EntriesStream = "github-actions"

// LogEntries rewrites a job log's plain-text lines as LogEntry JSON lines, so
// the web view stores them: loghorn keeps a line only when it is a JSON
// record with a stream. Each line keeps GitHub's timestamp; ##[error] and
// ##[warning] lines get ERROR and WARNING severity (the marker dropped), and
// every line carries gh.group, the title of the ##[group] it ran under (a
// step's "Run …" line, say). ##[group] and ##[endgroup] marker lines
// themselves are dropped. A line that is already a JSON object is kept as it
// is, prefix and all, for the parser to read; a blank line is dropped.
func LogEntries(log []byte) []byte {
	var out bytes.Buffer
	group := ""
	sc := bufio.NewScanner(bytes.NewReader(log))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		raw := bytes.TrimRight(sc.Bytes(), "\r")
		line := string(raw)
		ts := ""
		if _, err := time.Parse(time.RFC3339Nano, line); err == nil && strings.HasSuffix(line, "Z") {
			continue // a timestamp alone: GitHub's stamp on a blank output line
		}
		if stamp, rest, ok := strings.Cut(line, " "); ok {
			if t, err := time.Parse(time.RFC3339Nano, stamp); err == nil && strings.HasSuffix(stamp, "Z") {
				ts = t.UTC().Format(time.RFC3339Nano)
				line = rest
			}
		}
		if strings.HasPrefix(strings.TrimSpace(line), "{") && json.Valid([]byte(line)) {
			out.Write(raw)
			out.WriteByte('\n')
			continue
		}
		severity := "INFO"
		switch {
		case strings.HasPrefix(line, "##[group]"):
			group = stripControl(strings.TrimSpace(line[len("##[group]"):]))
			continue
		case strings.HasPrefix(line, "##[endgroup]"):
			group = ""
			continue
		case strings.HasPrefix(line, "##[error]"):
			severity, line = "ERROR", line[len("##[error]"):]
		case strings.HasPrefix(line, "##[warning]"):
			severity, line = "WARNING", line[len("##[warning]"):]
		}
		msg := strings.TrimRight(stripControl(line), " ")
		if strings.TrimSpace(msg) == "" {
			continue
		}
		e := entry{Severity: severity, Message: msg, Group: group}
		e.Timestamp = ts
		e.Labels.Schema = EntriesStream
		b, err := json.Marshal(e)
		if err != nil {
			continue
		}
		out.Write(b)
		out.WriteByte('\n')
	}
	return out.Bytes()
}

type entry struct {
	Timestamp string `json:"timestamp,omitempty"`
	Severity  string `json:"severity"`
	Message   string `json:"message"`
	Group     string `json:"gh.group,omitempty"`
	Labels    struct {
		Schema string `json:"schema"`
	} `json:"labels"`
}
