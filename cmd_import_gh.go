package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	allJobs     bool      // every job's log, each record tagged with its job
	trace       bool      // the run as a trace of jobs and steps
	noArtifacts bool      // don't read the run's artifacts
	budget      *ghBudget // bytes downloaded, for -gh-max-mb; made once per import
}

// defaultGHMaxMB is -gh-max-mb's default: enough for a large run, and a stop
// before a matrix of hundreds of jobs downloads gigabytes.
const defaultGHMaxMB = 1024

// maxGHMaxMB is the largest -gh-max-mb whose bytes fit in an int.
const maxGHMaxMB = math.MaxInt >> 20

// ghBudget counts what an import downloads, for -gh-max-mb. Job logs, the
// trace's and -gh-all-jobs' alike, a log fetched again included, are checked
// before each download, so the last one can take it past max. An artifact is
// taken only if it fits, and costs the larger of its download and its
// unzipped telemetry.
type ghBudget struct {
	max       int  // 0 = no limit
	used      int  // bytes counted
	artifacts bool // used counts an artifact
	limited   bool // GitHub's rate limit stopped a download; none is tried after it
}

// stop records that GitHub's rate limit is used up.
func (b *ghBudget) stop() {
	if b != nil {
		b.limited = true
	}
}

// rateLimited reports whether GitHub's rate limit stopped a download.
func (b *ghBudget) rateLimited() bool { return b != nil && b.limited }

// full reports whether no more logs may be downloaded. A nil budget never is.
func (b *ghBudget) full() bool { return b != nil && b.max > 0 && b.used >= b.max }

func (b *ghBudget) add(n int) {
	if b != nil {
		b.used += n
	}
}

// left is how many bytes may still be downloaded.
func (b *ghBudget) left() int64 {
	if b == nil || b.max == 0 {
		return math.MaxInt64
	}
	return int64(max(b.max-b.used, 0))
}

// addArtifact counts n bytes of an artifact. Without a limit n can be any
// size a zip states, so the sum stops at the largest int.
func (b *ghBudget) addArtifact(n int64) {
	if b != nil {
		b.artifacts = true
		b.used += int(min(n, int64(math.MaxInt-b.used)))
	}
}

// what names what used counts.
func (b *ghBudget) what() string {
	if b.artifacts {
		return "job logs and artifacts"
	}
	return "job logs"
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
	dir, done, err := importTempDir()
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return tempLoad{}, 1
	}
	defer done()
	// Listen before downloading the logs, so a port in use fails first.
	ws := startView(o.webPort, cwd, repo+" run "+run.Run, store.ModeGHRun, cfg.Input, sockPath, true)
	st := ws.store()
	st.SetFallbackApp(app)
	load := tempLoad{ws: ws, from: "run " + run.Run, github: true}
	res, err := loadRun(o, run, jobs, importIndex{runs: map[string]bool{}}, st, app, cfg, dir, env.stderr)
	load.spans = res.spans + res.artifacts.spans
	fmt.Fprint(env.stderr, expiredLine(res.artifacts.expired))
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return load, 1
	}
	fmt.Fprint(env.stderr, limitWarning(res.unread, 0, o.gh.budget, ""))
	if res.logs > 0 {
		fmt.Fprintf(env.stderr, "loghorn: read %s (%s)\n", plural(res.read, "job log"), byteSize(res.readBytes))
	}
	return load, 0
}

// runLoad counts what loadRun put in the store.
type runLoad struct {
	spans     int // span lines added
	logs      int // job logs the run lists to read (read and unread)
	read      int // job logs read
	readBytes int
	unread    int // job logs left out at the -gh-max-mb limit
	artifacts artifactCounts
}

// runSkip is a run that has nothing to load (no job ran, no log could be
// fetched). A single run's import fails with it; a window leaves the run out.
type runSkip struct{ msg string }

func (e runSkip) Error() string { return e.msg }

// loadRun reads one run of jobs into st as -gh-trace and -gh-all-jobs say, in
// app: with trace the run's spans, then (with allJobs) every job's log, then
// the run's artifacts. The job logs are fetched first, so -gh-max-mb is theirs
// before the artifacts', but loaded last, so that a line an artifact holds too
// is left out. Each waits its turn in a file in dir, so a large run never sits
// in memory whole (only the failed jobs' logs the trace read ahead, up to
// maxHeldLogBytes). Once the downloads reach -gh-max-mb, a log still to
// download is left unread; one the trace kept costs nothing and is read. ix
// holds the captures loaded so far, for a window. A run with no log to read is
// still loaded for its trace and artifacts; it is a runSkip when they give
// nothing either.
func loadRun(o importOpts, run ghjob.RunRef, jobs []ghjob.Job, ix importIndex, st *store.Store, app string, cfg config.Config, dir string, stderr io.Writer) (runLoad, error) {
	var res runLoad
	budget := o.gh.budget
	var logs []ghLog
	var spans [][]byte
	var err error
	if o.gh.trace {
		logs, spans, err = fetchGHTrace(run, jobs, o.gh.allJobs, budget, app, stderr)
	} else {
		logs, err = jobLogs(run, jobs, nil, nil, budget, stderr)
	}
	var noLogs runSkip
	if err != nil && !errors.As(err, &noLogs) {
		return res, err
	}
	for _, l := range spans {
		if r, ok := record.NormalizeSpan(l); ok {
			st.AddWait(r, time.Time{})
			res.spans++
		}
	}
	res.logs = len(logs)
	var files []string // the logs read, as ghLogData made them
	for i := range logs {
		l := &logs[i]
		if !l.fetched && budget.full() {
			res.unread++
			continue
		}
		data, ok := l.take()
		if !ok {
			continue // fetchJobLog warned
		}
		res.read++
		res.readBytes += len(data)
		fmt.Fprintf(stderr, "loghorn: job %s %q (%s)\n", l.id, l.name, byteSize(len(data)))
		path := filepath.Join(dir, l.id+".log")
		if err := os.WriteFile(path, ghLogData(data, l), 0o600); err != nil {
			return res, fmt.Errorf("can't keep job %s's log: %v", l.id, err)
		}
		files = append(files, path)
	}
	from := artifactSource{app: app, fill: runAttrs(run.Host, repoOf(run, jobs), jobs), skip: ix.runs}
	dup, n, err := loadArtifacts(st, run, o, ix, from, cfg, dir, stderr)
	res.artifacts = n
	if err != nil {
		return res, err
	}
	dropped := 0
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return res, fmt.Errorf("can't read back a job's log: %v", err)
		}
		data, d := dup.filter(data, cfg.Input)
		dropped += d
		rec := recorder.New(recorder.Options{Store: st, Input: cfg.Input, App: app, Wait: true})
		if err := wrap.Pipe(bytes.NewReader(data), wrap.Options{Recorder: rec, Frame: configuredFrame(cfg), JoinQuiet: -1, Stdout: io.Discard}); err != nil {
			return res, err
		}
		_ = os.Remove(path)
	}
	loadDups(dropped, stderr)
	if noLogs.msg != "" && res.spans+n.logs+n.spans == 0 {
		return res, noLogs
	}
	return res, nil
}

// sinceRepo is the "owner/name" of -gh-since's repository URL, "" for the
// current repository.
func sinceRepo(v string) string {
	v = strings.TrimSuffix(v, "/")
	if _, rest, ok := strings.Cut(v, "github.com/"); ok {
		return rest
	}
	return ""
}

// sinceRuns lists the completed runs of the repository (""/"" the current
// one) created since o.since, newest first; every failure exits. A window
// past the API's 1,000 runs goes on with those, after a warning.
func sinceRuns(o importOpts, repo, host string, stderr io.Writer) []ghjob.Run {
	runs, err := ghjob.Runs(ghjob.RunFilter{Repo: repo, Host: host, Since: o.since, Workflow: o.workflow, Branch: o.branch})
	if errors.Is(err, ghjob.ErrRunListCut) {
		fmt.Fprintln(stderr, "loghorn: warning: the window holds more than 1000 runs; importing the newest 1000 (narrow it with a later -gh-since, -gh-workflow or -gh-branch)")
		err = nil
	}
	if err != nil {
		fmt.Fprintln(stderr, "loghorn:", err)
		if repo == "" {
			fmt.Fprintln(stderr, bareIDHint)
		}
		os.Exit(1)
	}
	return runs
}

// windowJobs lists a window run's jobs. A failure other than the rate limit
// leaves the run out, with a warning, so one bad run doesn't end the window;
// a run with no jobs has nothing to read.
func windowJobs(run ghjob.RunRef, stderr io.Writer) ([]ghjob.Job, error) {
	jobs, err := ghjob.Jobs(run)
	if errors.Is(err, ghjob.ErrJobListCut) {
		fmt.Fprintf(stderr, "loghorn: warning: run %s: %v; using the first %d\n", run.Run, err, len(jobs))
		err = nil
	}
	if errors.Is(err, ghjob.ErrRateLimited) {
		return nil, err
	}
	if err != nil {
		fmt.Fprintf(stderr, "loghorn: warning: skipping run %s: %v\n", run.Run, err)
		return nil, nil
	}
	return jobs, nil
}

// limitWarning is the warning for logs and runs an import left out at the
// -gh-max-mb limit; "" when it left none. again ends it (continueHint).
func limitWarning(unread, runs int, b *ghBudget, again string) string {
	var left []string
	if unread > 0 {
		left = append(left, plural(unread, "job log"))
	}
	if runs > 0 {
		left = append(left, plural(runs, "run"))
	}
	if len(left) == 0 {
		return ""
	}
	s := fmt.Sprintf("loghorn: warning: %s not read: %s of %s were downloaded, the -gh-max-mb limit (raise it, or 0 for no limit)",
		strings.Join(left, ", and "), byteSize(b.used), b.what())
	return s + again + "\n"
}

// tempSince loads the runs -gh-since lists, newest first, into one temporary
// store as tempGHRun does a run: every job's log, and with -gh-trace each
// run's trace. -gh-max-mb bounds the whole window, and a run not reached when
// it is full is not read at all. GitHub's rate limit ends the load, keeping
// what it holds.
func tempSince(o importOpts, sockPath string, cfg config.Config, cwd string, env cliEnv) (tempLoad, int) {
	repo := sinceRepo(o.src.value)
	runs := sinceRuns(o, repo, "", env.stderr)
	since := o.since.UTC().Format(time.RFC3339)
	title := "runs since " + since
	if repo != "" {
		title = repo + " " + title
	}
	dir, done, err := importTempDir()
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return tempLoad{}, 1
	}
	defer done()
	ws := startView(o.webPort, cwd, title, store.ModeGHRun, cfg.Input, sockPath, true)
	st := ws.store()
	budget := o.gh.budget
	load := tempLoad{ws: ws, github: true}
	ix := importIndex{runs: map[string]bool{}}
	var total runLoad
	loaded, notReached := 0, 0
	for i, r := range runs {
		if budget.full() || budget.rateLimited() {
			notReached = len(runs) - i
			break
		}
		run := ghjob.RunRef{Repo: repo, Run: strconv.FormatInt(r.ID, 10)}
		jobs, err := windowJobs(run, env.stderr)
		if errors.Is(err, ghjob.ErrRateLimited) {
			budget.stop()
			notReached = len(runs) - i
			break
		}
		if len(jobs) == 0 {
			continue
		}
		app := importApp(o.app, o.src, repoOf(run, jobs))
		st.SetFallbackApp(app)
		fmt.Fprintf(env.stderr, "loghorn: run %s: %s\n", run.Run, plural(len(jobs), "job"))
		res, err := loadRun(o, run, jobs, ix, st, app, cfg, dir, env.stderr)
		total.spans += res.spans + res.artifacts.spans
		total.artifacts.add(res.artifacts)
		total.logs += res.logs
		total.read += res.read
		total.readBytes += res.readBytes
		total.unread += res.unread
		load.spans = total.spans
		var skip runSkip
		if errors.As(err, &skip) {
			fmt.Fprintf(env.stderr, "loghorn: warning: %v; run %s left out\n", err, run.Run)
			continue
		} else if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return load, 1
		}
		loaded++
	}
	load.from = plural(loaded, "run") + " since " + since
	fmt.Fprint(env.stderr, expiredLine(total.artifacts.expired))
	if budget.rateLimited() {
		fmt.Fprintf(env.stderr, "loghorn: GitHub's API rate limit is used up; the store holds %s of the window, not all of it\n", plural(loaded, "run"))
	} else if w := limitWarning(total.unread, notReached, budget, ""); w != "" {
		fmt.Fprint(env.stderr, w)
	}
	if total.logs > 0 {
		fmt.Fprintf(env.stderr, "loghorn: read %s (%s)\n", plural(total.read, "job log"), byteSize(total.readBytes))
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
// and the repository's identity (vcs.*, Job.VCS), so the focus columns are
// filled as they are for run's records.
func jobAttrs(host, repo string, j ghjob.Job) map[string]string {
	m := j.VCS(host, repo)
	m["gh.job"] = ghjob.CleanText(j.Name)
	m["gh.job_id"] = strconv.FormatInt(j.ID, 10)
	if j.RunID != 0 {
		m["cicd.pipeline.run.id"] = strconv.FormatInt(j.RunID, 10)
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
// and the span lines, whose service is app. A run none of whose jobs ran is
// a runSkip; so is one none of whose logs can be read with allJobs, which still
// returns the spans.
func fetchGHTrace(run ghjob.RunRef, jobs []ghjob.Job, allJobs bool, budget *ghBudget, app string, stderr io.Writer) ([]ghLog, [][]byte, error) {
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
	spans, st := ghtrace.Spans(jobs, logs, ghtrace.Options{Host: run.Host, Repo: run.Repo, Service: app})
	if len(spans) == 0 {
		return nil, nil, runSkip{fmt.Sprintf("no job of run %s ran: each was skipped or hasn't started", run.Run)}
	}
	fmt.Fprintf(stderr, "loghorn: run %s as a trace: %s (%s) for %s and %s; kept %s from %s (%s, %s)\n",
		run.Run, plural(st.Spans, "span"), byteSize(st.SpanBytes), plural(st.Jobs, "job"), plural(st.Steps, "step"),
		plural(st.Events, "error or warning line"), plural(st.LogJobs, "job log"), plural(st.LogLines, "line"), byteSize(st.LogBytes))
	var read []ghLog
	if allJobs {
		var err error
		if read, err = jobLogs(run, jobs, held, unfetchable, budget, stderr); err != nil {
			return nil, spans, err
		}
	}
	return read, spans, nil
}

// jobLogs lists the run's jobs to read, each tagged with its job, skipping
// jobs that never ran and those in unfetchable (already tried and warned
// about). A log in have is used as it is; the rest are fetched at their
// turn. The first log is fetched now, so a failed login or a missing
// permission is reported before anything is served (unless budget is already
// full); no log fetchable is a runSkip. Each download counts
// toward budget.
func jobLogs(run ghjob.RunRef, jobs []ghjob.Job, have map[int64][]byte, unfetchable map[int64]bool, budget *ghBudget, stderr io.Writer) ([]ghLog, error) {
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
		return nil, runSkip{fmt.Sprintf("no job log of run %s could be fetched", run.Run)}
	}
	return logs, nil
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
	if budget.rateLimited() {
		return nil, false // the limit is used up; the import has said so
	}
	data, err := fetchJobLogOrStop(run, j, budget)
	if err != nil {
		if errors.Is(err, ghjob.ErrRateLimited) {
			budget.stop()
		}
		warnSkip(stderr, j, err)
		return nil, false
	}
	return data, true
}

// warnSkip warns that job j is skipped, its log unfetched for err.
func warnSkip(stderr io.Writer, j ghjob.Job, err error) {
	fmt.Fprintf(stderr, "loghorn: skipping job %d %q: %v\n", j.ID, ghjob.CleanText(j.Name), err)
}

// fetchJobLogOrStop is fetchJobLog for a caller that decides what a failure
// means, so it is returned, not warned about (GitHub's rate limit as
// ghjob.ErrRateLimited). A log it downloads counts toward budget.
func fetchJobLogOrStop(run ghjob.RunRef, j ghjob.Job, budget *ghBudget) ([]byte, error) {
	data, err := ghjob.FetchLog(run.JobRef(j.ID))
	if err != nil {
		return nil, err
	}
	budget.add(len(data))
	return data, nil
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
func byteSize(n int) string { return byteSize64(int64(n)) }

func byteSize64(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
