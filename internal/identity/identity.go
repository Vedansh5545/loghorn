// Package identity says where a command ran: the host, the git checkout and,
// on GitHub Actions, the workflow run.
package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// Git is the git checkout a run starts in. A field is empty when git
// can't tell it (no origin remote, a detached HEAD, no commit yet).
type Git struct{ Root, Repo, Branch, Commit string }

// gitTimeout bounds each git command ReadGit runs, so a hung git can't hold
// up the child's start.
const gitTimeout = 2 * time.Second

// ReadGit reads the checkout holding dir. It is false outside a work tree or
// when git isn't installed. In a linked worktree it reads that worktree's
// root and branch. Repo is origin's URL as record.RepoURL stores it, without
// credentials.
func ReadGit(dir string) (Git, bool) {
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
		return Git{}, false
	}
	// Git for Windows prints the root with forward slashes.
	g := Git{Root: filepath.FromSlash(root)}
	if repo, ok := out("remote", "get-url", "origin"); ok {
		g.Repo = record.RepoURL(repo)
	}
	g.Branch, _ = out("branch", "--show-current")
	g.Commit, _ = out("rev-parse", "HEAD")
	return g, true
}

// Run is the identity run stamps on its child, its captured lines and
// its run resource: host.name, then the checkout's repo URL, branch and
// commit when known, then service.namespace. A key the child's
// OTEL_RESOURCE_ATTRIBUTES sets takes the user's value instead (an empty one
// drops it), as ChildEnv leaves it in the child's environment, so the
// captured lines land in the same app and workspace as the child's OTLP.
func Run(environ []string, host string, g Git, inGit bool) []otlp.ResourceAttr {
	user := userAttrs(environ)
	if !inGit {
		g = Git{}
	}
	var out []otlp.ResourceAttr
	add := adder(&out, user)
	add(record.AttrHost, host)
	add(record.AttrRepo, g.Repo)
	add(record.AttrBranch, g.Branch)
	add(record.AttrCommit, g.Commit)
	add("service.namespace", "")
	return out
}

// Collect is the identity collect stamps on its child and what it receives:
// Run's, and on GitHub Actions (GITHUB_ACTIONS=true) the branch from GitHub,
// since a CI checkout has a detached HEAD; no commit for a pull request, where
// the checkout is GitHub's temporary merge commit; GitHub's repository when
// git gives none; the workflow run; and a matrix job's values, each as
// github.matrix.<key>. The user's values win, as in Run.
func Collect(environ []string, host string, g Git, inGit bool) []otlp.ResourceAttr {
	env := lastValues(environ)
	if env["GITHUB_ACTIONS"] != "true" {
		return Run(environ, host, g, inGit)
	}
	if !inGit {
		g = Git{}
	}
	g.Branch = env["GITHUB_HEAD_REF"] // set only for a pull request
	if g.Branch != "" {
		g.Commit = ""
	} else if env["GITHUB_REF_TYPE"] == "branch" {
		g.Branch = env["GITHUB_REF_NAME"]
	}
	var repoURL string
	if server, repo := env["GITHUB_SERVER_URL"], env["GITHUB_REPOSITORY"]; server != "" && repo != "" {
		repoURL = record.RepoURL(server + "/" + repo)
	}
	if g.Repo == "" {
		g.Repo = repoURL
	}
	out := Run(environ, host, g, true)
	add := adder(&out, userAttrs(environ))
	add("cicd.pipeline.name", env["GITHUB_WORKFLOW"])
	add("cicd.pipeline.run.id", env["GITHUB_RUN_ID"])
	var runURL string
	if id, attempt := env["GITHUB_RUN_ID"], env["GITHUB_RUN_ATTEMPT"]; repoURL != "" && id != "" && attempt != "" {
		runURL = repoURL + "/actions/runs/" + id + "/attempts/" + attempt
	}
	add("cicd.pipeline.run.url.full", runURL)
	for _, a := range matrixAttrs(env[MatrixVar]) {
		add(a.Key, a.Value)
	}
	return out
}

// MatrixVar holds the job's matrix values as a JSON object, or null. The GitHub
// action sets it for collect, since GitHub gives a job no variable with them.
const MatrixVar = "LOGHORN_CI_MATRIX"

// matrixAttrs is the matrix in v, by key: a string as it is, any other value as
// compact JSON. A key's characters that would need quoting in
// OTEL_RESOURCE_ATTRIBUTES are made "-". It is empty when v isn't an object:
// a missing label must not stop the command.
func matrixAttrs(v string) []otlp.ResourceAttr {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(v), &m) != nil {
		return nil
	}
	var out []otlp.ResourceAttr
	for _, k := range slices.Sorted(maps.Keys(m)) {
		raw := m[k]
		if string(raw) == "null" {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			var b bytes.Buffer
			_ = json.Compact(&b, raw) // raw is valid: it was just decoded
			s = b.String()
		}
		key := strings.Map(func(r rune) rune {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '.':
				return r
			}
			return '-'
		}, k)
		out = append(out, otlp.ResourceAttr{Key: "github.matrix." + key, Value: s})
	}
	return out
}

// lastValues is environ as a map. The last of a repeated key wins, as in a
// process's environment.
func lastValues(environ []string) map[string]string {
	m := make(map[string]string, len(environ))
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

// userAttrs is what environ's OTEL_RESOURCE_ATTRIBUTES sets.
func userAttrs(environ []string) map[string]string {
	return otlp.ParseResourceAttrs(lastValues(environ)["OTEL_RESOURCE_ATTRIBUTES"])
}

// adder appends an attribute to out, with the user's value when user has the
// key, and nothing when the value is empty.
func adder(out *[]otlp.ResourceAttr, user map[string]string) func(k, v string) {
	return func(k, v string) {
		if u, ok := user[k]; ok {
			v = u
		}
		if v != "" {
			*out = append(*out, otlp.ResourceAttr{Key: k, Value: v})
		}
	}
}
