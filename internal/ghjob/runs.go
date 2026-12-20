package ghjob

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// RunFilter selects the completed runs Runs lists.
type RunFilter struct {
	Repo, Host string // "" = gh's current repository
	Since      time.Time
	Workflow   string // name, file (*.yml/*.yaml) or numeric ID; "" = all
	Branch     string
}

// Run is what the runs list says about one workflow run.
type Run struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	HeadBranch string `json:"head_branch"`
	HeadSHA    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	CreatedAt  string `json:"created_at"`
	Attempt    int64  `json:"run_attempt"`
}

// ErrRunListCut comes with the runs Runs did list when the window holds more
// than the API will page through; the caller can warn and go on.
var ErrRunListCut = fmt.Errorf("the window holds more than %d runs", maxRunPages*100)

// ErrRateLimited marks a gh failure that is GitHub's rate limit (HTTP 403 or
// 429 with "rate limit" in the message).
var ErrRateLimited = errors.New("GitHub's API rate limit is used up")

// maxRunPages bounds the run list at 1,000 runs: GitHub returns no more for a
// query that uses created, branch or status.
const maxRunPages = 10

var rateLimitStatus = regexp.MustCompile(`\b(403|429)\b`)

// rateLimited reports whether a gh failure message is the rate limit.
func rateLimited(msg string) bool {
	return strings.Contains(strings.ToLower(msg), "rate limit") && rateLimitStatus.MatchString(msg)
}

// RunRef names one of the filter's runs, for Jobs.
func (f RunFilter) RunRef(id int64) RunRef {
	return RunRef{Host: f.Host, Repo: f.Repo, Run: strconv.FormatInt(id, 10)}
}

// Runs lists the completed runs created at or after f.Since, newest first,
// each once by ID. Past 1,000 runs it returns what it has with ErrRunListCut.
func Runs(f RunFilter) ([]Run, error) {
	base := repoPath(f.Repo) + "/actions"
	if f.Workflow == "" {
		base += "/runs"
	} else {
		w, err := f.workflowPath()
		if err != nil {
			return nil, err
		}
		base += "/workflows/" + w + "/runs"
	}
	query := "?created=>=" + f.Since.UTC().Format(time.RFC3339) + "&status=completed&per_page=100&page=%d"
	if f.Branch != "" {
		query += "&branch=" + url.QueryEscape(f.Branch)
	}
	var runs []Run
	seen := map[int64]bool{}
	for page := 1; ; page++ {
		if page > maxRunPages {
			return runs, ErrRunListCut
		}
		body, err := api(f.Host, base+fmt.Sprintf(query, page))
		if err != nil {
			return nil, err
		}
		var p struct {
			Total int   `json:"total_count"`
			Runs  []Run `json:"workflow_runs"`
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return nil, fmt.Errorf("reading the workflow runs: %w", err)
		}
		for _, r := range p.Runs {
			if !seen[r.ID] {
				seen[r.ID] = true
				r.Name = CleanText(r.Name)
				r.HeadBranch = CleanText(r.HeadBranch)
				r.HeadSHA = CleanText(r.HeadSHA)
				r.Status = CleanText(r.Status)
				r.Conclusion = CleanText(r.Conclusion)
				r.CreatedAt = CleanText(r.CreatedAt)
				runs = append(runs, r)
			}
		}
		if len(p.Runs) == 0 || len(runs) >= p.Total {
			return runs, nil
		}
	}
}

// workflowPath is the workflow's ID or file name for the runs URL; a name is
// looked up in the repository's workflows.
func (f RunFilter) workflowPath() (string, error) {
	w := f.Workflow
	lw := strings.ToLower(w)
	if isID(w) || strings.HasSuffix(lw, ".yml") || strings.HasSuffix(lw, ".yaml") {
		return url.PathEscape(w), nil
	}
	body, err := api(f.Host, repoPath(f.Repo)+"/actions/workflows?per_page=100")
	if err != nil {
		return "", err
	}
	var p struct {
		Workflows []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"workflows"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return "", fmt.Errorf("reading the workflows: %w", err)
	}
	var names []string
	for _, x := range p.Workflows {
		if strings.EqualFold(CleanText(x.Name), w) {
			return strconv.FormatInt(x.ID, 10), nil
		}
		names = append(names, CleanText(x.Name))
	}
	sort.Strings(names)
	return "", fmt.Errorf("no workflow named %q; the repository has: %s", w, strings.Join(names, ", "))
}
