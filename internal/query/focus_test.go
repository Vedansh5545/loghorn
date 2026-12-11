package query

import (
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func sp(s string) *string { return &s }

func TestFocusJSON(t *testing.T) {
	f := Focus{App: "shop", Constraints: map[Facet]*string{
		FacetBranch: nil, FacetEnv: sp("local/dev"), FacetRepo: sp("https://x/shop.git"),
	}}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"env":"local/dev","repo":"https://x/shop.git","branch":null}`
	if string(b) != want {
		t.Errorf("Marshal = %s; want %s", b, want)
	}
	var g Focus
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	f.App = "" // not in the JSON
	if !reflect.DeepEqual(g, f) {
		t.Errorf("round trip = %+v; want %+v", g, f)
	}
	if v, ok := g.Constraints[FacetBranch]; !ok || v != nil {
		t.Errorf("branch = %v, %v; want a NULL constraint", v, ok)
	}
	if _, ok := (Focus{Constraints: map[Facet]*string{FacetBranch: nil}}).Constraints[FacetRepo]; ok {
		t.Error("repo is constrained; want absent")
	}

	// Key order is stable whatever the map order.
	for range 20 {
		if b2, _ := json.Marshal(f); string(b2) != want {
			t.Fatalf("unstable: %s", b2)
		}
	}

	if err := json.Unmarshal([]byte(`{"bogus":"x"}`), &g); err == nil || !strings.Contains(err.Error(), `focus: unknown facet "bogus"`) {
		t.Errorf("bogus: err = %v", err)
	}
	if err := json.Unmarshal([]byte(`{"branch":1}`), &g); err == nil {
		t.Error("a number value decoded")
	}
	if b, _ := json.Marshal(Focus{}); string(b) != `{}` {
		t.Errorf("zero focus = %s", b)
	}

	// Inside a query.
	var q Query
	if err := json.Unmarshal([]byte(`{"app":"shop","focus":{"branch":"main"}}`), &q); err != nil {
		t.Fatal(err)
	}
	if q.Focus == nil || *q.Focus.Constraints[FacetBranch] != "main" {
		t.Errorf("query focus = %+v", q.Focus)
	}
	if err := json.Unmarshal([]byte(`{"focus":{"bogus":1}}`), &q); err == nil {
		t.Error("query with a bogus focus decoded")
	}
}

// TestFocusJSONIgnoresLegacyKeys: an old focus's run and at are skipped,
// not refused, and never written back.
func TestFocusJSONIgnoresLegacyKeys(t *testing.T) {
	var f Focus
	if err := json.Unmarshal([]byte(`{"run":"this","at":"2026-01-01T00:00:00Z","host":"laptop","service":null,"commit":"abc","branch":"main"}`), &f); err != nil {
		t.Fatal(err)
	}
	want := Focus{Constraints: map[Facet]*string{FacetBranch: sp("main")}}
	if !reflect.DeepEqual(f, want) {
		t.Errorf("Unmarshal = %+v; want %+v", f, want)
	}
	if b, _ := json.Marshal(f); string(b) != `{"branch":"main"}` {
		t.Errorf("Marshal = %s; want {\"branch\":\"main\"}", b)
	}
	// A legacy value of any type is skipped too.
	if err := json.Unmarshal([]byte(`{"run":1,"at":null}`), &f); err != nil || f.Constraints != nil {
		t.Errorf("odd legacy values = %+v, %v", f, err)
	}
	for _, v := range []url.Values{
		{"run": {"this"}},
		{"run": {"all"}, "at": {"yesterday"}},
		{"run": {"this"}, "service": {"shop"}}, // service alone is the app alias
		{"host": {"laptop"}, "commit": {"abc"}},
	} {
		if f, err := FocusFromValues(v); f != nil || err != nil {
			t.Errorf("FocusFromValues(%v) = %+v, %v; want nil, nil", v, f, err)
		}
	}
	f2, err := FocusFromValues(url.Values{"run": {"this"}, "at": {"x"}, "host": {"laptop"}, "service": {"shop-api"}, "commit": {"abc"}, "branch": {"main"}})
	if err != nil || f2 == nil || !reflect.DeepEqual(*f2, want) {
		t.Errorf("FocusFromValues with a branch = %+v, %v; want %+v", f2, err, want)
	}
	for _, k := range []string{"run", "at", "host", "service", "commit"} {
		found := false
		for _, l := range LegacyFocusKeys {
			found = found || l == k
		}
		if !found {
			t.Errorf("LegacyFocusKeys lacks %q", k)
		}
	}
}

func TestFocusFlagRefusesRun(t *testing.T) {
	for _, s := range []string{"run=this", "run=all", "at=2026-01-01T00:00:00Z", "branch=main,run=this", "host=laptop", "service=shop-api", "commit=abc"} {
		_, err := ParseFocusFlag(s)
		if err == nil || !strings.Contains(err.Error(), "was removed") {
			t.Errorf("ParseFocusFlag(%q) = %v; want a was removed error", s, err)
		}
	}
	if _, err := ParseFocusFlag("run=this"); err == nil || !strings.Contains(err.Error(), "loghorn.run.id") {
		t.Errorf("run= error = %v; want it to name loghorn.run.id", err)
	}
	if _, err := ParseFocusFlag("at=2026-01-01T00:00:00Z"); err == nil || !strings.Contains(err.Error(), "range") {
		t.Errorf("at= error = %v; want it to name the range", err)
	}
}

func TestFocusValidate(t *testing.T) {
	if err := (Focus{Constraints: map[Facet]*string{"bogus": nil}}).Validate(); err == nil {
		t.Error("an unknown facet validated")
	}
	if err := (Focus{Constraints: map[Facet]*string{FacetEnv: nil}}).Validate(); err == nil {
		t.Error("a NULL env validated")
	}
	q := Query{Focus: &Focus{Constraints: map[Facet]*string{FacetEnv: nil}}}
	if err := q.Validate(sch()); err == nil || !strings.Contains(err.Error(), "focus") {
		t.Errorf("Query.Validate = %v; want the focus error", err)
	}
}

func TestFocusValuesAndFlag(t *testing.T) {
	v, _ := url.ParseQuery("repo=https://x/shop.git&branch=")
	f, err := FocusFromValues(v)
	if err != nil {
		t.Fatal(err)
	}
	want := Focus{Constraints: map[Facet]*string{FacetRepo: sp("https://x/shop.git"), FacetBranch: nil}}
	if f == nil || !reflect.DeepEqual(*f, want) {
		t.Errorf("FocusFromValues = %+v; want %+v", f, want)
	}
	if f, err := FocusFromValues(url.Values{"app": {"shop"}, "q": {"{}"}}); f != nil || err != nil {
		t.Errorf("no focus parameters = %+v, %v; want nil, nil", f, err)
	}
	// service alone is still the legacy app alias.
	if f, err := FocusFromValues(url.Values{"service": {"shop"}}); f != nil || err != nil {
		t.Errorf("service alone = %+v, %v; want nil, nil", f, err)
	}
	if f, _ := FocusFromValues(url.Values{"service": {"shop-api"}, "branch": {"main"}}); f == nil || len(f.Constraints) != 1 {
		t.Errorf("service with a branch = %+v; want the branch only", f)
	}

	flag, err := ParseFocusFlag("env=local/dev,repo=git@github.com:me/shop.git")
	if err != nil {
		t.Fatal(err)
	}
	v, _ = url.ParseQuery("env=local/dev&repo=git@github.com:me/shop.git")
	fv, _ := FocusFromValues(v)
	if !reflect.DeepEqual(flag, *fv) {
		t.Errorf("flag = %+v; values = %+v", flag, *fv)
	}
	if _, err := ParseFocusFlag("bogus=1"); err == nil {
		t.Error("bogus facet parsed")
	}
	if _, err := ParseFocusFlag("branch"); err == nil {
		t.Error("a pair with no = parsed")
	}
	nb, _ := ParseFocusFlag("branch=")
	if v, ok := nb.Constraints[FacetBranch]; !ok || v != nil {
		t.Errorf("branch= is %v, %v; want NULL", v, ok)
	}

	full := Focus{Constraints: map[Facet]*string{FacetRepo: sp("r"), FacetBranch: nil, FacetEnv: sp("dev")}}
	back, err := FocusFromValues(full.Values())
	if err != nil || !reflect.DeepEqual(*back, full) {
		t.Errorf("Values round trip = %+v, %v; want %+v", back, err, full)
	}
	if got := (Focus{}).Values(); len(got) != 0 {
		t.Errorf("zero Values = %v; want none", got)
	}
	if got, want := full.String(), "env=dev repo=r branch=(none)"; got != want {
		t.Errorf("String = %q; want %q", got, want)
	}
	a := Focus{App: "shop", Constraints: map[Facet]*string{FacetRepo: sp("r"), FacetBranch: nil}}
	b := Focus{App: "shop", Constraints: map[Facet]*string{FacetBranch: nil, FacetRepo: sp("r")}}
	if a.Key() != b.Key() {
		t.Errorf("Key differs: %q vs %q", a.Key(), b.Key())
	}
	c := Focus{App: "shop", Constraints: map[Facet]*string{FacetRepo: sp("r"), FacetBranch: sp("")}}
	if a.Key() == c.Key() {
		t.Error("NULL branch and empty branch share a key")
	}
	if a.Key() == (Focus{App: "other", Constraints: a.Constraints}).Key() {
		t.Error("the app is not in the key")
	}
}

// TestFocusBound: the record condition is the constraints in Facets order
// over all_records' columns, NULL as IS NULL, values bound, then the mode.
func TestFocusBound(t *testing.T) {
	f := &Focus{App: "shop", Constraints: map[Facet]*string{FacetBranch: nil, FacetEnv: sp("gcp/staging")}}
	c, args := f.Bound()
	if want := `_env = ? AND "vcs.ref.head.name" IS NULL AND _test = ?`; c != want || !reflect.DeepEqual(args, []any{"gcp/staging", false}) {
		t.Errorf("Bound = %q %v; want %q [gcp/staging false]", c, args, want)
	}
	for _, f := range []*Focus{nil, {App: "shop"}, {App: "shop", Constraints: map[Facet]*string{}}} {
		if c, args := f.Bound(); c != "_test = ?" || !reflect.DeepEqual(args, []any{false}) {
			t.Errorf("Bound(%+v) = %q %v; want the app mode only", f, c, args)
		}
	}
}

// TestFocusModelCond: the generated SQL's condition is the constraints over
// the model views' columns, values quoted literals, then the mode.
func TestFocusModelCond(t *testing.T) {
	f := &Focus{App: "shop", Constraints: map[Facet]*string{
		FacetEnv: sp("local/dev"), FacetRepo: sp("https://x/shop.git"), FacetBranch: sp("it's")}}
	got, err := f.ModelCond()
	want := `env_key = 'local/dev' AND "vcs.repository.url.full" = 'https://x/shop.git' AND "vcs.ref.head.name" = 'it''s' AND test = false`
	if err != nil || got != want {
		t.Errorf("ModelCond = %q, %v; want %q", got, err, want)
	}
	if got, err := (&Focus{Constraints: map[Facet]*string{FacetRepo: nil}}).ModelCond(); got != `"vcs.repository.url.full" IS NULL AND test = false` || err != nil {
		t.Errorf("NULL repo = %q, %v", got, err)
	}
	if got, err := (*Focus)(nil).ModelCond(); got != "test = false" || err != nil {
		t.Errorf("nil = %q, %v", got, err)
	}
	if _, err := (&Focus{Constraints: map[Facet]*string{FacetBranch: sp("a\x00b")}}).ModelCond(); err == nil {
		t.Error("a NUL byte was accepted")
	}
}

// TestFocusCondReadsNoJSON: neither condition reads attributes or _raw (nor
// the instance index).
func TestFocusCondReadsNoJSON(t *testing.T) {
	f := &Focus{App: "shop", Constraints: map[Facet]*string{FacetEnv: sp("local/dev"), FacetRepo: nil, FacetBranch: sp("main")}}
	b, _ := f.Bound()
	m, _ := f.ModelCond()
	for _, c := range []string{b, m} {
		for _, bad := range []string{"attributes", "_raw", "instances", "json_"} {
			if strings.Contains(c, bad) {
				t.Errorf("%q reads %s", c, bad)
			}
		}
	}
}

// TestWorktreeFocus: a worktree constrains repo and branch (nil is NULL);
// both nil is no worktree; a nil env is All environments.
func TestWorktreeFocus(t *testing.T) {
	f := WorktreeFocus("shop", sp("local/dev"), nil, sp("main"))
	if f.App != "shop" || f.Env() != "local/dev" || len(f.Constraints) != 3 || f.Constraints[FacetRepo] != nil || *f.Constraints[FacetBranch] != "main" {
		t.Errorf("worktree = %+v", f)
	}
	if f := WorktreeFocus("shop", sp("local/dev"), nil, nil); len(f.Constraints) != 1 {
		t.Errorf("no worktree = %+v; want env only", f)
	}
	if f := WorktreeFocus("shop", nil, sp("r"), nil); f.Env() != "" || len(f.Constraints) != 2 {
		t.Errorf("no env = %+v", f)
	}
}
