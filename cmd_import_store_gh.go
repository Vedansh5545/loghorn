package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/ghtrace"
	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/recorder"
	"github.com/jimbeveridge/loghorn/internal/shipper"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/wrap"
)

// runStored counts what storing one run's jobs did.
type runStored struct {
	stored  int // jobs stored
	skipped int // jobs already stored, and left as they are
	again   int // jobs stored again in place of an earlier copy (-replace)
	running int // jobs not yet completed, left out
	unread  int // jobs left out at the -gh-max-mb limit
	left    int // jobs not reached because the import stopped (rate limit)
	records int
	spans   int
	bytes   int // job-log bytes stored
	dups    int // job-log lines not stored, as an artifact holds them

	artifacts artifactCounts
}

func (r *runStored) add(o runStored) {
	r.stored += o.stored
	r.skipped += o.skipped
	r.again += o.again
	r.running += o.running
	r.unread += o.unread
	r.left += o.left
	r.records += o.records
	r.spans += o.spans
	r.bytes += o.bytes
	r.dups += o.dups
	r.artifacts.add(o.artifacts)
}

// any reports whether a record was stored.
func (r runStored) any() bool {
	return r.stored > 0 || r.spans > 0 || r.artifacts.logs+r.artifacts.spans > 0
}

// dedupChunk is how many span IDs one dedup query names.
const dedupChunk = 500

// pendingJob is one request still to send to serve: a job, or the run's root
// span.
type pendingJob struct {
	h       sock.ImportHeader
	logPath string // the job's log as ghLogData made it, in a temp file; "" = none
	spans   [][]byte
	jobID   int64  // 0 for the root
	bytes   int    // job-log bytes as downloaded
	spanID  string // the job's or root's span ID
	again   bool   // serve has an earlier copy, which this one replaces
}

// replacing collects the earlier copies an import has stored again (with
// -replace, or an artifact that was cut off), so that one request deletes them
// all: each request rewrites the archives that hold them.
type replacing struct{ q sock.ReplaceRequest }

// before keeps the earlier copies to delete below first, the id of a new
// copy's first record.
func (r *replacing) before(first int64) {
	if first > 0 && (r.q.Before == 0 || first < r.q.Before) {
		r.q.Before = first
	}
}

// sentArtifact notes that f is stored whole, its first record as id first.
func (r *replacing) sentArtifact(f fetchedArtifact, first int64) {
	r.before(first)
	if f.again {
		r.q.ArtifactIDs = append(r.q.ArtifactIDs, strconv.FormatInt(f.a.ID, 10))
	}
}

// sent notes that p is stored, its first record as id first.
func (r *replacing) sent(p pendingJob, first int64) {
	r.before(first)
	switch {
	case !p.again:
	case p.jobID == 0:
		r.q.Roots = append(r.q.Roots, p.spanID)
	default:
		r.q.JobIDs = append(r.q.JobIDs, strconv.FormatInt(p.jobID, 10))
		r.q.JobSpans = append(r.q.JobSpans, p.spanID)
	}
}

// finish deletes the earlier copies of what was sent. Until it succeeds
// serve holds both copies, which its error says how to mend.
func (r *replacing) finish(path string, stderr io.Writer) error {
	if len(r.q.JobIDs)+len(r.q.Roots)+len(r.q.ArtifactIDs) == 0 {
		return nil
	}
	fmt.Fprintln(stderr, "loghorn: deleting the earlier copy…")
	n, err := shipper.Replace(path, r.q)
	if err == nil && n == 0 {
		err = errors.New("serve found no record of it")
	}
	if err != nil {
		return fmt.Errorf("the new copy is stored, but the earlier one could not be deleted (%v), so both are there; import again with -replace to delete it", err)
	}
	return nil
}

// fetchedRun is a run downloaded and not yet stored.
type fetchedRun struct {
	run     ghjob.RunRef
	created string // when GitHub created the run, for -gh-since's order
	jobs    []pendingJob
	root    *pendingJob
	res     runStored // what fetching counted: skipped, running, unread, left

	artifacts []fetchedArtifact
	from      artifactSource
}

// errRateLimit stops a stored import at GitHub's rate limit.
var errRateLimit = errors.New("rate limit")

// storeGH stores a GitHub job or run (-gh-job, -gh-run, a URL) in the serve at
// path: the run's jobs are listed first, so the dedup check and the root span
// see the whole run.
func storeGH(o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv) int {
	var run ghjob.RunRef
	var jobs []ghjob.Job
	var only int64
	var ix *importIndex // nil: no artifacts, as for one job: which are its can't be told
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
		var err error
		if ix, err = artifactIndex(o, path); err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return 1
		}
		if !o.gh.allJobs {
			only = jobs[chooseRunJob(run, jobs, env.stderr)].ID
		}
	}
	res, err := storeGHRun(run, jobs, only, withRoot, ix, o, path, sess, cfg, env)
	if err == nil || errors.Is(err, errRateLimit) {
		fmt.Fprint(env.stderr, expiredLine(res.artifacts.expired))
	}
	if errors.Is(err, errRateLimit) {
		rateLimitStop(env.stderr, res, 0, o.replace)
		return 1
	}
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return 1
	}
	fmt.Fprint(env.stderr, limitWarning(res.unread, 0, o.gh.budget, continueHint(o.replace)))
	fmt.Fprintln(env.stderr, runSummary(run.Run, res))
	if res.any() {
		fmt.Fprintf(env.stderr, "loghorn: stored as test data in app %s (add -tests to query them); web view at %s\n",
			importApp(o.app, o.src, repoOf(run, jobs)), testsLink(sess.WebURL()))
	}
	return 0
}

// rateLimitStop says a stored import stopped at GitHub's rate limit: what res
// counts as stored is in, what it counts as left and runs of its window were
// not reached.
func rateLimitStop(w io.Writer, res runStored, runs int, replace bool) {
	arts := res.artifacts
	stored, next := plural(res.stored, "job"), "jobs already stored are skipped"
	if arts.stored > 0 {
		stored += " and " + plural(arts.stored, "artifact")
		next = "jobs and artifacts already stored are skipped"
	}
	var left []string
	if res.left > 0 || arts.left == 0 && !arts.unlisted {
		left = append(left, fmt.Sprintf("%d left", res.left))
	}
	if arts.left > 0 {
		left = append(left, plural(arts.left, "artifact")+" left")
	}
	if arts.unlisted {
		left = append(left, "the run's artifacts not listed")
	}
	if runs > 0 {
		left = append(left, plural(runs, "run")+" not reached")
	}
	if replace {
		next = "-replace fetches every job again, so name fewer at a time"
	}
	fmt.Fprintf(w, "loghorn: GitHub's API rate limit is used up; stored %s, %s. Import again after it resets (gh api rate_limit shows when); %s.\n",
		stored, strings.Join(left, ", and "), next)
}

// continueHint ends the -gh-max-mb warning of a stored import: importing
// again goes on where it stopped, but with -replace, which skips nothing, it
// would stop at the same place.
func continueHint(replace bool) string {
	if replace {
		return "; -replace starts over each time, so importing again needs a higher limit or fewer jobs"
	}
	return "; import again to continue"
}

// storeSince stores every job of the completed runs -gh-since lists. It
// downloads them newest first, so that -gh-max-mb (which bounds the whole
// window) is spent on the newest runs, and stores them oldest first, so that
// the store numbers them in time order. Jobs serve has are skipped. A run not
// reached when -gh-max-mb is full is not read, not even its jobs listed, and
// importing again continues with it. GitHub's rate limit, or an error, ends
// the downloading; what was downloaded before it is stored.
func storeSince(o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv) int {
	repo := sinceRepo(o.src.value)
	runs := sinceRuns(o, repo, "", env.stderr)
	since := o.since.UTC().Format(time.RFC3339)
	if len(runs) == 0 {
		fmt.Fprintln(env.stderr, "loghorn: no completed run since", since)
		return 0
	}
	dir, done, err := importTempDir()
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return 1
	}
	defer done()
	ix, err := artifactIndex(o, path)
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return 1
	}
	budget := o.gh.budget
	var fetched []fetchedRun
	var fetchErr error
	limited := false
	unreadRuns, notReached := 0, 0
	for i, r := range runs {
		if budget.full() {
			unreadRuns = len(runs) - i
			break
		}
		run := ghjob.RunRef{Repo: repo, Run: strconv.FormatInt(r.ID, 10)}
		jobs, err := windowJobs(run, env.stderr)
		if errors.Is(err, ghjob.ErrRateLimited) {
			limited, notReached = true, len(runs)-i
			break
		}
		if len(jobs) == 0 {
			continue
		}
		if repo == "" {
			repo = repoOf(run, jobs) // the current repository's name, for the app
		}
		f, err := fetchGHRun(run, jobs, 0, true, ix, o, path, sess, cfg, env, dir)
		f.created = r.CreatedAt
		fetched = append(fetched, f)
		if errors.Is(err, errRateLimit) {
			limited, notReached = true, len(runs)-i-1
			break
		}
		if err != nil {
			fetchErr = err
			break
		}
	}
	// Oldest first; runs created in the same second by ID (decimal, so the
	// shorter is the smaller).
	slices.SortFunc(fetched, func(a, b fetchedRun) int {
		return cmp.Or(cmp.Compare(a.created, b.created), cmp.Compare(len(a.run.Run), len(b.run.Run)), cmp.Compare(a.run.Run, b.run.Run))
	})
	var tot runStored
	var rep replacing
	stored := 0
	for _, f := range fetched {
		res, err := sendGHRun(f, path, cfg, &rep, env.stderr)
		tot.add(res)
		if res.any() {
			stored++
		}
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", errors.Join(err, rep.finish(path, env.stderr)))
			return 1
		}
	}
	if err := rep.finish(path, env.stderr); err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return 1
	}
	fmt.Fprint(env.stderr, expiredLine(tot.artifacts.expired))
	if limited {
		rateLimitStop(env.stderr, tot, notReached, o.replace)
		return 1
	}
	if fetchErr != nil {
		fmt.Fprintln(env.stderr, "loghorn:", fetchErr)
		return 1
	}
	fmt.Fprint(env.stderr, limitWarning(tot.unread, unreadRuns, budget, continueHint(o.replace)))
	what := plural(tot.stored, "job")
	if tot.artifacts.stored > 0 {
		what += " and " + plural(tot.artifacts.stored, "artifact")
	}
	s := fmt.Sprintf("loghorn: stored %s of %s since %s", what, plural(stored, "run"), since)
	if tot.bytes > 0 {
		s += " (" + byteSize(tot.bytes) + ")"
	}
	if tot.again > 0 {
		s += fmt.Sprintf("; replaced %d already stored", tot.again)
	}
	if tot.skipped > 0 {
		s += fmt.Sprintf("; %d already stored", tot.skipped)
	}
	if tot.artifacts.skipped > 0 {
		s += "; " + plural(tot.artifacts.skipped, "artifact") + " already stored"
	}
	if tot.running > 0 {
		s += fmt.Sprintf("; %d still running, not imported", tot.running)
	}
	s += dupClause(tot.dups)
	fmt.Fprintln(env.stderr, s)
	if tot.any() {
		fmt.Fprintf(env.stderr, "loghorn: stored as test data in app %s (add -tests to query them); web view at %s\n",
			importApp(o.app, o.src, repo), testsLink(sess.WebURL()))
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
	if a := r.artifacts; a.stored > 0 {
		s += fmt.Sprintf(" and %s (%s, %s)", plural(a.stored, "artifact"), count(a.logs, "log"), count(a.spans, "span"))
	}
	if r.again > 0 {
		s += fmt.Sprintf("; replaced %d already stored", r.again)
	}
	if r.skipped > 0 {
		s += fmt.Sprintf("; %d already stored", r.skipped)
	}
	if r.artifacts.skipped > 0 {
		s += "; " + plural(r.artifacts.skipped, "artifact") + " already stored"
	}
	if r.running > 0 {
		s += fmt.Sprintf("; %d still running, not imported", r.running)
	}
	return s + dupClause(r.dups)
}

// dupClause ends a summary with the job-log lines left to an artifact's copy;
// "" for none.
func dupClause(n int) string {
	if n == 0 {
		return ""
	}
	return "; " + count(n, "job-log line") + " also in an artifact, not stored twice"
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
// not 0, the one job to store) and, unless ix is nil, its artifacts in the
// serve at path: fetchGHRun, then sendGHRun. The error is a failed dedup
// check, GitHub's rate limit (errRateLimit, with left set; the jobs downloaded
// before it are stored), a log that can't be fetched or kept, or a broken
// request.
func storeGHRun(run ghjob.RunRef, jobs []ghjob.Job, only int64, withRoot bool, ix *importIndex, o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv) (runStored, error) {
	dir, done, err := importTempDir()
	if err != nil {
		return runStored{}, err
	}
	defer done()
	f, fetchErr := fetchGHRun(run, jobs, only, withRoot, ix, o, path, sess, cfg, env, dir)
	if fetchErr != nil && !errors.Is(fetchErr, errRateLimit) {
		return f.res, fetchErr
	}
	var rep replacing
	res, err := sendGHRun(f, path, cfg, &rep, env.stderr)
	if err := errors.Join(err, rep.finish(path, env.stderr)); err != nil {
		return res, err
	}
	return res, fetchErr
}

// importTempDir makes the folder a stored GitHub import downloads job logs
// to. The folder goes when the command ends, whatever the outcome: done
// removes it, and a SIGINT, SIGTERM or SIGHUP before done removes it and
// exits with the signal's status (128+N), as the signal's default would.
func importTempDir() (dir string, done func(), err error) {
	dir, err = os.MkdirTemp("", "loghorn-import-")
	if err != nil {
		return "", nil, err
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	stop := make(chan struct{})
	go func() {
		select {
		case sig := <-sigs:
			_ = os.RemoveAll(dir)
			os.Exit(128 + signalNumber(sig))
		case <-stop:
		}
	}()
	var once sync.Once
	return dir, func() {
		once.Do(func() {
			signal.Stop(sigs)
			close(stop)
			_ = os.RemoveAll(dir)
		})
	}, nil
}

// fetchGHRun downloads what storing run takes, writing each job's log to dir:
// one request per job, its log's records then its spans, the job span last,
// which is the job's dedup marker. Jobs whose marker serve already has are
// skipped before any log is fetched, or with -replace fetched as well (a log
// GitHub no longer has leaves the stored copy alone). The run's root span is
// a request of its own, once every job of the run has completed and when
// serve lacks it or -replace is given. The artifacts come last, after every
// job log, unless ix (what serve has of them) is nil. The run returned holds
// what was downloaded before an error.
func fetchGHRun(run ghjob.RunRef, jobs []ghjob.Job, only int64, withRoot bool, ix *importIndex, o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv, dir string) (fetchedRun, error) {
	f := fetchedRun{run: run}
	res := &f.res
	repo := repoOf(run, jobs)
	app := importApp(o.app, o.src, repo)
	topts := ghtrace.Options{Host: run.Host, Repo: run.Repo, Service: app}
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
			return f, errors.New("can't check which jobs are stored (the jobs have no times); not importing, so as not to store them twice")
		}
		list := make([]string, 0, len(ids))
		for id := range ids {
			list = append(list, id)
		}
		var err error
		if stored, err = storedSpanIDs(path, list, from.Add(-time.Hour), to.Add(time.Hour)); err != nil {
			return f, fmt.Errorf("can't check which jobs are stored (%v); not importing, so as not to store them twice", err)
		}
	}

	var todo []ghjob.Job
	for _, j := range in {
		if stored[ghtrace.JobSpanID(repo, j.ID)] && !o.replace {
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
			return f, errRateLimit
		}
		if err != nil && only != 0 {
			// The one job asked for: nothing to go on with, and no root
			// stored for a job that isn't.
			return f, fmt.Errorf("can't fetch job %d's log (%v); nothing imported", j.ID, err)
		}
		if err != nil {
			warnSkip(env.stderr, j, err)
			continue
		}
		l := ghLog{name: ghjob.CleanText(j.Name), id: strconv.FormatInt(j.ID, 10), failed: j.Failed(), attrs: jobAttrs(run.Host, repo, j)}
		fmt.Fprintf(env.stderr, "loghorn: job %s %q (%s)\n", l.id, l.name, byteSize(len(data)))
		log := ghtrace.ReadLog(data)
		spans := ghtrace.JobSpans(jobs, j, &log, topts)
		p := pendingJob{h: importHeader(app, otlp.NewRunID(time.Now()), cfg.Input, l.attrs), spans: spans, jobID: j.ID, bytes: len(data),
			spanID: ghtrace.JobSpanID(repo, j.ID), again: stored[ghtrace.JobSpanID(repo, j.ID)]}
		if entries := ghLogData(data, &l); len(entries) > 0 {
			p.logPath = filepath.Join(dir, l.id+".log")
			if err := os.WriteFile(p.logPath, entries, 0o600); err != nil {
				return f, fmt.Errorf("can't keep job %d's log: %v", j.ID, err)
			}
		}
		f.jobs = append(f.jobs, p)
	}
	if rootOK && withRoot && (!stored[rootID] || o.replace) {
		f.root = &pendingJob{h: importHeader(app, otlp.NewRunID(time.Now()), cfg.Input, runAttrs(run.Host, repo, jobs)), spans: [][]byte{root}, spanID: rootID, again: stored[rootID]}
	}
	if ix != nil {
		f.from = artifactSource{app: app, fill: runAttrs(run.Host, repo, jobs), skip: ix.local}
		if o.replace {
			// Skip nothing: the earlier copy is deleted, so a capture left out
			// because a folder import names its run ID could be lost.
			f.from.skip = nil
		}
		var err error
		f.artifacts, res.artifacts, err = fetchArtifacts(run, *ix, o, dir, env.stderr)
		if err != nil {
			return f, err
		}
	}
	return f, nil
}

// sendGHRun stores a fetched run in the serve at path, its artifacts, its jobs
// in order and then its root, and returns f.res with what was stored added.
// rep notes what was stored, for the caller to finish.
func sendGHRun(f fetchedRun, path string, cfg config.Config, rep *replacing, stderr io.Writer) (runStored, error) {
	res := f.res
	var dup dupKeys // what the run's stored artifacts hold
	for _, a := range f.artifacts {
		s, err := sendArtifact(path, f.run, a, f.from, cfg, &res.artifacts, &dup, stderr)
		if err != nil {
			return res, err
		}
		rep.sentArtifact(a, s.FirstID)
	}
	for _, p := range f.jobs {
		var log []byte
		if p.logPath != "" {
			var err error
			if log, err = os.ReadFile(p.logPath); err != nil {
				return res, fmt.Errorf("can't read back job %d's log: %v", p.jobID, err)
			}
		}
		log, dropped := dup.filter(log, cfg.Input)
		r, forged, err := storeJob(path, p.h, log, p.spans, cfg)
		if forged > 0 {
			fmt.Fprintf(stderr, "loghorn: warning: %s of job %d's log claimed to be loghorn's own import records; not stored\n", plural(forged, "line"), p.jobID)
		}
		if err != nil {
			return res, storeFailure(fmt.Sprintf("job %d", p.jobID), err)
		}
		rep.sent(p, r.FirstID)
		if p.again {
			res.again++
		}
		res.stored++
		res.records += r.Records
		res.spans += r.Spans
		res.bytes += p.bytes
		res.dups += dropped
	}
	if f.root != nil {
		r, _, err := storeJob(path, f.root.h, nil, f.root.spans, cfg)
		if err != nil {
			if errors.Is(err, shipper.ErrRefused) {
				return res, err
			}
			return res, fmt.Errorf("serve stopped answering while storing run %s's root span (%v); importing again stores it", f.run.Run, err)
		}
		rep.sent(*f.root, r.FirstID)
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
// committed them. A log line in the form of an import record, which would say
// that an artifact is stored, is left out and counted in forged.
func storeJob(path string, h sock.ImportHeader, log []byte, spans [][]byte, cfg config.Config) (res sock.ImportResult, forged int, err error) {
	stream, err := shipper.Import(path, h)
	if err != nil {
		return sock.ImportResult{}, 0, err
	}
	var sendErr error
	if len(log) > 0 {
		parser := adapter.New(cfg.Input)
		rec := recorder.New(recorder.Options{Input: cfg.Input, Sink: func(line []byte) {
			switch {
			case claimsImport(line, parser, cfg.Input):
				forged++
			case sendErr == nil:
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
		return sock.ImportResult{}, forged, sendErr
	}
	res, err = stream.Close()
	return res, forged, err
}

// claimsImport reports whether serve would store line under the scope of
// import's own records.
func claimsImport(line []byte, parser *adapter.Parser, in config.Input) bool {
	// Parsing costs, so only lines that can hold the name: as it is, or with
	// letters as \u escapes.
	if !bytes.Contains(line, []byte(duckstore.ImportScope)) && !bytes.Contains(line, []byte(`\u`)) {
		return false
	}
	r, ok := record.Normalize(parser.ParseLine(line), in)
	return ok && r.Fields["otel.scope.name"] == duckstore.ImportScope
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
		return sqlRefusal(resp)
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

// sqlRefusal is the error an /api/sql answer with an error status gives.
func sqlRefusal(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		return errors.New(e.Error)
	}
	return fmt.Errorf("serve answered %s: %s", resp.Status, strings.TrimSpace(string(b)))
}
