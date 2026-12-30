package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/identity"
	"github.com/jimbeveridge/loghorn/internal/pageurl"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/sock/socktest"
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

// fakeServe is a serve on a /tmp socket that answers /api/session (host
// "laptop") and /api/focus/locate (echoing its parameters as the focus) and
// records the locate requests' queries and the last /api/query body.
type fakeServe struct {
	path string
	mu   sync.Mutex
	loc  []url.Values
	body string
	// locateStatus, when not zero, is what locate answers instead.
	locateStatus int
	// step, when set, replaces locate's "branch"; cands are its candidates.
	step  string
	cands []any
	env   string // the located focus's environment ("" for none)
}

func newFakeServe(t *testing.T) *fakeServe {
	t.Helper()
	f := &fakeServe{path: sockPath(t)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(sock.Session{PID: 1, Port: 4380, OTLPPort: 4318, Host: "laptop"})
	})
	mux.HandleFunc("GET /api/focus/locate", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		f.loc = append(f.loc, q)
		status := f.locateStatus
		f.mu.Unlock()
		if status != 0 {
			http.Error(w, "no such endpoint", status)
			return
		}
		// As serve's: a worktree focus (no host, no commit).
		focus := map[string]any{}
		page := pageurl.New(q.Get("app"), q.Get("tests") == "1")
		f.mu.Lock()
		if f.env != "" {
			focus["env"] = f.env
			page.Env = &f.env
		}
		f.mu.Unlock()
		for _, k := range []string{"repo", "branch"} {
			if q.Has(k) {
				focus[k] = q.Get(k)
			}
		}
		if q.Has("branch") {
			branch := q.Get("branch")
			page.Branch, page.HasBranch = &branch, true
		}
		if q.Get("tests") == "1" {
			focus["tests"] = true
		}
		step := "branch"
		f.mu.Lock()
		if f.step != "" {
			step = f.step
		}
		cands := f.cands
		f.mu.Unlock()
		if cands == nil {
			cands = []any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"step": step, "app": q.Get("app"), "focus": focus, "candidates": cands, "url": page.String(),
		})
	})
	mux.HandleFunc("POST /api/query", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.body = string(b)
		f.mu.Unlock()
		_, _ = w.Write([]byte("ok\n"))
	})
	ln, err := sock.Listen(f.path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return f
}

func (f *fakeServe) locates() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.loc)
}

func (f *fakeServe) queryBody() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.body
}

// namedRepo is gitRepo in a directory called name.
func namedRepo(t *testing.T, name, branch string) string {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	gitIn(t, dir, "init", "-q", "-b", branch)
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	return dir
}

func repoFocusOf(t *testing.T, f *fakeServe, cwd string) (located, identity.Git, bool) {
	t.Helper()
	sess, err := sock.Probe(f.path)
	if err != nil {
		t.Fatal(err)
	}
	l, g, ok, err := repoFocus(sock.Client(f.path), "http://loghorn", sess, cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	return l, g, ok
}

func TestRepoFocusBranch(t *testing.T) {
	f := newFakeServe(t)
	dir := namedRepo(t, "shop", "fix-bids")
	gitIn(t, dir, "remote", "add", "origin", "https://user:secret@example.com/acme/shop.git")
	l, _, ok := repoFocusOf(t, f, dir)
	if !ok {
		t.Fatal("not in git")
	}
	got := f.locates()
	if len(got) != 1 {
		t.Fatalf("locate requests: %v", got)
	}
	q := got[0]
	if q.Get("repo") != "https://example.com/acme/shop.git" || q.Get("branch") != "fix-bids" || q.Get("host") != "laptop" || q.Get("app") != "shop" || q.Has("commit") {
		t.Errorf("locate query %v", q)
	}
	if l.App != "shop" || l.Focus.App != "shop" || l.Step != "branch" || !strings.Contains(l.URL, "branch=fix-bids") {
		t.Errorf("located %+v", l)
	}
}

func TestRepoFocusNoOrigin(t *testing.T) {
	f := newFakeServe(t)
	repoFocusOf(t, f, namedRepo(t, "shop", "main"))
	if q := f.locates()[0]; q.Has("repo") || q.Get("branch") != "main" {
		t.Errorf("locate query %v", q)
	}
}

func TestRepoFocusDetached(t *testing.T) {
	f := newFakeServe(t)
	dir := namedRepo(t, "shop", "main")
	gitIn(t, dir, "checkout", "-q", "--detach")
	_, g, _ := repoFocusOf(t, f, dir)
	if q := f.locates()[0]; q.Has("branch") || q.Get("commit") != g.Commit || g.Commit == "" {
		t.Errorf("locate query %v, commit %q", q, g.Commit)
	}
}

func TestRepoFocusWorktree(t *testing.T) {
	f := newFakeServe(t)
	dir := namedRepo(t, "shop", "main")
	wt := filepath.Join(filepath.Dir(dir), "shop-fix")
	gitIn(t, dir, "worktree", "add", "-q", "-b", "fix-bids", wt)
	_, g, _ := repoFocusOf(t, f, wt)
	q := f.locates()[0]
	if q.Get("branch") != "fix-bids" || q.Get("app") != "shop-fix" {
		t.Errorf("locate query %v", q)
	}
	// The app is the service-prefix rule's name for that directory.
	if q.Get("app") != filepath.Base(repoRoot(wt)) || g.Root != wt {
		t.Errorf("app %q, repoRoot %q, toplevel %q", q.Get("app"), repoRoot(wt), g.Root)
	}
}

func TestRepoFocusSubdir(t *testing.T) {
	f := newFakeServe(t)
	dir := namedRepo(t, "shop", "fix-bids")
	sub := filepath.Join(dir, "sub", "dir")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	repoFocusOf(t, f, dir)
	repoFocusOf(t, f, sub)
	got := f.locates()
	if len(got) != 2 || got[0].Encode() != got[1].Encode() {
		t.Errorf("locate queries differ: %v", got)
	}
}

func TestRepoFocusOutsideGit(t *testing.T) {
	f := newFakeServe(t)
	dir := socktest.Dir(t, "nogit")
	if _, _, ok := repoFocusOf(t, f, dir); ok {
		t.Error("outside git: ok")
	}
	if n := len(f.locates()); n != 0 {
		t.Errorf("%d locate requests", n)
	}
}

// TestDefaultBranch: origin's HEAD names the base branch; with none it is
// main.
func TestDefaultBranch(t *testing.T) {
	dir := namedRepo(t, "shop", "fix-bids")
	if got := defaultBranch(dir); got != "main" {
		t.Errorf("no origin: %q", got)
	}
	gitIn(t, dir, "update-ref", "refs/remotes/origin/trunk", "HEAD")
	gitIn(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	if got := defaultBranch(dir); got != "trunk" {
		t.Errorf("origin/HEAD -> trunk: %q", got)
	}
	if got := defaultBranch(nonGitDir(t)); got != "main" {
		t.Errorf("outside git: %q", got)
	}
}
