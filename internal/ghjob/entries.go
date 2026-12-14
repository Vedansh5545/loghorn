package ghjob

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// EntriesStream is the stream (labels.schema) of the records LogEntries makes.
const EntriesStream = "github-actions"

// EntryOptions says what LogEntries knows of the log's job.
type EntryOptions struct {
	Failed bool   // the job failed, so Go's failure lines in it are errors
	Job    string // gh.job of every line; "" = none
	JobID  string // gh.job_id of every line; "" = none
}

// LogEntries rewrites a job log's plain-text lines as LogEntry JSON lines in
// the github-actions stream, so the web view sees GitHub's markers as
// severities and each line's step group and job as fields. Each line keeps GitHub's timestamp (a line without
// one takes the previous line's); ##[error], ##[warning], ##[notice] and
// ##[debug] lines get ERROR, WARNING, NOTICE and DEBUG severity and
// ##[command] lines INFO, each with the marker dropped; in a failed job, a Go
// failure line (GoFailure: "--- FAIL: …", "FAIL<tab>pkg", "panic: …") is
// ERROR; and every line carries gh.group, the title of the ##[group] it ran
// under (a step's "Run …" line, say), and gh.job and gh.job_id when o names
// them. ##[group] and ##[endgroup] marker lines
// themselves are dropped. A line that is already a JSON object is kept as it
// is, prefix and all, for the parser to read; a blank line is dropped.
//
// Go failure lines count only in a failed job: a job that passed may print
// FAIL without failing anything (a step with continue-on-error, a test of a
// failure reporter), and -gh-trace leaves such lines out too.
func LogEntries(log []byte, o EntryOptions) []byte {
	var out bytes.Buffer
	group, last := "", ""
	EachLine(log, func(raw []byte) {
		line := string(raw)
		ts := ""
		if _, err := time.Parse(time.RFC3339Nano, line); err == nil && strings.HasSuffix(line, "Z") {
			return // a timestamp alone: GitHub's stamp on a blank output line
		}
		if stamp, rest, ok := strings.Cut(line, " "); ok {
			if t, err := time.Parse(time.RFC3339Nano, stamp); err == nil && strings.HasSuffix(stamp, "Z") {
				ts = t.UTC().Format(time.RFC3339Nano)
				line = rest
				last = ts
			}
		}
		if strings.HasPrefix(strings.TrimSpace(line), "{") && json.Valid([]byte(line)) {
			out.Write(raw)
			out.WriteByte('\n')
			return
		}
		severity := "INFO"
		switch {
		case strings.HasPrefix(line, "##[group]"):
			group = CleanText(strings.TrimSpace(line[len("##[group]"):]))
			return
		case strings.HasPrefix(line, "##[endgroup]"):
			group = ""
			return
		case strings.HasPrefix(line, "##[error]"):
			severity, line = "ERROR", line[len("##[error]"):]
		case strings.HasPrefix(line, "##[warning]"):
			severity, line = "WARNING", line[len("##[warning]"):]
		case strings.HasPrefix(line, "##[notice]"):
			severity, line = "NOTICE", line[len("##[notice]"):]
		case strings.HasPrefix(line, "##[debug]"):
			severity, line = "DEBUG", line[len("##[debug]"):]
		case strings.HasPrefix(line, "##[command]"):
			line = line[len("##[command]"):]
		case o.Failed && GoFailure(line): // raw, before CleanText turns its tab into a space
			severity = "ERROR"
		}
		if ts == "" {
			ts = last // a line GitHub didn't stamp belongs with the one before
		}
		msg := strings.TrimRight(CleanText(line), " ")
		if strings.TrimSpace(msg) == "" {
			return
		}
		e := entry{Severity: severity, Message: msg, Group: group, Job: o.Job, JobID: o.JobID}
		e.Timestamp = ts
		e.Labels.Schema = EntriesStream
		b, err := json.Marshal(e)
		if err != nil {
			return
		}
		out.Write(b)
		out.WriteByte('\n')
	})
	return out.Bytes()
}

type entry struct {
	Timestamp string `json:"timestamp,omitempty"`
	Severity  string `json:"severity"`
	Message   string `json:"message"`
	Group     string `json:"gh.group,omitempty"`
	Job       string `json:"gh.job,omitempty"`
	JobID     string `json:"gh.job_id,omitempty"`
	Labels    struct {
		Schema string `json:"schema"`
	} `json:"labels"`
}
