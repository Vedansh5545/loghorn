package query

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

// envFocus is f with env constrained to env.
func envFocus(f Focus, env string) Focus {
	if f.Constraints == nil {
		f.Constraints = map[Facet]*string{}
	}
	f.Constraints[FacetEnv] = &env
	return f
}

// TestFocusOldKeys: env= and env=* are no constraint; env is never NULL;
// tests is never written; -focus refuses tests=.
func TestFocusOldKeys(t *testing.T) {
	if v, _ := FocusFromValues(url.Values{"run": {"all"}, "tests": {"yes"}}); v == nil || v.Env() != "" || v.Tests {
		t.Errorf("tests=yes: %+v; want app mode, no env", v)
	}
	for _, e := range []string{"*", ""} {
		v, err := FocusFromValues(url.Values{"env": {e}})
		if _, has := v.Constraints[FacetEnv]; err != nil || v == nil || v.Env() != "" || has {
			t.Errorf("env=%q: %+v, %v; want no env constraint", e, v, err)
		}
	}
	for _, c := range []struct {
		js, env string
		tests   bool
	}{
		{`{"run":"all","tests":"only"}`, "", true},
		{`{"tests":"only","env":"gcp/staging"}`, "gcp/staging", true},
		{`{"tests":"all"}`, "", false},
		{`{"tests":false}`, "", false},
		{`{"env":"*"}`, "", false},
		{`{"env":""}`, "", false},
	} {
		var f Focus
		if err := json.Unmarshal([]byte(c.js), &f); err != nil || f.Env() != c.env || f.Tests != c.tests || f.Validate() != nil {
			t.Errorf("%s: %+v, %v; want env %q tests %v", c.js, f, err, c.env, c.tests)
		}
		if _, has := f.Constraints[FacetEnv]; has != (c.env != "") {
			t.Errorf("%s: constraints %v", c.js, f.Constraints)
		}
	}
	var bad Focus
	if err := json.Unmarshal([]byte(`{"tests":1}`), &bad); err == nil {
		t.Error(`{"tests":1} decoded`)
	}
	var null Focus
	if err := json.Unmarshal([]byte(`{"env":null}`), &null); err != nil {
		t.Fatal(err)
	}
	if err := null.Validate(); err == nil || !strings.Contains(err.Error(), "env: want an environment") {
		t.Errorf("env null: Validate %v", err)
	}
	if err := (Focus{Constraints: map[Facet]*string{FacetEnv: nil}}).Validate(); err == nil || !strings.Contains(err.Error(), "env: want an environment") {
		t.Errorf("FacetEnv nil: Validate %v", err)
	}
	if _, err := ParseFocusFlag("tests=only"); err == nil || err.Error() != "focus: tests= was removed: add -tests" {
		t.Errorf("-focus tests=only: %v", err)
	}
	if _, err := ParseFocusFlag("env=dev/app"); err == nil ||
		err.Error() != "focus: env=dev/app was removed: app data is the default; drop env= or use env=local/dev" {
		t.Errorf("-focus env=dev/app: %v", err)
	}
	fl, err := ParseFocusFlag("env=gcp/staging,branch=main")
	if err != nil || fl.Env() != "gcp/staging" || *fl.Constraints[FacetBranch] != "main" {
		t.Errorf("-focus env=gcp/staging: %+v, %v", fl, err)
	}
	if s := fl.String(); s != "env=gcp/staging branch=main" {
		t.Errorf("String %q", s)
	}
	for _, s := range []string{"env=*", "env=", "env=local/dev,env=*"} {
		fl, err := ParseFocusFlag(s)
		if _, has := fl.Constraints[FacetEnv]; err != nil || has {
			t.Errorf("-focus %s: %+v, %v; want no env constraint", s, fl, err)
		}
	}
	f := envFocus(Focus{}, "gcp/staging")
	vals := f.Values()
	if vals.Get("env") != "gcp/staging" || vals.Has("tests") || vals.Has("mode") {
		t.Errorf("Values %v", vals)
	}
	if b, err := json.Marshal(f); err != nil || string(b) != `{"env":"gcp/staging"}` {
		t.Errorf("marshal %s, %v", b, err)
	}
	if strings.Contains(f.Key(), "tests") || !strings.Contains(f.Key(), `env="gcp/staging"`) {
		t.Errorf("Key %q", f.Key())
	}
}

// TestFocusLegacyEnvMode: the old modes as environments (env=dev/test,
// env=dev/app) and tests=only land in their mode with no env constraint,
// in URL parameters and JSON; the mode is written as mode=tests and
// "tests":true; -focus refuses the old envs, naming -tests.
func TestFocusLegacyEnvMode(t *testing.T) {
	for _, c := range []struct {
		q     string
		tests bool
		env   string
	}{
		{"env=dev/test", true, ""},
		{"env=dev/app", false, ""},
		{"tests=only", true, ""},
		{"mode=tests&env=gcp/staging", true, "gcp/staging"},
		{"mode=tests", true, ""},
		{"mode=app", false, ""},
	} {
		v, _ := url.ParseQuery(c.q)
		f, err := FocusFromValues(v)
		if err != nil || f == nil {
			t.Errorf("%s: %+v, %v; want a focus", c.q, f, err)
			continue
		}
		if f.Tests != c.tests || f.Env() != c.env {
			t.Errorf("%s: tests %v env %q; want %v %q", c.q, f.Tests, f.Env(), c.tests, c.env)
		}
		if _, has := f.Constraints[FacetEnv]; has != (c.env != "") {
			t.Errorf("%s: constraints %v", c.q, f.Constraints)
		}
	}
	for _, c := range []struct {
		js    string
		tests bool
		env   string
	}{
		{`{"env":"dev/test"}`, true, ""},
		{`{"env":"dev/app","branch":"main"}`, false, ""},
		{`{"tests":"only"}`, true, ""},
		{`{"tests":true}`, true, ""},
		{`{"tests":true,"env":"local/test"}`, true, "local/test"},
	} {
		var f Focus
		if err := json.Unmarshal([]byte(c.js), &f); err != nil || f.Tests != c.tests || f.Env() != c.env {
			t.Errorf("%s: %+v, %v; want tests %v env %q", c.js, f, err, c.tests, c.env)
		}
	}
	if _, err := ParseFocusFlag("env=dev/test"); err == nil || !strings.Contains(err.Error(), "add -tests") {
		t.Errorf("-focus env=dev/test: %v", err)
	}
	if f, err := ParseFocusFlag("env=gcp/staging"); err != nil || f.Env() != "gcp/staging" || f.Tests {
		t.Errorf("-focus env=gcp/staging: %+v, %v", f, err)
	}
	tf := Focus{Tests: true}
	v := tf.Values()
	if v.Get("mode") != "tests" || v.Has("tests") {
		t.Errorf("Values = %v; want mode=tests and no tests key", v)
	}
	if back, err := FocusFromValues(v); err != nil || back == nil || !back.Tests {
		t.Errorf("Values round trip = %+v, %v", back, err)
	}
	if b, err := json.Marshal(tf); err != nil || string(b) != `{"tests":true}` {
		t.Errorf("Marshal = %s, %v", b, err)
	}
	tf.App = "shop"
	tf.Constraints = map[Facet]*string{FacetBranch: nil}
	if b, _ := json.Marshal(tf); string(b) != `{"tests":true,"branch":null}` {
		t.Errorf("Marshal with a branch = %s", b)
	}
	var back Focus
	if b, _ := json.Marshal(tf); json.Unmarshal(b, &back) != nil || !back.Tests || len(back.Constraints) != 1 {
		t.Errorf("JSON round trip = %+v", back)
	}
	app := Focus{App: "shop", Constraints: tf.Constraints}
	if tf.Key() == app.Key() || !strings.Contains(tf.Key(), "mode=tests") {
		t.Errorf("Key %q vs app %q", tf.Key(), app.Key())
	}
	if s := tf.String(); s != "branch=(none) (tests)" {
		t.Errorf("String = %q", s)
	}
	if s := (Focus{Tests: true}).String(); s != "(tests)" {
		t.Errorf("bare String = %q", s)
	}
}

// TestBoundCarriesMode: every condition ends with the mode; a nil focus is
// app mode; All apps keeps only the mode.
func TestBoundCarriesMode(t *testing.T) {
	if c, args := (*Focus)(nil).Bound(); c != "_test = ?" || len(args) != 1 || args[0] != false {
		t.Errorf("nil Bound = %q %v", c, args)
	}
	tf := &Focus{App: "shop", Tests: true, Constraints: map[Facet]*string{FacetEnv: sp("local/dev")}}
	c, args := tf.Bound()
	if !strings.HasSuffix(c, "_test = ?") || len(args) != 2 || args[len(args)-1] != true {
		t.Errorf("tests Bound = %q %v", c, args)
	}
	if mc, err := (*Focus)(nil).ModelCond(); mc != "test = false" || err != nil {
		t.Errorf("nil ModelCond = %q, %v", mc, err)
	}
	if mc, _ := tf.ModelCond(); !strings.HasSuffix(mc, " AND test = true") {
		t.Errorf("tests ModelCond = %q", mc)
	}
	for _, app := range []string{"*", ""} {
		all := tf.ForApp(app)
		if all == nil || !all.Tests || len(all.Constraints) != 0 || all.App != app {
			t.Errorf("ForApp(%q) = %+v; want the mode only", app, all)
		}
	}
	if one := tf.ForApp("cart"); one.App != "cart" || !one.Tests || one.Env() != "local/dev" || tf.App != "shop" {
		t.Errorf("ForApp(cart) = %+v (f %+v)", one, tf)
	}
	if (*Focus)(nil).ForApp("*") != nil || (*Focus)(nil).ForApp("shop") != nil {
		t.Error("nil ForApp is not nil")
	}
	if (*Focus)(nil).Mode() || !tf.Mode() {
		t.Error("Mode")
	}
}

// TestFacetEnvColumn: the env facet is the env_key column, never an
// attribute.
func TestFacetEnvColumn(t *testing.T) {
	if FacetEnv.Column() != "env_key" || FacetEnv.Attr() != "" {
		t.Errorf("FacetEnv column %q attr %q", FacetEnv.Column(), FacetEnv.Attr())
	}
}
