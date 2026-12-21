package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/ghtrace"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/recorder"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/wrap"
)

// ghRunOpts are import's flags that read a whole GitHub Actions run.
type ghRunOpts struct {
	allJobs bool      // every job's log, each record tagged with its job
	trace   bool      // the run as a trace of jobs and steps
	budget  *ghBudget // job-log bytes downloaded, for -gh-max-mb; made once per import
}

// defaultGHMaxMB is -gh-max-mb's default: enough for a large run, and a stop
// before a matrix of hundreds of jobs downloads gigabytes.
const defaultGHMaxMB = 1024

// maxGHMaxMB is the largest -gh-max-mb whose bytes fit in an int.
const maxGHMaxMB = math.MaxInt >> 20

// ghBudget counts the job logs an import downloads, for -gh-max-mb:
// the trace's and -gh-all-jobs' alike, a log fetched again included. It is
// checked before each download, so the last one can take it past max.
type ghBudget struct {
	max  int // 0 = no limit
	used int // bytes downloaded
}

// full reports whether no more logs may be downloaded. A nil budget never is.
func (b *ghBudget) full() bool { return b != nil && b.max > 0 && b.used >= b.max }

func (b *ghBudget) add(n int) {
	if b != nil {
		b.used += n
	}
}

// tempGHRun loads a run read with -gh-all-jobs or -gh-trace into the
// temporary store: with trace the run's spans, with allJobs (or a trace and
// allJobs) every job's log after them, one job at a time.
func tempGHRun(o importOpts, sockPath string, cfg config.Config, cwd string, env cliEnv) (tempLoad, int) {
	run, jobs := runJobs(o.src.value, env.stderr)
	if o.gh.allJobs {
		describeAllJobs(env.stderr, run.Run, jobs)
	}
	repo := repoOf(run, jobs)
	app := importApp(o.app, o.src, repo)
	// Listen before downloading the logs, so a port in use fails first.
	ws := startView(o.webPort, cwd, repo+" run "+run.Run, store.ModeGHRun, cfg.Input, sockPath, true)
	st := ws.store()
	st.SetFallbackApp(app)
	budget := o.gh.budget
	var logs []ghLog
	load := tempLoad{ws: ws, from: "run " + run.Run, github: true}
	if o.gh.trace {
		var spans [][]byte
		logs, spans = fetchGHTrace(run, jobs, o.gh.allJobs, budget, app, env.stderr)
		for _, l := range spans {
			if r, ok := record.NormalizeSpan(l); ok {
				st.AddWait(r, time.Time{})
				load.spans++
			}
		}
	} else {
		logs = jobLogs(run, jobs, nil, nil, budget, env.stderr)
	}

	// One job at a time: each log is fetched at its turn and let go once
	// read, so a large run never sits in memory whole (only the failed jobs'
	// logs the trace read ahead, up to maxHeldLogBytes). Once the downloads
	// reach -gh-max-mb, a log still to download is left unread; one the trace
	// kept costs nothing and is read.
	read, readBytes, unread := 0, 0, 0
	for i := range logs {
		l := &logs[i]
		if !l.fetched && budget.full() {
			unread++
			continue
		}
		data, ok := l.take()
		if !ok {
			continue // fetchJobLog warned
		}
		read++
		readBytes += len(data)
		fmt.Fprintf(env.stderr, "loghorn: job %s %q (%s)\n", l.id, l.name, byteSize(len(data)))
		rec := recorder.New(recorder.Options{Store: st, Input: cfg.Input, App: app, Wait: true})
		if err := wrap.Pipe(bytes.NewReader(ghLogData(data, l)), wrap.Options{Recorder: rec, Frame: configuredFrame(cfg), JoinQuiet: -1, Stdout: io.Discard}); err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return load, 1
		}
	}
	if unread > 0 {
		fmt.Fprintf(env.stderr, "loghorn: warning: %s not read: %s of job logs were downloaded, the -gh-max-mb limit (raise it, or 0 for no limit)\n",
			plural(unread, "job log"), byteSize(budget.used))
	}
	if len(logs) > 0 {
		fmt.Fprintf(env.stderr, "loghorn: read %s (%s)\n", plural(read, "job log"), byteSize(readBytes))
	}
	return load, 0
}

// ghLogData prepares a GitHub job's log for the store: the workflow wrote
// it, so its escape sequences are removed, and its plain lines become
// LogEntry records (ghjob.LogEntries), with GitHub's ##[error] and
// ##[warning] markers (and, in a failed job, Go's failure lines) as
// severities, the step's group as a field, and the job's attrs in every
// line, JSON lines included.
func ghLogData(data []byte, l *ghLog) []byte {
	return ghjob.LogEntries(data, ghjob.EntryOptions{Failed: l.failed, Job: l.name, JobID: l.id, Attrs: l.attrs})
}

// jobAttrs are the attrs every log line of job j carries: its run, its job
// and the repository's identity (vcs.*), so the focus columns are filled as
// they are for run's records. repo is "owner/name" ("" leaves the URL out).
func jobAttrs(host, repo string, j ghjob.Job) map[string]string {
	m := map[string]string{
		"gh.job":    ghjob.CleanText(j.Name),
		"gh.job_id": strconv.FormatInt(j.ID, 10),
	}
	if j.RunID != 0 {
		m["cicd.pipeline.run.id"] = strconv.FormatInt(j.RunID, 10)
	}
	if repo != "" {
		if host == "" {
			host = "github.com"
		}
		m["vcs.repository.url.full"] = "https://" + host + "/" + repo
	}
	if j.Branch != "" {
		m["vcs.ref.head.name"] = ghjob.CleanText(j.Branch)
	}
	if j.HeadSHA != "" {
		m["vcs.ref.head.revision"] = ghjob.CleanText(j.HeadSHA)
	}
	return m
}

// ghLog is one GitHub Actions job's log to read. Logs are fetched at their
// turn (fetch), so a run's logs are held one at a time; a log already
// fetched (the first, or a failed job's read for its trace) is in data.
type ghLog struct {
	name    string            // the job's name, cleaned; the job a single-job import read, too
	id      string            // the job's ID; the job a single-job import read, too
	failed  bool              // the job failed, so Go's failure lines in it are errors
	attrs   map[string]string // jobAttrs, written into every line
	data    []byte
	fetched bool
	fetch   func() ([]byte, bool)
}

// maxHeldLogBytes bounds the failed jobs' logs -gh-trace -gh-all-jobs keeps
// from the trace for reading; past it, a log is fetched again at its turn.
// A variable so a test can shrink it: the tests that do must not call
// t.Parallel, and nor may any other test in package main that reaches it.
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
// maxHeldLogBytes. Once budget is full the other failed jobs' logs are left
// unread, and their spans have no error lines. It returns the logs to read,
// and the span lines, whose service is app. A run none of whose jobs ran
// exits.
func fetchGHTrace(run ghjob.RunRef, jobs []ghjob.Job, allJobs bool, budget *ghBudget, app string, stderr io.Writer) ([]ghLog, [][]byte) {
	logs := map[int64]ghtrace.Log{}
	held, heldBytes := map[int64][]byte{}, 0
	unfetchable := map[int64]bool{} // tried and warned about; not tried again
	unread := 0
	for _, j := range jobs {
		if !j.Failed() {
			continue
		}
		if budget.full() {
			unread++
			continue
		}
		data, ok := fetchJobLog(run, j, budget, stderr)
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
	if unread > 0 {
		fmt.Fprintf(stderr, "loghorn: warning: the trace has no error lines for %s: %s of job logs were downloaded, the -gh-max-mb limit (raise it, or 0 for no limit)\n",
			plural(unread, "failed job"), byteSize(budget.used))
	}
	spans, st, _ := ghtrace.Spans(jobs, logs, ghtrace.Options{Repo: run.Repo, Service: app})
	if len(spans) == 0 {
		fmt.Fprintf(stderr, "loghorn: no job of run %s ran: each was skipped or hasn't started\n", run.Run)
		os.Exit(1)
	}
	fmt.Fprintf(stderr, "loghorn: run %s as a trace: %s (%s) for %s and %s; kept %s from %s (%s, %s)\n",
		run.Run, plural(st.Spans, "span"), byteSize(st.SpanBytes), plural(st.Jobs, "job"), plural(st.Steps, "step"),
		plural(st.Events, "error or warning line"), plural(st.LogJobs, "job log"), plural(st.LogLines, "line"), byteSize(st.LogBytes))
	var read []ghLog
	if allJobs {
		read = jobLogs(run, jobs, held, unfetchable, budget, stderr)
	}
	return read, spans
}

// jobLogs lists the run's jobs to read, each tagged with its job, skipping
// jobs that never ran and those in unfetchable (already tried and warned
// about). A log in have is used as it is; the rest are fetched at their
// turn. The first log is fetched now, so a failed login or a missing
// permission is reported before anything is served (unless budget is already
// full); the run fails only when no log can be fetched. Each download counts
// toward budget.
func jobLogs(run ghjob.RunRef, jobs []ghjob.Job, have map[int64][]byte, unfetchable map[int64]bool, budget *ghBudget, stderr io.Writer) []ghLog {
	var logs []ghLog
	repo := repoOf(run, jobs)
	for _, j := range jobs {
		if j.Conclusion == "skipped" || unfetchable[j.ID] {
			continue // never ran, so it has no log; or its log failed already
		}
		l := ghLog{name: ghjob.CleanText(j.Name), id: strconv.FormatInt(j.ID, 10), failed: j.Failed(), attrs: jobAttrs(run.Host, repo, j)}
		if data, ok := have[j.ID]; ok {
			l.data, l.fetched = data, true
		} else {
			l.fetch = func() ([]byte, bool) { return fetchJobLog(run, j, budget, stderr) }
		}
		logs = append(logs, l)
	}
	for len(logs) > 0 && !logs[0].fetched && !budget.full() {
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
	return run, listJobs(run, stderr)
}

// listJobs lists the run's jobs; every failure exits. A run with more jobs
// than the list holds goes on with those, after a warning.
func listJobs(run ghjob.RunRef, stderr io.Writer) []ghjob.Job {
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
	return jobs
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

// fetchJobLog downloads one job's log, counting it toward budget (nil: none);
// a failure is a warning, and false.
func fetchJobLog(run ghjob.RunRef, j ghjob.Job, budget *ghBudget, stderr io.Writer) ([]byte, bool) {
	data, ok, err := fetchJobLogOrStop(run, j, budget, stderr)
	if err != nil {
		warnSkip(stderr, j, err)
	}
	return data, ok
}

// warnSkip warns that job j is skipped, its log unfetched for err.
func warnSkip(stderr io.Writer, j ghjob.Job, err error) {
	fmt.Fprintf(stderr, "loghorn: skipping job %d %q: %v\n", j.ID, ghjob.CleanText(j.Name), err)
}

// fetchJobLogOrStop is fetchJobLog for an import that stops at GitHub's rate
// limit: that failure is returned (ghjob.ErrRateLimited), not warned about.
func fetchJobLogOrStop(run ghjob.RunRef, j ghjob.Job, budget *ghBudget, stderr io.Writer) ([]byte, bool, error) {
	data, err := ghjob.FetchLog(run.JobRef(j.ID))
	if errors.Is(err, ghjob.ErrRateLimited) {
		return nil, false, err
	}
	if err != nil {
		warnSkip(stderr, j, err)
		return nil, false, nil
	}
	budget.add(len(data))
	return data, true, nil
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
