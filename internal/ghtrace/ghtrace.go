// Package ghtrace turns a GitHub Actions run into spans: one root span for the
// run, one span per job under it and one per step under its job, timed as the
// jobs API reports them. Error and warning annotations from a job's log, and
// the Go toolchain's failure lines on a failed step, become events on the step
// they were written in, so a failure can be read without keeping the rest of
// the log.
//
// The spans are lines in loghorn's span format (as in
// .loghorn/loghorn.traces.jsonl), so record.NormalizeSpan stores them like
// spans from -otel. Their IDs are derived from the run and its latest attempt
// (the trace and the root) and from the job and step (not the attempt, so a
// job re-read in a later attempt is the same span), so the same run read
// twice gives the same trace.
package ghtrace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/ghjob"
)

// DefaultMaxEvents is how many errors, and separately how many warnings, a
// span keeps when Options leaves MaxEvents at zero.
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
	// MaxEvents caps the errors kept per span, and separately the warnings,
	// so a step's flood of warnings can't crowd out the error that failed it.
	// The rest are counted in gh.events_dropped. Zero means DefaultMaxEvents.
	MaxEvents int
	// Service, when set, is the spans' service.name in place of the repository
	// (the repository keeps its role in the IDs).
	Service string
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

// annotation is one ##[error] or ##[warning] line of a job log, or a line
// the Go toolchain prints on a failure (ghjob.GoFailure).
type annotation struct {
	at      time.Time
	level   string // "error" or "warning"
	message string
	goFail  bool // a Go failure line, not a GitHub annotation
}

// Log is what the trace keeps of one job's log: its error and warning lines
// (ReadLog), not the log itself, so a run's logs can be let go as soon as
// each is read.
type Log struct {
	notes []annotation
	lines int // lines in the log
	bytes int // its size
}

// ReadLog extracts a job log's ##[error] and ##[warning] lines and Go's
// failure lines, for Spans.
func ReadLog(log []byte) Log {
	notes, n := annotations(log)
	return Log{notes: notes, lines: n, bytes: len(log)}
}

// RunRepo is the repository the run's IDs are keyed by: GitHub's spelling from
// the jobs' page URLs, else o.Repo.
func RunRepo(jobs []ghjob.Job, o Options) string {
	for _, j := range jobs {
		if repo := j.Repo(); repo != "" {
			return repo
		}
	}
	return o.Repo
}

// runIDs are the run's repository, trace and root span IDs; the trace is the
// run's latest attempt.
func runIDs(jobs []ghjob.Job, o Options) (repo, traceID, rootID string) {
	repo = RunRepo(jobs, o)
	attempt := int64(1)
	for _, j := range jobs {
		attempt = max(attempt, j.RunAttempt)
	}
	runKey := fmt.Sprintf("github-actions/%s/run/%d/attempt/%d", repo, jobs[0].RunID, attempt)
	return repo, hexID(runKey, 16), hexID(runKey+"/root", 8)
}

// JobSpanID is a job's span ID. It is keyed by the job's own ID, not by the
// run's attempt, so a job re-read in another attempt is the same span (dedup
// finds it).
func JobSpanID(repo string, jobID int64) string {
	return hexID(jobKey(repo, jobID), 8)
}

func jobKey(repo string, jobID int64) string {
	return "github-actions/" + repo + "/job/" + strconv.FormatInt(jobID, 10)
}

// RootSpanID is the run's root span ID ("" for no jobs), for dedup.
func RootSpanID(jobs []ghjob.Job, o Options) string {
	if len(jobs) == 0 {
		return ""
	}
	_, _, rootID := runIDs(jobs, o)
	return rootID
}

func serviceName(repo string, o Options) string {
	if o.Service != "" {
		return o.Service
	}
	return repo
}

// RootSpan is the run's root span line. ok is false while any job has no
// conclusion yet (the run is unfinished), or when no job has a span.
func RootSpan(jobs []ghjob.Job, o Options) (line []byte, ok bool) {
	root, unfinished, anyJob := rootSpan(jobs, o)
	if unfinished || !anyJob {
		return nil, false
	}
	b, err := json.Marshal(root)
	if err != nil {
		return nil, false
	}
	return b, true
}

// rootSpan builds the root; anyJob says some job has a span, unfinished that a
// job has no conclusion.
func rootSpan(jobs []ghjob.Job, o Options) (root span, unfinished, anyJob bool) {
	if len(jobs) == 0 {
		return span{}, false, false
	}
	repo, traceID, rootID := runIDs(jobs, o)
	first := jobs[0]
	attempt := int64(1)
	for _, j := range jobs {
		attempt = max(attempt, j.RunAttempt)
	}
	var runStart, runEnd time.Time
	runFailed, runCancelled := false, false
	for _, j := range jobs {
		switch {
		case j.Failed():
			runFailed = true
		case j.Conclusion == "cancelled":
			runCancelled = true
		case j.Conclusion == "":
			unfinished = true // queued or still running
		}
		start, okStart := parseTime(j.StartedAt)
		if !okStart || j.Conclusion == "skipped" {
			continue
		}
		anyJob = true
		end, okEnd := parseTime(j.CompletedAt)
		if runStart.IsZero() || start.Before(runStart) {
			runStart = start
		}
		if okEnd && end.After(runEnd) {
			runEnd = end
		}
	}
	rootName := first.Workflow
	if rootName == "" {
		rootName = "run " + strconv.FormatInt(first.RunID, 10)
	}
	// The run failed if any job failed; else it was cancelled if any job was;
	// else, with a job unfinished, it has no conclusion and no end yet.
	conclusion := "success"
	switch {
	case runFailed:
		conclusion = "failure"
	case runCancelled:
		conclusion = "cancelled"
	case unfinished:
		conclusion = ""
	}
	if unfinished {
		runEnd = time.Time{}
	}
	rootAttrs := map[string]any{
		"cicd.pipeline.name":            first.Workflow,
		"cicd.pipeline.run.id":          first.RunID,
		"cicd.pipeline.task.run.result": result(conclusion),
		"vcs.ref.head.name":             first.Branch,
		"gh.run_attempt":                attempt,
	}
	dropEmpty(rootAttrs)
	root = newSpan(traceID, rootID, "", rootName, runStart, runEnd, !runEnd.IsZero(), conclusion, rootAttrs, serviceName(repo, o))
	return root, unfinished, anyJob
}

// jobBuilt is one job's spans: its steps, then the job's own.
type jobBuilt struct {
	steps    []span
	job      span
	failures []Failure
}

// buildJob builds job j's spans under the run's root; ok is false for a job
// that never started or was skipped. log is nil for no events.
func buildJob(jobs []ghjob.Job, j ghjob.Job, log *Log, o Options) (b jobBuilt, ok bool) {
	if len(jobs) == 0 {
		return b, false
	}
	maxEvents := o.MaxEvents
	if maxEvents <= 0 {
		maxEvents = DefaultMaxEvents
	}
	repo, traceID, rootID := runIDs(jobs, o)
	svc := serviceName(repo, o)
	start, okStart := parseTime(j.StartedAt)
	if !okStart || j.Conclusion == "skipped" {
		return b, false
	}
	end, okEnd := parseTime(j.CompletedAt)
	jobAttempt := j.RunAttempt
	if jobAttempt == 0 {
		jobAttempt = 1
	}
	jk := jobKey(repo, j.ID)
	jobID := hexID(jk, 8)
	jobIDText := strconv.FormatInt(j.ID, 10)
	jobAttrs := map[string]any{
		"cicd.pipeline.name":              j.Workflow,
		"cicd.pipeline.run.id":            j.RunID,
		"cicd.pipeline.task.name":         j.Name,
		"cicd.pipeline.task.run.id":       j.ID,
		"cicd.pipeline.task.run.url.full": j.HTMLURL,
		"cicd.pipeline.task.run.result":   result(j.Conclusion),
		"vcs.ref.head.name":               j.Branch,
		"gh.job":                          j.Name,
		"gh.job_id":                       jobIDText,
		"gh.run_attempt":                  jobAttempt,
	}
	dropEmpty(jobAttrs)
	js := newSpan(traceID, jobID, rootID, j.Name, start, end, okEnd, j.Conclusion, jobAttrs, svc)

	var notes []annotation
	if log != nil {
		notes = log.notes
	}

	stepSpans := make([]span, 0, len(j.Steps))
	windows := make([][2]time.Time, 0, len(j.Steps))
	for _, s := range j.Steps {
		sStart, ok := parseTime(s.StartedAt)
		if !ok || s.Conclusion == "skipped" {
			continue
		}
		sEnd, okSEnd := parseTime(s.CompletedAt)
		stepKey := jk + "/step/" + strconv.FormatInt(s.Number, 10)
		// A step span repeats only what filtering needs: its job's name
		// (to narrow the Spans views to one job), its job's ID (the test
		// mark, so a step is test data as its job is) and its number. The
		// job's log link is on its parent, and the step's own link is
		// that link plus #step:<number>:1, so it isn't repeated here:
		// a run has an order of magnitude more steps than jobs. Its result
		// is kept only when the status doesn't already say it (a passed
		// step is status ok).
		attrs := map[string]any{
			"gh.job":         j.Name,
			"gh.job_id":      jobIDText,
			"gh.step.number": s.Number,
		}
		if s.Conclusion != "success" {
			attrs["cicd.pipeline.task.run.result"] = result(s.Conclusion)
		}
		dropEmpty(attrs)
		stepSpans = append(stepSpans, newSpan(traceID, hexID(stepKey, 8), jobID, s.Name, sStart, sEnd, okSEnd, s.Conclusion, attrs, svc))
		// GitHub times steps to the second, so a step's window runs to the
		// end of its last second.
		w := [2]time.Time{sStart.Truncate(time.Second), sEnd.Truncate(time.Second).Add(time.Second)}
		if !okSEnd {
			w[1] = time.Time{}
		}
		windows = append(windows, w)
	}

	// Each annotation goes to the step whose window holds it, else the job.
	// Windows overlap by a second (a step starts in the second the one
	// before it ends), so a line in that second goes to the later step,
	// which the line more likely came from; an error line prefers a failed
	// step among those that hold it.
	//
	// A Go failure line is kept only where it explains a failure: on a
	// failed step, or anywhere in a failed job none of whose steps failed
	// (a timeout cancels the running step). A step that passed, say with
	// continue-on-error or by testing that a failure is reported, may
	// print FAIL without failing anything.
	anyFailedStep := false
	for _, s := range stepSpans {
		anyFailedStep = anyFailedStep || s.Status == "error"
	}
	for _, a := range notes {
		target, onFailed := &js, false
		for i, w := range windows {
			if a.at.Before(w[0]) || (!w[1].IsZero() && !a.at.Before(w[1])) {
				continue
			}
			isFailed := a.level == "error" && stepSpans[i].Status == "error"
			if onFailed && !isFailed {
				continue // an error line stays on the failed step it found
			}
			target, onFailed = &stepSpans[i], isFailed
		}
		if a.goFail && !onFailed && (anyFailedStep || !j.Failed()) {
			continue
		}
		addEvent(target, a, maxEvents)
	}

	if j.Failed() {
		stepFailed := false
		for i, s := range stepSpans {
			if s.Status == "error" {
				stepFailed = true
				b.failures = append(b.failures, failure(j.Name, s.Name, &stepSpans[i]))
			}
		}
		if !stepFailed {
			// The job failed outside any failed step (a timeout cancels
			// the step that was running, say); its error lines sit on
			// whichever steps held them, so gather them from the steps
			// that didn't pass. A step that passed (continue-on-error, say)
			// may have printed ##[error] without failing the job.
			f := failure(j.Name, "", &js)
			for i := range stepSpans {
				if stepSpans[i].Status != "ok" {
					f.Messages = append(f.Messages, failure("", "", &stepSpans[i]).Messages...)
				}
			}
			b.failures = append(b.failures, f)
		}
	}
	b.steps, b.job = stepSpans, js
	return b, true
}

// JobSpans is job j's span lines under the run's root (jobs is the run's
// list, as ghjob.Jobs gives it): its steps first, then the job's own span. log
// is nil for no events. A job that never started, or was skipped, gives nil.
func JobSpans(jobs []ghjob.Job, j ghjob.Job, log *Log, o Options) [][]byte {
	b, ok := buildJob(jobs, j, log, o)
	if !ok {
		return nil
	}
	var out [][]byte
	for _, s := range append(b.steps, b.job) {
		if line, err := json.Marshal(s); err == nil {
			out = append(out, line)
		}
	}
	return out
}

// Spans builds the run's span lines from its jobs, as ghjob.Jobs lists them:
// the latest attempt of each job, so after "re-run failed jobs" the list mixes
// attempts. The trace is the run's latest attempt; each job span carries its
// own attempt. logs maps a job ID to its log as ReadLog read it; a job with no
// log gets no events, so a caller can fetch only the failed jobs'. A job or
// step that never started, or was skipped, has no span. The order is the root,
// then each job's span followed by its steps.
func Spans(jobs []ghjob.Job, logs map[int64]Log, o Options) ([][]byte, Stats, []Failure) {
	var st Stats
	if len(jobs) == 0 {
		return nil, st, nil
	}
	var out []span
	var failures []Failure
	for _, j := range jobs {
		var lp *Log
		if log, ok := logs[j.ID]; ok {
			lp = &log
		}
		b, ok := buildJob(jobs, j, lp, o)
		if !ok {
			continue
		}
		if lp != nil {
			st.LogJobs++
			st.LogBytes += lp.bytes
			st.LogLines += lp.lines
		}
		st.Jobs++
		st.Steps += len(b.steps)
		failures = append(failures, b.failures...)
		out = append(out, b.job)
		out = append(out, b.steps...)
	}
	if len(out) == 0 {
		return nil, st, nil
	}
	root, _, _ := rootSpan(jobs, o)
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
	same := 0
	for _, e := range s.Events {
		if e.Name == a.level {
			same++
		}
	}
	if same >= max {
		n, _ := s.Attributes["gh.events_dropped"].(int)
		s.Attributes["gh.events_dropped"] = n + 1
		return
	}
	attrs := map[string]any{"message": a.message}
	if a.goFail {
		attrs["gh.source"] = "go"
	}
	s.Events = append(s.Events, event{
		Time:       a.at.UTC().Format(time.RFC3339Nano),
		Name:       a.level,
		Attributes: attrs,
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
	ghjob.EachLine(log, func(raw []byte) {
		n++
		stamp, rest, ok := strings.Cut(string(raw), " ")
		if !ok {
			return
		}
		at, ok := parseTime(stamp)
		if !ok {
			return
		}
		var level string
		switch {
		case strings.HasPrefix(rest, "##[error]"):
			level = "error"
		case strings.HasPrefix(rest, "##[warning]"):
			level = "warning"
		case ghjob.GoFailure(rest): // raw: before clean trims an indent or a tab
			out = append(out, annotation{at: at, level: "error", message: clean(rest), goFail: true})
			return
		default:
			return
		}
		msg := clean(rest[len("##["+level+"]"):])
		out = append(out, annotation{at: at, level: level, message: msg})
	})
	return out, n
}

// clean makes a log message safe and readable (ghjob.CleanText: a log is
// written by the workflow, which on a public repository anyone opening a pull
// request controls) and caps the length.
func clean(s string) string {
	s = strings.TrimSpace(ghjob.CleanText(s))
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
