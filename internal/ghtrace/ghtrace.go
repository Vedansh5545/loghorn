// Package ghtrace turns a GitHub Actions run into spans: one root span for the
// run, one span per job under it and one per step under its job, timed as the
// jobs API reports them. Error and warning annotations from a job's log become
// events on the step they were written in, so a failure can be read without
// keeping the rest of the log.
//
// The spans are lines in loghorn's span format (as in
// .loghorn/loghorn.traces.jsonl), so record.NormalizeSpan stores them like
// spans from -otel. Their IDs are derived from the run, attempt, job and step,
// so the same run read twice gives the same trace.
package ghtrace

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jimbeveridge/loghorn/internal/ghjob"
)

// DefaultMaxEvents is how many annotations a span keeps when Options leaves
// MaxEvents at zero.
const DefaultMaxEvents = 20

// maxMessage caps an event's message, in runes.
const maxMessage = 512

// Options configures Spans.
type Options struct {
	// Repo is "owner/name", used as the spans' service and in their trace ID
	// when the jobs' page URLs don't name it. GitHub's spelling from those URLs
	// wins, so a run named by a URL typed in another letter case is still the
	// same trace.
	Repo string
	// MaxEvents caps the annotations kept per span; the rest are counted in
	// gh.events_dropped. Zero means DefaultMaxEvents.
	MaxEvents int
}

// Stats says how much a run's spans hold against the logs they were read from.
type Stats struct {
	Jobs, Steps int // timed jobs and steps that became spans
	Spans       int // span lines, the run's root included
	SpanBytes   int // their total size, newlines included
	Events      int // annotations kept as span events
	LogJobs     int // jobs whose log was read
	LogLines    int // lines in those logs
	LogBytes    int // their size
}

// Failure is a failed job or step, for a text summary.
type Failure struct {
	Job      string
	Step     string // "" when the job failed outside any step
	Result   string
	Duration time.Duration
	Messages []string // its error annotations, as kept
}

// span is one stored span line; the keys and their order match the -otel
// receiver's lines (internal/otlp spanLine).
type span struct {
	TraceID       string         `json:"trace_id"`
	SpanID        string         `json:"span_id"`
	ParentSpanID  string         `json:"parent_span_id,omitempty"`
	Name          string         `json:"name"`
	Kind          string         `json:"kind,omitempty"`
	Start         string         `json:"start,omitempty"`
	End           string         `json:"end,omitempty"`
	DurationMS    *float64       `json:"duration_ms,omitempty"`
	Status        string         `json:"status,omitempty"`
	StatusMessage string         `json:"status_message,omitempty"`
	Attributes    map[string]any `json:"attributes,omitempty"`
	Events        []event        `json:"events,omitempty"`
	ServiceName   string         `json:"service.name,omitempty"`
}

type event struct {
	Time       string         `json:"time,omitempty"`
	Name       string         `json:"name"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

// annotation is one ##[error] or ##[warning] line of a job log.
type annotation struct {
	at      time.Time
	level   string // "error" or "warning"
	message string
}

// Spans builds the run's span lines from its jobs, all of one run attempt (as
// ghjob.Jobs lists them). logs maps a job ID to that job's whole log; a job
// with no log gets no events, so a caller can fetch only the failed jobs'.
// A job or step that never started has no span.
func Spans(jobs []ghjob.Job, logs map[int64][]byte, o Options) ([][]byte, Stats, []Failure) {
	var st Stats
	if len(jobs) == 0 {
		return nil, st, nil
	}
	maxEvents := o.MaxEvents
	if maxEvents <= 0 {
		maxEvents = DefaultMaxEvents
	}
	repo := ""
	for _, j := range jobs {
		if repo = j.Repo(); repo != "" {
			break
		}
	}
	if repo == "" {
		repo = o.Repo
	}
	first := jobs[0]
	attempt := first.RunAttempt
	if attempt == 0 {
		attempt = 1
	}
	runKey := fmt.Sprintf("github-actions/%s/run/%d/attempt/%d", repo, first.RunID, attempt)
	traceID := hexID(runKey, 16)
	rootID := hexID(runKey+"/root", 8)

	var out []span
	var failures []Failure
	var runStart, runEnd time.Time
	runFailed := false
	for _, j := range jobs {
		start, okStart := parseTime(j.StartedAt)
		if !okStart {
			continue
		}
		end, okEnd := parseTime(j.CompletedAt)
		if runStart.IsZero() || start.Before(runStart) {
			runStart = start
		}
		if okEnd && end.After(runEnd) {
			runEnd = end
		}
		if j.Failed() {
			runFailed = true
		}
		jobKey := runKey + "/job/" + strconv.FormatInt(j.ID, 10)
		jobID := hexID(jobKey, 8)
		jobAttrs := map[string]any{
			"cicd.pipeline.name":              j.Workflow,
			"cicd.pipeline.run.id":            j.RunID,
			"cicd.pipeline.task.name":         j.Name,
			"cicd.pipeline.task.run.id":       j.ID,
			"cicd.pipeline.task.run.url.full": j.HTMLURL,
			"cicd.pipeline.task.run.result":   result(j.Conclusion),
			"vcs.ref.head.name":               j.Branch,
			"gh.job":                          j.Name,
			"gh.job_id":                       strconv.FormatInt(j.ID, 10),
			"gh.run_attempt":                  attempt,
		}
		dropEmpty(jobAttrs)
		js := newSpan(traceID, jobID, rootID, j.Name, start, end, okEnd, j.Conclusion, jobAttrs, repo)
		st.Jobs++

		var notes []annotation
		if log, ok := logs[j.ID]; ok {
			st.LogJobs++
			st.LogBytes += len(log)
			var n int
			notes, n = annotations(log)
			st.LogLines += n
		}

		stepSpans := make([]span, 0, len(j.Steps))
		windows := make([][2]time.Time, 0, len(j.Steps))
		for _, s := range j.Steps {
			sStart, ok := parseTime(s.StartedAt)
			if !ok {
				continue
			}
			sEnd, okSEnd := parseTime(s.CompletedAt)
			stepKey := jobKey + "/step/" + strconv.FormatInt(s.Number, 10)
			attrs := map[string]any{
				"cicd.pipeline.task.run.result": result(s.Conclusion),
				"gh.job":                        j.Name,
				"gh.job_id":                     strconv.FormatInt(j.ID, 10),
				"gh.step.number":                s.Number,
			}
			if j.HTMLURL != "" {
				attrs["url.full"] = fmt.Sprintf("%s#step:%d:1", j.HTMLURL, s.Number)
			}
			dropEmpty(attrs)
			stepSpans = append(stepSpans, newSpan(traceID, hexID(stepKey, 8), jobID, s.Name, sStart, sEnd, okSEnd, s.Conclusion, attrs, repo))
			// GitHub times steps to the second, so a step's window runs to the
			// end of its last second.
			w := [2]time.Time{sStart.Truncate(time.Second), sEnd.Truncate(time.Second).Add(time.Second)}
			if !okSEnd {
				w[1] = time.Time{}
			}
			windows = append(windows, w)
			st.Steps++
		}

		// Each annotation goes to the step whose window holds it, else the job.
		for _, a := range notes {
			target := &js
			for i, w := range windows {
				if !a.at.Before(w[0]) && (w[1].IsZero() || a.at.Before(w[1])) {
					target = &stepSpans[i]
					break
				}
			}
			addEvent(target, a, maxEvents)
		}

		if j.Failed() {
			stepFailed := false
			for i, s := range stepSpans {
				if s.Status == "error" {
					stepFailed = true
					failures = append(failures, failure(j.Name, s.Name, &stepSpans[i]))
				}
			}
			if !stepFailed {
				failures = append(failures, failure(j.Name, "", &js))
			}
		}
		out = append(out, js)
		out = append(out, stepSpans...)
	}
	if len(out) == 0 {
		return nil, st, nil
	}

	rootName := first.Workflow
	if rootName == "" {
		rootName = "run " + strconv.FormatInt(first.RunID, 10)
	}
	conclusion := "success"
	if runFailed {
		conclusion = "failure"
	}
	rootAttrs := map[string]any{
		"cicd.pipeline.name":            first.Workflow,
		"cicd.pipeline.run.id":          first.RunID,
		"cicd.pipeline.task.run.result": result(conclusion),
		"vcs.ref.head.name":             first.Branch,
		"gh.run_attempt":                attempt,
	}
	dropEmpty(rootAttrs)
	root := newSpan(traceID, rootID, "", rootName, runStart, runEnd, !runEnd.IsZero(), conclusion, rootAttrs, repo)
	out = append([]span{root}, out...)

	lines := make([][]byte, 0, len(out))
	for _, s := range out {
		b, err := json.Marshal(s)
		if err != nil {
			continue // every value is a string, number or map of them
		}
		lines = append(lines, b)
		st.SpanBytes += len(b) + 1
		st.Events += len(s.Events)
	}
	st.Spans = len(lines)
	return lines, st, failures
}

func newSpan(traceID, spanID, parent, name string, start, end time.Time, hasEnd bool, conclusion string, attrs map[string]any, repo string) span {
	s := span{
		TraceID:      traceID,
		SpanID:       spanID,
		ParentSpanID: parent,
		Name:         name,
		Kind:         "internal",
		Start:        start.UTC().Format(time.RFC3339Nano),
		Attributes:   attrs,
		ServiceName:  repo,
	}
	if hasEnd && !end.Before(start) {
		s.End = end.UTC().Format(time.RFC3339Nano)
		d := float64(end.Sub(start)) / float64(time.Millisecond)
		s.DurationMS = &d
	}
	switch conclusion {
	case "success":
		s.Status = "ok"
	case "failure", "timed_out", "startup_failure":
		s.Status = "error"
		s.StatusMessage = conclusion
	}
	return s
}

func addEvent(s *span, a annotation, max int) {
	if len(s.Events) >= max {
		n, _ := s.Attributes["gh.events_dropped"].(int)
		s.Attributes["gh.events_dropped"] = n + 1
		return
	}
	s.Events = append(s.Events, event{
		Time:       a.at.UTC().Format(time.RFC3339Nano),
		Name:       a.level,
		Attributes: map[string]any{"message": a.message},
	})
}

func failure(job, step string, s *span) Failure {
	f := Failure{Job: job, Step: step, Result: s.StatusMessage}
	if s.DurationMS != nil {
		f.Duration = time.Duration(*s.DurationMS * float64(time.Millisecond))
	}
	for _, e := range s.Events {
		if e.Name == "error" {
			if m, ok := e.Attributes["message"].(string); ok {
				f.Messages = append(f.Messages, m)
			}
		}
	}
	return f
}

// annotations returns the ##[error] and ##[warning] lines of a job log, which
// GitHub prefixes with an RFC 3339 timestamp, and the number of lines read.
func annotations(log []byte) ([]annotation, int) {
	var out []annotation
	n := 0
	sc := bufio.NewScanner(bytes.NewReader(log))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		n++
		line := strings.TrimRight(sc.Text(), "\r")
		stamp, rest, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		at, ok := parseTime(stamp)
		if !ok {
			continue
		}
		var level string
		switch {
		case strings.HasPrefix(rest, "##[error]"):
			level = "error"
		case strings.HasPrefix(rest, "##[warning]"):
			level = "warning"
		default:
			continue
		}
		msg := clean(rest[len("##["+level+"]"):])
		out = append(out, annotation{at: at, level: level, message: msg})
	}
	return out, n
}

// clean drops control characters (a log is written by the workflow, which on
// a public repository anyone opening a pull request controls) and caps the
// length.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxMessage {
		s = string(r[:maxMessage]) + "…"
	}
	return s
}

func parseTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.IsZero() {
		return time.Time{}, false
	}
	return t, true
}

// result maps a GitHub conclusion to OpenTelemetry's CI/CD result values;
// one it doesn't know is kept as GitHub wrote it.
func result(conclusion string) string {
	switch conclusion {
	case "success":
		return "success"
	case "failure":
		return "failure"
	case "cancelled":
		return "cancellation"
	case "skipped":
		return "skip"
	case "timed_out":
		return "timeout"
	case "startup_failure":
		return "error"
	}
	return conclusion
}

func dropEmpty(m map[string]any) {
	for k, v := range m {
		switch x := v.(type) {
		case string:
			if x == "" {
				delete(m, k)
			}
		case int64:
			if x == 0 {
				delete(m, k)
			}
		}
	}
}

// hexID derives a stable non-zero ID of n bytes from key.
func hexID(key string, n int) string {
	sum := sha256.Sum256([]byte(key))
	id := sum[:n]
	if strings.Trim(hex.EncodeToString(id), "0") == "" {
		id[n-1] = 1
	}
	return hex.EncodeToString(id)
}
