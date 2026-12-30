package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/favorites"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
)

func TestSQLListsFavorites(t *testing.T) {
	base := t.TempDir()
	book := &favorites.Book{Base: base}
	q := query.Query{Filters: []query.Filter{{Field: "severity_text", Op: "=", Values: []string{"ERROR"}}}}
	if _, err := book.Create("*", favorites.ScopeGlobal, favorites.Favorite{Name: "Everywhere", Query: q}); err != nil {
		t.Fatal(err)
	}
	if _, err := book.Create("shop-api", favorites.ScopeApp, favorites.Favorite{Name: "Shop errors", Query: q}); err != nil {
		t.Fatal(err)
	}
	c, _ := sqlServerBase(t, 1, base)
	resp, body := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT id, name, scope, app_key FROM loghorn.favorites","format":"jsonl","limit":1000}`)
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	got := map[string]string{} // id -> scope/app_key
	var app, global bool
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		var r struct{ ID, Scope, App_key, Name string }
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		got[r.ID] = r.Scope
		app = app || (r.Name == "Shop errors" && r.Scope == "app" && r.App_key == "shop-api")
		global = global || (r.Name == "Everywhere" && r.Scope == "global" && r.App_key == "")
	}
	if !app || !global {
		t.Fatalf("app=%v global=%v in %s", app, global, body)
	}
	for _, b := range favorites.Builtins() {
		if !b.InMode(favorites.ModeApp) {
			continue // the request is in app mode
		}
		if got[b.ID] != "global" {
			t.Errorf("built-in %s missing or not global: %q", b.ID, got[b.ID])
		}
	}
}

// TestFavoriteURL: a favorite's link is its app's page, or the one of no app,
// with its id and what its query changes; a this-run range reads as all, and
// a focus, cell or offset is left out.
func TestFavoriteURL(t *testing.T) {
	builtin := func(id string) favorites.Listed {
		for _, b := range favorites.Builtins() {
			if b.ID == id {
				return favorites.Listed{Favorite: b.Favorite, Scope: favorites.ScopeGlobal, Builtin: true}
			}
		}
		t.Fatalf("no built-in %s", id)
		return favorites.Listed{}
	}
	q := query.Query{
		Source: record.SourceOtel, Columns: []string{"name"}, Range: query.Range{From: "this-run"}, Offset: 5,
		Focus: &query.Focus{App: "shop-api"}, Cell: &query.HeatCell{},
	}
	slow := func(scope favorites.Scope, app string) favorites.Listed {
		return favorites.Listed{Favorite: favorites.Favorite{ID: "slow", Query: q}, Scope: scope, App: app}
	}
	const cols = "&q=%7B%22columns%22:%5B%22name%22%5D,%22fill%22:false%7D"
	spans := builtin("all_spans")
	ofApp := spans // an override of All spans that changes nothing
	ofApp.Scope, ofApp.App = favorites.ScopeApp, "shop-api"
	for _, c := range []struct {
		name  string
		port  int
		l     favorites.Listed
		tests bool
		want  string
	}{
		{"app", 4380, slow(favorites.ScopeApp, "shop-api"), false, "http://127.0.0.1:4380/app/shop-api?fav=app:slow" + cols},
		{"app, tests", 4380, slow(favorites.ScopeApp, "shop-api"), true, "http://127.0.0.1:4380/tests/shop-api?fav=app:slow" + cols},
		{"global", 4380, slow(favorites.ScopeGlobal, ""), false, "http://127.0.0.1:4380/app?fav=global:slow" + cols},
		{"global, tests", 0, slow(favorites.ScopeGlobal, ""), true, "/tests?fav=global:slow" + cols},
		// /app alone would open the last query.
		{"All spans", 0, spans, false, "/app?fav=global:all_spans"},
		{"All logs", 0, builtin("all_logs"), false, "/app?q=%7B%22source%22:%22log%22%7D"},
		{"an app's own", 0, ofApp, false, "/app/shop-api?fav=app:all_spans"},
	} {
		if got := favoriteURL(c.port, c.l, c.tests); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestSQLFavoritesFileBroken(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "queries.toml"), []byte("this is [not toml"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ := sqlServerBase(t, 1, base)
	resp, body := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT count(*) AS n FROM loghorn.favorites WHERE id = 'kind_server'"}`)
	if resp.StatusCode != 200 || body != "n\n1\n" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	if n := resp.Header.Get("X-Loghorn-Note"); !strings.HasPrefix(n, "favorites unavailable") {
		t.Fatalf("note = %q", n)
	}
}

// TestSQLFavoritesByMode: /api/sql lists, and makes views for, the
// favorites of its mode only; their links open that mode.
func TestSQLFavoritesByMode(t *testing.T) {
	base := t.TempDir()
	book := &favorites.Book{Base: base}
	q := query.Query{Columns: []string{"name"}}
	if _, err := book.Create("*", favorites.ScopeGlobal, favorites.Favorite{Name: "Appy", Query: q}); err != nil {
		t.Fatal(err)
	}
	if _, err := book.Create("*", favorites.ScopeGlobal, favorites.Favorite{Name: "Testy", Modes: []string{favorites.ModeTest}, Query: q}); err != nil {
		t.Fatal(err)
	}
	c, _ := sqlServerBase(t, 1, base)
	for _, m := range []struct {
		tests     bool
		has, lack string
	}{{false, "appy", "testy"}, {true, "testy", "appy"}} {
		run := func(sql string) (int, string) {
			t.Helper()
			req, err := json.Marshal(map[string]any{"sql": sql, "tests": m.tests})
			if err != nil {
				t.Fatal(err)
			}
			resp, body := postSQL(t, c, "http://loghorn/api/sql", string(req))
			return resp.StatusCode, body
		}
		code, body := run("SELECT id FROM loghorn.favorites WHERE id IN ('appy','testy','kind_server') ORDER BY id")
		want := "id\nappy\nkind_server\n"
		if m.tests {
			want = "id\ntesty\n"
		}
		if code != 200 || body != want {
			t.Errorf("tests=%v: favorites = %d %q, want %q", m.tests, code, body, want)
		}
		if code, body = run(`SELECT count(*) AS n FROM favorites."` + m.has + `"`); code != 200 {
			t.Errorf("tests=%v: view %s: %d %s", m.tests, m.has, code, body)
		}
		if code, body = run(`SELECT count(*) AS n FROM favorites."` + m.lack + `"`); code == 200 {
			t.Errorf("tests=%v: view %s exists: %s", m.tests, m.lack, body)
		}
		_, body = run("SELECT url FROM loghorn.favorites WHERE id = '" + m.has + "'")
		if got := strings.Contains(body, "/tests?fav="); got != m.tests {
			t.Errorf("tests=%v: url %q", m.tests, body)
		}
	}
}
