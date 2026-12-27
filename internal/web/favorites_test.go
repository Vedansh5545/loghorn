package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// favSpans are six spans of two apps: shop-api has a server span with an
// HTTP method, a client span with a database system, a server span with
// error status and an internal span; mail-worker a client span with an HTTP
// method and a server span.
const favSpans = `{"trace_id":"000000000000000000000000000f0001","span_id":"00000000000f0001","name":"GET /items","kind":"server","start":"2026-11-17T16:00:00.000Z","end":"2026-11-17T16:00:00.012Z","duration_ms":12,"attributes":{"http.request.method":"GET","http.response.status_code":200},"service.name":"shop-api"}
{"trace_id":"000000000000000000000000000f0001","span_id":"00000000000f0002","name":"SELECT items","kind":"client","start":"2026-11-17T16:00:01.000Z","end":"2026-11-17T16:00:01.005Z","duration_ms":5,"attributes":{"db.system.name":"postgresql"},"service.name":"shop-api"}
{"trace_id":"000000000000000000000000000f0002","span_id":"00000000000f0003","name":"checkout","kind":"server","status":"error","start":"2026-11-17T16:00:02.000Z","end":"2026-11-17T16:00:02.030Z","duration_ms":30,"attributes":{},"service.name":"shop-api"}
{"trace_id":"000000000000000000000000000f0003","span_id":"00000000000f0004","name":"sweep","kind":"internal","start":"2026-11-17T16:00:03.000Z","end":"2026-11-17T16:00:03.002Z","duration_ms":2,"attributes":{},"service.name":"shop-api"}
{"trace_id":"000000000000000000000000000f0004","span_id":"00000000000f0005","name":"POST /send","kind":"client","start":"2026-11-17T16:00:04.000Z","end":"2026-11-17T16:00:04.040Z","duration_ms":40,"attributes":{"http.request.method":"POST"},"service.name":"mail-worker"}
{"trace_id":"000000000000000000000000000f0005","span_id":"00000000000f0006","name":"deliver","kind":"server","start":"2026-11-17T16:00:05.000Z","end":"2026-11-17T16:00:05.009Z","duration_ms":9,"attributes":{},"service.name":"mail-worker"}
`

func newFavFixture(t *testing.T) *fixture {
	t.Helper()
	p := filepath.Join(t.TempDir(), "spans.jsonl")
	if err := os.WriteFile(p, []byte(favSpans), 0o644); err != nil {
		t.Fatal(err)
	}
	return newFixture(t, p)
}

type listedResp struct {
	ID         string
	Name       string
	Scope      string
	App        string
	Builtin    bool
	Pin        int
	Hidden     bool
	Count      *int
	CountError string
	Query      struct{ Source string }
}

func (f *fixture) favorites(t *testing.T, app, source string) []listedResp {
	t.Helper()
	var got struct{ Favorites []listedResp }
	f.getJSON(t, "/api/favorites?app="+app+"&source="+source+"&from=all", &got)
	if got.Favorites == nil {
		t.Fatalf("favorites of %s/%s: null list", app, source)
	}
	return got.Favorites
}

func find(ls []listedResp, scope, app, id string) (listedResp, bool) {
	for _, l := range ls {
		if l.Scope == scope && l.App == app && l.ID == id {
			return l, true
		}
	}
	return listedResp{}, false
}

// send does a write and decodes a 200 answer into v (nil skips it). Pass a
// fresh value each time: json.Unmarshal keeps fields the answer omits, so a
// reused struct still shows the previous answer's values.
func (f *fixture) send(t *testing.T, method, path, body string, v any) {
	t.Helper()
	code, b := f.do(t, method, path, body, "")
	if code != 200 {
		t.Fatalf("%s %s = %d %s", method, path, code, b)
	}
	if v != nil {
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("%s %s: %v in %s", method, path, err, b)
		}
	}
}

// TestFavoritesListCounts: every span built-in is listed with its exact
// count over the app's spans; logs built-ins are absent; Client · HTTP is
// listed with 0 (the page hides it).
func TestFavoritesListCounts(t *testing.T) {
	f := newFavFixture(t)
	ls := f.favorites(t, "shop-api", "otel")
	want := map[string]int{
		"kind_server": 2, "kind_client": 1, "kind_internal": 1, "kind_producer": 0, "kind_consumer": 0,
		"server_http": 1, "client_db": 1, "client_http": 0, "rpc": 0, "messaging": 0, "gen_ai": 0,
		"span_errors": 1, "span_stack_dumps": 0, "all_spans": 4,
	}
	if len(ls) != len(want) {
		t.Errorf("%d favorites listed, want %d: %+v", len(ls), len(want), ls)
	}
	for id, n := range want {
		l, ok := find(ls, "global", "", id)
		switch {
		case !ok:
			t.Errorf("%s not listed", id)
		case !l.Builtin || l.Query.Source != "otel":
			t.Errorf("%s = %+v", id, l)
		case l.Count == nil || l.CountError != "":
			t.Errorf("%s: no count (%q)", id, l.CountError)
		case *l.Count != n:
			t.Errorf("%s count = %d, want %d", id, *l.Count, n)
		}
	}
	for _, l := range f.favorites(t, "shop-api", "log") {
		if l.Query.Source != "log" && l.Query.Source != "" {
			t.Errorf("logs list has %+v", l)
		}
	}
	if _, ok := find(f.favorites(t, "shop-api", "log"), "global", "", "log_errors"); !ok {
		t.Error("log_errors missing from the logs list")
	}

	// A hidden built-in is listed, not counted.
	f.send(t, http.MethodPatch, "/api/favorites/global/rpc?app=shop-api", `{"hidden":true}`, nil)
	l, _ := find(f.favorites(t, "shop-api", "otel"), "global", "", "rpc")
	if !l.Hidden || l.Count != nil || l.CountError != "" {
		t.Errorf("hidden rpc = %+v", l)
	}
	code, b := f.do(t, http.MethodGet, "/api/favorites?app=shop-api&source=otel&from=yesterday", "", "")
	wantError(t, code, 400, b)
	code, b = f.do(t, http.MethodGet, "/api/favorites?app=shop-api&source=bogus", "", "")
	wantError(t, code, 400, b)
}

// TestFavoritesListAll: under All, each app's favorites are listed with
// their app and counted over that app only; built-ins over every app.
func TestFavoritesListAll(t *testing.T) {
	f := newFavFixture(t)
	q := `{"name":"Servers","scope":"app","query":{"source":"otel","filters":[{"field":"span.kind","op":"=","values":["server"]}]}}`
	for _, app := range []string{"shop-api", "mail-worker"} {
		f.send(t, http.MethodPost, "/api/favorites?app="+app, q, nil)
	}
	ls := f.favorites(t, "*", "otel")
	for app, n := range map[string]int{"shop-api": 2, "mail-worker": 1} {
		l, ok := find(ls, "app", app, "servers")
		if !ok || l.Count == nil || *l.Count != n {
			t.Errorf("%s Servers = %+v (found %v), want count %d", app, l, ok, n)
		}
	}
	if l, _ := find(ls, "global", "", "kind_server"); l.Count == nil || *l.Count != 3 {
		t.Errorf("kind_server under All = %+v, want 3", l)
	}
	if l, _ := find(ls, "global", "", "client_http"); l.Count == nil || *l.Count != 1 {
		t.Errorf("client_http under All = %+v, want 1", l)
	}
	// One app's list holds its own favorite only.
	mail := f.favorites(t, "mail-worker", "otel")
	if _, ok := find(mail, "app", "shop-api", "servers"); ok {
		t.Error("mail-worker lists shop-api's favorite")
	}
	if l, ok := find(mail, "app", "mail-worker", "servers"); !ok || l.Count == nil || *l.Count != 1 {
		t.Errorf("mail-worker Servers = %+v", l)
	}
}

// TestFavoritesListBadFavorite: a saved favorite that no longer fits the
// schema is listed with no count and the reason; the rest still count.
func TestFavoritesListBadFavorite(t *testing.T) {
	f := newFavFixture(t)
	dir := f.svcDir("shop-api")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := `format = 2

[[favorite]]
id = "bad-status"
name = "Bad status"
[favorite.query]
source = "otel"
[[favorite.query.filters]]
field = "http.response.status_code"
op = "="
values = ["abc"]
`
	if err := os.WriteFile(filepath.Join(dir, "queries.toml"), []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	ls := f.favorites(t, "shop-api", "otel")
	bad, ok := find(ls, "app", "shop-api", "bad-status")
	if !ok || bad.Count != nil || bad.CountError == "" {
		t.Fatalf("bad favorite = %+v (found %v)", bad, ok)
	}
	if l, _ := find(ls, "global", "", "kind_server"); l.Count == nil || *l.Count != 2 {
		t.Errorf("kind_server = %+v, want 2", l)
	}
	for _, l := range ls {
		if l.ID != "bad-status" && l.Count == nil {
			t.Errorf("%s not counted: %q", l.ID, l.CountError)
		}
	}
}

// TestFavoriteCRUD: create, rename, move app → global, pin, delete, and the
// refusals.
func TestFavoriteCRUD(t *testing.T) {
	f := newFavFixture(t)
	get := `"query":{"source":"otel","filters":[{"field":"http.request.method","op":"=","values":["GET"]}]}`
	var l listedResp
	f.send(t, http.MethodPost, "/api/favorites?app=shop-api", `{"name":"Slow GET","description":"d","scope":"app",`+get+`}`, &l)
	if l.ID == "" || l.Scope != "app" || l.App != "shop-api" || l.Name != "Slow GET" {
		t.Fatalf("created %+v", l)
	}
	id := l.ID
	data, err := os.ReadFile(filepath.Join(f.svcDir("shop-api"), "queries.toml"))
	if err != nil || strings.Contains(string(data), "shop-api") {
		t.Fatalf("queries.toml: %v\n%s", err, data)
	}
	code, b := f.do(t, http.MethodPost, "/api/favorites?app=shop-api", `{"name":"slow get","scope":"app",`+get+`}`, "")
	wantError(t, code, http.StatusConflict, b)
	code, b = f.do(t, http.MethodPost, "/api/favorites?app=shop-api", `{"name":"`+strings.Repeat("n", 101)+`","scope":"app",`+get+`}`, "")
	wantError(t, code, 400, b)
	bad := `{"name":"Bad","scope":"app","query":{"source":"otel","filters":[{"field":"http.response.status_code","op":"=","values":["abc"]}]}}`
	code, b = f.do(t, http.MethodPost, "/api/favorites?app=shop-api", bad, "")
	wantError(t, code, 400, b)
	code, b = f.do(t, http.MethodPost, "/api/favorites?app=shop-api", `{"name":"No scope",`+get+`}`, "")
	wantError(t, code, 400, b)

	f.send(t, http.MethodPut, "/api/favorites/app/"+id+"?app=shop-api", `{"name":"Slow GETs","scope":"app",`+get+`}`, &l)
	if l.ID != id || l.Name != "Slow GETs" || l.Scope != "app" {
		t.Fatalf("renamed %+v", l)
	}
	l = listedResp{} // omitempty fields absent from the answer keep old values
	f.send(t, http.MethodPut, "/api/favorites/app/"+id+"?app=shop-api", `{"name":"Slow GETs","scope":"global",`+get+`}`, &l)
	if l.ID != id || l.Scope != "global" || l.App != "" {
		t.Fatalf("moved %+v", l)
	}
	ls := f.favorites(t, "shop-api", "otel")
	if _, ok := find(ls, "app", "shop-api", id); ok {
		t.Error("still in the app file after the move")
	}
	if g, ok := find(ls, "global", "", id); !ok || g.Count == nil || *g.Count != 1 {
		t.Errorf("global %s = %+v (found %v), want count 1", id, g, ok)
	}
	f.send(t, http.MethodPatch, "/api/favorites/global/"+id+"?app=shop-api", `{"pinned":true}`, &l)
	if l.Pin != 1 {
		t.Fatalf("pinned %+v", l)
	}
	code, b = f.do(t, http.MethodPatch, "/api/favorites/global/"+id+"?app=shop-api", `{"hidden":true}`, "")
	wantError(t, code, 400, b) // only built-ins hide
	code, b = f.do(t, http.MethodDelete, "/api/favorites/global/kind_server?app=shop-api", "", "")
	wantError(t, code, 400, b) // an unedited built-in has nothing to reset
	code, b = f.do(t, http.MethodPut, "/api/favorites/bogus/"+id+"?app=shop-api", `{"name":"x",`+get+`}`, "")
	wantError(t, code, http.StatusNotFound, b)

	var del struct{ Deleted string }
	f.send(t, http.MethodDelete, "/api/favorites/global/"+id+"?app=shop-api", "", &del)
	if del.Deleted != id {
		t.Fatalf("deleted %+v", del)
	}
	code, b = f.do(t, http.MethodDelete, "/api/favorites/global/"+id+"?app=shop-api", "", "")
	wantError(t, code, http.StatusNotFound, b)

	// Under All, app writes are refused and global ones allowed.
	code, b = f.do(t, http.MethodPost, "/api/favorites?app=*", `{"name":"Everywhere","scope":"app",`+get+`}`, "")
	wantError(t, code, 400, b)
	if !strings.Contains(string(b), "Choose an app to save") {
		t.Errorf("POST app under * = %s", b)
	}
	f.send(t, http.MethodPost, "/api/favorites?app=*", `{"name":"Everywhere","scope":"global",`+get+`}`, &l)
	if l.Scope != "global" {
		t.Errorf("global under * = %+v", l)
	}
	code, b = f.do(t, http.MethodPut, "/api/favorites/app/x?app=*", `{"name":"x",`+get+`}`, "")
	wantError(t, code, 400, b)
	if !strings.Contains(string(b), "Choose an app to save") {
		t.Errorf("PUT app under * = %s", b)
	}
	f.noServicesBut(t, "shop-api", "mail-worker")
}

// noServicesBut fails when an app other than keep has a config folder.
func (f *fixture) noServicesBut(t *testing.T, keep ...string) {
	t.Helper()
	ents, _ := os.ReadDir(filepath.Join(f.base, "services"))
	for _, e := range ents {
		ok := false
		for _, k := range keep {
			ok = ok || filepath.Base(f.svcDir(k)) == e.Name()
		}
		if !ok {
			t.Errorf("unexpected config folder %s", e.Name())
		}
	}
}

// TestMarkConcurrent: parallel pins of ten favorites all land, each at its
// own position.
func TestMarkConcurrent(t *testing.T) {
	f := newFavFixture(t)
	const n = 10
	ids := make([]string, n)
	for i := range ids {
		var l listedResp
		f.send(t, http.MethodPost, "/api/favorites?app=shop-api",
			fmt.Sprintf(`{"name":"f%d","scope":"app","query":{"source":"otel"}}`, i), &l)
		ids[i] = l.ID
	}
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodPatch, f.srv.URL+"/api/favorites/app/"+id+"?app=shop-api", strings.NewReader(`{"pinned":true}`))
			req.Header.Set("Origin", f.srv.URL)
			resp, err := f.srv.Client().Do(req)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode != 200 {
					err = fmt.Errorf("PATCH %s = %d", id, resp.StatusCode)
				}
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	seen := map[int]string{}
	for _, l := range f.favorites(t, "shop-api", "otel") {
		if l.Scope != "app" {
			continue
		}
		if l.Pin < 1 || l.Pin > n || seen[l.Pin] != "" {
			t.Errorf("%s pin %d (seen %v)", l.ID, l.Pin, seen)
		}
		seen[l.Pin] = l.ID
	}
	if len(seen) != n {
		t.Errorf("%d pinned, want %d: %v", len(seen), n, seen)
	}
}

// TestConvertLogged: the first list of a v1 app folder converts it, and the
// conversion is logged through Options.Logf.
func TestConvertLogged(t *testing.T) {
	f := newFavFixture(t)
	dir := f.svcDir("shop-api")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	v1 := "[[favorite]]\nname = \"slow\"\n[favorite.query]\nsource = \"otel\"\nsearch = \"slow\"\n"
	if err := os.WriteFile(filepath.Join(dir, "queries.toml"), []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := find(f.favorites(t, "shop-api", "otel"), "app", "shop-api", "slow"); !ok {
		t.Fatal("converted favorite not listed")
	}
	logs := strings.Join(f.logged(), "\n")
	if !strings.Contains(logs, "favorites of shop-api: ") || !strings.Contains(logs, "converted") {
		t.Fatalf("logged %q", logs)
	}
	data, err := os.ReadFile(filepath.Join(dir, "queries.toml"))
	if err != nil || !strings.Contains(string(data), "format = 2") {
		t.Fatalf("queries.toml after: %v\n%s", err, data)
	}
}

func TestFavoritesFocusParam(t *testing.T) {
	f := newFocusFixture(t)
	server := func(q string) int {
		t.Helper()
		var got struct{ Favorites []listedResp }
		f.getJSON(t, "/api/favorites?app=shop-api&source=otel&from=all"+q, &got)
		l, ok := find(got.Favorites, "global", "", "kind_server")
		if !ok || l.Count == nil {
			t.Fatalf("kind_server = %+v", l)
		}
		return *l.Count
	}
	if n := server(""); n != 3 { // the default focus: every branch
		t.Errorf("no focus: %d; want 3", n)
	}
	if n := server("&focus=" + url.QueryEscape(`{"branch":"main"}`)); n != 2 {
		t.Errorf("main: %d; want 2", n)
	}
	if n := server("&focus=" + url.QueryEscape(`{}`)); n != 3 {
		t.Errorf("empty focus: %d; want 3", n)
	}
	if n := server("&focus=" + url.QueryEscape(`{"branch":"fix-bids"}`)); n != 1 {
		t.Errorf("fix-bids: %d; want 1", n)
	}
	code, b := f.do(t, http.MethodGet, "/api/favorites?app=shop-api&source=otel&focus=%7Bbad", "", "")
	wantError(t, code, 400, b)
	if !strings.Contains(string(b), "bad focus") {
		t.Errorf("bad focus: %s", b)
	}
}

// TestFavoritesCountedInFocus: with no focus= the counts use the app's
// default focus (every branch of its default environment); with one, that
// focus.
func TestFavoritesCountedInFocus(t *testing.T) {
	f := newRunsFixture(t)
	count := func(q string) int {
		t.Helper()
		var got struct{ Favorites []listedResp }
		f.getJSON(t, "/api/favorites?app=shop-api&source=otel&from=all"+q, &got)
		l, ok := find(got.Favorites, "global", "", "kind_server")
		if !ok || l.Count == nil {
			t.Fatalf("kind_server = %+v", l)
		}
		return *l.Count
	}
	if n := count(""); n != 4 { // every branch
		t.Errorf("default focus: %d; want 4", n)
	}
	if n := count("&focus=" + url.QueryEscape(`{"branch":"main"}`)); n != 3 {
		t.Errorf("main: %d; want 3", n)
	}
	if n := count("&focus=" + url.QueryEscape(`{"branch":"fix-bids"}`)); n != 1 {
		t.Errorf("fix-bids: %d; want 1", n)
	}
}

// TestRunsFavoriteSkipped: a stored global favorite of the old runs source
// (with saved columns) is not listed, has no row in loghorn.favorites and no
// view, and is never an error; saving another favorite of the same book keeps
// it on disk.
func TestRunsFavoriteSkipped(t *testing.T) {
	f := newFavFixture(t)
	file := `format = 2

[[favorite]]
id = "main-runs"
name = "Main runs"
[favorite.query]
source = "runs"
columns = ["key", "branch"]
[[favorite.query.filters]]
field = "branch"
op = "="
values = ["main"]

[[favorite]]
id = "servers"
name = "Servers"
[favorite.query]
source = "otel"
columns = ["name"]
[[favorite.query.filters]]
field = "span.kind"
op = "="
values = ["server"]
`
	path := filepath.Join(f.base, "queries.toml")
	if err := os.WriteFile(path, []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"otel", "log"} {
		ls := f.favorites(t, "shop-api", src)
		if _, ok := find(ls, "global", "", "main-runs"); ok {
			t.Errorf("%s list has the runs favorite", src)
		}
		for _, l := range ls {
			if l.CountError != "" {
				t.Errorf("%s: %s count error %q", src, l.ID, l.CountError)
			}
		}
	}
	if _, ok := find(f.favorites(t, "shop-api", "otel"), "global", "", "servers"); !ok {
		t.Error("servers not listed")
	}
	c, _ := sqlServerBase(t, 1, f.base)
	resp, body := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT (SELECT count(*) FROM loghorn.favorites WHERE id = 'main-runs') AS runs, (SELECT count(*) FROM loghorn.favorites WHERE id = 'servers') AS servers, (SELECT count(*) FROM loghorn.tables WHERE name LIKE '%main-runs%') AS views"}`)
	if resp.StatusCode != 200 || body != "runs\tservers\tviews\n0\t1\t0\n" {
		t.Fatalf("/api/sql = %d %q", resp.StatusCode, body)
	}
	code, b := f.do(t, http.MethodPost, "/api/query", `{"source":"otel","app":"shop-api","range":{"from":"all"}}`, "")
	if code != 200 {
		t.Fatalf("/api/query = %d %s", code, b)
	}
	f.send(t, http.MethodPatch, "/api/favorites/global/servers?app=shop-api", `{"pinned":true}`, nil)
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), `id = "main-runs"`) || !strings.Contains(string(data), `source = "runs"`) {
		t.Fatalf("runs favorite not kept on disk: %v\n%s", err, data)
	}
}

// TestRunsSourceRefused: the runs source is gone; /api/query refuses it.
func TestRunsSourceRefused(t *testing.T) {
	f := newFavFixture(t)
	code, b := f.do(t, http.MethodPost, "/api/query", `{"source":"runs","app":"shop-api","range":{"from":"all"}}`, "")
	if code != 400 || !strings.Contains(strings.ReplaceAll(string(b), `\"`, `"`), `unknown source "runs"`) {
		t.Fatalf("/api/query runs = %d %s", code, b)
	}
}

// modeSpans are shop-api's two app spans, each of its own process, and one
// span of a test process.
const modeSpans = `{"trace_id":"000000000000000000000000000e0001","span_id":"00000000000e0001","name":"GET /items","kind":"server","start":"2026-11-17T16:00:00.000Z","end":"2026-11-17T16:00:00.012Z","duration_ms":12,"attributes":{},"service.name":"shop-api","otel.resource.service.instance.id":"I-app"}
{"trace_id":"000000000000000000000000000e0002","span_id":"00000000000e0002","name":"sweep","kind":"internal","start":"2026-11-17T16:00:01.000Z","end":"2026-11-17T16:00:01.002Z","duration_ms":2,"attributes":{},"service.name":"shop-api","otel.resource.service.instance.id":"I-app"}
{"trace_id":"000000000000000000000000000e0003","span_id":"00000000000e0003","name":"TestCheckout","kind":"internal","start":"2026-11-17T16:00:02.000Z","end":"2026-11-17T16:00:02.002Z","duration_ms":2,"attributes":{"test.case.name":"TestCheckout"},"service.name":"shop-api","otel.resource.service.instance.id":"I-test"}
`

// TestFavoritesByMode: ?tests=1 lists the test-mode favorites, counted over
// test records; a save stores the modes it names.
func TestFavoritesByMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "spans.jsonl")
	if err := os.WriteFile(p, []byte(modeSpans), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, p)
	list := func(query string) map[string]listedResp {
		t.Helper()
		var got struct{ Favorites []listedResp }
		f.getJSON(t, "/api/favorites?source=otel&from=all&"+query, &got)
		out := map[string]listedResp{}
		for _, l := range got.Favorites {
			out[l.ID] = l
		}
		return out
	}
	count := func(l listedResp) int {
		if l.Count == nil {
			return -1
		}
		return *l.Count
	}

	const body = `"scope":"app","query":{"source":"otel"}`
	var made struct {
		ID    string
		Modes []string
	}
	f.send(t, http.MethodPost, "/api/favorites?app=shop-api", `{"name":"Mine","modes":["test"],`+body+`}`, &made)
	if len(made.Modes) != 1 || made.Modes[0] != "test" {
		t.Fatalf("created modes = %v", made.Modes)
	}
	f.send(t, http.MethodPost, "/api/favorites?app=shop-api", `{"name":"Plain",`+body+`}`, nil)
	// A rename sends no modes: they stay.
	f.send(t, http.MethodPut, "/api/favorites/app/mine?app=shop-api", `{"name":"Still mine",`+body+`}`, nil)
	code, b := f.do(t, http.MethodPost, "/api/favorites?app=shop-api", `{"name":"Bad","modes":["prod"],`+body+`}`, "")
	wantError(t, code, 400, b)

	focus := "&focus=" + url.QueryEscape(`{"tests":true}`)
	for _, q := range []string{"app=shop-api&tests=1", "app=shop-api&tests=1" + focus, "app=*&tests=1", "app=*&tests=1" + focus} {
		got := list(q)
		var ids []string
		for id := range got {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		if want := []string{"all_spans", "mine", "span_errors", "span_stack_dumps", "test_failures", "test_slowest"}; !slices.Equal(ids, want) {
			t.Errorf("%s lists %v, want %v", q, ids, want)
		}
		if n := count(got["all_spans"]); n != 1 {
			t.Errorf("%s: all_spans count = %d, want the 1 test span", q, n)
		}
		if n := count(got["mine"]); n != 1 {
			t.Errorf("%s: mine count = %d, want 1", q, n)
		}
	}
	got := list("app=shop-api")
	if _, ok := got["mine"]; ok {
		t.Error("a test-mode favorite is listed in app mode")
	}
	if _, ok := got["plain"]; !ok {
		t.Error("a favorite with no modes is missing from app mode")
	}
	if n := count(got["all_spans"]); n != 2 {
		t.Errorf("app mode all_spans count = %d, want 2", n)
	}
}

// TestAppsByMode: /api/apps counts the app records, or with ?tests=1 the
// test records: an app with only test records is absent in app mode.
func TestAppsByMode(t *testing.T) {
	runner := `{"trace_id":"000000000000000000000000000e0004","span_id":"00000000000e0004","name":"TestCart","kind":"internal","start":"2026-11-17T16:00:03.000Z","end":"2026-11-17T16:00:03.002Z","duration_ms":2,"attributes":{"test.case.name":"TestCart"},"service.name":"shop-runner","otel.resource.service.instance.id":"I-runner"}` + "\n"
	p := filepath.Join(t.TempDir(), "spans.jsonl")
	if err := os.WriteFile(p, []byte(modeSpans+runner), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, p)
	var app, tests appsResp
	f.getJSON(t, "/api/apps?source=otel&from=all", &app)
	if fmt.Sprint(app.Apps) != "[{shop-api 2}]" {
		t.Errorf("app mode apps = %+v; want shop-api's 2 app spans alone", app.Apps)
	}
	f.getJSON(t, "/api/apps?source=otel&from=all&tests=1", &tests)
	if fmt.Sprint(tests.Apps) != "[{shop-api 1} {shop-runner 1}]" {
		t.Errorf("test mode apps = %+v; want shop-api 1, shop-runner 1", tests.Apps)
	}
}

// TestFavoritesListUncounted: counts=0 lists the same favorites with no
// count and no count error, so the page can open one before the counts.
func TestFavoritesListUncounted(t *testing.T) {
	f := newFavFixture(t)
	var got struct{ Favorites []listedResp }
	f.getJSON(t, "/api/favorites?app=shop-api&source=otel&from=all&counts=0", &got)
	counted := f.favorites(t, "shop-api", "otel")
	if len(got.Favorites) != len(counted) {
		t.Fatalf("%d uncounted, %d counted", len(got.Favorites), len(counted))
	}
	for _, l := range got.Favorites {
		if l.Count != nil || l.CountError != "" {
			t.Errorf("%s: count %v, error %q; want neither", l.ID, l.Count, l.CountError)
		}
	}
}
