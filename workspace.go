package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/sock"
)

// gitInfo is the git checkout a run starts in. A field is empty when git
// can't tell it (no origin remote, a detached HEAD, no commit yet).
type gitInfo struct{ Root, Repo, Branch, Commit string }

// gitTimeout bounds each git command readGit runs, so a hung git can't hold
// up the child's start.
const gitTimeout = 2 * time.Second

// readGit reads the checkout holding dir. It is false outside a work tree or
// when git isn't installed. In a linked worktree it reads that worktree's
// root and branch. Repo is origin's URL as record.RepoURL stores it, without
// credentials.
func readGit(dir string) (gitInfo, bool) {
	out := func(args ...string) (string, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		// A git hook's GIT_DIR or GIT_WORK_TREE would name its repo, not dir's.
		cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
			return strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "GIT_WORK_TREE=")
		})
		// A child that keeps stdout open (an fsmonitor helper) must not
		// hold Output past the timeout.
		cmd.WaitDelay = time.Second
		b, err := cmd.Output()
		s := strings.TrimSpace(string(b))
		return s, err == nil && s != ""
	}
	root, ok := out("rev-parse", "--show-toplevel")
	if !ok {
		return gitInfo{}, false
	}
	// Git for Windows prints the root with forward slashes.
	g := gitInfo{Root: filepath.FromSlash(root)}
	if repo, ok := out("remote", "get-url", "origin"); ok {
		g.Repo = record.RepoURL(repo)
	}
	g.Branch, _ = out("branch", "--show-current")
	g.Commit, _ = out("rev-parse", "HEAD")
	return g, true
}

// runIdentity is the identity run stamps on its child, its captured lines and
// its run resource: host.name, then the checkout's repo URL, branch and
// commit when known, then service.namespace. A key the child's
// OTEL_RESOURCE_ATTRIBUTES sets takes the user's value instead (an empty one
// drops it), as ChildEnv leaves it in the child's environment, so the
// captured lines land in the same app and workspace as the child's OTLP.
func runIdentity(environ []string, host string, g gitInfo, inGit bool) []otlp.ResourceAttr {
	var res string
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, "OTEL_RESOURCE_ATTRIBUTES="); ok {
			res = v // the last one wins, as in a process's environment
		}
	}
	user := otlp.ParseResourceAttrs(res)
	if !inGit {
		g = gitInfo{}
	}
	var out []otlp.ResourceAttr
	add := func(k, v string) {
		if u, ok := user[k]; ok {
			v = u
		}
		if v != "" {
			out = append(out, otlp.ResourceAttr{Key: k, Value: v})
		}
	}
	add(record.AttrHost, host)
	add(record.AttrRepo, g.Repo)
	add(record.AttrBranch, g.Branch)
	add(record.AttrCommit, g.Commit)
	add("service.namespace", "")
	return out
}

// attrMap is attrs as a map, for incoming.Meta and the recorder.
func attrMap(attrs []otlp.ResourceAttr) map[string]string {
	if len(attrs) == 0 {
		return nil
	}
	m := make(map[string]string, len(attrs))
	for _, a := range attrs {
		m[a.Key] = a.Value
	}
	return m
}

// located is /api/focus/locate's answer: where a checkout's records are, and
// the page URL (host-less) that opens them. Candidates are the other
// workspaces of the repo, as serve reports them.
type located struct {
	Step       string            `json:"step"`
	App        string            `json:"app"`
	Focus      query.Focus       `json:"focus"`
	Candidates []json.RawMessage `json:"candidates"`
	URL        string            `json:"url"`
}

// locateTimeout bounds a locate request.
const locateTimeout = 10 * time.Second

// repoFocus asks serve (at base, through client) which focus opens the
// checkout holding cwd: the checkout's repo and branch (its commit when
// detached) on serve's host, with the checkout's directory name as the app.
// The match is among the records of the mode: test processes' when tests is
// set, app ones otherwise. It is false, with no request, when cwd is not in
// git.
func repoFocus(client *http.Client, base string, sess sock.Session, cwd string, tests bool) (located, gitInfo, bool, error) {
	g, ok := readGit(cwd)
	if !ok {
		return located{}, gitInfo{}, false, nil
	}
	v := url.Values{}
	if g.Repo != "" {
		v.Set("repo", g.Repo)
	}
	if g.Branch != "" {
		v.Set("branch", g.Branch)
	} else if g.Commit != "" {
		v.Set("commit", g.Commit)
	}
	if sess.Host != "" {
		v.Set("host", sess.Host)
	}
	v.Set("app", filepath.Base(g.Root))
	if tests {
		v.Set("tests", "1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), locateTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/focus/locate?"+v.Encode(), nil)
	if err != nil {
		return located{}, g, true, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return located{}, g, true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		return located{}, g, true, fmt.Errorf("locate answered %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	var l located
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&l); err != nil {
		return located{}, g, true, fmt.Errorf("locate: %w", err)
	}
	l.Focus.App = l.App
	l.Focus.Tests = tests
	return l, g, true, nil
}

// defaultBranch is the base branch of the repo at root: origin's HEAD
// (refs/remotes/origin/HEAD, without "origin/"), else "main".
func defaultBranch(root string) string {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", root, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "GIT_WORK_TREE=")
	})
	cmd.WaitDelay = time.Second
	b, err := cmd.Output()
	if err != nil {
		return "main"
	}
	if s := strings.TrimPrefix(strings.TrimSpace(string(b)), "origin/"); s != "" {
		return s
	}
	return "main"
}
