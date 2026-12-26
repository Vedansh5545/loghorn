package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/identity"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
)

const hereUsage = `Usage: loghorn here [-json] [-tests]

Show the focus that 'loghorn ui' and 'loghorn query' use in this directory:
the git checkout, its app, environment and worktree, how it matched, the
other worktrees of the app in that environment, and the page's URL. -json
prints the same as one JSON object. -tests shows the test-mode focus (see
'loghorn help tests'). Exits 1 when serve isn't running; it never starts
serve.
`

func cmdHere(args []string, env cliEnv) int {
	fs := newFlagSet("here", hereUsage, env)
	asJSON := fs.Bool("json", false, "print JSON instead of text")
	tests := fs.Bool("tests", false, "the test-mode focus (see 'loghorn help tests')")
	pos, code, ok := parseCmd(fs, args, true)
	if !ok {
		return code
	}
	if len(pos) > 0 {
		return usageError(env, "here takes no arguments")
	}
	cwd, _ := os.Getwd()
	return runHere(*asJSON, *tests, env, cwd)
}

// hereCandidate is one of locate's candidates, as the text view reads it.
type hereCandidate struct {
	Repo   *string   `json:"repo"`
	Branch *string   `json:"branch"`
	Last   time.Time `json:"last"`
}

// runHere prints the focus for cwd against serve's socket, the test-mode
// one when tests is set.
func runHere(asJSON, tests bool, env cliEnv, cwd string) int {
	path := sock.DefaultPath()
	sess, err := sock.Probe(path)
	if err != nil {
		if errors.Is(err, sock.ErrNotRunning) {
			fmt.Fprintln(env.stderr, "loghorn: "+downMessage(path))
		} else {
			fmt.Fprintf(env.stderr, "loghorn: serve on %s: %v\n", path, err)
		}
		return 1
	}
	client, base := sock.Client(path), "http://loghorn"
	u := sess.WebURL()
	var (
		l     located
		g     identity.Git
		inGit bool
	)
	if cwd != "" {
		l, g, inGit, err = repoFocus(client, base, sess, cwd, tests)
		if err != nil {
			fmt.Fprintf(env.stderr, "loghorn: can't place %s on its checkout: %v\n", cwd, err)
			return 1
		}
	}
	var cands []hereCandidate
	if inGit {
		u += strings.TrimPrefix(l.URL, "/")
		for _, raw := range l.Candidates {
			var c hereCandidate
			if json.Unmarshal(raw, &c) == nil {
				cands = append(cands, c)
			}
		}
	}
	if tests && !inGit {
		u += "?mode=tests"
	}
	if asJSON {
		return hereJSON(env, g, inGit, tests, l, u)
	}
	hereText(env, g, inGit, tests, l, cands, u, time.Now())
	return 0
}

func hereJSON(env cliEnv, g identity.Git, inGit, tests bool, l located, u string) int {
	out := map[string]any{
		"git": nil, "app": nil, "env": nil, "match": map[string]any{"step": nil, "app": nil},
		"focus": nil, "others": []json.RawMessage{}, "url": u, "tests": tests,
	}
	if inGit {
		out["git"] = map[string]any{
			"root": g.Root, "repo": nilIfEmpty(g.Repo), "branch": nilIfEmpty(g.Branch), "commit": nilIfEmpty(g.Commit),
		}
		out["match"] = map[string]any{"step": l.Step, "app": l.App}
		out["focus"] = l.Focus
		out["app"] = l.App
		out["env"] = l.Focus.Constraints[query.FacetEnv]
		if l.Candidates != nil {
			out["others"] = l.Candidates
		}
	}
	enc := json.NewEncoder(env.stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		fmt.Fprintf(env.stderr, "loghorn: %v\n", err)
		return 1
	}
	return 0
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func hereText(env cliEnv, g identity.Git, inGit, tests bool, l located, cands []hereCandidate, u string, now time.Time) {
	w := env.stdout
	line := func(label, format string, a ...any) {
		fmt.Fprintf(w, "%-9s%s\n", label, fmt.Sprintf(format, a...))
	}
	short := func(s string) string {
		if len(s) > 7 {
			return s[:7]
		}
		return s
	}
	if !inGit {
		line("git", "not in a git repo")
	} else {
		repo := g.Repo
		if repo == "" {
			repo = "(no origin)"
		}
		branch := g.Branch
		if branch == "" {
			branch = "(detached)"
		}
		line("git", "repo   %s", repo)
		line("", "branch %s", branch)
		line("", "commit %s (HEAD)", short(g.Commit))
	}
	if !inGit {
		if tests {
			line("focus", "default: most recently active test environment, all branches (tests)")
		} else {
			line("focus", "default: most recently active environment, all branches")
		}
		line("url", "%s", u)
		return
	}
	if tests {
		line("app", "%s (tests)", l.App)
	} else {
		line("app", "%s", l.App)
	}
	line("env", "%s", ptrOr(l.Focus.Constraints[query.FacetEnv], "(any)"))
	if b := l.Focus.Constraints[query.FacetBranch]; b != nil && *b != "" {
		line("worktree", "%s · %s", *b, repoName(l.Focus.Constraints[query.FacetRepo]))
	} else {
		line("worktree", "(no worktree)")
	}
	line("match", "%s", stepWords(l, g))
	for _, c := range cands {
		line("others", "%s · %s (active %s ago)", ptrOr(c.Branch, "(no branch)"), repoName(c.Repo), ago(now.Sub(c.Last)))
	}
	line("url", "%s", u)
}

// stepWords says how locate matched the checkout.
func stepWords(l located, g identity.Git) string {
	switch l.Step {
	case store.StepRepoBranch:
		return "repo + branch"
	case store.StepBranch:
		return "branch (app sends no repo)"
	case store.StepRepoCommit:
		return "repo + commit"
	case store.StepCommit:
		return "commit (app sends no repo)"
	case store.StepNoBranch:
		return "no branch (app sends no git identity)"
	}
	what := g.Branch
	if what == "" {
		what = g.Commit
		if len(what) > 7 {
			what = what[:7]
		}
	}
	return "nothing from " + what + " yet"
}

// repoName is the short name of a repo URL: its last path element without
// ".git" ("(no repo)" for none).
func repoName(repo *string) string {
	s := strings.TrimSuffix(strings.TrimRight(ptrOr(repo, ""), "/"), ".git")
	if i := strings.LastIndexAny(s, "/:"); i >= 0 {
		s = s[i+1:]
	}
	if s == "" {
		return "(no repo)"
	}
	return s
}

func ptrOr(p *string, def string) string {
	if p == nil || *p == "" {
		return def
	}
	return *p
}

// ago is d as a short age: 40s, 5m, 3h, 2d.
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return strconv.Itoa(max(int(d.Seconds()), 0)) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h"
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d"
}
