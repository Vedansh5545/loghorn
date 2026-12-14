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
	"github.com/jimbeveridge/loghorn/internal/ingest"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/recorder"
	"github.com/jimbeveridge/loghorn/internal/wrap"
)

// runReplay reads a finished log once — a file on stdin, the stored days, or
// a GitHub Actions job — and never opens the log file. With -filter the
// important records go to stdout; with -web the view is served after reading
// until SIGINT or SIGTERM. kindNone (only with -web) replays the stored days.
func runReplay(m mode, o opts, cfg config.Config, cwd string) int {
	kind := m.kind
	if kind == kindNone {
		kind = kindHistorical
	}

	var sources []io.Reader
	var ghLogs []ghLog // the GitHub flags' job logs, replayed after sources
	var ghSpans [][]byte
	var ghFailures []ghtrace.Failure
	ghRepo := ""
	frame := configuredFrame(cfg)
	switch kind {
	case kindHistorical:
		refuseOtherInput("-historical reads the stored logs")
		files := openHistoricalFiles()
		defer func() {
			for _, f := range files {
				f.Close()
			}
		}()
		for _, f := range files {
			sources = append(sources, f)
		}
		// A stored day can mix producers (JSON lines, then YAML documents), so
		// it is framed record by record rather than by the configured format.
		frame = ingest.Stored
	case kindGHJob, kindGHRun:
		if o.ghTrace {
			ghLogs, ghSpans, ghFailures, ghRepo = fetchGHTrace(o)
		} else {
			ghLogs, ghRepo = fetchGHLogs(o)
		}
	case kindFile:
		sources = []io.Reader{os.Stdin}
	}

	// Listen before reading, so a port in use fails before the work is done.
	var ws *webServer
	if m.web {
		gh := kind == kindGHJob || kind == kindGHRun
		mode, runStart := webStoreMode(kind == kindHistorical, gh, kind == kindFile, time.Now())
		ws = startWeb(o, cfg, cwd, mode, runStart)
		defer ws.close()
	}

	// A GitHub import's records name no service; they take the repository's,
	// the service of its trace, so logs and spans sit together in the view.
	if ghRepo != "" {
		ws.store().SetFallbackService(ghRepo)
	}
	if st := ws.store(); st != nil {
		for _, l := range ghSpans {
			if r, ok := record.NormalizeSpan(l); ok {
				st.Add(r, time.Time{})
			}
		}
	}
	if m.filter {
		printFailures(os.Stdout, ghFailures)
	}

	ro := recorder.Options{Store: ws.store(), Input: cfg.Input}
	rec := recorder.New(ro)
	var out io.Writer = io.Discard
	if m.filter {
		out = os.Stdout
	}
	// Each source is read on its own, in order: the stored days oldest first.
	for _, src := range sources {
		if err := wrap.Pipe(src, wrap.Options{Recorder: rec, Frame: frame, Filter: m.filter, Stdout: out}); err != nil {
			fmt.Fprintln(os.Stderr, "loghorn:", err)
			return 1
		}
	}
	// GitHub job logs, by job name, one at a time: each is fetched at its turn
	// and let go once read, so a large run never sits in memory whole (only
	// the failed jobs' logs that -gh-trace read ahead, up to maxHeldLogBytes).
	for i := range ghLogs {
		l := &ghLogs[i]
		data, ok := l.take()
		if !ok {
			continue // fetchJobLog warned
		}
		if l.fields != nil {
			// Each job of -gh-all-jobs gets its own recorder, so its records
			// carry its name and ID.
			jo := ro
			jo.Fields = l.fields
			rec = recorder.New(jo)
			if m.filter {
				fmt.Fprintf(os.Stderr, "loghorn: job %s %q:\n", l.fields["gh.job_id"], l.name)
			}
		}
		switch {
		case m.web:
			// The web view keeps only JSON records with a stream, so plain
			// CI output becomes LogEntry lines first (cleaned on the way).
			data = ghjob.LogEntries(data, l.failed)
		case m.filter:
			// The workflow wrote these lines; keep its escape sequences off
			// the terminal.
			data = ghjob.CleanLog(data)
		}
		if err := wrap.Pipe(bytes.NewReader(data), wrap.Options{Recorder: rec, Frame: frame, Filter: m.filter, Stdout: out}); err != nil {
			fmt.Fprintln(os.Stderr, "loghorn:", err)
			return 1
		}
	}

	if ws != nil && kind == kindHistorical {
		if dir, err := logDir(); err == nil {
			preloadSpans(ws.st, dir, cfg.Input)
		}
	}

	if ws != nil {
		fmt.Fprintf(os.Stderr, "loghorn: web view at %s\n", ws.url)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		<-ctx.Done()
		stop()
	}
	return 0
}

// ghLog is one GitHub Actions job's log to replay. Logs are fetched at their
// turn (fetch), so -gh-all-jobs holds one job's log at a time; a log already
// fetched (the first, or a failed job's read for its trace) is in data.
type ghLog struct {
	name    string
	fields  map[string]any // added to the job's records; nil for a single job
	failed  bool           // the job failed, so Go's failure lines in it are errors
	data    []byte
	fetched bool
	fetch   func() ([]byte, bool)
}

// maxHeldLogBytes bounds the failed jobs' logs -gh-trace -gh-all-jobs keeps
// from the trace for the replay; past it, a log is fetched again at its turn.
const maxHeldLogBytes = 64 << 20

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

// fetchGHLogs resolves what the GitHub flags name: one job's log, or with
// -gh-all-jobs every job's log of the run, each tagged with its job. It also
// returns the repository, as the records' service.
func fetchGHLogs(o opts) ([]ghLog, string) {
	if !o.ghAllJobs {
		data, repo, failed := fetchGHLog(o)
		return []ghLog{{data: data, fetched: true, failed: failed}}, repo
	}
	run, jobs := runJobs(o)
	describeAllJobs(os.Stderr, run.Run, jobs)
	return jobLogs(run, jobs, nil, nil), repoOf(run, jobs)
}

// fetchGHTrace reads -gh-run as a trace: the run's jobs and steps from the
// jobs API, plus the logs of its failed jobs for their error lines. With
// -gh-all-jobs every job's log is replayed too. It returns the logs to
// replay, the span lines, the failures for -filter and the repository.
func fetchGHTrace(o opts) ([]ghLog, [][]byte, []ghtrace.Failure, string) {
	run, jobs := runJobs(o)
	if o.ghAllJobs {
		describeAllJobs(os.Stderr, run.Run, jobs)
	}
	logs := map[int64][]byte{}
	unfetchable := map[int64]bool{} // tried and warned about; not tried again
	for _, j := range jobs {
		if !j.Failed() {
			continue
		}
		if data, ok := fetchJobLog(run, j); ok {
			logs[j.ID] = data
		} else {
			unfetchable[j.ID] = true
		}
	}
	spans, st, failures := ghtrace.Spans(jobs, logs, ghtrace.Options{Repo: run.Repo})
	if len(spans) == 0 {
		fmt.Fprintf(os.Stderr, "loghorn: no job of run %s ran: each was skipped or hasn't started\n", run.Run)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "loghorn: run %s as a trace: %s (%s) for %s and %s; kept %s from %s (%s, %s)\n",
		run.Run, plural(st.Spans, "span"), byteSize(st.SpanBytes), plural(st.Jobs, "job"), plural(st.Steps, "step"),
		plural(st.Events, "error or warning line"), plural(st.LogJobs, "job log"), plural(st.LogLines, "line"), byteSize(st.LogBytes))
	var replay []ghLog
	if o.ghAllJobs {
		replay = jobLogs(run, jobs, holdLogs(jobs, logs, maxHeldLogBytes), unfetchable)
	}
	return replay, spans, failures, repoOf(run, jobs)
}

// holdLogs picks the logs to keep for the replay, in job order, while their
// total stays within max bytes, so many failed jobs can't fill memory; the
// rest are fetched again at their turn.
func holdLogs(jobs []ghjob.Job, logs map[int64][]byte, max int) map[int64][]byte {
	held, keep := 0, map[int64][]byte{}
	for _, j := range jobs {
		if d, ok := logs[j.ID]; ok && held+len(d) <= max {
			keep[j.ID] = d
			held += len(d)
		}
	}
	return keep
}

// jobLogs lists the run's jobs to replay, each tagged with its job, skipping
// jobs that never ran and those in unfetchable (already tried and warned
// about). A log in have is used as it is; the rest are fetched at their
// turn. The first log is fetched now, so a failed login or a missing
// permission is reported before anything is served; the run fails only when
// no log can be fetched.
func jobLogs(run ghjob.RunRef, jobs []ghjob.Job, have map[int64][]byte, unfetchable map[int64]bool) []ghLog {
	var logs []ghLog
	for _, j := range jobs {
		if j.Conclusion == "skipped" || unfetchable[j.ID] {
			continue // never ran, so it has no log; or its log failed already
		}
		l := ghLog{name: j.Name, failed: j.Failed(), fields: map[string]any{"gh.job": j.Name, "gh.job_id": strconv.FormatInt(j.ID, 10)}}
		if data, ok := have[j.ID]; ok {
			l.data, l.fetched = data, true
		} else {
			l.fetch = func() ([]byte, bool) { return fetchJobLog(run, j) }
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
		fmt.Fprintf(os.Stderr, "loghorn: no job log of run %s could be fetched\n", run.Run)
		os.Exit(1)
	}
	return logs
}

// runJobs resolves -gh-run and lists its jobs; every failure exits. A run
// with more jobs than the list holds goes on with those, after a warning.
func runJobs(o opts) (ghjob.RunRef, []ghjob.Job) {
	run, err := ghjob.ParseRun(o.ghRun)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loghorn:", err)
		os.Exit(2)
	}
	refuseOtherInput("-gh-run reads a GitHub Actions log")
	jobs, err := ghjob.Jobs(run)
	if errors.Is(err, ghjob.ErrJobListCut) {
		fmt.Fprintf(os.Stderr, "loghorn: warning: %v; using the first %d\n", err, len(jobs))
		err = nil
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "loghorn:", err)
		if run.Repo == "" {
			fmt.Fprintln(os.Stderr, bareIDHint)
		}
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
func fetchJobLog(run ghjob.RunRef, j ghjob.Job) ([]byte, bool) {
	data, err := ghjob.FetchLog(run.JobRef(j.ID))
	if err != nil {
		fmt.Fprintf(os.Stderr, "loghorn: skipping job %d %q: %v\n", j.ID, j.Name, err)
		return nil, false
	}
	return data, true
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

// fetchGHLog resolves -gh-job or -gh-run and fetches the job's whole log, so
// a missing gh, a failed login or a wrong ID is reported before anything is
// served. It also returns the repository, as GitHub spells it, and whether
// the job failed. Every failure exits.
func fetchGHLog(o opts) ([]byte, string, bool) {
	var ref ghjob.Ref
	if o.ghJob != "" {
		var err error
		if ref, err = ghjob.Parse(o.ghJob); err != nil {
			fmt.Fprintln(os.Stderr, "loghorn:", err)
			os.Exit(2)
		}
		refuseOtherInput("-gh-job reads a GitHub Actions log")
	} else {
		run, err := ghjob.ParseRun(o.ghRun)
		if err != nil {
			fmt.Fprintln(os.Stderr, "loghorn:", err)
			os.Exit(2)
		}
		refuseOtherInput("-gh-run reads a GitHub Actions log")
		ref = pickRunJob(run)
	}
	job, logBytes, err := ghjob.Fetch(ref)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loghorn:", err)
		if ref.Repo == "" {
			fmt.Fprintln(os.Stderr, bareIDHint)
		}
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "loghorn:", job.Describe(ref.Job))
	repo := job.Repo()
	if repo == "" {
		repo = ref.Repo
	}
	return logBytes, repo, job.Failed()
}

// pickRunJob chooses the run's job to show: its only job, or else the first
// failed one (the first job when none failed), listing them all on stderr so
// another can be named with -gh-job.
func pickRunJob(run ghjob.RunRef) ghjob.Ref {
	jobs, err := ghjob.Jobs(run)
	if errors.Is(err, ghjob.ErrJobListCut) {
		fmt.Fprintf(os.Stderr, "loghorn: warning: %v; choosing among the first %d\n", err, len(jobs))
		err = nil
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "loghorn:", err)
		if run.Repo == "" {
			fmt.Fprintln(os.Stderr, bareIDHint)
		}
		os.Exit(1)
	}
	switch len(jobs) {
	case 0:
		fmt.Fprintf(os.Stderr, "loghorn: run %s has no jobs\n", run.Run)
		os.Exit(1)
	case 1:
		return run.JobRef(jobs[0].ID)
	}
	chosen := ghjob.FirstFailed(jobs)
	describeJobs(os.Stderr, run.Run, jobs, chosen)
	return run.JobRef(jobs[chosen].ID)
}
