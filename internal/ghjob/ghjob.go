// Package ghjob fetches the log of one finished GitHub Actions job through
// the GitHub CLI (gh), so loghorn can replay it under -gh-job.
//
// A job ID alone is enough: GitHub serves a job's log by job ID, and the job's
// own record names the run it belongs to, so the run number is looked up
// rather than asked for. gh supplies the authentication, and with no
// repository given it picks the one the current directory's git remotes
// point at, exactly as `gh run view` does.
package ghjob

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode"
)

// Ref names one Actions job.
type Ref struct {
	// Host is the GitHub host, empty for gh's default (github.com).
	Host string
	// Repo is "owner/name", empty for the repository of the current directory.
	Repo string
	// Job is the numeric job ID.
	Job string
}

// RunRef names one Actions workflow run.
type RunRef struct {
	Host, Repo string // as in Ref
	Run        string // the numeric run ID
}

// JobRef names one of the run's jobs.
func (r RunRef) JobRef(id int64) Ref {
	return Ref{Host: r.Host, Repo: r.Repo, Job: strconv.FormatInt(id, 10)}
}

// Job is what GitHub records about a job, as much as loghorn shows.
type Job struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Workflow   string `json:"workflow_name"`
	RunID      int64  `json:"run_id"`
	Branch     string `json:"head_branch"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	HTMLURL    string `json:"html_url"`
	// RunAttempt counts re-runs of the run, from 1; 0 when GitHub omits it.
	RunAttempt  int64  `json:"run_attempt"`
	HeadSHA     string `json:"head_sha"`     // the run's head commit; "" when GitHub omits it
	StartedAt   string `json:"started_at"`   // RFC 3339, "" before the job starts
	CompletedAt string `json:"completed_at"` // RFC 3339, "" until it ends
	Steps       []Step `json:"steps"`
}

// Step is one step of a job, as the jobs API lists it.
type Step struct {
	Number      int64  `json:"number"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
}

// sanitize drops control characters from every text field. Job and workflow
// names are chosen by whoever writes the workflow — on a public repository,
// anyone opening a pull request — and are printed straight to the terminal,
// so an escape sequence in one could otherwise drive it.
func (j *Job) sanitize() {
	for _, f := range []*string{&j.Name, &j.Workflow, &j.Branch, &j.Status, &j.Conclusion, &j.HTMLURL, &j.StartedAt, &j.CompletedAt} {
		*f = CleanText(*f)
	}
	for i := range j.Steps {
		st := &j.Steps[i]
		for _, f := range []*string{&st.Name, &st.Status, &st.Conclusion, &st.StartedAt, &st.CompletedAt} {
			*f = CleanText(*f)
		}
	}
}

// stripControl removes C0, DEL and C1 control characters, ESC among them.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || isBidiControl(r) {
			return -1
		}
		return r
	}, s)
}

// isBidiControl reports the invisible marks that reorder text for display
// (U+202E RIGHT-TO-LEFT OVERRIDE and kin). They can't drive a terminal, but
// they can make a printed job name or log line read as something else.
func isBidiControl(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069)
}

// Repo is the job's "owner/name", read from its page URL, or "" if that
// URL has an unexpected shape.
func (j Job) Repo() string {
	u, err := url.Parse(j.HTMLURL)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

// VCS is the identity (vcs.*) of the commit j ran on, which every record of
// the job carries, its log lines and its spans alike: the page shows one
// worktree (repository and branch) at a time, so a record without it is
// hidden from the rest of its run. repo is "owner/name" ("" leaves the URL
// out) and host its server ("" is github.com); what GitHub omits is left out.
func (j Job) VCS(host, repo string) map[string]string {
	m := map[string]string{}
	if repo != "" {
		if host == "" {
			host = "github.com"
		}
		m["vcs.repository.url.full"] = "https://" + host + "/" + repo
	}
	if j.Branch != "" {
		m["vcs.ref.head.name"] = CleanText(j.Branch)
	}
	if j.HeadSHA != "" {
		m["vcs.ref.head.revision"] = CleanText(j.HeadSHA)
	}
	return m
}

// Describe is a one-line summary: repo, job, run, workflow and outcome.
func (j Job) Describe(id string) string {
	outcome := j.Outcome()
	s := fmt.Sprintf("job %s %q of run %d", id, j.Name, j.RunID)
	if repo := j.Repo(); repo != "" {
		s = repo + " " + s
	}
	if j.Workflow != "" {
		s += " (" + j.Workflow
		if outcome != "" {
			s += ", " + outcome
		}
		s += ")"
	} else if outcome != "" {
		s += " (" + outcome + ")"
	}
	return s
}

// Outcome is the job's conclusion, or its status while it has none.
func (j Job) Outcome() string {
	if j.Conclusion != "" {
		return j.Conclusion
	}
	return j.Status
}

// Failed reports whether the job ended in failure: a failed step, a timeout,
// or a run that never started. A cancelled or skipped job is not a failure.
func (j Job) Failed() bool {
	switch j.Conclusion {
	case "failure", "timed_out", "startup_failure":
		return true
	}
	return false
}

// FirstFailed is the index of the first failed job, or 0 when none failed,
// the job -gh-run shows: the one most likely wanted.
func FirstFailed(jobs []Job) int {
	for i, j := range jobs {
		if j.Failed() {
			return i
		}
	}
	return 0
}

// Parse reads -gh-job's value: a bare job ID, or a job's page URL such as
// https://github.com/owner/repo/actions/runs/123/job/456, which also names
// the repository (and host). The run ID in a URL is not needed and not used.
func Parse(s string) (Ref, error) {
	s = strings.TrimSpace(s)
	if isID(s) {
		return Ref{Job: s}, nil
	}
	u, err := url.Parse(s)
	if err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
		// owner/repo/actions/runs/<run>/job/<job> — "jobs" is accepted too, as
		// the API spells it.
		p := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(p) == 7 && p[2] == "actions" && p[3] == "runs" && (p[5] == "job" || p[5] == "jobs") && isID(p[6]) {
			host := u.Host
			if host == "github.com" || host == "www.github.com" {
				host = ""
			}
			return Ref{Host: host, Repo: p[0] + "/" + p[1], Job: p[6]}, nil
		}
	}
	return Ref{}, fmt.Errorf("-gh-job wants a job ID or a job URL (…/actions/runs/<run>/job/<job>), not %q", s)
}

// ParseRun reads -gh-run's value: a bare run ID, or a run's page URL such as
// https://github.com/owner/repo/actions/runs/123 — a job URL within the run
// (…/runs/123/job/456) is accepted too, and names the same run.
func ParseRun(s string) (RunRef, error) {
	s = strings.TrimSpace(s)
	if isID(s) {
		return RunRef{Run: s}, nil
	}
	u, err := url.Parse(s)
	if err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
		p := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(p) >= 5 && p[2] == "actions" && p[3] == "runs" && isID(p[4]) {
			host := u.Host
			if host == "github.com" || host == "www.github.com" {
				host = ""
			}
			return RunRef{Host: host, Repo: p[0] + "/" + p[1], Run: p[4]}, nil
		}
	}
	return RunRef{}, fmt.Errorf("-gh-run wants a run ID or a run URL (…/actions/runs/<run>), not %q", s)
}

func isID(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}

// runGH runs gh with args and returns its stdout. A variable so tests can
// stand in for gh.
var runGH = func(args ...string) ([]byte, error) {
	out, err := exec.Command("gh", args...).Output()
	if err != nil {
		var exit *exec.ExitError
		var stderr []byte
		if errors.As(err, &exit) {
			stderr = exit.Stderr
		}
		return nil, ghError(args, err, stderr)
	}
	return out, nil
}

// ghError words a failure to run gh, for runGH and streamGH.
func ghError(args []string, err error, stderr []byte) error {
	if errors.Is(err, exec.ErrNotFound) {
		return errors.New("-gh-job and -gh-run need the GitHub CLI (gh) on PATH: https://cli.github.com")
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		msg := strings.TrimSpace(string(stderr))
		if msg == "" {
			msg = exit.Error()
		}
		return fmt.Errorf("gh %s: %s", strings.Join(args, " "), msg)
	}
	return err
}

// bom is the UTF-8 byte order mark GitHub starts every job log with.
var bom = []byte("\xef\xbb\xbf")

// allowEscapes is the gh api flag that lets a response with terminal escape
// sequences through; gh names it in the error when it refuses one.
const allowEscapes = "--allow-escape-sequences"

// escapesNeeded is set once gh has refused a log for its escape sequences.
var escapesNeeded atomic.Bool

// api runs `gh api` against host (empty for gh's default); rest is extra
// flags, then the path.
func api(host string, rest ...string) ([]byte, error) {
	out, err := runGH(apiArgs(host, rest...)...)
	if err != nil {
		return nil, limitError(err)
	}
	return out, nil
}

// apiArgs are gh's arguments for `gh api` against host.
func apiArgs(host string, rest ...string) []string {
	args := []string{"api"}
	if host != "" {
		args = append(args, "--hostname", host)
	}
	return append(args, rest...)
}

// limitError wraps a gh failure that is GitHub's rate limit in ErrRateLimited.
func limitError(err error) error {
	if err != nil && rateLimited(err.Error()) {
		return fmt.Errorf("%w: %v", ErrRateLimited, err)
	}
	return err
}

// repoPath is "repos/<owner>/<name>", or gh's placeholders for the current
// directory's repository when repo is empty.
func repoPath(repo string) string {
	if repo == "" {
		return "repos/{owner}/{repo}"
	}
	return "repos/" + repo
}

// ErrJobListCut comes with the jobs Jobs did list when the run has more than
// maxJobPages pages of them; the caller can warn and go on.
var ErrJobListCut = fmt.Errorf("the job list stops at %d jobs", maxJobPages*100)

// Jobs lists the jobs of a run's latest attempt, sorted by name so matrix
// legs like "integration (1)…(4)" sit together in order. A job listed on two
// pages (one added to a running run between reads) is kept once. Past
// maxJobPages pages it returns what it has with ErrJobListCut.
func Jobs(r RunRef) ([]Job, error) {
	// 100 is the API's page maximum, so a large matrix run takes several
	// pages; total_count says when every job is in.
	var jobs []Job
	seen := map[int64]bool{}
	cut := false
	for page := 1; ; page++ {
		if page > maxJobPages {
			cut = true
			break
		}
		body, err := api(r.Host, fmt.Sprintf("%s/actions/runs/%s/jobs?per_page=100&page=%d", repoPath(r.Repo), r.Run, page))
		if err != nil {
			return nil, err
		}
		var p struct {
			Total int   `json:"total_count"`
			Jobs  []Job `json:"jobs"`
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return nil, fmt.Errorf("reading the jobs of run %s: %w", r.Run, err)
		}
		for _, j := range p.Jobs {
			if !seen[j.ID] {
				seen[j.ID] = true
				jobs = append(jobs, j)
			}
		}
		if len(p.Jobs) == 0 || len(jobs) >= p.Total {
			break
		}
	}
	if len(jobs) == 0 {
		return nil, fmt.Errorf("run %s has no jobs", r.Run)
	}
	for i := range jobs {
		jobs[i].sanitize()
	}
	sort.SliceStable(jobs, func(i, k int) bool { return jobs[i].Name < jobs[k].Name })
	if cut {
		return jobs, ErrJobListCut
	}
	return jobs, nil
}

// maxJobPages bounds the job list at 1,000 jobs, so a wrong total_count
// can't keep it fetching.
const maxJobPages = 10

// Fetch looks the job up and downloads its whole log. Both calls go through
// gh, so a missing gh, a failed login or an unknown job is an error here,
// before anything is shown.
func Fetch(r Ref) (Job, []byte, error) {
	job, err := LookUp(r)
	if err != nil {
		return Job{}, nil, err
	}
	logs, err := FetchLog(r)
	return job, logs, err
}

// LookUp reads the job's record without its log.
func LookUp(r Ref) (Job, error) {
	meta, err := api(r.Host, repoPath(r.Repo)+"/actions/jobs/"+r.Job)
	if err != nil {
		return Job{}, err
	}
	var job Job
	if err := json.Unmarshal(meta, &job); err != nil {
		return Job{}, fmt.Errorf("reading job %s: %w", r.Job, err)
	}
	job.sanitize()
	return job, nil
}

// FetchLog downloads a job's whole log without looking the job up, for a
// caller that already has its record (from Jobs, say).
func FetchLog(r Ref) ([]byte, error) {
	path := repoPath(r.Repo) + "/actions/jobs/" + r.Job + "/logs"
	// Newer gh refuses to print a response holding terminal escape
	// sequences, which nearly every CI log does, unless told to; older gh
	// doesn't know the flag, so it is passed only once gh has asked for it,
	// and from then on (a refusal costs a whole download). The log is
	// cleaned (CleanLog) before anything shows it.
	if escapesNeeded.Load() {
		logs, err := api(r.Host, allowEscapes, path)
		if err != nil {
			return nil, err
		}
		return bytes.TrimPrefix(logs, bom), nil
	}
	logs, err := api(r.Host, path)
	if err != nil && strings.Contains(err.Error(), allowEscapes) {
		escapesNeeded.Store(true)
		logs, err = api(r.Host, allowEscapes, path)
	}
	if err != nil {
		return nil, err
	}
	return bytes.TrimPrefix(logs, bom), nil
}
