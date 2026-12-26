package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

// newRunsFixture serves shop-api spans on host laptop with no repo: branch
// main's older instance I0 (one span), its latest I1 (two spans, the last
// record of all) and fix-bids' I2 (two spans).
func newRunsFixture(t *testing.T) *fixture {
	t.Helper()
	lines := []string{
		focusSpanLine("9", "91", "", "GET /a", "server", "00", "main", "I0"),
		focusSpanLine("1", "11", "", "GET /a", "server", "01", "main", "I1"),
		focusSpanLine("2", "21", "", "GET /a", "server", "02", "fix-bids", "I2"),
		focusSpanLine("2", "22", "0000000000000021", "db", "client", "03", "fix-bids", "I2"),
		focusSpanLine("3", "31", "", "GET /a", "server", "04", "main", "I1"),
	}
	p := filepath.Join(t.TempDir(), "runs.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return newFixture(t, p)
}

// matched runs a focus-less spans query of app over all time.
func matched(t *testing.T, f *fixture, app, focus string) int {
	t.Helper()
	body := `{"source":"otel","app":"` + app + `","range":{"from":"all"}` + focus + `}`
	code, b := f.do(t, http.MethodPost, "/api/query", body, "")
	var res struct{ Matched int }
	if code != 200 || json.Unmarshal(b, &res) != nil {
		t.Fatalf("query %s = %d %s", body, code, b)
	}
	return res.Matched
}

func TestDefaultFocus(t *testing.T) {
	f := newRunsFixture(t)
	// No focus: every branch of the default environment.
	if n := matched(t, f, "shop-api", ""); n != 5 {
		t.Errorf("no focus: %d; want 5", n)
	}
	if n := matched(t, f, "shop-api", `,"focus":{"branch":"main"}`); n != 3 {
		t.Errorf("main: %d; want 3", n)
	}
	// An explicit focus wins.
	if n := matched(t, f, "shop-api", `,"focus":{}`); n != 5 {
		t.Errorf("empty focus: %d; want 5", n)
	}
	// An app with no records: no default, nothing to narrow.
	if n := matched(t, f, "nope", ""); n != 0 {
		t.Errorf("nope: %d", n)
	}
	var agg struct{ Traces int }
	f.postJSON(t, "/api/aggregate", aggBody(`"app":"shop-api"`, aSpans), &agg)
	if agg.Traces != 4 {
		t.Errorf("aggregate: %d traces; want 4", agg.Traces)
	}
}

func TestDefaultFocusNotUnderAll(t *testing.T) {
	f := newRunsFixture(t)
	if n := matched(t, f, "*", ""); n != 5 {
		t.Errorf("all apps: %d; want 5", n)
	}
	if n := matched(t, f, "*", `,"focus":{"branch":"main"}`); n != 5 {
		t.Errorf("all apps with a focus: %d; want 5", n)
	}
	var agg struct{ Traces int }
	f.postJSON(t, "/api/aggregate", aggBody(`"app":"*"`, aSpans, `"focus":{"branch":"main"}`), &agg)
	if agg.Traces != 4 {
		t.Errorf("aggregate under All: %d traces; want 4", agg.Traces)
	}
	var got struct{ Favorites []listedResp }
	f.getJSON(t, "/api/favorites?app=*&source=otel&from=all", &got)
	if l, ok := find(got.Favorites, "global", "", "kind_server"); !ok || l.Count == nil || *l.Count != 4 {
		t.Errorf("kind_server under All = %+v", l)
	}
}

// TestRunsEndpointGone: /api/focus/runs was removed with This run.
func TestRunsEndpointGone(t *testing.T) {
	f := newRunsFixture(t)
	if code, b := f.do(t, http.MethodGet, "/api/focus/runs?app=shop-api", "", ""); code != http.StatusNotFound {
		t.Errorf("/api/focus/runs = %d %s; want 404", code, b)
	}
}

// TestQueryIgnoresRun: a focus that still carries an old run (and at) is
// read as the same focus without them.
func TestQueryIgnoresRun(t *testing.T) {
	f := newRunsFixture(t)
	for _, c := range []struct{ old, plain string }{
		{`,"focus":{"host":"laptop","branch":"main","run":"this"}`, `,"focus":{"host":"laptop","branch":"main"}`},
		{`,"focus":{"branch":"fix-bids","run":"I2","at":"2020-01-01T00:00:00Z"}`, `,"focus":{"branch":"fix-bids"}`},
		{`,"focus":{"run":"this"}`, `,"focus":{}`},
	} {
		got, want := matched(t, f, "shop-api", c.old), matched(t, f, "shop-api", c.plain)
		if got != want || want == 0 {
			t.Errorf("%s: matched %d; want %d as %s", c.old, got, want, c.plain)
		}
	}
}

func TestFacetsEndpoint(t *testing.T) {
	f := newRunsFixture(t)
	var pairs struct {
		Pairs []struct {
			Values map[string]*string
			N      int
			Active bool
		}
	}
	f.getJSON(t, "/api/focus/facets?app=shop-api&pairs=repo,branch", &pairs)
	if len(pairs.Pairs) != 2 || *pairs.Pairs[0].Values["branch"] != "main" || pairs.Pairs[0].N != 3 {
		t.Fatalf("pairs = %+v", pairs)
	}
	if v, ok := pairs.Pairs[0].Values["repo"]; !ok || v != nil {
		t.Errorf("repo = %v, %v; want null", v, ok)
	}
	var facets struct {
		Facets map[string][]struct {
			Value *string
			N     int
		}
	}
	f.getJSON(t, "/api/focus/facets?app=shop-api&focus="+url.QueryEscape(`{"repo":null}`), &facets)
	if _, ok := facets.Facets["repo"]; ok || len(facets.Facets) != 2 {
		t.Errorf("unconstrained facets = %v", facets.Facets)
	}
	if b := facets.Facets["branch"]; len(b) != 2 || *b[0].Value != "main" {
		t.Errorf("branch = %+v", b)
	}
	facets.Facets = nil // Unmarshal merges into a map it already holds
	f.getJSON(t, "/api/focus/facets?app=shop-api&facets=branch", &facets)
	if len(facets.Facets) != 1 || len(facets.Facets["branch"]) != 2 {
		t.Errorf("facets=branch: %v", facets.Facets)
	}
	for _, bad := range []string{"app=*", "app=shop-api&facets=bogus", "app=shop-api&pairs=host,nope", "app=shop-api&pairs=", "app=shop-api&focus=%7Bbad"} {
		code, b := f.do(t, http.MethodGet, "/api/focus/facets?"+bad, "", "")
		wantError(t, code, 400, b)
	}
}

// TestFacetsSkipLegacy: a legacy facet name (host, service, commit) in
// pairs= or facets= is skipped for one release, not a 400.
func TestFacetsSkipLegacy(t *testing.T) {
	f := newRunsFixture(t)
	var pairs struct {
		Pairs []struct{ Values map[string]*string }
	}
	f.getJSON(t, "/api/focus/facets?app=shop-api&pairs=host,repo,branch", &pairs)
	if len(pairs.Pairs) != 2 {
		t.Fatalf("pairs = %+v", pairs)
	}
	for _, p := range pairs.Pairs {
		if _, r := p.Values["repo"]; len(p.Values) != 2 || !r || p.Values["branch"] == nil {
			t.Errorf("pair keys = %v; want repo and branch only", p.Values)
		}
	}
	var facets struct{ Facets map[string]any }
	f.getJSON(t, "/api/focus/facets?app=shop-api&facets=service,commit,branch", &facets)
	if _, ok := facets.Facets["branch"]; len(facets.Facets) != 1 || !ok {
		t.Errorf("facets = %v; want branch only", facets.Facets)
	}
	// Only legacy names: an empty answer, not a 400 or every facet.
	pairs.Pairs = nil
	f.getJSON(t, "/api/focus/facets?app=shop-api&pairs=host", &pairs)
	if len(pairs.Pairs) != 0 {
		t.Errorf("pairs=host = %+v; want none", pairs)
	}
	facets.Facets = nil
	f.getJSON(t, "/api/focus/facets?app=shop-api&facets=service,commit", &facets)
	if len(facets.Facets) != 0 {
		t.Errorf("facets=service,commit = %v; want none", facets.Facets)
	}
}

func TestLocateNothing(t *testing.T) {
	f := newRunsFixture(t)
	var got struct {
		Step       string
		App        string
		Focus      map[string]*string
		Candidates []struct{ App string }
		URL        string
	}
	f.getJSON(t, "/api/focus/locate?repo="+url.QueryEscape("git@github.com:me/shop.git")+"&branch=new&host=laptop&app=shop", &got)
	// No app shop: run's shop-api ("<dir>-<cmd>") is where the records will go.
	if got.Step != "none" || got.App != "shop-api" {
		t.Errorf("located %+v", got)
	}
	if _, host := got.Focus["host"]; len(got.Focus) != 3 || host || *got.Focus["env"] != "local/dev" || *got.Focus["repo"] != "git@github.com:me/shop.git" ||
		*got.Focus["branch"] != "new" {
		t.Errorf("focus = %v", got.Focus)
	}
	const want = "/?app=shop-api&env=local%2Fdev"
	if got.URL != want {
		t.Errorf("url = %s; want %s", got.URL, want)
	}
	if len(got.Candidates) != 2 {
		t.Errorf("candidates = %+v", got.Candidates)
	}
	// A match: the URL carries the branch and never the repo.
	f.getJSON(t, "/api/focus/locate?repo="+url.QueryEscape("git@github.com:me/shop.git")+"&branch=fix-bids&host=laptop", &got)
	if got.Step != "branch" || got.App != "shop-api" || got.URL != "/?app=shop-api&env=local%2Fdev&branch=fix-bids" {
		t.Errorf("branch: %+v", got)
	}
	code, b := f.do(t, http.MethodGet, "/api/focus/locate?branch=x&app=*", "", "")
	wantError(t, code, 400, b)
}

// TestPageFocus: the page URL carries env and a matched branch, never the
// repo, and no branch that wasn't matched.
func TestPageFocus(t *testing.T) {
	str := func(s string) *string { return &s }
	env, repo := str("local/dev"), str("r")
	for _, c := range []struct {
		step   string
		branch *string
		absent bool
		want   *string // the branch kept; nil: env alone
	}{
		{step: store.StepRepoBranch, branch: str("main"), want: str("main")},
		{step: store.StepBranch, branch: str("main"), want: str("main")},
		{step: store.StepRepoCommit, branch: str("main"), want: str("main")},
		{step: store.StepCommit, branch: str("main"), want: str("main")},
		{step: store.StepRepoCommit},
		{step: store.StepCommit},
		{step: store.StepNoBranch, absent: true},
		{step: store.StepNone, branch: str("new")},
	} {
		f := query.Focus{App: "shop", Tests: true, Constraints: map[query.Facet]*string{query.FacetEnv: env, query.FacetRepo: repo}}
		if !c.absent {
			f.Constraints[query.FacetBranch] = c.branch
		}
		n := len(f.Constraints)
		got := pageFocus(c.step, f)
		want := map[query.Facet]*string{query.FacetEnv: env}
		if c.want != nil {
			want[query.FacetBranch] = c.want
		}
		if !reflect.DeepEqual(got.Constraints, want) || !got.Tests || got.App != "shop" {
			t.Errorf("%s %v: %+v", c.step, c.branch, got)
		}
		if len(f.Constraints) != n {
			t.Errorf("%s: pageFocus changed its argument: %v", c.step, f.Constraints)
		}
	}
}

func TestSessionHost(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	st := store.New(store.ModeHistorical)
	srv := httptest.NewServer(New(Options{Store: st, ConfigBase: t.TempDir(), Host: "laptop"}))
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/api/session")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct{ Host string }
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || got.Host != "laptop" {
		t.Errorf("host = %q, %v", got.Host, err)
	}
}

// TestFocusURL: the page URL of a test-mode focus carries mode=tests after
// its facets, and /api/focus/locate?tests=1 locates in test mode (here no
// test rows: step none, the mode kept in the focus and the URL).
func TestFocusURL(t *testing.T) {
	f := query.Focus{Tests: true, Constraints: map[query.Facet]*string{query.FacetBranch: nil}}
	if got, want := focusURL("shop", f), "/?app=shop&branch=&mode=tests"; got != want {
		t.Errorf("focusURL = %s; want %s", got, want)
	}
	if got := focusURL("shop", query.Focus{}); strings.Contains(got, "mode=") {
		t.Errorf("app mode focusURL = %s", got)
	}
	fx := newRunsFixture(t)
	var got struct {
		Step  string
		App   string
		Focus map[string]any
		URL   string
	}
	fx.getJSON(t, "/api/focus/locate?repo="+url.QueryEscape("git@github.com:me/shop.git")+"&branch=main&host=laptop&app=shop&tests=1", &got)
	if got.Step != "none" || got.Focus["tests"] != true || !strings.HasSuffix(got.URL, "&mode=tests") {
		t.Errorf("tests=1: %+v", got)
	}
	got.Focus = nil
	fx.getJSON(t, "/api/focus/locate?repo="+url.QueryEscape("git@github.com:me/shop.git")+"&branch=main&host=laptop&app=shop", &got)
	if got.Step != "branch" || got.Focus["tests"] != nil || strings.Contains(got.URL, "mode=") {
		t.Errorf("app mode: %+v", got)
	}
	code, b := fx.do(t, http.MethodGet, "/api/focus/locate?branch=x&tests=maybe", "", "")
	wantError(t, code, 400, b)
}

// TestFocusLocateTempDropsWorktree: a temporary store's locate that finds
// nothing answers app and env only; a match is the same as serve's.
func TestFocusLocateTempDropsWorktree(t *testing.T) {
	line := strings.Replace(focusSpanLine("1", "11", "", "GET /a", "server", "01", "main", "I1"),
		`"otel.resource.vcs.ref.head.name"`, `"otel.resource.vcs.repository.url.full":"https://github.com/me/shop","otel.resource.vcs.ref.head.name"`, 1)
	p := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(p, []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	type located struct {
		Step  string
		App   string
		Focus map[string]*string
	}
	none := "/api/focus/locate?repo=" + url.QueryEscape("git@github.com:me/other.git") + "&branch=new&host=laptop&app=shop"
	match := "/api/focus/locate?repo=" + url.QueryEscape("https://github.com/me/shop") + "&branch=main&host=laptop"
	for _, temp := range []bool{false, true} {
		f := newFixtureWith(t, func(o *Options) { o.Temp = temp }, p)
		var got located
		f.getJSON(t, none, &got)
		_, hasRepo := got.Focus["repo"]
		_, hasBranch := got.Focus["branch"]
		if got.Step != "none" || got.App != "shop-api" || got.Focus["env"] == nil {
			t.Errorf("temp=%v none: %+v", temp, got)
		}
		if hasRepo == temp || hasBranch == temp {
			t.Errorf("temp=%v none: focus %v (repo %v, branch %v)", temp, got.Focus, hasRepo, hasBranch)
		}
		got = located{}
		f.getJSON(t, match, &got)
		if got.Step != "repo+branch" || got.Focus["repo"] == nil || *got.Focus["branch"] != "main" {
			t.Errorf("temp=%v match: %+v", temp, got)
		}
	}
}
