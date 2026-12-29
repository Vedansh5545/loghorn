package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/svcconf"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

type fixture struct {
	srv  *httptest.Server
	base string // temp config base (<base>/services/<key>/)

	mu   sync.Mutex
	logs []string // what the server logged (Options.Logf)
}

func newFixture(t *testing.T, files ...string) *fixture {
	t.Helper()
	return newFixtureWith(t, func(*Options) {}, files...)
}

// newFixtureWith is newFixture with mod applied to the handler's options.
func newFixtureWith(t *testing.T, mod func(*Options), files ...string) *fixture {
	t.Helper()
	testenv.SetHome(t, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	st := store.New(store.ModeHistorical)
	if err := store.Preload(st, files, config.Input{}); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	now := time.Date(2026, 11, 17, 18, 0, 0, 0, time.UTC)
	f := &fixture{base: base}
	logf := func(format string, args ...any) {
		f.mu.Lock()
		f.logs = append(f.logs, fmt.Sprintf(format, args...))
		f.mu.Unlock()
	}
	o := Options{Store: st, ConfigBase: base, Now: func() time.Time { return now }, Logf: logf}
	mod(&o)
	f.srv = httptest.NewServer(New(o))
	t.Cleanup(f.srv.Close)
	return f
}

// logged is every line the server logged so far.
func (f *fixture) logged() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.logs...)
}

// svcDir is the config dir of app key under the fixture's base.
func (f *fixture) svcDir(key string) string { return svcconf.Dir(f.base, key) }

// noServices fails when a refused write created any app config or field
// settings.
func (f *fixture) noServices(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.base, "services")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused write created config: %v", err)
	}
	for _, name := range []string{"fields-log.toml", "fields-otel.toml"} {
		if _, err := os.Stat(filepath.Join(f.base, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a refused write created %s: %v", name, err)
		}
	}
}

const pino = "../../testdata/web/pino.log"

// do sends a request; a write method gets the server's own Origin unless
// origin is given ("-" means no Origin header).
func (f *fixture) do(t *testing.T, method, path, body, origin string) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, f.srv.URL+path, r)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case origin == "-":
	case origin != "":
		req.Header.Set("Origin", origin)
	case method != http.MethodGet:
		req.Header.Set("Origin", f.srv.URL)
	}
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (f *fixture) postJSON(t *testing.T, path, body string, v any) {
	t.Helper()
	code, b := f.do(t, http.MethodPost, path, body, "")
	if code != 200 {
		t.Fatalf("POST %s = %d %s", path, code, b)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) getJSON(t *testing.T, path string, v any) {
	t.Helper()
	code, b := f.do(t, http.MethodGet, path, "", "")
	if code != 200 {
		t.Fatalf("GET %s = %d %s", path, code, b)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("GET %s: %v in %s", path, err, b)
	}
}

func wantError(t *testing.T, code, want int, b []byte) {
	t.Helper()
	if code != want {
		t.Fatalf("status = %d %s; want %d", code, b, want)
	}
	var e struct{ Error string }
	if err := json.Unmarshal(b, &e); err != nil || e.Error == "" {
		t.Fatalf("body %s is not {\"error\": ...}", b)
	}
}

// TestStreamsGone: records have no streams since schema v2.
func TestStreamsGone(t *testing.T) {
	f := newFixture(t, pino)
	if code, b := f.do(t, http.MethodGet, "/api/streams", "", ""); code != http.StatusNotFound {
		t.Fatalf("GET /api/streams = %d %s, want 404", code, b)
	}
}

type schemaResp struct {
	Schema struct {
		Columns []string
		Fields  []struct {
			Path, Type, Visualizer, Inferred, Label string
			Count                                   int
			Saved                                   bool
		}
	}
	Ops map[string][]string
}

func TestSchemaInferred(t *testing.T) {
	f := newFixture(t, pino)
	var got schemaResp
	f.getJSON(t, "/api/schema", &got)
	if len(got.Schema.Columns) == 0 {
		t.Fatalf("schema = %+v", got.Schema)
	}
	types := map[string]string{}
	for _, fl := range got.Schema.Fields {
		types[fl.Path] = fl.Type
	}
	if types["latency"] != "duration" || types["databaseContext.metadata.rowsAffected"] != "int" {
		t.Fatalf("types = %v", types)
	}
	if len(got.Ops["duration"]) == 0 || len(got.Ops["string"]) == 0 || len(got.Ops["bool"]) == 0 {
		t.Fatalf("ops = %v", got.Ops)
	}
	// Cached per snapshot version: a second call returns the same schema.
	var again schemaResp
	f.getJSON(t, "/api/schema", &again)
	if len(again.Schema.Fields) != len(got.Schema.Fields) {
		t.Fatalf("second call differs")
	}
	code, b := f.do(t, http.MethodGet, "/api/schema?source=bogus", "", "")
	wantError(t, code, 400, b)
}

func TestQueryEndToEnd(t *testing.T) {
	f := newFixture(t, pino)
	// No stream: the query reads every log record.
	q := `{"range":{"from":"all"},"filters":[{"field":"latency","op":">","values":["1ms"]}]}`
	code, b := f.do(t, http.MethodPost, "/api/query", q, "")
	if code != 200 {
		t.Fatalf("query = %d %s", code, b)
	}
	var res struct {
		Matched     int
		StreamTotal int
		Rows        []struct{ Seq int }
	}
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	if res.Matched != 2 || res.StreamTotal != 8 || len(res.Rows) != 2 {
		t.Fatalf("result = %s", b)
	}
	// curl-style: no Origin header is allowed for POST /api/query only.
	if code, b := f.do(t, http.MethodPost, "/api/query", q, "-"); code != 200 {
		t.Fatalf("query without Origin = %d %s", code, b)
	}
	code, b = f.do(t, http.MethodPost, "/api/query", q, "http://evil.example")
	wantError(t, code, 403, b)
}

func TestQueryTableAndGraphOverHTTP(t *testing.T) {
	f := newFixture(t, pino)
	for _, view := range []string{"table", "graph"} {
		q := `{"stream":"db","view":"` + view + `","range":{"from":"all"},"groupBy":["level"]}`
		code, b := f.do(t, http.MethodPost, "/api/query", q, "")
		if code != 200 {
			t.Fatalf("%s query = %d %s", view, code, b)
		}
		var res struct {
			View  string
			Rows  []json.RawMessage
			Graph *struct{ Series []json.RawMessage }
		}
		if err := json.Unmarshal(b, &res); err != nil || res.View != view {
			t.Fatalf("%s result = %s (%v)", view, b, err)
		}
		if view == "table" && len(res.Rows) == 0 {
			t.Errorf("table has no rows: %s", b)
		}
		if view == "graph" && (res.Graph == nil || len(res.Graph.Series) == 0) {
			t.Errorf("graph has no series: %s", b)
		}
	}
}

func TestQueryValidation400(t *testing.T) {
	f := newFixture(t, pino)
	for _, body := range []string{
		`{"stream":"db","filters":[{"field":"latency","op":"contains","values":["x"]}]}`,
		`{"stream":"db","filters":[{"field":"latency","op":">","values":["soon"]}]}`,
		`{"stream":"db","range":{"from":"yesterday-ish"}}`,
		`{not json`,
	} {
		code, b := f.do(t, http.MethodPost, "/api/query", body, "")
		wantError(t, code, 400, b)
	}
}

func TestSchemaPutWritesFile(t *testing.T) {
	f := newFixture(t, pino)
	body := `{"fields":[{"path":"latency","type":"duration","unit":"ms","visualizer":"duration"}]}`
	code, b := f.do(t, http.MethodPut, "/api/schema?stream=db", body, "")
	if code != 200 {
		t.Fatalf("PUT = %d %s", code, b)
	}
	want := filepath.Join(f.base, "fields-log.toml")
	var res struct{ Path string }
	if err := json.Unmarshal(b, &res); err != nil || res.Path != want {
		t.Fatalf("response %s; want path %s", b, want)
	}
	data, err := os.ReadFile(want)
	if err != nil || !strings.Contains(string(data), "latency") {
		t.Fatalf("file: %v %s", err, data)
	}
	var got schemaResp
	f.getJSON(t, "/api/schema?stream=db", &got)
	for _, fl := range got.Schema.Fields {
		if fl.Path == "latency" && !fl.Saved {
			t.Fatalf("saved field not marked saved: %+v", fl)
		}
	}
	var sess struct{ ConfigBase string }
	f.getJSON(t, "/api/session", &sess)
	if sess.ConfigBase != f.base {
		t.Fatalf("session = %+v", sess)
	}
}

func TestSchemaPutInvalid400(t *testing.T) {
	f := newFixture(t, pino)
	for _, body := range []string{
		`{"fields":[{"path":"latency","type":"weird","visualizer":"text"}]}`,
		`{"fields":[{"path":"latency","type":"int","unit":"ms","visualizer":"x"}]}`,
		`{"fields":`,
	} {
		code, b := f.do(t, http.MethodPut, "/api/schema", body, "")
		wantError(t, code, 400, b)
	}
	f.noServices(t)
}

func TestRecordMultilineText(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "app.log")
	lines := `{"severity":"INFO","time":"2026-11-17T17:00:01.000Z","message":"started\n","logging.googleapis.com/labels":{"schema":"app"}}
{"severity":"ERROR","time":"2026-11-17T17:00:02.000Z","message":"panic: boom\n\ngoroutine 1 [running]:\nmain.main()","stack":"one line","logging.googleapis.com/labels":{"schema":"app"}}
`
	if err := os.WriteFile(logf, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, logf)
	var got struct {
		Text map[string]string
		SQL  map[string]string
	}
	// Inferred multiline: only values that span lines get a block.
	f.getJSON(t, "/api/record?seq=2", &got)
	if got.Text["message"] != "panic: boom\n\ngoroutine 1 [running]:\nmain.main()" || len(got.Text) != 1 || len(got.SQL) != 0 {
		t.Fatalf("seq 2 text = %v sql = %v", got.Text, got.SQL)
	}
	got.Text = nil
	f.getJSON(t, "/api/record?seq=1", &got)
	if len(got.Text) != 0 {
		t.Fatalf("seq 1 text = %v", got.Text)
	}
}

// TestRecordEventStackText: a span's exception event with a multi-line
// stack trace gets a text block; a one-line one and other attributes don't.
func TestRecordEventStackText(t *testing.T) {
	spanf := filepath.Join(t.TempDir(), "spans.jsonl")
	line := `{"trace_id":"0000000000000000000000000000000a","span_id":"000000000000000a","parent_span_id":"","name":"op","kind":"client","start":"2026-11-17T17:00:01.000Z","end":"2026-11-17T17:00:01.005Z","duration_ms":5,"status":"error","service.name":"shop-api",` +
		`"events":[{"time":"2026-11-17T17:00:01.004Z","name":"exception","attributes":{"exception.type":"Error","exception.message":"two\nlines","exception.stacktrace":"Error\n    at f (x.js:1)"}},` +
		`{"time":"2026-11-17T17:00:01.004Z","name":"exception","attributes":{"exception.stacktrace":"one line"}}]}` + "\n"
	if err := os.WriteFile(spanf, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, spanf)
	var got struct{ Text map[string]string }
	f.getJSON(t, "/api/record?seq=1", &got)
	if got.Text["events[0].exception.stacktrace"] != "Error\n    at f (x.js:1)" || len(got.Text) != 1 {
		t.Fatalf("text = %q", got.Text)
	}
}

// TestRecordFields: the answer names the record's fields, and the trace and
// span it belongs to, for the Live view's pane.
func TestRecordFields(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "app.log")
	line := `{"severity":"INFO","time":"2026-11-17T17:00:01.000Z","message":"hi","http":{"status":200},"trace":"projects/p/traces/0000000000000000000000000000000A","spanId":"000000000000000a","logging.googleapis.com/labels":{"schema":"app"}}` + "\n"
	if err := os.WriteFile(logf, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, logf)
	var got struct {
		Fields          []string
		TraceID, SpanID string
	}
	f.getJSON(t, "/api/record?seq=1", &got)
	for _, p := range []string{"http.status", "message", "severity_text"} {
		if !slices.Contains(got.Fields, p) {
			t.Errorf("fields = %q, want %s in them", got.Fields, p)
		}
	}
	if !slices.IsSorted(got.Fields) || got.TraceID != "0000000000000000000000000000000a" || got.SpanID != "000000000000000a" {
		t.Errorf("got %+v", got)
	}
}

func TestRecordSQLFormatted(t *testing.T) {
	f := newFixture(t, pino)
	toml := "[[field]]\npath = \"databaseContext.metadata.query\"\ntype = \"string\"\nvisualizer = \"sql\"\n"
	if err := os.WriteFile(filepath.Join(f.base, "fields-log.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Raw       string
		SQL       map[string]string
		SQLTokens map[string][]struct{ C, T string }
		RawTokens []struct{ C, T string }
	}
	f.getJSON(t, "/api/record?seq=2", &got)
	if !strings.Contains(got.Raw, "\n  \"severity\"") {
		t.Fatalf("raw not pretty-printed: %q", got.Raw)
	}
	var rawBack strings.Builder
	keys := 0
	for _, tk := range got.RawTokens {
		rawBack.WriteString(tk.T)
		if tk.C == "key" {
			keys++
		}
	}
	if rawBack.String() != got.Raw || keys == 0 {
		t.Fatalf("raw tokens (%d keys) do not colour the raw record", keys)
	}
	sql := got.SQL["databaseContext.metadata.query"]
	if !strings.Contains(sql, "\n") || !strings.Contains(strings.ToLower(sql), "from") {
		t.Fatalf("sql not formatted: %q (all %v)", sql, got.SQL)
	}
	var rebuilt strings.Builder
	kw := false
	for _, tk := range got.SQLTokens["databaseContext.metadata.query"] {
		rebuilt.WriteString(tk.T)
		kw = kw || tk.C == "kw"
	}
	if rebuilt.String() != sql || !kw {
		t.Fatalf("sql tokens %v do not colour %q", got.SQLTokens, sql)
	}
	// Big ints keep their digits in raw.
	f.getJSON(t, "/api/record?seq=4", &got)
	if !strings.Contains(got.Raw, "1763400000123456789") {
		t.Fatalf("raw lost big int: %s", got.Raw)
	}
	code, b := f.do(t, http.MethodGet, "/api/record?seq=999", "", "")
	wantError(t, code, 404, b)
	code, b = f.do(t, http.MethodGet, "/api/record?seq=x", "", "")
	wantError(t, code, 400, b)
}

func TestForeignHost403(t *testing.T) {
	f := newFixture(t, pino)
	port := f.srv.Listener.Addr().(interface{ String() string }).String()
	port = port[strings.LastIndex(port, ":")+1:]
	for _, host := range []string{"evil.example:" + port, "evil.example", "127.0.0.1:1", "localhost.evil.example:" + port, "127.0.0.1"} {
		for _, path := range []string{"/", "/api/apps", "/api/session", "/api/favorites", "/static/index.html"} {
			req, _ := http.NewRequest(http.MethodGet, f.srv.URL+path, nil)
			req.Host = host
			resp, err := f.srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 403 {
				t.Fatalf("Host %s GET %s = %d %s; want 403", host, path, resp.StatusCode, b)
			}
		}
	}
	// localhost:<port> is the server's own name too.
	req, _ := http.NewRequest(http.MethodGet, f.srv.URL+"/api/apps", nil)
	req.Host = "localhost:" + port
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("localhost Host = %d", resp.StatusCode)
	}
}

// TestForeignHostWrites403 pins the Host guard on the write routes: a foreign
// Host is refused even when the Origin matches the server or the Host.
func TestForeignHostWrites403(t *testing.T) {
	f := newFixture(t, pino)
	port := f.srv.Listener.Addr().String()
	port = port[strings.LastIndex(port, ":")+1:]
	reqs := []struct{ method, path, body string }{
		{http.MethodPut, "/api/schema?stream=db", `{"stream":"db","fields":[]}`},
		{http.MethodPut, "/api/favorites/app/x", `{"name":"x"}`},
		{http.MethodDelete, "/api/favorites/app/x", ""},
		{http.MethodPost, "/api/query", `{"stream":"db"}`},
	}
	for _, host := range []string{"evil.example:" + port, "evil.example", "127.0.0.1:1"} {
		for _, origin := range []string{"", f.srv.URL, "http://" + host} {
			for _, rq := range reqs {
				req, _ := http.NewRequest(rq.method, f.srv.URL+rq.path, strings.NewReader(rq.body))
				req.Host = host
				if origin != "" {
					req.Header.Set("Origin", origin)
				}
				resp, err := f.srv.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 403 {
					t.Fatalf("Host %s Origin %q %s %s = %d %s; want 403", host, origin, rq.method, rq.path, resp.StatusCode, b)
				}
			}
		}
	}
	f.noServices(t)
}

func TestForeignOrigin403(t *testing.T) {
	f := newFixture(t, pino)
	body := `{"stream":"db","fields":[]}`
	for _, o := range []string{"http://evil.example", "null", "https" + strings.TrimPrefix(f.srv.URL, "http")} {
		code, b := f.do(t, http.MethodPut, "/api/schema?stream=db", body, o)
		wantError(t, code, 403, b)
		code, b = f.do(t, http.MethodPut, "/api/favorites/app/x", `{"name":"x"}`, o)
		wantError(t, code, 403, b)
		code, b = f.do(t, http.MethodDelete, "/api/favorites/app/x", "", o)
		wantError(t, code, 403, b)
	}
	f.noServices(t)
}

func TestMissingOriginPut403(t *testing.T) {
	f := newFixture(t, pino)
	code, b := f.do(t, http.MethodPut, "/api/schema?stream=db", `{"stream":"db","fields":[]}`, "-")
	wantError(t, code, 403, b)
	code, b = f.do(t, http.MethodPut, "/api/favorites/app/x", `{"name":"x"}`, "-")
	wantError(t, code, 403, b)
	code, b = f.do(t, http.MethodDelete, "/api/favorites/app/x", "", "-")
	wantError(t, code, 403, b)
	f.noServices(t)
}

func TestEmptyStore(t *testing.T) {
	f := newFixture(t)
	code, b := f.do(t, http.MethodGet, "/api/apps?source=log", "", "")
	if code != 200 || strings.TrimSpace(string(b)) != `{"apps":[]}` {
		t.Fatalf("apps = %d %s; want none", code, b)
	}
	var sess struct {
		Mode       string
		Count      int
		ConfigBase string
	}
	f.getJSON(t, "/api/session", &sess)
	if sess.Count != 0 || sess.Mode != "historical" || sess.ConfigBase != f.base {
		t.Fatalf("session = %+v", sess)
	}
}

// TestSessionSource: /api/session names what a view opened (Options.Source),
// and serve (no Source) sends no source key at all.
func TestSessionSource(t *testing.T) {
	f := newFixture(t)
	code, b := f.do(t, http.MethodGet, "/api/session", "", "")
	if code != 200 || bytes.Contains(b, []byte(`"source"`)) {
		t.Fatalf("serve session = %d %s; want no source", code, b)
	}
	srv := httptest.NewServer(New(Options{Store: store.New(store.ModeHistorical), ConfigBase: t.TempDir(), Source: "in.log"}))
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/api/session")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var sess struct{ Source string }
	if err := json.NewDecoder(resp.Body).Decode(&sess); err != nil || sess.Source != "in.log" {
		t.Fatalf("view session source = %q (%v); want in.log", sess.Source, err)
	}
}

func TestIndexServed(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{"/", "/static/index.html"} {
		code, b := f.do(t, http.MethodGet, p, "", "")
		if code != 200 || !bytes.Contains(b, []byte("<title>loghorn</title>")) {
			t.Fatalf("GET %s = %d %.200s", p, code, b)
		}
	}
	code, _ := f.do(t, http.MethodGet, "/nope", "", "")
	if code != 404 {
		t.Fatalf("GET /nope = %d; want 404", code)
	}
}

// TestPageRoutes: every page URL's path answers with the page itself, not a
// redirect (which would lose an escaped slash), and nothing else does.
func TestPageRoutes(t *testing.T) {
	f := newFixture(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path, host string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, f.srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			req.Host = host
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, b
	}
	page := []byte("<title>loghorn</title>")
	for _, p := range []string{
		"/", "/app", "/tests", "/app/shop", "/tests/shop/checkout.submit", "/app/*", "/app/shop/logs",
		"/app/shop/GET%20%2Fusers%2F%7Bid%7D", "/app/a%2F%2Fb/x", "/app/shop/a%2F%2Fb", "/app/shop/50%25",
		"/app/shop/a%3Fb%23c", "/app/shop/it%27s", "/app/shop/a+b", "/app/gr%C3%B6%C3%9Fe/x", "/app?app=..",
		"/app/shop?env=local/dev&q=nonsense",
	} {
		if code, b := get(p, ""); code != 200 || !bytes.Contains(b, page) {
			t.Errorf("GET %s = %d %.200s; want the page", p, code, b)
		}
	}
	for _, p := range []string{"/app/shop/logs/x", "/other", "/app/shop/", "/other/shop", "/tests/"} {
		if code, b := get(p, ""); code != 404 || bytes.Contains(b, page) {
			t.Errorf("GET %s = %d %.200s; want 404", p, code, b)
		}
	}
	for _, p := range []string{"/app", "/app/shop", "/tests/shop/x"} {
		if code, b := get(p, "evil.example"); code != 403 {
			t.Errorf("GET %s for a foreign Host = %d %.200s; want 403", p, code, b)
		}
	}
}

func TestListenLoopback(t *testing.T) {
	l, err := Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if !strings.HasPrefix(l.Addr().String(), "127.0.0.1:") {
		t.Fatalf("addr = %s", l.Addr())
	}
}

func TestStaticAssetsServed(t *testing.T) {
	f := newFixture(t)
	for _, c := range []struct{ path, ctype, want string }{
		{"/static/app.js", "javascript", "function visualize("},
		{"/static/app.css", "text/css", "prefers-color-scheme"},
	} {
		resp, err := f.srv.Client().Get(f.srv.URL + c.path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("GET %s = %d", c.path, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, c.ctype) {
			t.Fatalf("GET %s Content-Type = %q; want %s", c.path, ct, c.ctype)
		}
		if !bytes.Contains(b, []byte(c.want)) {
			t.Fatalf("GET %s body lacks %q", c.path, c.want)
		}
	}
}

// TestStaticFocusModule: the page's focus module is served as JavaScript.
func TestStaticFocusModule(t *testing.T) {
	f := newFixture(t)
	resp, err := f.srv.Client().Get(f.srv.URL + "/static/focus.js")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /static/focus.js = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("GET /static/focus.js Content-Type = %q; want javascript", ct)
	}
	if !bytes.Contains(b, []byte("export function focusJSON(")) {
		t.Fatal("focus.js lacks focusJSON")
	}
}

const spans = "../../testdata/web/spans.jsonl"

func TestSpanAndLogSourcesApart(t *testing.T) {
	f := newFixture(t, pino, spans)
	for _, c := range []struct{ source, want string }{
		{"otel", `{"apps":[{"key":"demo-svc","count":9}]}`},
		{"log", `{"apps":[{"key":"default","count":8}]}`},
	} {
		code, b := f.do(t, http.MethodGet, "/api/apps?source="+c.source+"&from=all", "", "")
		if code != 200 || strings.TrimSpace(string(b)) != c.want {
			t.Errorf("apps of %s = %d %s; want %s", c.source, code, b, c.want)
		}
	}

	type result struct {
		Matched, StreamTotal int
		Columns              []struct{ Path string }
	}
	q := `{"source":"otel","app":"demo-svc","range":{"from":"all"},"focus":{},"columns":["db.query.text","duration_ms"],"filters":[{"field":"db.query.text","op":"not-empty"}]}`
	code, b := f.do(t, http.MethodPost, "/api/query", q, "")
	if code != 200 {
		t.Fatalf("otel query = %d %s", code, b)
	}
	var res result
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	hasCol := false
	for _, c := range res.Columns {
		hasCol = hasCol || c.Path == "db.query.text"
	}
	if res.Matched != 2 || res.StreamTotal != 9 || !hasCol {
		t.Fatalf("otel result = %s", b)
	}
	code, b = f.do(t, http.MethodPost, "/api/query", `{"range":{"from":"all"}}`, "")
	res = result{}
	if code != 200 || json.Unmarshal(b, &res) != nil || res.StreamTotal != 8 {
		t.Fatalf("log query = %d %s", code, b)
	}
	code, b = f.do(t, http.MethodPost, "/api/query", `{"source":"bogus","range":{"from":"all"}}`, "")
	wantError(t, code, 400, b)

	var sch struct {
		Schema struct {
			Source string
			Fields []struct{ Path string }
		}
	}
	f.getJSON(t, "/api/schema?source=otel&app=demo-svc", &sch)
	hasField := false
	for _, fl := range sch.Schema.Fields {
		hasField = hasField || fl.Path == "db.query.text"
	}
	if !hasField || sch.Schema.Source != "otel" {
		t.Fatalf("otel schema = %+v", sch)
	}
	code, b = f.do(t, http.MethodGet, "/api/schema?source=bogus", "", "")
	wantError(t, code, 400, b)
}

func TestSchemaPutOtelWritesOtelDir(t *testing.T) {
	f := newFixture(t, pino, spans)
	code, b := f.do(t, http.MethodGet, "/api/schema?stream=db&source=otel&app=demo-svc", "", "")
	if code != 200 {
		t.Fatalf("GET = %d %s", code, b)
	}
	var resp struct{ Schema json.RawMessage }
	if err := json.Unmarshal(b, &resp); err != nil {
		t.Fatal(err)
	}
	body := string(resp.Schema)
	code, b = f.do(t, http.MethodPut, "/api/schema?stream=db&source=otel&app=demo-svc", body, "")
	if code != 200 {
		t.Fatalf("PUT = %d %s", code, b)
	}
	var res struct{ Path string }
	if err := json.Unmarshal(b, &res); err != nil || !strings.HasSuffix(res.Path, "fields-otel.toml") {
		t.Fatalf("response %s", b)
	}
	if _, err := os.Stat(filepath.Join(f.base, "fields-log.toml")); !os.IsNotExist(err) {
		t.Fatalf("log schema file written: %v", err)
	}
	var got schemaResp
	f.getJSON(t, "/api/schema?stream=db&source=otel&app=demo-svc", &got)
	saved := 0
	for _, fl := range got.Schema.Fields {
		if fl.Saved {
			saved++
		}
	}
	if saved == 0 {
		t.Fatalf("otel fields not saved: %+v", got.Schema.Fields)
	}
	got = schemaResp{}
	f.getJSON(t, "/api/schema?stream=db", &got)
	for _, fl := range got.Schema.Fields {
		if fl.Saved {
			t.Fatalf("log field marked saved: %+v", fl)
		}
	}
	code, b = f.do(t, http.MethodPut, "/api/schema?stream=db&source=bogus", body, "")
	wantError(t, code, 400, b)
}

const services = "../../testdata/web/services.jsonl"

type appsResp struct {
	Apps []struct {
		Key   string
		Count int
	}
}

// TestAppsEndpoint: /api/apps counts each app's records of the source in
// the range; /api/kinds and /api/pins are gone.
func TestAppsEndpoint(t *testing.T) {
	f := newFixture(t, services)
	var all appsResp
	f.getJSON(t, "/api/apps?source=otel&app=shop-api&from=all", &all)
	if len(all.Apps) != 2 || all.Apps[0].Key != "shop-api" || all.Apps[0].Count != 88 ||
		all.Apps[1].Key != "mail" || all.Apps[1].Count != 5 {
		t.Errorf("apps = %+v", all.Apps)
	}
	var early appsResp
	f.getJSON(t, "/api/apps?source=otel&from=2026-11-17T16:00:00Z&to=2026-11-17T16:30:00Z", &early)
	if len(early.Apps) == 0 || early.Apps[0].Key != "shop-api" || early.Apps[0].Count >= 88 {
		t.Errorf("apps before 16:30 = %+v; want some of shop-api's, not all", early.Apps)
	}
	var logs appsResp
	f.getJSON(t, "/api/apps?source=log&from=all", &logs)
	if fmt.Sprint(logs.Apps) != "[{shop-api 5} {default 3}]" {
		t.Errorf("log apps = %+v", logs)
	}
	for _, path := range []string{"/api/kinds?source=otel", "/api/pins?app=shop-api"} {
		code, b := f.do(t, http.MethodGet, path, "", "")
		wantError(t, code, http.StatusNotFound, b)
	}
}

func TestAppsBadRange400(t *testing.T) {
	f := newFixture(t, services)
	for _, q := range []string{"from=yesterday", "to=later", "source=bogus"} {
		code, b := f.do(t, http.MethodGet, "/api/apps?"+q, "", "")
		wantError(t, code, 400, b)
	}
}

func TestQueryAppFilter(t *testing.T) {
	f := newFixture(t, services)
	matched := func(body string) int {
		t.Helper()
		code, b := f.do(t, http.MethodPost, "/api/query", body, "")
		var res struct{ Matched int }
		if code != 200 || json.Unmarshal(b, &res) != nil {
			t.Fatalf("query %s = %d %s", body, code, b)
		}
		return res.Matched
	}
	if n := matched(`{"source":"otel","app":"mail","range":{"from":"all"}}`); n != 5 {
		t.Errorf("mail spans = %d; want 5", n)
	}
	if n := matched(`{"source":"otel","app":"*","range":{"from":"all"}}`); n != 93 {
		t.Errorf("all spans = %d; want 93", n)
	}
	sendEmail := `"filters":[{"field":"name","op":"=","values":["send email"]}]`
	if n := matched(`{"source":"otel","app":"mail","range":{"from":"all"},` + sendEmail + `}`); n != 3 {
		t.Errorf("mail send email = %d; want 3", n)
	}
	if n := matched(`{"source":"otel","app":"*","range":{"from":"all"},` + sendEmail + `}`); n != 12 {
		t.Errorf("all send email = %d; want 12", n)
	}
	if n := matched(`{"app":"nobody","range":{"from":"all"}}`); n != 0 {
		t.Errorf("unknown app logs = %d; want 0", n)
	}
}

func TestSchemaPutMergesBySource(t *testing.T) {
	f := newFixture(t, services)
	body := `{"fields":[{"path":"duration_ms","type":"duration","visualizer":"duration","unit":"ms"}]}`
	code, b := f.do(t, http.MethodPut, "/api/schema?source=otel&app=shop-api", body, "")
	if code != 200 {
		t.Fatalf("PUT = %d %s", code, b)
	}
	var res struct{ Path string }
	want := filepath.Join(f.base, "fields-otel.toml")
	if json.Unmarshal(b, &res) != nil || res.Path != want {
		t.Fatalf("response %s; want %s", b, want)
	}
	for _, kind := range []string{"db", url.QueryEscape("sweep orders")} {
		var got schemaResp
		f.getJSON(t, "/api/schema?stream="+kind+"&source=otel&app=shop-api", &got)
		ok := false
		for _, fl := range got.Schema.Fields {
			ok = ok || (fl.Path == "duration_ms" && fl.Saved && fl.Type == "duration")
		}
		if !ok {
			t.Errorf("%s: duration_ms not saved: %+v", kind, got.Schema.Fields)
		}
	}
	// The settings are every app's, all apps together too.
	for _, app := range []string{"shop-api", "*"} {
		var got schemaResp
		f.getJSON(t, "/api/schema?source=otel&app="+url.QueryEscape(app), &got)
		ok := false
		for _, fl := range got.Schema.Fields {
			ok = ok || (fl.Path == "duration_ms" && fl.Saved && fl.Type == "duration")
		}
		if !ok {
			t.Errorf("%s: duration_ms not saved: %+v", app, got.Schema.Fields)
		}
	}
	// A save under All goes to the same file.
	code, b = f.do(t, http.MethodPut, "/api/schema?source=otel&app=*", `{"fields":[{"path":"name","label":"op"}]}`, "")
	res.Path = ""
	if code != 200 || json.Unmarshal(b, &res) != nil || res.Path != want {
		t.Fatalf("PUT * = %d %s; want path %s", code, b, want)
	}
	var got schemaResp
	f.getJSON(t, "/api/schema?source=otel&app=shop-api", &got)
	label := ""
	for _, fl := range got.Schema.Fields {
		if fl.Path == "name" {
			label = fl.Label
		}
	}
	if label != "op" {
		t.Errorf("name's label = %q; want op", label)
	}
	data, err := os.ReadFile(want)
	if err != nil || strings.Count(string(data), "[[field]]") != 2 {
		t.Fatalf("file: %v\n%s", err, data)
	}
	code, b = f.do(t, http.MethodPut, "/api/schema?source=bogus&app=shop-api", body, "")
	wantError(t, code, 400, b)
}

// TestSchemaIgnoresAppFile: an app's own field settings, as earlier versions
// wrote them, are neither applied nor changed.
func TestSchemaIgnoresAppFile(t *testing.T) {
	f := newFixture(t, services)
	dir := f.svcDir("shop-api")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := []byte("[[field]]\npath = \"name\"\nlabel = \"old\"\n")
	file := filepath.Join(dir, "fields-otel.toml")
	if err := os.WriteFile(file, old, 0o644); err != nil {
		t.Fatal(err)
	}
	var got schemaResp
	f.getJSON(t, "/api/schema?source=otel&app=shop-api", &got)
	for _, fl := range got.Schema.Fields {
		if fl.Path == "name" && (fl.Label != "" || fl.Saved) {
			t.Errorf("the app's file was applied: %+v", fl)
		}
	}
	body := `{"fields":[{"path":"duration_ms","type":"duration","visualizer":"duration","unit":"ms"}]}`
	if code, b := f.do(t, http.MethodPut, "/api/schema?source=otel&app=shop-api", body, ""); code != 200 {
		t.Fatalf("PUT = %d %s", code, b)
	}
	if data, err := os.ReadFile(file); err != nil || !bytes.Equal(data, old) {
		t.Errorf("the app's file changed: %v\n%s", err, data)
	}
}

func TestSchemaPutConcurrentMerge(t *testing.T) {
	f := newFixture(t, services)
	const n = 20
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			body := fmt.Sprintf(`{"fields":[{"path":"f%02d","type":"string","visualizer":"plain"}]}`, i)
			app := "shop-api"
			if i%2 == 1 {
				app = "*"
			}
			req, _ := http.NewRequest(http.MethodPut, f.srv.URL+"/api/schema?source=otel&app="+app, strings.NewReader(body))
			req.Header.Set("Origin", f.srv.URL)
			resp, err := f.srv.Client().Do(req)
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode != 200 {
					err = fmt.Errorf("PUT f%02d = %d", i, resp.StatusCode)
				}
			}
			errs <- err
		}(i)
	}
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(f.base, "fields-otel.toml"))
	if err != nil || strings.Count(string(data), "[[field]]") != n {
		t.Fatalf("file: %v\n%s", err, data)
	}
}

const traceFile = "../../testdata/web/trace.jsonl"

const traceT1 = "4bf92f3577b34da6a3ce929d0e0e4736"

func TestTraceAPIByTrace(t *testing.T) {
	f := newFixture(t, traceFile)
	var got struct {
		TraceID string
		Nodes   []json.RawMessage
	}
	f.getJSON(t, "/api/trace?trace="+traceT1, &got)
	if got.TraceID != traceT1 || len(got.Nodes) != 24 {
		t.Errorf("traceId %q, %d nodes", got.TraceID, len(got.Nodes))
	}
}

func TestTraceAPIBySpan(t *testing.T) {
	f := newFixture(t, traceFile)
	for _, id := range []string{"1000000000000013", "ffffffffffffff02"} {
		var got struct{ TraceID string }
		f.getJSON(t, "/api/trace?span="+id, &got)
		if got.TraceID != traceT1 {
			t.Errorf("span %s: traceId %q", id, got.TraceID)
		}
	}
}

func TestTraceAPIByCloudTraceForm(t *testing.T) {
	f := newFixture(t, traceFile)
	var got struct{ TraceID string }
	f.getJSON(t, "/api/trace?trace="+url.QueryEscape("projects/example-project/traces/"+strings.ToUpper(traceT1)), &got)
	if got.TraceID != traceT1 {
		t.Errorf("traceId %q", got.TraceID)
	}
}

func TestTraceAPIErrors(t *testing.T) {
	f := newFixture(t, traceFile)
	for _, tc := range []struct {
		path string
		code int
		msg  string
	}{
		{"/api/trace", 400, "trace or span is required"},
		{"/api/trace?trace=" + strings.Repeat("a", 300), 400, "id too long"},
		{"/api/trace?span=" + strings.Repeat("a", 300), 400, "id too long"},
		{"/api/trace?trace=deadbeef", 404, "no spans or logs with that trace id"},
		{"/api/trace?span=deadbeef", 404, "no record with that span id"},
	} {
		code, b := f.do(t, http.MethodGet, tc.path, "", "")
		wantError(t, code, tc.code, b)
		var e struct{ Error string }
		_ = json.Unmarshal(b, &e)
		if e.Error != tc.msg {
			t.Errorf("%s: error %q; want %q", tc.path, e.Error, tc.msg)
		}
	}
	var got struct{ Nodes []json.RawMessage }
	f.getJSON(t, "/api/trace?app=pricing&trace="+traceT1, &got)
	if len(got.Nodes) != 24 {
		t.Errorf("app filter changed the trace: %d nodes", len(got.Nodes))
	}
}

const aggFile = "../../testdata/web/aggregate.jsonl"

// nameFilter selects the spans named GET /orders; kindFilter the server ones
// (a7's nested GET /orders is internal).
const (
	nameFilter = `{"field":"name","op":"=","values":["GET /orders"]}`
	kindFilter = `{"field":"kind","op":"=","values":["server"]}`
)

// aggBody is an /api/aggregate body over all time: parts are JSON members.
func aggBody(parts ...string) string {
	return `{"source":"otel","range":{"from":"all"},` + strings.Join(parts, ",") + `}`
}

func TestAggregateAPI(t *testing.T) {
	f := newFixture(t, aggFile)
	var got struct {
		Name   string
		Traces int
		Nodes  []struct {
			Name        string
			SerialCalls int
		}
	}
	f.postJSON(t, "/api/aggregate", aggBody(`"app":"*"`, `"filters":[`+nameFilter+`,`+kindFilter+`]`), &got)
	if got.Traces != 5 || len(got.Nodes) != 8 || got.Name != "selected traces" {
		t.Fatalf("name %q traces %d, %d nodes", got.Name, got.Traces, len(got.Nodes))
	}
	if n := got.Nodes[3]; n.Name != "SELECT orders" || n.SerialCalls != 9 {
		t.Errorf("nodes[3] = %+v", n)
	}
	// A view's own parts are ignored, not refused.
	f.postJSON(t, "/api/aggregate", aggBody(`"app":"*"`, `"view":"table"`, `"groupBy":["name"]`, `"limit":3`, `"filters":[`+nameFilter+`,`+kindFilter+`]`), &got)
	if got.Traces != 5 {
		t.Errorf("with table parts: %d traces", got.Traces)
	}
}

// TestAggregateAPINoFilters: no filters is every trace in range.
func TestAggregateAPINoFilters(t *testing.T) {
	f := newFixture(t, aggFile)
	var got struct{ Traces int }
	f.postJSON(t, "/api/aggregate", aggBody(`"app":"*"`), &got)
	if got.Traces < 6 {
		t.Errorf("no filters: %d traces", got.Traces)
	}
}

// TestAggregateAPIAnyFilter: a filter on a field other than name selects
// the traces by those spans; roots of more than one name merge under the
// synthetic root.
func TestAggregateAPIAnyFilter(t *testing.T) {
	f := newFixture(t, aggFile)
	var got struct {
		Name     string
		Traces   int
		TraceIDs []string
	}
	f.postJSON(t, "/api/aggregate", aggBody(`"app":"*"`, `"filters":[{"field":"duration_ms","op":">","values":["150"]}]`), &got)
	if got.Traces == 0 || got.Name != "selected traces" && got.Traces > 1 {
		t.Errorf("= %+v", got)
	}
	f.postJSON(t, "/api/aggregate", aggBody(`"app":"*"`, `"filters":[{"field":"trace_id","op":"in","values":["a1000000000000000000000000000000","a2000000000000000000000000000000"]}]`), &got)
	want := []string{"a2000000000000000000000000000000", "a1000000000000000000000000000000"} // most recent first
	if got.Traces != 2 || !reflect.DeepEqual(got.TraceIDs, want) || got.Name != "GET /orders" {
		t.Errorf("trace_id in = %+v", got)
	}
}

func TestAggregateAPIErrors(t *testing.T) {
	f := newFixture(t, aggFile)
	for _, tc := range []struct {
		body string
		code int
		msg  string
	}{
		{`{`, 400, "bad query"},
		{`{"source":"log"}`, 400, "aggregate needs spans"},
		{`{"app":"*"}`, 400, "aggregate needs spans"},
		{aggBody(`"range":{"from":"yesterday"}`), 400, "range from"},
		{aggBody(`"app":"*"`, `"filters":[{"field":"name","op":"=","values":["nope"]}]`), 404, "no traces match"},
		{aggBody(`"app":"pricing"`, `"filters":[`+nameFilter+`]`), 404, "no traces match"},
		{aggBody(`"focus":{"bogus":1}`), 400, "bad focus"},
	} {
		code, b := f.do(t, http.MethodPost, "/api/aggregate", tc.body, "")
		wantError(t, code, tc.code, b)
		if !strings.Contains(string(b), tc.msg) {
			t.Errorf("%s: %s; want %q", tc.body, b, tc.msg)
		}
	}
	if code, b := f.do(t, http.MethodGet, "/api/aggregate", "", ""); code != http.StatusNotFound {
		t.Errorf("GET = %d %s; want 404 (the form is gone)", code, b)
	}
}

// TestAggregateAPIRefusedFilter: a refused filter answers 400 with its place,
// as /api/query does, so the page can mark its row.
func TestAggregateAPIRefusedFilter(t *testing.T) {
	f := newFixture(t, aggFile)
	code, b := f.do(t, http.MethodPost, "/api/aggregate", aggBody(`"app":"*"`, `"filters":[{"field":"duration_ms","op":"=","values":["abc"]}]`), "")
	wantError(t, code, 400, b)
	var e struct {
		Error  string
		Filter *int
	}
	if err := json.Unmarshal(b, &e); err != nil || e.Filter == nil || *e.Filter != 0 {
		t.Errorf("= %s; want filter 0", b)
	}
}

func TestAggregateAPIRange(t *testing.T) {
	f := newFixture(t, aggFile)
	var got struct {
		Traces int
		From   string
	}
	f.postJSON(t, "/api/aggregate", `{"source":"otel","app":"*","range":{"from":"2026-11-17T17:02:30Z"},"filters":[`+nameFilter+`,`+kindFilter+`]}`, &got)
	if got.Traces != 2 || got.From != "2026-11-17T17:02:30Z" {
		t.Errorf("traces %d from %q", got.Traces, got.From)
	}
}

// TestAggregateAPIMode: a test-mode query aggregates test traces only, and an
// app-mode one app traces only.
func TestAggregateAPIMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "spans.jsonl")
	if err := os.WriteFile(p, []byte(modeSpans), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, p)
	var app, tst struct {
		Traces   int
		TraceIDs []string
	}
	f.postJSON(t, "/api/aggregate", aggBody(`"app":"*"`, `"focus":{"tests":false}`), &app)
	f.postJSON(t, "/api/aggregate", aggBody(`"app":"*"`, `"focus":{"tests":true}`), &tst)
	if app.Traces == 0 || tst.Traces == 0 {
		t.Fatalf("app %+v, tests %+v", app, tst)
	}
	for _, id := range app.TraceIDs {
		if slices.Contains(tst.TraceIDs, id) {
			t.Errorf("trace %s in both modes", id)
		}
	}
}

func TestServerQueryAllKinds(t *testing.T) {
	f := newFixture(t, "../../testdata/web/aggregate.jsonl")
	body := `{"stream":"*","source":"otel","app":"*","view":"table","range":{"from":"all"},"groupBy":["name"],"aggregates":[{"op":"p90","field":"duration_ms"},{"op":"error_rate"}]}`
	code, b := f.do(t, http.MethodPost, "/api/query", body, "")
	if code != 200 {
		t.Fatalf("query = %d %s", code, b)
	}
	var res struct {
		Groups int
		Rows   []json.RawMessage
	}
	if err := json.Unmarshal(b, &res); err != nil || res.Groups < 2 || len(res.Rows) != res.Groups {
		t.Fatalf("result = %s (%v)", b, err)
	}
}

func TestServerHeatmap(t *testing.T) {
	f := newFixture(t, "../../testdata/web/aggregate.jsonl")
	body := `{"stream":"*","source":"otel","app":"*","view":"heatmap","range":{"from":"all"}}`
	code, b := f.do(t, http.MethodPost, "/api/query", body, "")
	if code != 200 {
		t.Fatalf("query = %d %s", code, b)
	}
	var res struct {
		Heatmap struct {
			BucketSeconds float64
			Starts        []time.Time
			Bands         []struct{ Lo, Hi float64 }
			Counts        [][]int
			Total         int
		}
	}
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	h := res.Heatmap
	if len(h.Starts) == 0 || len(h.Counts) != len(h.Starts) || h.Total == 0 {
		t.Fatalf("heatmap = %s", b)
	}
	// The first non-empty cell, selected as the page does, lists its count.
	for ti, row := range h.Counts {
		for bi, n := range row {
			if n == 0 {
				continue
			}
			to := h.Starts[ti].Add(time.Duration(h.BucketSeconds * float64(time.Second)))
			cell := fmt.Sprintf(`"cell":{"from":%q,"to":%q,"hi":%v`, h.Starts[ti].Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), h.Bands[bi].Hi)
			if bi > 0 {
				cell += fmt.Sprintf(`,"lo":%v`, h.Bands[bi].Lo)
			}
			body := `{"stream":"*","source":"otel","app":"*","range":{"from":"all"},"limit":1000,` + cell + `}}`
			code, b := f.do(t, http.MethodPost, "/api/query", body, "")
			var list struct{ Matched int }
			if code != 200 || json.Unmarshal(b, &list) != nil || list.Matched != n {
				t.Fatalf("cell query = %d %s, want %d matched", code, b, n)
			}
			return
		}
	}
}

func TestServerHeatmapLogs(t *testing.T) {
	f := newFixture(t, "../../testdata/web/aggregate.jsonl")
	code, _ := f.do(t, http.MethodPost, "/api/query", `{"stream":"app","view":"heatmap"}`, "")
	if code != http.StatusBadRequest {
		t.Fatalf("log heatmap = %d, want 400", code)
	}
}

func TestQueryFormatCSV(t *testing.T) {
	f := newFixture(t, pino)
	post := func(body string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, f.srv.URL+"/api/query", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := f.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	resp, body := post(`{"filters":[{"field":"databaseContext.metadata.operation","op":"not-empty"}],"range":{"from":"all"},"columns":["severity_text","message"],"format":"csv"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("csv = %d %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if !strings.HasPrefix(body, "severity_text,message\nWARNING,slow query\n") {
		t.Errorf("body = %q", body)
	}
	if n := resp.Header.Get("X-Loghorn-Note"); n != "" {
		t.Errorf("note = %q", n)
	}
	resp, body = post(`{"filters":[{"field":"databaseContext.metadata.operation","op":"not-empty"}],"range":{"from":"all"},"limit":1,"format":"csv"}`)
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("X-Loghorn-Note"), "3") {
		t.Errorf("limited = %d note %q", resp.StatusCode, resp.Header.Get("X-Loghorn-Note"))
	}
	resp, body = post(`{"stream":"db","range":{"from":"all"},"format":"bogus"}`)
	wantError(t, resp.StatusCode, http.StatusBadRequest, []byte(body))
}

func TestQueryFormatSQL(t *testing.T) {
	f := newFixture(t, "../../testdata/web/aggregate.jsonl")
	post := func(body string) (*http.Response, string) {
		t.Helper()
		resp, err := f.srv.Client().Post(f.srv.URL+"/api/query", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	resp, body := post(`{"stream":"app","app":"*","range":{"from":"24h"},"search":"x' OR 1=1","format":"sql"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("sql = %d %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/sql; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	for _, want := range []string{query.SQLHeader, `FROM logs`, `raw ILIKE '%x'' or 1=1%' ESCAPE '\'`, `ORDER BY time DESC NULLS LAST, seq DESC`} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	resp, body = post(`{"stream":"app","range":{"from":"all"},"view":"graph","format":"sql"}`)
	if resp.StatusCode != 200 || !strings.Contains(body, "time_bucket(") && !strings.Contains(body, "date_trunc('day'") {
		t.Errorf("graph sql = %d %s", resp.StatusCode, body)
	}
	resp, body = post(`{"stream":"app","range":{"from":"all"},"view":"graph","bucket":"1h","format":"sql"}`)
	if resp.StatusCode != 200 || !strings.Contains(body, "WITH matched AS") {
		t.Errorf("graph sql = %d %s", resp.StatusCode, body)
	}
	resp, body = post(`{"stream":"app","range":{"from":"all"},"view":"table","groupBy":["method"],"format":"sql"}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `GROUP BY "method"`) {
		t.Errorf("table sql = %d %s", resp.StatusCode, body)
	}
}

// TestAppParamAlias: ?app= and the old ?service= (kept one release) pick the
// same app, and a query body's old "service" key scopes it like "app".
func TestAppParamAlias(t *testing.T) {
	f := newFixture(t, services)
	body := `{"fields":[{"path":"duration_ms","type":"duration","visualizer":"duration","unit":"ms"}]}`
	if code, b := f.do(t, http.MethodPut, "/api/schema?source=otel&service=shop-api", body, ""); code != 200 {
		t.Fatalf("PUT with ?service= = %d %s", code, b)
	}
	code1, byApp := f.do(t, http.MethodGet, "/api/schema?source=otel&app=shop-api", "", "")
	code2, bySvc := f.do(t, http.MethodGet, "/api/schema?source=otel&service=shop-api", "", "")
	if code1 != 200 || code2 != 200 || string(byApp) != string(bySvc) || !strings.Contains(string(byApp), `"saved":true`) {
		t.Fatalf("?app= %d and ?service= %d schemas differ or lack the saved field:\n%s\n%s", code1, code2, byApp, bySvc)
	}
	code, b := f.do(t, http.MethodPut, "/api/schema?source=otel&service=*", body, "")
	if code != 200 || !strings.Contains(string(b), "fields-otel.toml") {
		t.Errorf("PUT ?service=* = %d %s", code, b)
	}

	matched := func(q string) int {
		t.Helper()
		code, b := f.do(t, http.MethodPost, "/api/query", q, "")
		var res struct{ Matched int }
		if code != 200 || json.Unmarshal(b, &res) != nil {
			t.Fatalf("query %s = %d %s", q, code, b)
		}
		return res.Matched
	}
	for _, q := range []string{
		`{"source":"otel","app":"mail","range":{"from":"all"}}`,
		`{"source":"otel","service":"mail","range":{"from":"all"}}`,
		`{"source":"otel","app":"mail","service":"shop-api","range":{"from":"all"}}`,
	} {
		if n := matched(q); n != 5 {
			t.Errorf("%s matched %d; want mail's 5", q, n)
		}
	}

	g := newFixture(t, aggFile)
	for _, c := range []struct {
		app  string
		code int
	}{
		{`"app":"api-server"`, 200}, {`"service":"api-server"`, 200}, {`"app":"*"`, 200},
		{`"app":"pricing"`, 404}, {`"service":"pricing"`, 404}, {`"app":"api-server","service":"pricing"`, 200},
	} {
		code, b := g.do(t, http.MethodPost, "/api/aggregate", aggBody(c.app, `"filters":[`+nameFilter+`]`), "")
		if code != c.code {
			t.Errorf("aggregate %s = %d %s; want %d", c.app, code, b, c.code)
		}
	}
}

// focusSpanLine is a shop-api span on host laptop, in a checkout of branch,
// from instance inst.
func focusSpanLine(trace, span, parent, name, kind, at, branch, inst string) string {
	return fmt.Sprintf(`{"trace_id":"%032s","span_id":"%016s","parent_span_id":%q,"name":%q,"kind":%q,"start":"2026-11-17T16:00:%s.000Z","end":"2026-11-17T16:00:%s.005Z","duration_ms":5,"attributes":{},"service.name":"shop-api","otel.resource.host.name":"laptop","otel.resource.vcs.ref.head.name":%q,"otel.resource.service.instance.id":%q}`,
		trace, span, parent, name, kind, at, at, branch, inst)
}

// newFocusFixture serves three GET /a traces of shop-api: traces 1 and 3
// rooted in branch main's instance, trace 2 in fix-bids'. Trace 1's client
// child runs in fix-bids.
func newFocusFixture(t *testing.T) *fixture {
	t.Helper()
	lines := []string{
		focusSpanLine("1", "11", "", "GET /a", "server", "01", "main", "I1"),
		focusSpanLine("1", "12", "0000000000000011", "db", "client", "02", "fix-bids", "I2"),
		focusSpanLine("2", "21", "", "GET /a", "server", "03", "fix-bids", "I2"),
		focusSpanLine("3", "31", "", "GET /a", "server", "04", "main", "I1"),
	}
	p := filepath.Join(t.TempDir(), "focus.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return newFixture(t, p)
}

const mainFocus = `{"branch":"main"}`

func TestQueryEndpointFocus(t *testing.T) {
	f := newFocusFixture(t)
	type result struct {
		Matched     int
		StreamTotal int
	}
	run := func(focus string) result {
		t.Helper()
		body := `{"source":"otel","app":"shop-api","range":{"from":"all"}` + focus + `}`
		code, b := f.do(t, http.MethodPost, "/api/query", body, "")
		var res result
		if code != 200 || json.Unmarshal(b, &res) != nil {
			t.Fatalf("query %s = %d %s", body, code, b)
		}
		var raw map[string]json.RawMessage
		if json.Unmarshal(b, &raw) == nil {
			if _, has := raw["focus"]; has {
				t.Errorf("query %s: the result has a focus key: %s", body, raw["focus"])
			}
		}
		return res
	}
	// No focus: the default, every branch.
	if r := run(""); r.Matched != 4 {
		t.Errorf("no focus: %+v", r)
	}
	if r := run(`,"focus":{}`); r.Matched != 4 {
		t.Errorf("empty focus: %+v", r)
	}
	if r := run(`,"focus":` + mainFocus); r.Matched != 2 || r.StreamTotal != 2 {
		t.Errorf("main: %+v", r)
	}
	// A focus that matches nothing yet: the stream total says so (the
	// page's "Nothing from … yet" note).
	for _, focus := range []string{`{"branch":"nope"}`, `{"host":"laptop","branch":null}`} {
		if r := run(`,"focus":` + focus); r.Matched != 0 || r.StreamTotal != 0 {
			t.Errorf("%s: %+v", focus, r)
		}
	}
	for _, bad := range []string{`{"bogus":1}`, `{"env":null}`, `{"branch":1}`} {
		code, b := f.do(t, http.MethodPost, "/api/query", `{"source":"otel","app":"shop-api","focus":`+bad+`}`, "")
		wantError(t, code, 400, b)
		if !strings.Contains(string(b), "bad focus") {
			t.Errorf("focus %s: %s", bad, b)
		}
	}
}

// TestSessionNoRunStart: /api/session no longer reports a run start (the
// this-run range is retired).
func TestSessionNoRunStart(t *testing.T) {
	f := newFixture(t)
	var sess map[string]any
	f.getJSON(t, "/api/session", &sess)
	if _, ok := sess["runStart"]; ok {
		t.Errorf("session still has runStart: %v", sess)
	}
	if sess["mode"] != "historical" {
		t.Errorf("session = %v", sess)
	}
}

// TestInstanceEvents: every response carries the handler's instance, which
// /api/events streams first, and another handler (a restarted serve) has
// another, so the page can tell that serve restarted.
func TestInstanceEvents(t *testing.T) {
	stream := func(f *fixture) (header, data string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel() // ends the stream before the fixture's server closes
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, f.srv.URL+"/api/events", nil)
		resp, err := f.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
			t.Fatalf("Content-Type = %q", ct)
		}
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if v, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				return resp.Header.Get("X-Loghorn-Instance"), v
			}
		}
		t.Fatalf("no data line: %v", sc.Err())
		return "", ""
	}
	a := newFixture(t)
	h, d := stream(a)
	if h == "" || d != h {
		t.Fatalf("header %q, data %q: want equal and non-empty", h, d)
	}
	if _, d2 := stream(newFixture(t)); d2 == h {
		t.Errorf("a second handler has the same instance %q", h)
	}
}

// TestQueryFilterErrorLocates checks that /api/query names the filter it
// refused, which the page uses to mark the row: it validates a filter only
// through the query itself.
func TestQueryFilterErrorLocates(t *testing.T) {
	f := newFixture(t, "../../testdata/web/aggregate.jsonl")
	code, b := f.do(t, http.MethodPost, "/api/query", `{"source":"otel","app":"*","range":{"from":"all"},"filters":[`+
		`{"field":"name","op":"not-empty","values":[]},`+
		`{"field":"name","op":"not-empty","values":[],"or":[{"field":"duration_ms","op":">","values":["fast"]}]}]}`, "")
	var got struct {
		Error       string
		Filter, Alt int
	}
	if code != http.StatusBadRequest || json.Unmarshal(b, &got) != nil {
		t.Fatalf("= %d %s, want 400", code, b)
	}
	if got.Filter != 1 || got.Alt != 0 || !strings.Contains(got.Error, "duration_ms") {
		t.Errorf("= %s, want filter 1, alt 0 and a message on duration_ms", b)
	}
}

// modeServer serves, on a unix socket, a store of app shop holding one span
// for each of modes: from a test process (true), from an app process (false).
func modeServer(t *testing.T, modes ...bool) *http.Client {
	t.Helper()
	testenv.SetHome(t, t.TempDir())
	st := store.New(store.ModeLive)
	t.Cleanup(func() { st.Close() })
	t0 := time.Now().Add(-10 * time.Minute)
	for i, test := range modes {
		attrs := `{"http.route":"/cart"}`
		if test {
			attrs = `{"test.case.name":"TestCart"}`
		}
		line := fmt.Sprintf(`{"trace_id":"%032d","span_id":"%016d","parent_span_id":"","name":"op","kind":"server","start":%q,"end":%q,"duration_ms":5,"service.name":"shop","service.instance.id":"i%d","attributes":%s}`,
			i+1, i+1, t0.Format(time.RFC3339Nano), t0.Add(time.Second).Format(time.RFC3339Nano), i+1, attrs)
		r, ok := record.NormalizeSpan([]byte(line))
		if !ok {
			t.Fatal(line)
		}
		r.AppKey = "shop"
		st.Add(r, time.Time{})
	}
	st.Flush()
	path := filepath.Join(shortTemp(t), "s.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: New(Options{Store: st, ConfigBase: t.TempDir()})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return unixClient(path)
}

// TestNoResultsHint: a query in a mode with no records says so in
// X-Loghorn-Note when the other mode has records, in /api/query (the page's
// JSON and an export format) and /api/sql; never when the other mode is
// empty, never when the query's own mode has records (a filter that matched
// nothing), and never when the query found rows.
func TestNoResultsHint(t *testing.T) {
	const addTests = "there are no app records; test records are separate: use a /tests/ link"
	const addTestsSQL = "there are no app records; test records are separate: add -tests"
	const dropTests = "there are no test records; app records are separate: use an /app/ link"
	const dropTestsSQL = "there are no test records; app records are separate: drop -tests"
	note := func(c *http.Client, path, body string) string {
		t.Helper()
		resp, b := postSQL(t, c, "http://loghorn"+path, body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: %d %s", path, body, resp.StatusCode, b)
		}
		return resp.Header.Get("X-Loghorn-Note")
	}
	q := func(app, format string, tests bool) string {
		f := ""
		if tests {
			f = `,"focus":{"tests":true}`
		}
		return `{"source":"otel","app":"` + app + `","range":{"from":"all"},"format":"` + format + `"` + f + `}`
	}
	sqlBody := func(tests bool) string {
		return fmt.Sprintf(`{"sql":"SELECT * FROM spans","tests":%v}`, tests)
	}
	testsOnly := modeServer(t, true)
	for _, format := range []string{"", "tsv"} {
		if got := note(testsOnly, "/api/query", q("shop", format, false)); got != addTests {
			t.Errorf("tests only, app mode, format %q: note %q", format, got)
		}
		if got := note(testsOnly, "/api/query", q("shop", format, true)); got != "" {
			t.Errorf("tests only, test mode with rows, format %q: note %q", format, got)
		}
	}
	if got := note(testsOnly, "/api/sql", sqlBody(false)); got != addTestsSQL {
		t.Errorf("tests only, /api/sql app mode: note %q", got)
	}
	if got := note(testsOnly, "/api/sql", sqlBody(true)); got != "" {
		t.Errorf("tests only, /api/sql test mode: note %q", got)
	}
	appsOnly := modeServer(t, false)
	for _, format := range []string{"", "tsv"} {
		if got := note(appsOnly, "/api/query", q("cart", format, false)); got != "" {
			t.Errorf("apps only, app mode no rows, format %q: note %q", format, got)
		}
		if got := note(appsOnly, "/api/query", q("shop", format, true)); got != dropTests {
			t.Errorf("apps only, test mode, format %q: note %q", format, got)
		}
	}
	if got := note(appsOnly, "/api/sql", `{"sql":"SELECT * FROM spans WHERE name = 'none'"}`); got != "" {
		t.Errorf("apps only, /api/sql app mode no rows: note %q", got)
	}
	if got := note(appsOnly, "/api/sql", sqlBody(true)); got != dropTestsSQL {
		t.Errorf("apps only, /api/sql test mode: note %q", got)
	}
	both := modeServer(t, false, true)
	for _, tests := range []bool{false, true} {
		if got := note(both, "/api/query", q("cart", "tsv", tests)); got != "" {
			t.Errorf("both modes, tests=%v, no rows: note %q", tests, got)
		}
		body := fmt.Sprintf(`{"sql":"SELECT * FROM spans WHERE name = 'none'","tests":%v}`, tests)
		if got := note(both, "/api/sql", body); got != "" {
			t.Errorf("both modes, /api/sql tests=%v, no rows: note %q", tests, got)
		}
	}
}

// aSpans selects the GET /a spans of the focus fixtures.
const aSpans = `"filters":[{"field":"name","op":"=","values":["GET /a"]}]`

func TestAggregateFocusParam(t *testing.T) {
	f := newFocusFixture(t)
	traces := func(extra ...string) int {
		t.Helper()
		var got struct{ Traces int }
		f.postJSON(t, "/api/aggregate", aggBody(append([]string{`"app":"shop-api"`, aSpans}, extra...)...), &got)
		return got.Traces
	}
	if n := traces(); n != 3 { // the default focus: every branch
		t.Errorf("no focus: %d traces; want 3", n)
	}
	if n := traces(`"focus":{}`); n != 3 {
		t.Errorf("empty focus: %d traces; want 3", n)
	}
	if n := traces(`"focus":` + mainFocus); n != 2 {
		t.Errorf("main: %d traces; want 2", n)
	}
	code, b := f.do(t, http.MethodPost, "/api/aggregate", aggBody(`"app":"shop-api"`, `"focus":{"bogus":1}`), "")
	wantError(t, code, 400, b)
	if !strings.Contains(string(b), "bad focus") {
		t.Errorf("bad focus: %s", b)
	}
}

// TestResolveTracesAPI: entries resolve to sorted IDs; short and ambiguous
// prefixes and oversize sets are usage errors, an unknown prefix a 404.
func TestResolveTracesAPI(t *testing.T) {
	var lines []string
	for _, tid := range []string{"4bf9a1c2", "4bf9a1d0", "77e0d3"} {
		lines = append(lines, fmt.Sprintf(`{"trace_id":"%s","span_id":"0000000000000001","name":"GET /cart","start":"2026-11-17T17:00:00Z","end":"2026-11-17T17:00:01Z","duration_ms":1000,"kind":"server","service.name":"shop-api"}`, tid+strings.Repeat("0", 32-len(tid))))
	}
	file := filepath.Join(t.TempDir(), "spans.jsonl")
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, file)
	full := func(p string) string { return p + strings.Repeat("0", 32-len(p)) }

	var ok struct{ IDs []string }
	f.getJSON(t, "/api/traces/resolve?id=77E0D3&id=4bf9a1c2,%204bf9a1c2", &ok)
	if want := []string{full("4bf9a1c2"), full("77e0d3")}; !reflect.DeepEqual(ok.IDs, want) {
		t.Fatalf("ids = %v, want %v", ok.IDs, want)
	}

	many := "/api/traces/resolve?id=" + strings.Repeat("a", 6) + "&id=" + strings.Repeat("b", 6)
	for i := 0; i < 1000; i++ {
		many += fmt.Sprintf("&id=%06x", 0x100000+i)
	}
	for _, tc := range []struct {
		path   string
		code   int
		usage  bool
		prefix string
		msg    string
	}{
		{"/api/traces/resolve?id=4bf9", 400, true, "4bf9", `trace ID prefix "4bf9": give at least 6 hex digits`},
		{"/api/traces/resolve?id=4bf9a1", 400, true, "4bf9a1", `trace ID prefix "4bf9a1" matches several traces (` + full("4bf9a1c2") + ", " + full("4bf9a1d0") + `); give more digits`},
		{"/api/traces/resolve?id=abcdef", 404, false, "abcdef", `no trace ID starts with "abcdef"`},
		{"/api/traces/resolve", 400, true, "", "give at least one trace ID"},
		{many, 400, true, "", "1002 traces; at most 1000 can be exported at once: narrow the set"},
	} {
		code, b := f.do(t, http.MethodGet, tc.path, "", "")
		wantError(t, code, tc.code, b)
		var e struct {
			Error, Prefix string
			Usage         bool
		}
		_ = json.Unmarshal(b, &e)
		if e.Error != tc.msg || e.Prefix != tc.prefix || e.Usage != tc.usage {
			t.Errorf("%.60s: %+v; want %q prefix %q usage %v", tc.path, e, tc.msg, tc.prefix, tc.usage)
		}
	}
}

// TestEventsLive: with ?live=1 the event stream also says what the writer has
// stored, at once and again when that changes.
func TestEventsLive(t *testing.T) {
	var st *store.Store
	f := newFixtureWith(t, func(o *Options) { st = o.Store }, "../../testdata/web/aggregate.jsonl")
	open := func(path string, wait time.Duration) (next func() (event, data string, ok bool)) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		t.Cleanup(cancel) // ends the stream before the fixture's server closes
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, f.srv.URL+path, nil)
		resp, err := f.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		sc := bufio.NewScanner(resp.Body)
		return func() (string, string, bool) {
			event := ""
			for sc.Scan() {
				if v, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
					event = v
				}
				if v, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
					return event, v, true
				}
			}
			return "", "", false
		}
	}
	type state struct{ Written, Skipped int64 }
	next := open("/api/events?live=1", 10*time.Second)
	data := func() state {
		t.Helper()
		event, d, ok := next()
		var s state
		if !ok || event != "data" || json.Unmarshal([]byte(d), &s) != nil {
			t.Fatalf("event %q, data %q, ok %v: want a data event", event, d, ok)
		}
		return s
	}
	if event, _, ok := next(); !ok || event != "instance" {
		t.Fatalf("first event %q, want instance", event)
	}
	first := data()
	st.Add(record.Record{Time: time.Date(2026, 11, 17, 17, 0, 0, 0, time.UTC)}, time.Time{})
	if got := data(); got.Written <= first.Written || got.Skipped != 0 {
		t.Errorf("after a record: %+v, was %+v", got, first)
	}

	plain := open("/api/events", 600*time.Millisecond)
	if event, _, ok := plain(); !ok || event != "instance" {
		t.Fatalf("first event %q, want instance", event)
	}
	st.Add(record.Record{Time: time.Date(2026, 11, 17, 17, 0, 1, 0, time.UTC)}, time.Time{})
	if event, d, ok := plain(); ok {
		t.Errorf("without live=1: event %q %q", event, d)
	}
}
