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
	if f, err := s.DefaultFocus(context.Background(), "shop"); f != nil || err != nil {
		t.Errorf("empty store: %+v %v", f, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	addAll(s, threeWorkspaces(now))
	f, err := s.DefaultFocus(context.Background(), "shop")
	if err != nil || f == nil {
		t.Fatalf("%+v %v", f, err)
	}
	if got := f.Key(); got != devApp(query.WorktreeFocus("shop", nil, sp(shopRepo), sp("main"))).Key() {
		t.Errorf("default = %s; want main's worktree", got)
	}
	f, err = s.DefaultFocus(context.Background(), "nope")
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

// envWorkspaces: shop's main@laptop has local/dev (M1, an hour ago) and a
// newer local/staging (M2); its fix-bids@laptop only local/staging (F1); cart
// has only local/staging.
func envWorkspaces(now time.Time) []record.Record {
	test := []string{"deployment.environment.name", "staging"}
	return []record.Record{
		wsRec("shop", "laptop", shopRepo, "main", "M1", now.Add(-time.Hour)),
		wsRec("shop", "laptop", shopRepo, "main", "M2", now.Add(-2*time.Minute), test...),
		wsRec("shop", "laptop", shopRepo, "fix-bids", "F1", now.Add(-time.Minute), test...),
		wsRec("cart", "laptop", "git@github.com:me/cart.git", "main", "C1", now.Add(-time.Minute), test...),
	}
}

// TestDefaultFocusPrefersLocalDev: the default focus takes the newest local/dev
// row's workspace and env over a newer local/staging row; an app with only
// local/staging rows gets local/staging.
func TestDefaultFocusPrefersLocalDev(t *testing.T) {
	s := New(ModeHistorical)
	defer s.Close()
	addAll(s, envWorkspaces(time.Now().UTC().Truncate(time.Second)))
	f, err := s.DefaultFocus(context.Background(), "shop")
	if err != nil || f == nil || f.Env() != record.EnvDefault || strOf(f.Constraints[query.FacetBranch]) != "main" {
		t.Errorf("shop default %+v, %v; want main, local/dev", f, err)
	}
	f, err = s.DefaultFocus(context.Background(), "cart")
	if err != nil || f == nil || f.Env() != envStaging {
		t.Errorf("cart default %+v, %v; want local/staging", f, err)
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
		{LocateRequest{Repo: shopRepo, Branch: "fix-bids", Host: "laptop", App: "shop"}, StepRepoBranch, envStaging},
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
	// fix-bids is local/staging only, and N1 names none.
	if got := names(locate(t, s, LocateRequest{Repo: shopRepo, Branch: "main", Host: "laptop", App: "shop"})); len(got) != 0 {
		t.Errorf("main (local/dev): others %v; want none", got)
	}
	// fix-bids is located in local/staging, where main has M2.
	if got := names(locate(t, s, LocateRequest{Repo: shopRepo, Branch: "fix-bids", Host: "laptop", App: "shop"})); !reflect.DeepEqual(got, []string{"main@" + shopRepo}) {
		t.Errorf("fix-bids (local/staging): others %v; want main", got)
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
	if err != nil || !reflect.DeepEqual(envs, []string{envStaging, record.EnvDefault}) {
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
