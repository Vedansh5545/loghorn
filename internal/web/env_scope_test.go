package web

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEnvScope: /api/query reads the focus's env: local/dev hides the
// staging test run's spans, local/staging shows only them, "*" is every
// environment, and a NULL env is a 400.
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
		`,"env":"local/dev"`: 1, `,"env":"local/staging"`: 2, `,"env":"*"`: 3, ``: 3,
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
	f.getJSON(t, "/api/focus/facets?app=shop-api&facets=env", &envs)
	if e := envs.Facets["env"]; len(e) != 2 || e[0].Value == nil || *e[0].Value != "local/staging" {
		t.Errorf("env facet values %+v", envs)
	}
}
