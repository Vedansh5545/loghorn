package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/ghtrace"
	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/recorder"
	"github.com/jimbeveridge/loghorn/internal/shipper"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/wrap"
)

// runStored counts what storing one run's jobs did.
type runStored struct {
	stored  int // jobs stored
	skipped int // jobs already stored
	running int // jobs not yet completed, left out
	unread  int // jobs left out at the -gh-max-mb limit
	left    int // jobs not reached because the import stopped (rate limit)
	records int
	spans   int
	bytes   int // job-log bytes stored
}

// dedupChunk is how many span IDs one dedup query names.
const dedupChunk = 500

// errRateLimit stops a stored import at GitHub's rate limit.
var errRateLimit = errors.New("rate limit")

// storeGH stores a GitHub job or run (-gh-job, -gh-run, a URL) in the serve at
// path: the run's jobs are listed first, so the dedup check and the root span
// see the whole run.
func storeGH(o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv) int {
	var run ghjob.RunRef
	var jobs []ghjob.Job
	var only int64
	withRoot := true
	if o.src.kind == "gh-job" {
		ref, err := ghjob.Parse(o.src.value)
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return 2
		}
		job, err := ghjob.LookUp(ref)
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			if ref.Repo == "" {
				fmt.Fprintln(env.stderr, bareIDHint)
			}
			return 1
		}
		fmt.Fprintln(env.stderr, "loghorn:", job.Describe(ref.Job))
		run = ghjob.RunRef{Host: ref.Host, Repo: ref.Repo, Run: strconv.FormatInt(job.RunID, 10)}
		if job.RunID != 0 {
			jobs = listJobs(run, env.stderr)
		}
		if !listsJob(jobs, job.ID) {
			// No run to list, or the listing (the run's latest attempt, at
			// most 1000 jobs) lacks the job, a job of an earlier attempt
			// say: the job alone, with no root, as the listing's root
			// belongs to another attempt.
			jobs, withRoot = []ghjob.Job{job}, false
		}
		only = job.ID
	} else {
		run, jobs = runJobs(o.src.value, env.stderr)
		if !o.gh.allJobs {
			only = jobs[chooseRunJob(run, jobs, env.stderr)].ID
		}
	}
	res, err := storeGHRun(run, jobs, only, withRoot, o, path, sess, cfg, env)
	if errors.Is(err, errRateLimit) {
		rateLimitStop(env.stderr, res.stored, res.left, 0)
		return 1
	}
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return 1
	}
	if res.unread > 0 {
		fmt.Fprintf(env.stderr, "loghorn: warning: %s not read: %s of job logs were downloaded, the -gh-max-mb limit (raise it, or 0 for no limit); import again to continue\n",
			plural(res.unread, "job log"), byteSize(o.gh.budget.used))
	}
	fmt.Fprintln(env.stderr, runSummary(run.Run, res))
	if res.stored > 0 || res.spans > 0 {
		fmt.Fprintf(env.stderr, "loghorn: stored as test data in app %s (add -tests to query them); web view at %s?mode=tests\n",
			importApp(o.app, o.src, repoOf(run, jobs)), sess.WebURL())
	}
	return 0
}

// rateLimitStop says a stored import stopped at GitHub's rate limit: stored
// jobs are in, left jobs of the run it was on and runs of its window were not
// reached.
func rateLimitStop(w io.Writer, stored, left, runs int) {
	more := fmt.Sprintf("%d left", left)
	if runs > 0 {
		more += ", and " + plural(runs, "run") + " not reached"
	}
	fmt.Fprintf(w, "loghorn: GitHub's API rate limit is used up; stored %s, %s. Import again after it resets (gh api rate_limit shows when); jobs already stored are skipped.\n",
		plural(stored, "job"), more)
}

// storeSince stores every job of the completed runs -gh-since lists, newest
// first, one run after another through storeGHRun, which skips the jobs serve
// has. -gh-max-mb bounds the whole window: a run not reached when it is full
// is not read, not even its jobs listed, and importing again continues with
// it. GitHub's rate limit ends the import, what was stored kept.
func storeSince(o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv) int {
	repo := sinceRepo(o.src.value)
	runs := sinceRuns(o, repo, "", env.stderr)
	since := o.since.UTC().Format(time.RFC3339)
	if len(runs) == 0 {
		fmt.Fprintln(env.stderr, "loghorn: no completed run since", since)
		return 0
	}
	budget := o.gh.budget
	var tot runStored
	stored, unreadRuns := 0, 0
	for i, r := range runs {
		if budget.full() {
			unreadRuns = len(runs) - i
			break
		}
		run := ghjob.RunRef{Repo: repo, Run: strconv.FormatInt(r.ID, 10)}
		jobs, err := windowJobs(run, env.stderr)
		if errors.Is(err, ghjob.ErrRateLimited) {
			rateLimitStop(env.stderr, tot.stored, 0, len(runs)-i)
			return 1
		}
		if len(jobs) == 0 {
			continue
		}
		if repo == "" {
			repo = repoOf(run, jobs) // the current repository's name, for the app
		}
		res, err := storeGHRun(run, jobs, 0, true, o, path, sess, cfg, env)
		tot.stored += res.stored
		tot.skipped += res.skipped
		tot.running += res.running
		tot.unread += res.unread
		tot.records += res.records
		tot.spans += res.spans
		tot.bytes += res.bytes
		if res.stored > 0 || res.spans > 0 {
			stored++
		}
		if errors.Is(err, errRateLimit) {
			rateLimitStop(env.stderr, tot.stored, res.left, len(runs)-i-1)
			return 1
		}
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return 1
		}
	}
	fmt.Fprint(env.stderr, limitWarning(tot.unread, unreadRuns, budget.used, true))
	s := fmt.Sprintf("loghorn: stored %s of %s since %s", plural(tot.stored, "job"), plural(stored, "run"), since)
	if tot.bytes > 0 {
		s += " (" + byteSize(tot.bytes) + ")"
	}
	if tot.skipped > 0 {
		s += fmt.Sprintf("; %d already stored", tot.skipped)
	}
	if tot.running > 0 {
		s += fmt.Sprintf("; %d still running, not imported", tot.running)
	}
	fmt.Fprintln(env.stderr, s)
	if tot.stored > 0 || tot.spans > 0 {
		fmt.Fprintf(env.stderr, "loghorn: stored as test data in app %s (add -tests to query them); web view at %s?mode=tests\n",
			importApp(o.app, o.src, repo), sess.WebURL())
	}
	return 0
}

// runSummary is the line that says what storing a run did; a clause that
// counts nothing is left out.
func runSummary(run string, r runStored) string {
	s := "loghorn: run " + run + ": stored " + plural(r.stored, "job")
	var what []string
	if r.bytes > 0 {
		what = append(what, byteSize(r.bytes))
	}
	if r.records > 0 {
		what = append(what, count(r.records, "record"))
	}
	if r.spans > 0 {
		what = append(what, count(r.spans, "span"))
	}
	if len(what) > 0 {
		s += " (" + strings.Join(what, ", ") + ")"
	}
	if r.skipped > 0 {
		s += fmt.Sprintf("; %d already stored", r.skipped)
	}
	if r.running > 0 {
		s += fmt.Sprintf("; %d still running, not imported", r.running)
	}
	return s
}

// importableJobs are the jobs an import stores: those that completed after
// starting. Skipped jobs and jobs that never started (no started_at: no span,
// so no dedup marker, and no log) are dropped; jobs not yet completed are
// returned in running, for the user to import later.
func importableJobs(jobs []ghjob.Job) (in []ghjob.Job, running []ghjob.Job) {
	for _, j := range jobs {
		switch {
		case j.Conclusion == "skipped":
		case j.Status != "completed":
			running = append(running, j)
		case j.StartedAt == "":
		default:
			in = append(in, j)
		}
	}
	return in, running
}

// storeGHRun stores the jobs of run (jobs is its whole listing; only, when
// not 0, the one job to store) in the serve at path, one request per job:
// its log's records, then its spans, the job span last, which is the job's
// dedup marker. Jobs whose marker serve already has are skipped before any
// log is fetched. The run's root span follows the jobs, in a request of its
// own, once every job of the run has completed and when serve lacks it.
// The error is a failed dedup check, GitHub's rate limit (errRateLimit, with
// left set) or a broken request.
func storeGHRun(run ghjob.RunRef, jobs []ghjob.Job, only int64, withRoot bool, o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv) (runStored, error) {
	var res runStored
	repo := repoOf(run, jobs)
	app := importApp(o.app, o.src, repo)
	topts := ghtrace.Options{Repo: run.Repo, Service: app}
	picked := jobs
	budget := o.gh.budget
	if only != 0 {
		picked = nil
		for _, j := range jobs {
			if j.ID == only {
				picked = append(picked, j)
			}
		}
		budget = nil // -gh-max-mb bounds a run's jobs, not one job
	}
	in, running := importableJobs(picked)
	res.running = len(running)
	if only != 0 && len(in)+len(running) < len(picked) {
		fmt.Fprintf(env.stderr, "loghorn: job %d was skipped or never started: it has no log; not imported\n", only)
	}
	for _, j := range running {
		fmt.Fprintf(env.stderr, "loghorn: job %d %q is still running; not imported (import again once it ends)\n", j.ID, ghjob.CleanText(j.Name))
	}

	// Jobs lists only the latest attempt, so a job named by ID may be missing
	// from it, and a root built from a partial list takes the run's root ID:
	// never store a root from less than the whole listing.
	// The dedup check: the job spans' IDs, and the root's when it is final.
	root, rootOK := ghtrace.RootSpan(jobs, topts)
	ids := map[string]int64{} // span ID → job ID (0: the root)
	var bounds []ghjob.Job    // the jobs whose spans' times bound the check
	for _, j := range in {
		ids[ghtrace.JobSpanID(repo, j.ID)] = j.ID
	}
	bounds = append(bounds, in...)
	rootID := ""
	if rootOK && withRoot {
		rootID = ghtrace.RootSpanID(jobs, topts)
		ids[rootID] = 0
		bounds = jobs // the root starts with the run's first job
	}
	var stored map[string]bool
	if len(ids) > 0 {
		from, to, ok := jobWindow(bounds)
		if !ok {
			return res, errors.New("can't check which jobs are stored (the jobs have no times); not importing, so as not to store them twice")
		}
		list := make([]string, 0, len(ids))
		for id := range ids {
			list = append(list, id)
		}
		var err error
		if stored, err = storedSpanIDs(path, list, from.Add(-time.Hour), to.Add(time.Hour)); err != nil {
			return res, fmt.Errorf("can't check which jobs are stored (%v); not importing, so as not to store them twice", err)
		}
	}

	var todo []ghjob.Job
	for _, j := range in {
		if stored[ghtrace.JobSpanID(repo, j.ID)] {
			res.skipped++
		} else {
			todo = append(todo, j)
		}
	}
	for i, j := range todo {
		if budget.full() {
			res.unread++
			continue
		}
		data, err := fetchJobLogOrStop(run, j, budget)
		if errors.Is(err, ghjob.ErrRateLimited) {
			res.left = len(todo) - i
			return res, errRateLimit
		}
		if err != nil && only != 0 {
			// The one job asked for: nothing to go on with, and no root
			// stored for a job that isn't.
			return res, fmt.Errorf("can't fetch job %d's log (%v); nothing imported", j.ID, err)
		}
		if err != nil {
			warnSkip(env.stderr, j, err)
			continue
		}
		l := ghLog{name: ghjob.CleanText(j.Name), id: strconv.FormatInt(j.ID, 10), failed: j.Failed(), attrs: jobAttrs(run.Host, repo, j)}
		fmt.Fprintf(env.stderr, "loghorn: job %s %q (%s)\n", l.id, l.name, byteSize(len(data)))
		log := ghtrace.ReadLog(data)
		spans := ghtrace.JobSpans(jobs, j, &log, topts)
		r, err := storeJob(path, importHeader(app, otlp.NewRunID(time.Now()), cfg.Input, l.attrs), ghLogData(data, &l), spans, cfg)
		if err != nil {
			return res, storeFailure(fmt.Sprintf("job %d", j.ID), err)
		}
		res.stored++
		res.records += r.Records
		res.spans += r.Spans
		res.bytes += len(data)
	}
	if rootOK && withRoot && !stored[rootID] {
		r, err := storeJob(path, importHeader(app, otlp.NewRunID(time.Now()), cfg.Input, runAttrs(run.Host, repo, jobs)), nil, [][]byte{root}, cfg)
		if err != nil {
			if errors.Is(err, shipper.ErrRefused) {
				return res, err
			}
			return res, fmt.Errorf("serve stopped answering while storing run %s's root span (%v); importing again stores it", run.Run, err)
		}
		res.spans += r.Spans
	}
	return res, nil
}

// listsJob reports whether jobs holds the job with ID id.
func listsJob(jobs []ghjob.Job, id int64) bool {
	for _, j := range jobs {
		if j.ID == id {
			return true
		}
	}
	return false
}

// storeFailure is the error for a request that failed while storing what:
// serve's refusal as it is, a broken connection with what it means.
func storeFailure(what string, err error) error {
	if errors.Is(err, shipper.ErrRefused) {
		return err
	}
	return fmt.Errorf("serve stopped answering while storing %s (%v); what it stored of that job is kept, and importing again stores the whole job again", what, err)
}

// storeJob sends one request: log (a job's log as ghLogData made it), framed
// as run frames lines, then the span lines. It returns once serve has
// committed them.
func storeJob(path string, h sock.ImportHeader, log []byte, spans [][]byte, cfg config.Config) (sock.ImportResult, error) {
	stream, err := shipper.Import(path, h)
	if err != nil {
		return sock.ImportResult{}, err
	}
	var sendErr error
	if len(log) > 0 {
		rec := recorder.New(recorder.Options{Input: cfg.Input, Sink: func(line []byte) {
			if sendErr == nil {
				sendErr = stream.Line(line)
			}
		}})
		if err := wrap.Pipe(bytes.NewReader(log), wrap.Options{Recorder: rec, Frame: configuredFrame(cfg), JoinQuiet: -1, Stdout: io.Discard}); err != nil && sendErr == nil {
			sendErr = err
		}
	}
	for _, s := range spans {
		if sendErr != nil {
			break
		}
		sendErr = stream.Span(s)
	}
	if sendErr != nil {
		// No Close: it would report what was sent as a finished import.
		return sock.ImportResult{}, sendErr
	}
	return stream.Close()
}

// runAttrs are the attrs of the run's root span request: the run and the
// repository's identity, as jobAttrs gives them without the job.
func runAttrs(host, repo string, jobs []ghjob.Job) map[string]string {
	m := jobAttrs(host, repo, jobs[0])
	delete(m, "gh.job")
	delete(m, "gh.job_id")
	return m
}

// jobWindow is the earliest start and latest end of jobs (an end missing or
// unreadable counts as its start); ok is false when no job has a time.
func jobWindow(jobs []ghjob.Job) (from, to time.Time, ok bool) {
	for _, j := range jobs {
		start, err := time.Parse(time.RFC3339, j.StartedAt)
		if err != nil {
			continue
		}
		end, err := time.Parse(time.RFC3339, j.CompletedAt)
		if err != nil || end.Before(start) {
			end = start
		}
		if !ok || start.Before(from) {
			from = start
		}
		if !ok || end.After(to) {
			to = end
		}
		ok = true
	}
	return from, to, ok
}

// storedSpanIDs asks the serve at path which of ids are the span_id of a test
// span that started in [from, to), through /api/sql, dedupChunk IDs a query.
func storedSpanIDs(path string, ids []string, from, to time.Time) (map[string]bool, error) {
	out := map[string]bool{}
	client := sock.ClientWait(path, sock.ResponseTimeout)
	for len(ids) > 0 {
		n := min(len(ids), dedupChunk)
		chunk := ids[:n]
		ids = ids[n:]
		zero := 0
		body, err := json.Marshal(struct {
			SQL      string `json:"sql"`
			Format   string `json:"format"`
			Limit    int    `json:"limit"`
			MaxBytes *int   `json:"max_bytes"`
			Tests    bool   `json:"tests"`
		}{store.StoredSpansSQL(chunk, from, to), "tsv", 100000, &zero, true})
		if err != nil {
			return nil, err
		}
		resp, err := client.Post("http://loghorn/api/sql", "application/json", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		err = readSpanIDs(resp, out)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// readSpanIDs adds the span IDs of a tsv answer (a header line, then one ID
// a line) to out; an error status is the error serve gave.
func readSpanIDs(resp *http.Response, out map[string]bool) error {
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("serve answered %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	sc := bufio.NewScanner(resp.Body)
	header := true
	for sc.Scan() {
		if header {
			header = false
			continue
		}
		if id := strings.TrimSpace(sc.Text()); id != "" {
			out[id] = true
		}
	}
	return sc.Err()
}
