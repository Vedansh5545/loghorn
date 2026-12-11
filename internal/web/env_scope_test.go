package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEnvScope: /api/query reads the focus's mode and env: the staging test
// run's spans are test records, so app mode never shows them and test mode
// shows only them (the old "tests":"only" too); within a mode an env
// narrows, "*" is every environment, and a NULL env is a 400. The env list
// is per mode.
func TestEnvScope(t *testing.T) {
	test := func(span, at, inst string) string {
		l := focusSpanLine("5", span, "", "TestCart", "internal", at, "main", inst)
		return strings.Replace(l, `"attributes":{}`, `"attributes":{},"otel.resource.test.run.id":"T1","otel.resource.deployment.environment.name":"staging"`, 1)
	}
	lines := []string{
		focusSpanLine("1", "11", "", "GET /a", "server", "01", "main", "I1"),
		test("51", "02", "T-a"),
		test("52", "03", "T-b"),
	}
	p := filepath.Join(t.TempDir(), "envs.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, p)
	main := `,"focus":{"host":"laptop","branch":"main"%s}`
	for env, want := range map[string]int{
		`,"env":"local/dev"`: 1, `,"env":"local/staging"`: 0, `,"env":"*"`: 1, ``: 1,
		`,"tests":true,"env":"local/dev"`: 0, `,"tests":true,"env":"local/staging"`: 2, `,"tests":true,"env":"*"`: 2, `,"tests":true`: 2,
		`,"tests":"only"`: 2, `,"env":"dev/test"`: 2, `,"env":"dev/app"`: 1,
	} {
		if n := matched(t, f, "shop-api", strings.Replace(main, "%s", env, 1)); n != want {
			t.Errorf("focus %s: %d spans; want %d", env, n, want)
		}
	}
	code, b := f.do(t, http.MethodPost, "/api/query", `{"source":"otel","app":"shop-api","focus":{"env":null}}`, "")
	wantError(t, code, 400, b)
	// The app's environments, newest first.
	var envs struct {
		Facets map[string][]struct{ Value *string }
	}
	for focus, want := range map[string]string{"": "local/dev", `{"tests":true}`: "local/staging"} {
		f.getJSON(t, "/api/focus/facets?app=shop-api&facets=env&focus="+url.QueryEscape(focus), &envs)
		if e := envs.Facets["env"]; len(e) != 1 || e[0].Value == nil || *e[0].Value != want {
			t.Errorf("focus %s: env facet values %+v; want %s", focus, envs, want)
		}
	}
}
