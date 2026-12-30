package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
)

const shopRepo = "git@github.com:me/shop.git"

// wsRec is a record of app on host in a checkout of repo and branch ("" is
// absent), from instance inst, at at.
func wsRec(app, host, repo, branch, inst string, at time.Time, kv ...string) record.Record {
	attrs := []string{record.AttrHost, host, "service.name", "shop-api", "service.instance.id", inst}
	if repo != "" {
		attrs = append(attrs, record.AttrRepo, repo)
	}
	if branch != "" {
		attrs = append(attrs, record.AttrBranch, branch)
	}
	r := identRec(at, "m", append(attrs, kv...)...)
	r.AppKey = app
	return r
}

// wtFacets are a worktree's facets.
var wtFacets = []query.Facet{query.FacetRepo, query.FacetBranch}

func strOf(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// threeWorkspaces is main@laptop (active), fix-bids@laptop (last record 10
// minutes ago) and main@ci (no repo), all of app shop.
func threeWorkspaces(now time.Time) []record.Record {
	return []record.Record{
		wsRec("shop", "ci", "", "main", "C1", now.Add(-2*time.Hour)),
		wsRec("shop", "ci", "", "main", "C1", now.Add(-time.Hour)),
		wsRec("shop", "laptop", shopRepo, "fix-bids", "F1", now.Add(-30*time.Minute)),
		wsRec("shop", "laptop", shopRepo, "fix-bids", "F1", now.Add(-10*time.Minute)),
		wsRec("shop", "laptop", shopRepo, "main", "M1", now.Add(-20*time.Minute)),
		wsRec("shop", "laptop", shopRepo, "main", "M1", now.Add(-time.Minute)),
		wsRec("other", "laptop", shopRepo, "main", "O1", now.Add(-time.Second)),
	}
}

func TestFacetPairs(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Second)
	addAll(s, threeWorkspaces(now))
	pairs, err := s.FacetPairs(context.Background(), query.Focus{App: "shop"}, wtFacets)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		repo, branch string
		n            int64
		active       bool
	}
	var got []row
	for _, p := range pairs {
		got = append(got, row{strOf(p.Values[query.FacetRepo]), strOf(p.Values[query.FacetBranch]), p.N, p.Active})
		if _, ok := p.Values[query.FacetRepo]; !ok {
			t.Errorf("pair %+v has no repo key", p.Values)
		}
	}
	want := []row{
		{shopRepo, "main", 2, true},
		{shopRepo, "fix-bids", 2, false},
		{"<nil>", "main", 2, false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("pairs = %+v; want %+v", got, want)
	}
	if !pairs[0].Last.Equal(now.Add(-time.Minute)) || !pairs[2].First.Equal(now.Add(-2*time.Hour)) {
		t.Errorf("bounds: %v %v", pairs[0].Last, pairs[2].First)
	}
	// A constraint narrows the pairs.
	f := query.Focus{App: "shop", Constraints: map[query.Facet]*string{query.FacetRepo: nil}}
	pairs, err = s.FacetPairs(context.Background(), f, wtFacets)
	if err != nil || len(pairs) != 1 || strOf(pairs[0].Values[query.FacetBranch]) != "main" || pairs[0].Values[query.FacetRepo] != nil {
		t.Errorf("repo NULL: %+v %v", pairs, err)
	}
}

func TestFacetValuesUnconstrained(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Second)
	addAll(s, threeWorkspaces(now))
	f := query.Focus{App: "shop", Constraints: map[query.Facet]*string{query.FacetRepo: sp(shopRepo)}}
	vals, err := s.FacetValues(context.Background(), f, []query.Facet{query.FacetBranch, query.FacetRepo, query.FacetEnv})
	if err != nil {
		t.Fatal(err)
	}
	var branches []string
	for _, v := range vals[query.FacetBranch] {
		branches = append(branches, strOf(v.Value))
	}
	if !reflect.DeepEqual(branches, []string{"main", "fix-bids"}) || !vals[query.FacetBranch][0].Active || vals[query.FacetBranch][1].Active {
		t.Errorf("branch = %+v", vals[query.FacetBranch])
	}
	if r := vals[query.FacetRepo]; len(r) != 1 || strOf(r[0].Value) != shopRepo || r[0].N != 4 {
		t.Errorf("repo = %+v", r)
	}
	if e := vals[query.FacetEnv]; len(e) != 1 || strOf(e[0].Value) != record.EnvDefault || e[0].N != 4 {
		t.Errorf("env = %+v", e)
	}
	if len(vals) != 3 {
		t.Errorf("facets = %v", vals)
	}
}

func TestDefaultFocusStore(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	if f, err := s.DefaultFocus(context.Background(), "shop", false); f != nil || err != nil {
		t.Errorf("empty store: %+v %v", f, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	addAll(s, threeWorkspaces(now))
	f, err := s.DefaultFocus(context.Background(), "shop", false)
	if err != nil || f == nil {
		t.Fatalf("%+v %v", f, err)
	}
	if got := f.Key(); got != devApp(query.Focus{App: "shop"}).Key() || len(f.Constraints) != 1 {
		t.Errorf("default = %s; want the environment alone", got)
	}
	f, err = s.DefaultFocus(context.Background(), "nope", false)
	if f != nil || err != nil {
		t.Errorf("unknown app: %+v %v", f, err)
	}
}

func locate(t *testing.T, s *Store, r LocateRequest) LocateResult {
	t.Helper()
	res, err := s.Locate(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestLocateRepoBranch(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Second)
	addAll(s, threeWorkspaces(now))
	res := locate(t, s, LocateRequest{Repo: shopRepo, Branch: "fix-bids", Host: "laptop", App: "x"})
	want := devApp(query.WorktreeFocus("shop", nil, sp(shopRepo), sp("fix-bids")))
	if res.Step != "repo+branch" || res.App != "shop" || res.Focus.Key() != want.Key() {
		t.Errorf("located %+v (%s)", res, res.Focus.Key())
	}
	// The other worktrees of shop, latest first; not other's.
	var cands []string
	for _, c := range res.Candidates {
		cands = append(cands, c.App+":"+strOf(c.Branch)+"@"+strOf(c.Repo))
	}
	if !reflect.DeepEqual(cands, []string{"shop:main@" + shopRepo, "shop:main@<nil>"}) || !res.Candidates[0].Active || res.Candidates[1].Active {
		t.Errorf("candidates = %v %+v", cands, res.Candidates)
	}
}

func TestLocateBranchOnly(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Second)
	addAll(s, []record.Record{wsRec("shop", "laptop", "", "fix-bids", "A", now.Add(-time.Minute))})
	res := locate(t, s, LocateRequest{Repo: shopRepo, Branch: "fix-bids", Host: "laptop"})
	want := devApp(query.WorktreeFocus("shop", nil, nil, sp("fix-bids")))
	if res.Step != "branch" || res.Focus.Key() != want.Key() {
		t.Errorf("located %+v (%s)", res, res.Focus.Key())
	}
	if v, ok := res.Focus.Constraints[query.FacetRepo]; !ok || v != nil {
		t.Errorf("repo constraint = %v, %v; want null", v, ok)
	}
	// A repo-less row of another repo's branch is not taken when the data
	// has the repo: only NULL-repo rows match the branch step.
	s2 := New(ModeHistorical)
	defer s2.Close()
	addAll(s2, []record.Record{wsRec("shop", "laptop", "git@github.com:me/other.git", "fix-bids", "A", now)})
	if res := locate(t, s2, LocateRequest{Repo: shopRepo, Branch: "fix-bids", Host: "laptop"}); res.Step != "none" {
		t.Errorf("other repo matched: %+v", res)
	}
	// With no origin, the branch matches any repo.
	if res := locate(t, s2, LocateRequest{Branch: "fix-bids", Host: "laptop"}); res.Step != "branch" ||
		strOf(res.Focus.Constraints[query.FacetRepo]) != "git@github.com:me/other.git" {
		t.Errorf("no origin: %+v", res)
	}
}

func TestLocateNoBranch(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Second)
	addAll(s, []record.Record{
		wsRec("shop", "ci", "", "", "B", now),
		wsRec("shop", "laptop", "", "", "A", now.Add(-time.Minute)),
	})
	res := locate(t, s, LocateRequest{Repo: shopRepo, Branch: "fix-bids", Host: "laptop", App: "shop"})
	want := devApp(query.WorktreeFocus("shop", nil, nil, nil))
	if res.Step != "no-branch" || res.Focus.Key() != want.Key() {
		t.Errorf("located %+v (%s)", res, res.Focus.Key())
	}
	// run's "<dir>-<cmd>" app of the checkout is the checkout's too.
	if res := locate(t, s, LocateRequest{Repo: shopRepo, Branch: "fix-bids", Host: "laptop", App: "sho"}); res.Step != "none" {
		t.Errorf("unrelated prefix: %+v", res)
	}
	// Only on the preferred host.
	if res := locate(t, s, LocateRequest{Repo: shopRepo, Branch: "fix-bids", Host: "elsewhere", App: "shop"}); res.Step != "none" {
		t.Errorf("other host: %+v", res)
	}
}

// An identity-less app of another checkout, or an app that sends branches
// (here on main), is not a new branch's no-branch workspace: step none.
func TestLocateNoBranchUnrelated(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Second)
	addAll(s, []record.Record{
		wsRec("redis", "laptop", "", "", "R", now),
		wsRec("shop-npm", "laptop", shopRepo, "main", "M", now.Add(-time.Hour)),
		wsRec("shop-npm", "laptop", "", "", "N", now.Add(-time.Minute)),
	})
	res := locate(t, s, LocateRequest{Repo: shopRepo, Branch: "new", Host: "laptop", App: "shop"})
	want := devApp(query.WorktreeFocus("shop-npm", nil, sp(shopRepo), sp("new")))
	if res.Step != "none" || res.App != "shop-npm" || res.Focus.Key() != want.Key() {
		t.Errorf("located %+v (%s)", res, res.Focus.Key())
	}
	// The run prefix finds a no-branch app of the checkout.
	addAll(s, []record.Record{wsRec("shop-web", "laptop", "", "", "W", now.Add(-2*time.Minute))})
	if res := locate(t, s, LocateRequest{Repo: shopRepo, Branch: "new", Host: "laptop", App: "shop"}); res.Step != "no-branch" || res.App != "shop-web" {
		t.Errorf("prefix: %+v", res)
	}
}

// TestLocateFocusIsWorktree: a detached checkout matched by commit focuses
// on the matched row's worktree (its repo and branch), with no host or
// commit key; nothing at that commit is step none with r's repo only.
func TestLocateFocusIsWorktree(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Second)
	const sha = "9c01e2f0000000000000000000000000000000aa"
	addAll(s, []record.Record{
		wsRec("shop", "laptop", shopRepo, "", "A", now, record.AttrCommit, sha),
		wsRec("shop", "laptop", shopRepo, "main", "B", now.Add(-time.Minute), record.AttrCommit, "1111111"),
	})
	noHostOrCommit := func(f query.Focus) bool {
		for fc := range f.Constraints {
			if fc != query.FacetEnv && fc != query.FacetRepo && fc != query.FacetBranch {
				return false
			}
		}
		return true
	}
	res := locate(t, s, LocateRequest{Repo: shopRepo, Commit: sha, Host: "laptop"})
	if want := devApp(query.WorktreeFocus("shop", nil, sp(shopRepo), nil)); res.Step != StepRepoCommit || res.App != "shop" ||
		res.Focus.Key() != want.Key() || !noHostOrCommit(res.Focus) {
		t.Errorf("detached: %+v (%s); want %s", res, res.Focus.Key(), want.Key())
	}
	// A commit seen on a branch focuses on that branch.
	res = locate(t, s, LocateRequest{Repo: shopRepo, Commit: "1111111", Host: "laptop"})
	if want := devApp(query.WorktreeFocus("shop", nil, sp(shopRepo), sp("main"))); res.Step != StepRepoCommit || res.Focus.Key() != want.Key() {
		t.Errorf("commit on main: %+v (%s)", res, res.Focus.Key())
	}
	// Another commit has nothing yet: shop sends branches, so its detached
	// (NULL-branch) records are not a no-branch workspace.
	if res := locate(t, s, LocateRequest{Repo: shopRepo, Commit: "abc", Host: "laptop", App: "shop"}); res.Step != "none" || res.App != "shop" {
		t.Errorf("another commit: %+v", res)
	}
	// Nothing on that branch: none, the branch's worktree.
	if res := locate(t, s, LocateRequest{Repo: shopRepo, Branch: "brand-new", Host: "elsewhere", App: "shop"}); res.Step != "none" ||
		res.Focus.Key() != devApp(query.WorktreeFocus("shop", nil, sp(shopRepo), sp("brand-new"))).Key() {
		t.Errorf("none with a branch: %+v (%s)", res, res.Focus.Key())
	}
	// Nothing at that commit, nor on the host: none, r's worktree (the
	// repo, no branch).
	res = locate(t, s, LocateRequest{Repo: shopRepo, Commit: "abc", Host: "elsewhere", App: "shop"})
	if want := devApp(query.WorktreeFocus("shop", nil, sp(shopRepo), nil)); res.Step != "none" || res.Focus.Key() != want.Key() || !noHostOrCommit(res.Focus) {
		t.Errorf("none: %+v (%s)", res, res.Focus.Key())
	}
}

// TestLocatePrefersHost: within a step the row on r.Host wins over a later
// one elsewhere; with no row on r.Host, the latest.
func TestLocatePrefersHost(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Second)
	addAll(s, []record.Record{
		wsRec("shop", "laptop", "git@github.com:me/a.git", "main", "A", now.Add(-time.Hour)),
		wsRec("shop", "ci", "git@github.com:me/b.git", "main", "B", now),
	})
	// No origin: the branch step takes any repo.
	if res := locate(t, s, LocateRequest{Branch: "main", Host: "laptop"}); strOf(res.Focus.Constraints[query.FacetRepo]) != "git@github.com:me/a.git" {
		t.Errorf("laptop: %s", res.Focus.Key())
	}
	if res := locate(t, s, LocateRequest{Branch: "main", Host: "other"}); strOf(res.Focus.Constraints[query.FacetRepo]) != "git@github.com:me/b.git" {
		t.Errorf("latest: %s", res.Focus.Key())
	}
}

func TestLocateNothingStore(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	addAll(s, threeWorkspaces(time.Now().UTC()))
	// The app named like the checkout, when the index has it.
	res := locate(t, s, LocateRequest{Repo: shopRepo, Branch: "new", Host: "laptop", App: "shop"})
	want := devApp(query.WorktreeFocus("shop", nil, sp(shopRepo), sp("new")))
	if res.Step != "none" || res.App != "shop" || res.Focus.Key() != want.Key() {
		t.Errorf("located %+v (%s)", res, res.Focus.Key())
	}
	if len(res.Candidates) != 4 { // every app's worktrees
		t.Errorf("candidates = %+v", res.Candidates)
	}
	// Else the app that last sent the repo (other, a second ago).
	if res := locate(t, s, LocateRequest{Repo: shopRepo, Branch: "new", Host: "laptop", App: "x"}); res.Step != "none" || res.App != "other" {
		t.Errorf("by repo: %+v", res)
	}
	// Else the app named, or the default app with none.
	for app, want := range map[string]string{"x": "x", "": record.DefaultApp} {
		if res := locate(t, s, LocateRequest{Repo: "git@github.com:me/else.git", Branch: "new", Host: "laptop", App: app}); res.Step != "none" || res.App != want {
			t.Errorf("app %q: %+v; want %s", app, res, want)
		}
	}
}

// envGCP is the _env of a record of cloud.provider gcp whose
// deployment.environment.name is staging.
const envGCP = "gcp/staging"

// envWorkspaces: shop's main@laptop has local/dev (M1, an hour ago) and a
// newer gcp/staging (M2); its fix-bids@laptop only gcp/staging (F1); cart
// has only gcp/staging.
func envWorkspaces(now time.Time) []record.Record {
	test := []string{record.AttrCloudProvider, "gcp", "deployment.environment.name", "staging"}
	return []record.Record{
		wsRec("shop", "laptop", shopRepo, "main", "M1", now.Add(-time.Hour)),
		wsRec("shop", "laptop", shopRepo, "main", "M2", now.Add(-2*time.Minute), test...),
		wsRec("shop", "laptop", shopRepo, "fix-bids", "F1", now.Add(-time.Minute), test...),
		wsRec("cart", "laptop", "git@github.com:me/cart.git", "main", "C1", now.Add(-time.Minute), test...),
	}
}

// envOnly reports whether f constrains the environment env and nothing else.
func envOnly(f *query.Focus, env string) bool {
	return f != nil && len(f.Constraints) == 1 && f.Env() == env
}

// TestDefaultFocusPrefersLocalDev: the default focus takes the newest local/dev
// row's env over a newer gcp/staging row; an app with only
// gcp/staging rows gets gcp/staging.
func TestDefaultFocusPrefersLocalDev(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	addAll(s, envWorkspaces(time.Now().UTC().Truncate(time.Second)))
	f, err := s.DefaultFocus(context.Background(), "shop", false)
	if err != nil || !envOnly(f, record.EnvDefault) {
		t.Errorf("shop default %+v, %v; want local/dev alone", f, err)
	}
	f, err = s.DefaultFocus(context.Background(), "cart", false)
	if err != nil || !envOnly(f, envGCP) {
		t.Errorf("cart default %+v, %v; want gcp/staging", f, err)
	}
}

// TestLocateEnv: Locate's focus takes the matched workspace's local/dev when
// it has one, else its newest env; step none takes the app's, and none when
// the app has no rows.
func TestLocateEnv(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	addAll(s, envWorkspaces(time.Now().UTC().Truncate(time.Second)))
	for _, c := range []struct {
		r         LocateRequest
		step, env string
	}{
		{LocateRequest{Repo: shopRepo, Branch: "main", Host: "laptop", App: "shop"}, StepRepoBranch, record.EnvDefault},
		{LocateRequest{Repo: shopRepo, Branch: "fix-bids", Host: "laptop", App: "shop"}, StepRepoBranch, envGCP},
		{LocateRequest{Repo: "git@github.com:me/else.git", Branch: "new", Host: "laptop", App: "shop"}, StepNone, record.EnvDefault},
		{LocateRequest{Repo: "git@github.com:me/else.git", Branch: "new", Host: "laptop", App: "zzz"}, StepNone, ""},
	} {
		res := locate(t, s, c.r)
		if res.Step != c.step || res.Focus.Env() != c.env {
			t.Errorf("%+v: step %s env %q; want %s %q", c.r, res.Step, res.Focus.Env(), c.step, c.env)
		}
		if _, has := res.Focus.Constraints[query.FacetEnv]; has != (c.env != "") {
			t.Errorf("%+v: constraints %v", c.r, res.Focus.Constraints)
		}
	}
}

// TestLocateCandidatesEnv: the other worktrees Locate offers are the app's
// in the located env, and never a row naming neither repo nor branch.
func TestLocateCandidatesEnv(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Second)
	addAll(s, append(envWorkspaces(now), wsRec("shop", "laptop", "", "", "N1", now.Add(-time.Second))))
	names := func(res LocateResult) []string {
		var out []string
		for _, c := range res.Candidates {
			out = append(out, strOf(c.Branch)+"@"+strOf(c.Repo))
		}
		return out
	}
	// main is located in local/dev, where shop has no other worktree:
	// fix-bids is gcp/staging only, and N1 names none.
	if got := names(locate(t, s, LocateRequest{Repo: shopRepo, Branch: "main", Host: "laptop", App: "shop"})); len(got) != 0 {
		t.Errorf("main (local/dev): others %v; want none", got)
	}
	// fix-bids is located in gcp/staging, where main has M2.
	if got := names(locate(t, s, LocateRequest{Repo: shopRepo, Branch: "fix-bids", Host: "laptop", App: "shop"})); !reflect.DeepEqual(got, []string{"main@" + shopRepo}) {
		t.Errorf("fix-bids (gcp/staging): others %v; want main", got)
	}
}

// TestFacetValuesEnv: the app's environments list newest first, and an env
// narrows the workspaces to those seen in it.
func TestFacetValuesEnv(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	addAll(s, envWorkspaces(time.Now().UTC().Truncate(time.Second)))
	ctx := context.Background()
	vals, err := s.FacetValues(ctx, query.Focus{App: "shop"}, []query.Facet{query.FacetEnv})
	var envs []string
	for _, v := range vals[query.FacetEnv] {
		envs = append(envs, strOf(v.Value))
	}
	if err != nil || !reflect.DeepEqual(envs, []string{envGCP, record.EnvDefault}) {
		t.Errorf("envs %v, %v", envs, err)
	}
	f := query.Focus{App: "shop", Constraints: map[query.Facet]*string{query.FacetEnv: sp(record.EnvDefault)}}
	pairs, err := s.FacetPairs(ctx, f, wtFacets)
	if err != nil || len(pairs) != 1 || strOf(pairs[0].Values[query.FacetBranch]) != "main" {
		t.Errorf("local/dev workspaces %+v, %v", pairs, err)
	}
}

// devApp is f with env local/dev, as Locate and DefaultFocus set it for an
// app whose records name no environment.
func devApp(f query.Focus) query.Focus { return envFocus(f, record.EnvDefault) }

// modeWorkspaces: shop's app rows in local/dev (M1, an hour ago) and a newer
// gcp/staging (M2), and a test process on fix-bids in local/test (T1,
// newest, marked by its env name test); cart has only gcp/staging.
func modeWorkspaces(now time.Time) []record.Record {
	gcp := []string{record.AttrCloudProvider, "gcp", "deployment.environment.name", "staging"}
	return []record.Record{
		wsRec("shop", "laptop", shopRepo, "main", "M1", now.Add(-time.Hour)),
		wsRec("shop", "laptop", shopRepo, "main", "M2", now.Add(-2*time.Minute), gcp...),
		wsRec("shop", "laptop", shopRepo, "fix-bids", "T1", now.Add(-time.Minute), "deployment.environment.name", "test"),
		wsRec("cart", "laptop", "git@github.com:me/cart.git", "main", "C1", now.Add(-time.Minute), gcp...),
	}
}

// TestDefaultFocusByMode: each mode's default reads only that mode's rows:
// app mode takes local/dev over a newer gcp/staging, an app with only
// gcp/staging gets it, and test mode takes the test process's local/test.
func TestDefaultFocusByMode(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	addAll(s, modeWorkspaces(time.Now().UTC().Truncate(time.Second)))
	ctx := context.Background()
	f, err := s.DefaultFocus(ctx, "shop", false)
	if err != nil || !envOnly(f, record.EnvDefault) || f.Tests {
		t.Errorf("shop app default %+v, %v; want local/dev alone", f, err)
	}
	f, err = s.DefaultFocus(ctx, "cart", false)
	if err != nil || !envOnly(f, envGCP) {
		t.Errorf("cart app default %+v, %v; want gcp/staging", f, err)
	}
	f, err = s.DefaultFocus(ctx, "shop", true)
	if err != nil || !envOnly(f, "local/test") || !f.Tests {
		t.Errorf("shop test default %+v, %v; want local/test alone, tests", f, err)
	}
	// No test rows: the bare test mode, never app mode.
	f, err = s.DefaultFocus(ctx, "cart", true)
	if err != nil || f == nil || !f.Tests || len(f.Constraints) != 0 {
		t.Errorf("cart test default %+v, %v; want tests only", f, err)
	}
}

// TestDefaultEnvOf: the latest-arriving local/ env, else the latest, else none.
func TestDefaultEnvOf(t *testing.T) {
	for _, c := range []struct {
		rows []envRow
		want string
	}{
		{nil, ""},
		{[]envRow{{"gcp/prod", 30}, {"local/dev", 20}, {"local/x", 10}}, "local/dev"},
		{[]envRow{{"gcp/prod", 10}, {"aws/qa", 20}}, "aws/qa"},
		{[]envRow{{"local/b", 5}, {"local/a", 5}}, "local/a"},
	} {
		if got := defaultEnvOf(c.rows); got != c.want {
			t.Errorf("defaultEnvOf(%v) = %q; want %q", c.rows, got, c.want)
		}
	}
}

// TestLocateByMode: a server app and its test app on one checkout: app mode
// locates the server, test mode the test app (newer), and test mode on a
// store with no test rows is step none on the checkout's own app.
func TestLocateByMode(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Second)
	addAll(s, []record.Record{
		wsRec("srv", "laptop", shopRepo, "main", "S1", now.Add(-time.Minute)),
		wsRec("srv-test", "laptop", shopRepo, "main", "T1", now, "test.run.id", "R1"),
	})
	r := LocateRequest{Repo: shopRepo, Branch: "main", Host: "laptop", App: "shop"}
	if res := locate(t, s, r); res.Step != StepRepoBranch || res.App != "srv" || res.Focus.Tests {
		t.Errorf("app mode: %+v", res)
	}
	r.Tests = true
	res := locate(t, s, r)
	if res.Step != StepRepoBranch || res.App != "srv-test" || !res.Focus.Tests || res.Focus.Env() != record.EnvDefault {
		t.Errorf("test mode: %+v", res)
	}
	for _, c := range res.Candidates {
		if c.App == "srv" {
			t.Errorf("test mode offers app rows: %+v", res.Candidates)
		}
	}
	none := New(ModeHistorical)
	defer none.Close()
	addAll(none, []record.Record{wsRec("srv", "laptop", shopRepo, "main", "S1", now)})
	if res := locate(t, none, r); res.Step != StepNone || res.App != "shop" || !res.Focus.Tests || res.Focus.Env() != "" {
		t.Errorf("no test rows: %+v", res)
	}
}

// TestFacetValuesByMode: the env list of a mode lists only its rows' envs.
func TestFacetValuesByMode(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	addAll(s, modeWorkspaces(time.Now().UTC().Truncate(time.Second)))
	ctx := context.Background()
	envs := func(f query.Focus) []string {
		t.Helper()
		vals, err := s.FacetValues(ctx, f, []query.Facet{query.FacetEnv})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, v := range vals[query.FacetEnv] {
			out = append(out, strOf(v.Value))
		}
		return out
	}
	if got := envs(query.Focus{App: "shop", Tests: true}); !reflect.DeepEqual(got, []string{"local/test"}) {
		t.Errorf("test envs %v", got)
	}
	if got := envs(query.Focus{App: "shop"}); !reflect.DeepEqual(got, []string{envGCP, record.EnvDefault}) {
		t.Errorf("app envs %v", got)
	}
	pairs, err := s.FacetPairs(ctx, query.Focus{App: "shop", Tests: true}, wtFacets)
	if err != nil || len(pairs) != 1 || strOf(pairs[0].Values[query.FacetBranch]) != "fix-bids" {
		t.Errorf("test worktrees %+v, %v", pairs, err)
	}
}

// TestDefaultsRankByArrival: a retired environment whose records were
// stamped weeks ahead (a test on a fake clock) loses to the environment that
// arrived later: the default focus, Locate and the env list all rank by
// arrival, not by record time.
func TestDefaultsRankByArrival(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Second)
	addAll(s, []record.Record{
		wsRec("shop", "laptop", shopRepo, "main", "F1", now.Add(30*24*time.Hour), "deployment.environment.name", "old"),
		wsRec("shop", "laptop", shopRepo, "main", "M1", now),
	})
	ctx := context.Background()
	f, err := s.DefaultFocus(ctx, "shop", false)
	if err != nil || !envOnly(f, record.EnvDefault) {
		t.Errorf("default focus %+v, %v; want %s", f, err, record.EnvDefault)
	}
	res, err := s.Locate(ctx, LocateRequest{Repo: shopRepo, Branch: "main", Host: "laptop", App: "shop"})
	if err != nil || res.Focus.Env() != record.EnvDefault {
		t.Errorf("Locate %+v, %v; want %s", res, err, record.EnvDefault)
	}
	vals, err := s.FacetValues(ctx, query.Focus{App: "shop"}, []query.Facet{query.FacetEnv})
	envs := vals[query.FacetEnv]
	if err != nil || len(envs) != 2 || strOf(envs[0].Value) != record.EnvDefault || envs[0].Seq <= envs[1].Seq {
		t.Errorf("env list %+v, %v; want %s first", envs, err, record.EnvDefault)
	}
}

// TestDefaultFocusFollowsArrival: the default focus follows the latest
// arrival whether it came live or through an import: an import's ids come
// from a block taken when it arrives, above the live ids before it.
func TestDefaultFocusFollowsArrival(t *testing.T) {
	c := newClock(dayNow)
	s := openLive(t, t.TempDir(), c)
	defer s.Close()
	ctx := context.Background()
	at := dayNow.Add(-time.Hour)
	run := func(env, inst string) record.Record {
		return wsRec("shop", "laptop", shopRepo, "main", inst, at, "test.run.id", inst, "deployment.environment.name", env)
	}
	live := func(env, inst string) {
		s.Add(run(env, inst), time.Time{})
		s.Flush()
	}
	imp := func(env, inst string) {
		q := begin(t, s)
		q.Add(run(env, inst), time.Time{})
		flushImport(t, q)
	}
	want := func(env string) {
		t.Helper()
		f, err := s.DefaultFocus(ctx, "shop", true)
		if err != nil || !envOnly(f, "local/"+env) {
			t.Fatalf("default focus %+v, %v; want local/%s", f, err, env)
		}
	}
	live("a", "A1")
	imp("b", "B1")
	want("b")
	live("a", "A2")
	want("a")
	imp("c", "C1")
	want("c")
	live("a", "A3")
	want("a")
}
