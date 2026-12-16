package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/ghtrace"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/recorder"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/wrap"
)

// ghRunOpts are open's flags that read a whole GitHub Actions run.
type ghRunOpts struct {
	allJobs  bool // every job's log, each record tagged with its job
	trace    bool // the run as a trace of jobs and steps
	maxBytes int  // with allJobs, stop once this many bytes of logs are read; 0 = no limit
}

// defaultGHMaxMB is -gh-max-mb's default: enough for a large run, and a stop
// before a matrix of hundreds of jobs downloads gigabytes.
const defaultGHMaxMB = 1024

// openGHRun is open for -gh-all-jobs and -gh-trace: src is a run. With trace
// the run's spans go to the view and, with filter, its failures to stdout;
// with allJobs (or a trace and allJobs) every job's log is read after them,
// one job at a time. Nothing is recorded.
func openGHRun(src openSrc, gh ghRunOpts, filter, view bool, webPort int, cfg config.Config, cwd string, env cliEnv) int {
	run, jobs := runJobs(src.value, env.stderr)
	if gh.allJobs {
		describeAllJobs(env.stderr, run.Run, jobs)
	}
	repo := repoOf(run, jobs)
	var logs []ghLog
	var spans [][]byte
	var failures []ghtrace.Failure
	if gh.trace {
		logs, spans, failures = fetchGHTrace(run, jobs, gh.allJobs, env.stderr)
	} else {
		logs = jobLogs(run, jobs, nil, nil, env.stderr)
	}

	var ws *webServer
	if view {
		ws = startView(webPort, cwd, repo+" run "+run.Run, store.ModeGHRun, cfg.Input)
		defer ws.close()
	}
	// The run's records name no app; they take the repository's, which is
	// also the service of its spans, so logs and trace sit together.
	if repo != "" {
		ws.store().SetFallbackApp(repo)
	}
	if st := ws.store(); st != nil {
		for _, l := range spans {
			if r, ok := record.NormalizeSpan(l); ok {
				st.Add(r, time.Time{})
			}
		}
	}
	if filter {
		printFailures(env.stdout, failures)
	}

	var out io.Writer = io.Discard
	if filter {
		out = env.stdout
	}
	// One job at a time: each log is fetched at its turn and let go once
	// read, so a large run never sits in memory whole (only the failed jobs'
	// logs the trace read ahead, up to maxHeldLogBytes). Past gh.maxBytes the
	// rest are left unread.
	read, readBytes := 0, 0
	for i := range logs {
		l := &logs[i]
		if gh.maxBytes > 0 && readBytes >= gh.maxBytes {
			fmt.Fprintf(env.stderr, "loghorn: warning: stopped after %s (%s), the -gh-max-mb limit; %d not read (raise -gh-max-mb, or 0 for no limit)\n",
				plural(read, "job log"), byteSize(readBytes), len(logs)-i)
			break
		}
		data, ok := l.take()
		if !ok {
			continue // fetchJobLog warned
		}
		read++
		readBytes += len(data)
		colon := "" // with -filter, the job's lines follow
		if filter {
			colon = ":"
		}
		fmt.Fprintf(env.stderr, "loghorn: job %s %q (%s)%s\n", l.id, l.name, byteSize(len(data)), colon)
		rec := recorder.New(recorder.Options{Store: ws.store(), Input: cfg.Input,
			Attrs: map[string]string{"gh.job": l.name, "gh.job_id": l.id}})
		data = ghLogData(data, l, filter, view)
		if err := wrap.Pipe(bytes.NewReader(data), wrap.Options{Recorder: rec, Frame: configuredFrame(cfg), JoinQuiet: -1, Filter: filter, Stdout: out}); err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return 1
		}
	}
	if len(logs) > 0 {
		fmt.Fprintf(env.stderr, "loghorn: read %s (%s)\n", plural(read, "job log"), byteSize(readBytes))
	}
	if ws != nil {
		fmt.Fprintf(env.stderr, "loghorn: web view at %s\n", ws.url)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		<-ctx.Done()
		stop()
	}
	return 0
}

// ghLogData prepares a GitHub job's log for reading. The workflow wrote it,
// so its escape sequences are removed either way. For the view alone its
// plain lines become LogEntry records (ghjob.LogEntries), with GitHub's
// ##[error] and ##[warning] markers as severities and the step's group and
// the job as fields; with -filter they stay plain lines, which -filter
// prints, and the view (with -view) shows them as plain-text records, tagged
// with the job by the recorder.
func ghLogData(data []byte, l *ghLog, filter, view bool) []byte {
	if view && !filter {
		return ghjob.LogEntries(data, ghjob.EntryOptions{Failed: l.failed, Job: l.name, JobID: l.id})
	}
	return ghjob.CleanLog(data)
}

// ghLog is one GitHub Actions job's log to read. Logs are fetched at their
// turn (fetch), so a run's logs are held one at a time; a log already
// fetched (the first, or a failed job's read for its trace) is in data.
type ghLog struct {
	name    string // the job's name, cleaned; "" for a single job
	id      string // the job's ID; "" for a single job
	failed  bool   // the job failed, so Go's failure lines in it are errors
	data    []byte
	fetched bool
	fetch   func() ([]byte, bool)
}

// maxHeldLogBytes bounds the failed jobs' logs -gh-trace -gh-all-jobs keeps
// from the trace for reading; past it, a log is fetched again at its turn.
// A variable so a test can shrink it.
var maxHeldLogBytes = 64 << 20

// take returns the log, fetching it now if it wasn't, and lets go of it.
// false means it couldn't be fetched (fetchJobLog warned).
func (l *ghLog) take() ([]byte, bool) {
	if l.fetched {
		d := l.data
		l.data, l.fetched = nil, false
		return d, true
	}
	if l.fetch == nil {
		return nil, false
	}
	return l.fetch()
}

// fetchGHTrace builds the run's trace: its jobs and steps from the jobs API,
// plus the error lines of its failed jobs' logs, each extracted as soon as it
// is fetched. With allJobs every job's log is to be read too, so a failed
// job's log is also kept for that while the kept logs fit in
// maxHeldLogBytes. It returns the logs to read, the span lines and the
// failures for -filter. A run none of whose jobs ran exits.
func fetchGHTrace(run ghjob.RunRef, jobs []ghjob.Job, allJobs bool, stderr io.Writer) ([]ghLog, [][]byte, []ghtrace.Failure) {
	logs := map[int64]ghtrace.Log{}
	held, heldBytes := map[int64][]byte{}, 0
	unfetchable := map[int64]bool{} // tried and warned about; not tried again
	for _, j := range jobs {
		if !j.Failed() {
			continue
		}
		data, ok := fetchJobLog(run, j, stderr)
		if !ok {
			unfetchable[j.ID] = true
			continue
		}
		logs[j.ID] = ghtrace.ReadLog(data)
		if allJobs && heldBytes+len(data) <= maxHeldLogBytes {
			held[j.ID] = data
			heldBytes += len(data)
		}
	}
	spans, st, failures := ghtrace.Spans(jobs, logs, ghtrace.Options{Repo: run.Repo})
	if len(spans) == 0 {
		fmt.Fprintf(stderr, "loghorn: no job of run %s ran: each was skipped or hasn't started\n", run.Run)
		os.Exit(1)
	}
	fmt.Fprintf(stderr, "loghorn: run %s as a trace: %s (%s) for %s and %s; kept %s from %s (%s, %s)\n",
		run.Run, plural(st.Spans, "span"), byteSize(st.SpanBytes), plural(st.Jobs, "job"), plural(st.Steps, "step"),
		plural(st.Events, "error or warning line"), plural(st.LogJobs, "job log"), plural(st.LogLines, "line"), byteSize(st.LogBytes))
	var read []ghLog
	if allJobs {
		read = jobLogs(run, jobs, held, unfetchable, stderr)
	}
	return read, spans, failures
}

// jobLogs lists the run's jobs to read, each tagged with its job, skipping
// jobs that never ran and those in unfetchable (already tried and warned
// about). A log in have is used as it is; the rest are fetched at their
// turn. The first log is fetched now, so a failed login or a missing
// permission is reported before anything is served; the run fails only when
// no log can be fetched.
func jobLogs(run ghjob.RunRef, jobs []ghjob.Job, have map[int64][]byte, unfetchable map[int64]bool, stderr io.Writer) []ghLog {
	var logs []ghLog
	for _, j := range jobs {
		if j.Conclusion == "skipped" || unfetchable[j.ID] {
			continue // never ran, so it has no log; or its log failed already
		}
		l := ghLog{name: ghjob.CleanText(j.Name), id: strconv.FormatInt(j.ID, 10), failed: j.Failed()}
		if data, ok := have[j.ID]; ok {
			l.data, l.fetched = data, true
		} else {
			l.fetch = func() ([]byte, bool) { return fetchJobLog(run, j, stderr) }
		}
		logs = append(logs, l)
	}
	for len(logs) > 0 && !logs[0].fetched {
		data, ok := logs[0].fetch()
		if ok {
			logs[0].data, logs[0].fetched = data, true
			break
		}
		logs = logs[1:]
	}
	if len(logs) == 0 {
		fmt.Fprintf(stderr, "loghorn: no job log of run %s could be fetched\n", run.Run)
		os.Exit(1)
	}
	return logs
}

// runJobs resolves a run ID or URL and lists its jobs; every failure exits.
// A run with more jobs than the list holds goes on with those, after a
// warning.
func runJobs(value string, stderr io.Writer) (ghjob.RunRef, []ghjob.Job) {
	run, err := ghjob.ParseRun(value)
	if err != nil {
		fmt.Fprintln(stderr, "loghorn:", err)
		os.Exit(2)
	}
	jobs, err := ghjob.Jobs(run)
	if errors.Is(err, ghjob.ErrJobListCut) {
		fmt.Fprintf(stderr, "loghorn: warning: %v; using the first %d\n", err, len(jobs))
		err = nil
	}
	if err != nil {
		fmt.Fprintln(stderr, "loghorn:", err)
		if run.Repo == "" {
			fmt.Fprintln(stderr, bareIDHint)
		}
		os.Exit(1)
	}
	if len(jobs) == 0 {
		fmt.Fprintf(stderr, "loghorn: run %s has no jobs\n", run.Run)
		os.Exit(1)
	}
	return run, jobs
}

// repoOf is the run's "owner/name" as GitHub spells it in the jobs' URLs,
// else as it was given.
func repoOf(run ghjob.RunRef, jobs []ghjob.Job) string {
	for _, j := range jobs {
		if r := j.Repo(); r != "" {
			return r
		}
	}
	return run.Repo
}

// fetchJobLog downloads one job's log; a failure is a warning, and false.
func fetchJobLog(run ghjob.RunRef, j ghjob.Job, stderr io.Writer) ([]byte, bool) {
	data, err := ghjob.FetchLog(run.JobRef(j.ID))
	if err != nil {
		fmt.Fprintf(stderr, "loghorn: skipping job %d %q: %v\n", j.ID, ghjob.CleanText(j.Name), err)
		return nil, false
	}
	return data, true
}

// describeAllJobs lists the run's jobs for -gh-all-jobs, which reads every
// one of them.
func describeAllJobs(w io.Writer, run string, jobs []ghjob.Job) {
	fmt.Fprintf(w, "loghorn: run %s has %s; reading all of them:\n", run, plural(len(jobs), "job"))
	items := jobItems(jobs)
	for i, j := range jobs {
		fmt.Fprintf(w, "    %d  %s\n", j.ID, items[i])
	}
}

// printFailures writes each failed job or step of a -gh-trace run and its
// error lines, for -filter.
func printFailures(w io.Writer, failures []ghtrace.Failure) {
	for _, f := range failures {
		where := f.Job
		if f.Step != "" {
			where += " / " + f.Step
		}
		fmt.Fprintf(w, "FAILED %s (%s, %s)\n", where, f.Duration.Round(time.Second), f.Result)
		for _, m := range f.Messages {
			fmt.Fprintf(w, "    %s\n", m)
		}
	}
}

// plural is n and word, with an s unless n is 1.
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// byteSize formats a byte count for a person.
func byteSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
