package identity

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/otlp"
)

// gitRepo makes a git repository with one commit in a temp dir, on branch,
// and returns its path (symlinks resolved, as git prints it).
func gitRepo(t *testing.T, branch string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", branch)
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	return dir
}

// gitIn runs git in dir with a fixed identity and no user config, and
// returns its trimmed output.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com",
		"-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestReadGit(t *testing.T) {
	repo := gitRepo(t, "main")
	head := gitIn(t, repo, "rev-parse", "HEAD")

	// No origin: the repo URL is empty, the rest is set.
	g, ok := ReadGit(repo)
	if want := (Git{Root: repo, Branch: "main", Commit: head}); !ok || g != want {
		t.Fatalf("no origin: ReadGit = %+v, %v; want %+v", g, ok, want)
	}

	gitIn(t, repo, "remote", "add", "origin", "git@github.com:me/shop.git")
	sub := filepath.Join(repo, "sub")
	os.Mkdir(sub, 0o755)
	g, ok = ReadGit(sub)
	if want := (Git{Root: repo, Repo: "git@github.com:me/shop.git", Branch: "main", Commit: head}); !ok || g != want {
		t.Fatalf("main checkout: ReadGit = %+v, %v; want %+v", g, ok, want)
	}

	// A linked worktree (.git is a file): its own root and branch.
	wt := filepath.Join(filepath.Dir(repo), "wt-fix-bids")
	gitIn(t, repo, "worktree", "add", "-q", "-b", "fix-bids", wt)
	t.Cleanup(func() { os.RemoveAll(wt) })
	g, ok = ReadGit(wt)
	if want := (Git{Root: wt, Repo: "git@github.com:me/shop.git", Branch: "fix-bids", Commit: head}); !ok || g != want {
		t.Fatalf("worktree: ReadGit = %+v, %v; want %+v", g, ok, want)
	}

	// A token in the origin URL is never read back.
	gitIn(t, repo, "remote", "set-url", "origin", "https://user:ghp_secret@github.com/me/shop.git?x=1")
	if g, _ := ReadGit(repo); g.Repo != "https://github.com/me/shop.git" {
		t.Fatalf("token origin: Repo = %q", g.Repo)
	}

	// A detached HEAD has no branch.
	gitIn(t, repo, "checkout", "-q", "--detach")
	g, ok = ReadGit(repo)
	if !ok || g.Branch != "" || g.Commit != head {
		t.Fatalf("detached: ReadGit = %+v, %v", g, ok)
	}

	if g, ok := ReadGit(t.TempDir()); ok {
		t.Fatalf("plain dir: ReadGit = %+v, true", g)
	}
}

func TestRunIdentity(t *testing.T) {
	g := Git{Root: "/r", Repo: "git@github.com:me/shop.git", Branch: "fix-bids", Commit: "abc"}
	got := Run([]string{"OTEL_RESOURCE_ATTRIBUTES=service.namespace=old, service.namespace = a%2Cb"}, "laptop", g, true)
	want := []otlp.ResourceAttr{
		{Key: "host.name", Value: "laptop"},
		{Key: "vcs.repository.url.full", Value: "git@github.com:me/shop.git"},
		{Key: "vcs.ref.head.name", Value: "fix-bids"},
		{Key: "vcs.ref.head.revision", Value: "abc"},
		{Key: "service.namespace", Value: "a,b"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Run = %+v\nwant %+v", got, want)
	}
	// Outside git, and on a detached HEAD, only what is known.
	if got := Run(nil, "laptop", g, false); !reflect.DeepEqual(got, want[:1]) {
		t.Fatalf("outside git: %+v", got)
	}
	g.Branch = ""
	if got := Run(nil, "laptop", g, true); len(got) != 3 || got[2].Key != "vcs.ref.head.revision" {
		t.Fatalf("detached: %+v", got)
	}
	// The user's own identity values win, decoded, outside git too; an empty
	// one drops the key.
	env := []string{"OTEL_RESOURCE_ATTRIBUTES=host.name=box,vcs.ref.head.name=a%2Cb,vcs.ref.head.revision=,vcs.repository.url.full=https://u:t@h/r"}
	got = Run(env, "laptop", g, false)
	want = []otlp.ResourceAttr{
		{Key: "host.name", Value: "box"},
		{Key: "vcs.repository.url.full", Value: "https://u:t@h/r"},
		{Key: "vcs.ref.head.name", Value: "a,b"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("user identity: Run = %+v\nwant %+v", got, want)
	}
}

func TestCollectGitHub(t *testing.T) {
	// A CI checkout: detached, so git has no branch.
	g := Git{Root: "/r", Repo: "https://github.com/example/app", Commit: "abc"}
	gh := func(extra ...string) []string {
		return append([]string{
			"GITHUB_ACTIONS=true", "GITHUB_SERVER_URL=https://github.com", "GITHUB_REPOSITORY=example/app",
			"GITHUB_WORKFLOW=CI", "GITHUB_RUN_ID=900", "GITHUB_RUN_ATTEMPT=2",
		}, extra...)
	}
	host := otlp.ResourceAttr{Key: "host.name", Value: "runner"}
	repo := otlp.ResourceAttr{Key: "vcs.repository.url.full", Value: "https://github.com/example/app"}
	branch := func(v string) otlp.ResourceAttr { return otlp.ResourceAttr{Key: "vcs.ref.head.name", Value: v} }
	commit := otlp.ResourceAttr{Key: "vcs.ref.head.revision", Value: "abc"}
	run := []otlp.ResourceAttr{
		{Key: "cicd.pipeline.name", Value: "CI"},
		{Key: "cicd.pipeline.run.id", Value: "900"},
		{Key: "cicd.pipeline.run.url.full", Value: "https://github.com/example/app/actions/runs/900/attempts/2"},
	}
	with := func(a ...otlp.ResourceAttr) []otlp.ResourceAttr { return append(a, run...) }
	for _, tc := range []struct {
		name  string
		env   []string
		g     Git
		inGit bool
		want  []otlp.ResourceAttr
	}{
		{"push to a branch", gh("GITHUB_HEAD_REF=", "GITHUB_REF_NAME=main", "GITHUB_REF_TYPE=branch"), g, true,
			with(host, repo, branch("main"), commit)},
		{"pull request", gh("GITHUB_HEAD_REF=fix-bids", "GITHUB_REF_NAME=7/merge", "GITHUB_REF_TYPE=branch"), g, true,
			with(host, repo, branch("fix-bids"))},
		{"tag", gh("GITHUB_REF_NAME=v1.0.0", "GITHUB_REF_TYPE=tag"), g, true,
			with(host, repo, commit)},
		{"git names a branch on a tag", gh("GITHUB_REF_TYPE=tag"), Git{Branch: "other", Commit: "abc"}, true,
			with(host, repo, commit)},
		{"no checkout", gh("GITHUB_REF_NAME=main", "GITHUB_REF_TYPE=branch"), g, false,
			with(host, repo, branch("main"))},
		{"no GitHub variables", []string{"GITHUB_ACTIONS=true"}, g, true,
			[]otlp.ResourceAttr{host, repo, commit}},
		{"the user's values win", gh("GITHUB_REF_NAME=main", "GITHUB_REF_TYPE=branch",
			"OTEL_RESOURCE_ATTRIBUTES=vcs.ref.head.name=mine,cicd.pipeline.name=a%2Cb,cicd.pipeline.run.id="), g, true,
			[]otlp.ResourceAttr{host, repo, branch("mine"), commit, {Key: "cicd.pipeline.name", Value: "a,b"}, run[2]}},
		{"a matrix job", gh("GITHUB_REF_NAME=main", "GITHUB_REF_TYPE=branch",
			"LOGHORN_CI_MATRIX={\n  \"shard\": 2,\n  \"os\": \"ubuntu, new\",\n  \"cfg\": {\n    \"a\": [1, true]\n  },\n  \"a,b=c\": 3.5,\n  \"none\": null,\n  \"empty\": \"\"\n}"), g, true,
			append(with(host, repo, branch("main"), commit),
				otlp.ResourceAttr{Key: "github.matrix.a-b-c", Value: "3.5"},
				otlp.ResourceAttr{Key: "github.matrix.cfg", Value: `{"a":[1,true]}`},
				otlp.ResourceAttr{Key: "github.matrix.os", Value: "ubuntu, new"},
				otlp.ResourceAttr{Key: "github.matrix.shard", Value: "2"})},
		{"the user's matrix value wins", gh("GITHUB_REF_TYPE=tag", `LOGHORN_CI_MATRIX={"shard":2}`,
			"OTEL_RESOURCE_ATTRIBUTES=github.matrix.shard=two"), g, true,
			append(with(host, repo, commit), otlp.ResourceAttr{Key: "github.matrix.shard", Value: "two"})},
		{"no matrix", gh("GITHUB_REF_TYPE=tag", "LOGHORN_CI_MATRIX=null"), g, true, with(host, repo, commit)},
		{"a matrix that isn't JSON", gh("GITHUB_REF_TYPE=tag", "LOGHORN_CI_MATRIX={"), g, true, with(host, repo, commit)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Collect(tc.env, "runner", tc.g, tc.inGit)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Collect = %+v\nwant %+v", got, tc.want)
			}
		})
	}
	// Not on GitHub, GITHUB_* says nothing.
	env := []string{"GITHUB_HEAD_REF=x", "GITHUB_WORKFLOW=CI", "GITHUB_RUN_ID=1"}
	g.Branch = "main"
	if got, want := Collect(env, "laptop", g, true), Run(env, "laptop", g, true); !reflect.DeepEqual(got, want) {
		t.Errorf("off GitHub: Collect = %+v\nwant %+v", got, want)
	}
}
