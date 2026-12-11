package main

import (
	"bytes"
	"context"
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
	var ghLogs []ghLog // one per source for the GitHub flags
	var ghSpans [][]byte
	var ghFailures []ghtrace.Failure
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
			ghLogs, ghSpans, ghFailures = fetchGHTrace(o)
		} else {
			ghLogs = fetchGHLogs(o)
		}
		for _, l := range ghLogs {
			data := l.data
			if m.web {
				// The web view keeps only JSON records with a stream, so plain
				// CI output becomes LogEntry lines first.
				data = ghjob.LogEntries(data)
			}
			sources = append(sources, bytes.NewReader(data))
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
	// Each source is read on its own, in order: the stored days oldest first,
	// or a run's jobs by name.
	for i, src := range sources {
		if i < len(ghLogs) && ghLogs[i].fields != nil {
			// Each job of -gh-all-jobs gets its own recorder, so its records
			// carry its name and ID.
			jo := ro
			jo.Fields = ghLogs[i].fields
			rec = recorder.New(jo)
			if m.filter {
				fmt.Fprintf(os.Stderr, "loghorn: job %s %q:\n", ghLogs[i].fields["gh.job_id"], ghLogs[i].name)
			}
		}
		if err := wrap.Pipe(src, wrap.Options{Recorder: rec, Frame: frame, Filter: m.filter, Stdout: out}); err != nil {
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

// ghLog is one GitHub Actions job's log to replay.
type ghLog struct {
	name   string
	fields map[string]any // added to the job's records; nil for a single job
	data   []byte
}

// fetchGHLogs fetches what the GitHub flags name: one job's log, or with
// -gh-all-jobs every job's log of the run, each tagged with its job. A job
// whose log can't be fetched (one still running, say) is skipped with a
// warning; the run fails only when no log could be fetched at all.
func fetchGHLogs(o opts) []ghLog {
	if !o.ghAllJobs {
		return []ghLog{{data: fetchGHLog(o)}}
	}
	run, jobs := runJobs(o)
	describeAllJobs(os.Stderr, run.Run, jobs)
	var logs []ghLog
	for _, j := range jobs {
		if j.Conclusion == "skipped" {
			continue // never ran, so it has no log
		}
		if l, ok := fetchJobLog(run, j); ok {
			logs = append(logs, l)
		}
	}
	if len(logs) == 0 {
		fmt.Fprintf(os.Stderr, "loghorn: no job log of run %s could be fetched\n", run.Run)
		os.Exit(1)
	}
	return logs
}

// fetchGHTrace reads -gh-run as a trace: the run's jobs and steps from the
// jobs API, plus the logs of its failed jobs for their error lines (every
// job's log with -gh-all-jobs, which also replays them). It returns the logs
// to replay, the span lines and the failures for -filter.
func fetchGHTrace(o opts) ([]ghLog, [][]byte, []ghtrace.Failure) {
	run, jobs := runJobs(o)
	if o.ghAllJobs {
		describeAllJobs(os.Stderr, run.Run, jobs)
	}
	logs := map[int64][]byte{}
	var replay []ghLog
	for _, j := range jobs {
		if (!o.ghAllJobs && !j.Failed()) || j.Conclusion == "skipped" {
			continue
		}
		l, ok := fetchJobLog(run, j)
		if !ok {
			continue
		}
		logs[j.ID] = l.data
		if o.ghAllJobs {
			replay = append(replay, l)
		}
	}
	spans, st, failures := ghtrace.Spans(jobs, logs, ghtrace.Options{Repo: run.Repo})
	if len(spans) == 0 {
		fmt.Fprintf(os.Stderr, "loghorn: no job of run %s has started\n", run.Run)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "loghorn: run %s as a trace: %s (%s) for %s and %s; kept %s from %s (%s, %s)\n",
		run.Run, plural(st.Spans, "span"), byteSize(st.SpanBytes), plural(st.Jobs, "job"), plural(st.Steps, "step"),
		plural(st.Events, "error or warning line"), plural(st.LogJobs, "job log"), plural(st.LogLines, "line"), byteSize(st.LogBytes))
	return replay, spans, failures
}

// runJobs resolves -gh-run and lists its jobs; every failure exits.
func runJobs(o opts) (ghjob.RunRef, []ghjob.Job) {
	run, err := ghjob.ParseRun(o.ghRun)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loghorn:", err)
		os.Exit(2)
	}
	refuseOtherInput("-gh-run reads a GitHub Actions log")
	jobs, err := ghjob.Jobs(run)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loghorn:", err)
		if run.Repo == "" {
			fmt.Fprintln(os.Stderr, bareIDHint)
		}
		os.Exit(1)
	}
	return run, jobs
}

// fetchJobLog downloads one job's log, tagged with its job; a failure is a
// warning, and false.
func fetchJobLog(run ghjob.RunRef, j ghjob.Job) (ghLog, bool) {
	data, err := ghjob.FetchLog(run.JobRef(j.ID))
	if err != nil {
		fmt.Fprintf(os.Stderr, "loghorn: skipping job %d %q: %v\n", j.ID, j.Name, err)
		return ghLog{}, false
	}
	id := strconv.FormatInt(j.ID, 10)
	return ghLog{
		name:   j.Name,
		fields: map[string]any{"gh.job": j.Name, "gh.job_id": id},
		data:   data,
	}, true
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
// served. Every failure exits.
func fetchGHLog(o opts) []byte {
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
	return logBytes
}

// pickRunJob chooses the run's job to show: its only job, or else the first
// failed one (the first job when none failed), listing them all on stderr so
// another can be named with -gh-job.
func pickRunJob(run ghjob.RunRef) ghjob.Ref {
	jobs, err := ghjob.Jobs(run)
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
