package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/testtmp"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/web"
)

const cliPino = "testdata/web/pino.log"

// allQuery names the pino fixture's 3 database records (those with
// databaseContext.metadata.operation).
const allQuery = `{"source":"log","range":{"from":"all"},"filters":[{"field":"databaseContext.metadata.operation","op":"not-empty"}]}`

// cliHandler is a web handler over the pino fixture, with instance identity.
func cliHandler(t *testing.T, pid, port int, cwd string) http.Handler {
	t.Helper()
	st := store.New(store.ModeHistorical)
	if err := store.Preload(st, []string{cliPino}, config.Input{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 17, 18, 0, 0, 0, time.UTC)
	return web.New(web.Options{
		Store: st, ConfigBase: t.TempDir(), Now: func() time.Time { return now },
		PID: pid, Cwd: cwd, Port: port, Started: now,
	})
}

// bodyRecorder wraps a handler and keeps the body of the last /api/query.
type bodyRecorder struct {
	h    http.Handler
	mu   sync.Mutex
	last string
}

func (r *bodyRecorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path == "/api/query" {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.last = string(b)
		r.mu.Unlock()
		req.Body = io.NopCloser(bytes.NewReader(b))
	}
	r.h.ServeHTTP(w, req)
}

func (r *bodyRecorder) body() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

// cliTCP serves the fixture over TCP and returns the server and the request
// recorder.
func cliTCP(t *testing.T) (*httptest.Server, *bodyRecorder) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	rec := &bodyRecorder{h: cliHandler(t, 4001, 0, "/work/a")}
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	return srv, rec
}

// qURL is the page URL of a query on base.
func qURL(base, q string) string { return base + "/?q=" + url.QueryEscape(q) }

type cliResult struct {
	code           int
	stdout, stderr string
}

// runCLI runs a query with stdin (nil = empty) against serve's socket at
// socket ("" = a path nothing listens on).
func runCLI(t *testing.T, o opts, stdin io.Reader, socket string) cliResult {
	t.Helper()
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	if socket == "" {
		socket = noSocket()
	}
	var out, errb bytes.Buffer
	code := runQuery(o, queryEnv{stdin: stdin, stdout: &out, stderr: &errb, socket: socket})
	return cliResult{code, out.String(), errb.String()}
}

// tsvRows is the number of data rows of TSV text (lines after the header).
func tsvRows(s string) int {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return len(lines) - 1
}

func TestIsQueryURL(t *testing.T) {
	for s, want := range map[string]bool{
		"http://127.0.0.1:60000/?q=%7B%7D": true,
		"http://localhost/?q=%7B%7D":       true,
		"http://localhost:8080/":           true,
		"http://127.0.0.1":                 true,
		"https://127.0.0.1/":               false,
		"http://example.com/":              false,
		"ls":                               false,
		"./http:":                          false,
		"":                                 false,
	} {
		if got := isQueryURL(s); got != want {
			t.Errorf("isQueryURL(%q) = %v; want %v", s, got, want)
		}
	}
}

func TestQueryPositionalTSV(t *testing.T) {
	srv, _ := cliTCP(t)
	r := runCLI(t, opts{url: qURL(srv.URL, allQuery)}, nil, "")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if !strings.Contains(r.stdout, "\t") || tsvRows(r.stdout) != 3 {
		t.Fatalf("stdout = %q; want TSV with 3 rows", r.stdout)
	}
	// localhost works too.
	lh := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	r2 := runCLI(t, opts{url: qURL(lh, allQuery)}, nil, "")
	if r2.code != 0 || r2.stdout != r.stdout {
		t.Fatalf("localhost: exit %d %s; stdout differs: %q", r2.code, r2.stderr, r2.stdout)
	}
}

func TestQueryStdinIgnored(t *testing.T) {
	srv, _ := cliTCP(t)
	want := runCLI(t, opts{url: qURL(srv.URL, allQuery)}, nil, "")

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	if _, err := pw.Write([]byte("junk line\n")); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	got := runCLI(t, opts{url: qURL(srv.URL, allQuery)}, pr, "")
	if got.code != 0 || got.stdout != want.stdout {
		t.Fatalf("with piped stdin: exit %d %s; stdout %q; want %q", got.code, got.stderr, got.stdout, want.stdout)
	}
	left, _ := io.ReadAll(pr)
	if string(left) != "junk line\n" {
		t.Fatalf("stdin was read: %q left", left)
	}
}

func TestQueryURLAtFile(t *testing.T) {
	srv, _ := cliTCP(t)
	f := filepath.Join(t.TempDir(), "url.txt")
	if err := os.WriteFile(f, []byte("\n  "+qURL(srv.URL, allQuery)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runCLI(t, opts{url: "@" + f}, nil, "")
	if r.code != 0 || tsvRows(r.stdout) != 3 {
		t.Fatalf("exit %d %s; stdout %q", r.code, r.stderr, r.stdout)
	}
	r = runCLI(t, opts{url: "@" + filepath.Join(t.TempDir(), "missing")}, nil, "")
	if r.code != 2 {
		t.Fatalf("missing @file: exit %d; want 2", r.code)
	}
}

func TestQueryURLAtStdin(t *testing.T) {
	srv, _ := cliTCP(t)
	r := runCLI(t, opts{url: "@-"}, strings.NewReader("  "+qURL(srv.URL, allQuery)+"\n"), "")
	if r.code != 0 || tsvRows(r.stdout) != 3 {
		t.Fatalf("exit %d %s; stdout %q", r.code, r.stderr, r.stdout)
	}
	r = runCLI(t, opts{url: "@-"}, strings.NewReader(" \n"), "")
	if r.code != 2 {
		t.Fatalf("empty stdin: exit %d; want 2 (%s)", r.code, r.stderr)
	}
}

func TestReadURLArg(t *testing.T) {
	if v, err := readURLArg("http://x/", strings.NewReader("ignored")); err != nil || v != "http://x/" {
		t.Fatalf("plain = %q, %v", v, err)
	}
	if v, err := readURLArg("@-", strings.NewReader(" /?q=1 \n")); err != nil || v != "/?q=1" {
		t.Fatalf("@- = %q, %v", v, err)
	}
}

func TestQueryFormatFromExt(t *testing.T) {
	srv, _ := cliTCP(t)
	dir := t.TempDir()
	md := filepath.Join(dir, "out.md")
	r := runCLI(t, opts{url: qURL(srv.URL, allQuery), out: md}, nil, "")
	if r.code != 0 || r.stdout != "" {
		t.Fatalf("exit %d %s; stdout %q", r.code, r.stderr, r.stdout)
	}
	b, err := os.ReadFile(md)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), "|") || !strings.Contains(string(b), "| --- |") && !strings.Contains(string(b), "|---") {
		t.Fatalf("out.md is not Markdown: %q", b)
	}

	r = runCLI(t, opts{url: qURL(srv.URL, allQuery), out: md, format: "csv"}, nil, "")
	if r.code != 0 {
		t.Fatalf("exit %d %s", r.code, r.stderr)
	}
	b, _ = os.ReadFile(md)
	if strings.HasPrefix(string(b), "|") || !strings.Contains(strings.SplitN(string(b), "\n", 2)[0], ",") {
		t.Fatalf("-format csv wrote %q", b)
	}

	r = runCLI(t, opts{url: qURL(srv.URL, allQuery), format: "xml"}, nil, "")
	if r.code != 2 {
		t.Fatalf("-format xml: exit %d; want 2", r.code)
	}
}

func TestQueryOutputNotTouchedOnError(t *testing.T) {
	srv, _ := cliTCP(t)
	f := filepath.Join(t.TempDir(), "keep.csv")
	if err := os.WriteFile(f, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runCLI(t, opts{url: qURL(srv.URL, `{"stream":"db","source":"bogus"}`), out: f}, nil, "")
	if r.code != 1 {
		t.Fatalf("exit %d; want 1", r.code)
	}
	if b, _ := os.ReadFile(f); string(b) != "old" {
		t.Fatalf("output file overwritten on error: %q", b)
	}
}

func TestQueryToSQL(t *testing.T) {
	srv, rec := cliTCP(t)
	r := runCLI(t, opts{url: qURL(srv.URL, allQuery), toSQL: true}, nil, "")
	if r.code != 0 || !strings.Contains(r.stdout, "FROM logs\n") {
		t.Fatalf("exit %d %s; stdout %q", r.code, r.stderr, r.stdout)
	}
	if !strings.Contains(rec.body(), `"format":"sql"`) {
		t.Fatalf("request %s", rec.body())
	}
	sqlFile := filepath.Join(t.TempDir(), "q.sql")
	r = runCLI(t, opts{url: qURL(srv.URL, allQuery), out: sqlFile}, nil, "")
	if b, _ := os.ReadFile(sqlFile); r.code != 0 || !strings.Contains(string(b), "FROM logs\n") {
		t.Fatalf("-o q.sql: exit %d %s; file %q", r.code, r.stderr, b)
	}
	r = runCLI(t, opts{url: qURL(srv.URL, allQuery), toSQL: true, format: "csv"}, nil, "")
	if r.code != 2 {
		t.Fatalf("-to-sql -format csv: exit %d; want 2", r.code)
	}
}

func TestQueryLimit(t *testing.T) {
	srv, rec := cliTCP(t)
	r := runCLI(t, opts{url: qURL(srv.URL, allQuery), limit: 2, limitSet: true}, nil, "")
	if r.code != 0 || tsvRows(r.stdout) != 2 {
		t.Fatalf("samples -limit 2: exit %d %s; stdout %q", r.code, r.stderr, r.stdout)
	}
	if !strings.Contains(r.stderr, "loghorn:") {
		t.Fatalf("no truncation note on stderr: %q", r.stderr)
	}

	table := `{"stream":"db","source":"log","range":{"from":"all"},"view":"table","groupBy":["message"]}`
	// Two messages ("query ok", "slow query"); -limit 1 keeps one group.
	r = runCLI(t, opts{url: qURL(srv.URL, table), limit: 1, limitSet: true}, nil, "")
	if r.code != 0 || tsvRows(r.stdout) != 1 {
		t.Fatalf("table -limit 1: exit %d %s; stdout %q", r.code, r.stderr, r.stdout)
	}
	if b := rec.body(); !strings.Contains(b, `"top":1`) {
		t.Fatalf("table request %s; want top 1", b)
	}

	heat := `{"stream":"db","source":"log","range":{"from":"all"},"view":"heatmap"}`
	r = runCLI(t, opts{url: qURL(srv.URL, heat), limit: 1, limitSet: true}, nil, "")
	if r.code != 2 {
		t.Fatalf("heatmap -limit 1: exit %d; want 2", r.code)
	}
	r = runCLI(t, opts{url: qURL(srv.URL, allQuery), limit: 0, limitSet: true}, nil, "")
	if r.code != 2 {
		t.Fatalf("-limit 0: exit %d; want 2", r.code)
	}
}

func TestQueryForeignHost(t *testing.T) {
	q := "/?q=" + url.QueryEscape(allQuery)
	for _, u := range []string{"http://example.com" + q, "https://127.0.0.1:1" + q, "http://localhost.example.com" + q, "http://[::1]:1" + q} {
		r := runCLI(t, opts{url: u}, nil, "")
		if r.code != 2 {
			t.Errorf("%s: exit %d; want 2", u, r.code)
		}
	}
	// A positional URL that only looks loopback is refused, never run.
	r := runCLI(t, opts{url: "http://localhost.example.com" + q}, nil, "")
	if r.code != 2 {
		t.Fatalf("positional foreign host: exit %d; want 2", r.code)
	}
}

func TestQueryServerError(t *testing.T) {
	srv, _ := cliTCP(t)
	r := runCLI(t, opts{url: qURL(srv.URL, `{"stream":"db","source":"bogus"}`)}, nil, "")
	if r.code != 1 || !strings.HasPrefix(r.stderr, "loghorn: ") || !strings.Contains(r.stderr, "bogus") {
		t.Fatalf("exit %d; stderr %q", r.code, r.stderr)
	}
	r = runCLI(t, opts{url: srv.URL + "/?x=1"}, nil, "")
	if r.code != 2 {
		t.Fatalf("no q: exit %d; want 2", r.code)
	}
	r = runCLI(t, opts{url: srv.URL + "/?q=notjson"}, nil, "")
	if r.code != 2 {
		t.Fatalf("bad q: exit %d; want 2", r.code)
	}
}

func TestQueryWedgedInstance(t *testing.T) {
	old := sock.ResponseTimeout
	sock.ResponseTimeout = 100 * time.Millisecond
	t.Cleanup(func() { sock.ResponseTimeout = old })
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release); srv.Close() })
	start := time.Now()
	r := runCLI(t, opts{url: qURL(srv.URL, allQuery)}, nil, "")
	if r.code != 1 || !strings.Contains(r.stderr, "can't reach") {
		t.Fatalf("exit %d; stderr %q", r.code, r.stderr)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("gave up after %v", d)
	}
}

func TestQueryUnreachable(t *testing.T) {
	srv, _ := cliTCP(t)
	u := srv.URL
	srv.Close()
	r := runCLI(t, opts{url: qURL(u, allQuery)}, nil, "")
	if r.code != 1 || !strings.Contains(r.stderr, "loghorn status") {
		t.Fatalf("exit %d; stderr %q", r.code, r.stderr)
	}
}

func TestQueryCrumbsIgnored(t *testing.T) {
	srv, _ := cliTCP(t)
	r := runCLI(t, opts{url: qURL(srv.URL, allQuery) + "&trace=abc"}, nil, "")
	if r.code != 0 || tsvRows(r.stdout) != 3 || !strings.Contains(r.stderr, "trace") {
		t.Fatalf("exit %d; stderr %q", r.code, r.stderr)
	}
	r = runCLI(t, opts{url: qURL(srv.URL, allQuery) + "&agg=x"}, nil, "")
	if r.code != 0 || !strings.Contains(r.stderr, "aggregate") {
		t.Fatalf("exit %d; stderr %q", r.code, r.stderr)
	}
}

// sockPath is a short socket path in a fresh /tmp dir.
func sockPath(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp(testtmp.Root(), "lh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return filepath.Join(d, "s.sock")
}

func TestQueryViaSocket(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := sockPath(t)
	hostless := "/?q=" + url.QueryEscape(allQuery)

	r := runCLI(t, opts{url: hostless}, nil, path)
	if r.code != 1 || !strings.Contains(r.stderr, "loghorn serve isn't running (no answer on "+path+")") {
		t.Fatalf("none: exit %d; stderr %q", r.code, r.stderr)
	}

	ln, err := sock.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: cliHandler(t, 4001, 5001, "")}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	r = runCLI(t, opts{url: hostless}, nil, path)
	if r.code != 0 || tsvRows(r.stdout) != 3 {
		t.Fatalf("serve up: exit %d %s; stdout %q", r.code, r.stderr, r.stdout)
	}
}

// TestQueryFocusFlag: -focus and the URL's focus parameters become the
// request's focus; -focus wins; -sql takes no focus.
func TestQueryFocusFlag(t *testing.T) {
	srv, rec := cliTCP(t)
	send := func(o opts) string {
		t.Helper()
		runCLI(t, o, nil, "")
		return rec.body()
	}
	u := qURL(srv.URL, allQuery)
	if b := send(opts{url: u, focus: "env=gcp/staging,branch="}); !strings.Contains(b, `"focus":{"env":"gcp/staging","branch":null}`) {
		t.Errorf("-focus: request %s", b)
	}
	// An old link's run=, at=, host= and commit= are dropped.
	if b := send(opts{url: u + "&env=gcp/staging&host=laptop&commit=abc&run=this&at=2026-01-01T00:00:00Z"}); !strings.Contains(b, `"focus":{"env":"gcp/staging"}`) {
		t.Errorf("URL focus: request %s", b)
	}
	if b := send(opts{url: u + "&repo=r", focus: "branch=main"}); !strings.Contains(b, `"focus":{"branch":"main"}`) {
		t.Errorf("both: request %s", b)
	}
	if r := runCLI(t, opts{url: u, focus: "branch=main,run=this"}, nil, ""); r.code != 2 || !strings.Contains(r.stderr, "run= was removed") {
		t.Errorf("-focus run=: exit %d %s", r.code, r.stderr)
	}
	if r := runCLI(t, opts{url: u, focus: "host=laptop"}, nil, ""); r.code != 2 || !strings.Contains(r.stderr, "host= was removed: filter on host.name") {
		t.Errorf("-focus host=: exit %d %s", r.code, r.stderr)
	}
	if b := send(opts{url: u}); strings.Contains(b, `"focus"`) {
		t.Errorf("no focus: request %s", b)
	}
	if r := runCLI(t, opts{url: u, focus: "bogus"}, nil, ""); r.code != 2 {
		t.Errorf("bad -focus: exit %d %s", r.code, r.stderr)
	}
	r := runCLI(t, opts{sql: "SELECT 1", focus: "branch=main"}, nil, "")
	if r.code != 2 || !strings.Contains(r.stderr, "-focus doesn't apply to -sql; filter on loghorn.instances instead") {
		t.Errorf("-sql with -focus: exit %d %s", r.code, r.stderr)
	}
}

// TestDecodeQDefaultAll: a URL whose query names no range reads from all to
// now (this-run is retired).
func TestDecodeQDefaultAll(t *testing.T) {
	q, err := decodeQ(`{"source":"log"}`)
	if err != nil {
		t.Fatal(err)
	}
	if q.Range.From != "all" || q.Range.To != "now" {
		t.Errorf("range = %+v; want all to now", q.Range)
	}
}

// TestDecodeQSource: a q that names no source is Spans, as the page reads
// it (the page writes only a log source); a log source stays log.
func TestDecodeQSource(t *testing.T) {
	for in, want := range map[string]string{
		`{}`:                record.SourceOtel,
		`{"source":"otel"}`: record.SourceOtel,
		`{"source":"log"}`:  record.SourceLog,
	} {
		q, err := decodeQ(in)
		if err != nil {
			t.Fatal(err)
		}
		if q.Source != want {
			t.Errorf("decodeQ(%s).Source = %q; want %q", in, q.Source, want)
		}
	}
}

// TestQueryUsesRepoFocus: with no focus in the URL and no -focus, a query run
// inside a repo carries the located focus; any given focus skips the lookup.
func TestQueryUsesRepoFocus(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newFakeServe(t)
	dir := namedRepo(t, "shop", "fix-bids")
	run := func(o opts, cwd string) cliResult {
		t.Helper()
		var out, errb bytes.Buffer
		code := runQuery(o, queryEnv{stdin: strings.NewReader(""), stdout: &out, stderr: &errb, socket: f.path, cwd: cwd})
		return cliResult{code, out.String(), errb.String()}
	}
	u := "/?q=" + url.QueryEscape(allQuery)
	if r := run(opts{url: u}, dir); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if b := f.queryBody(); !strings.Contains(b, `"focus":{"branch":"fix-bids"}`) {
		t.Errorf("located: request %s", b)
	}
	if n := len(f.locates()); n != 1 {
		t.Fatalf("%d locate requests", n)
	}
	if b := f.queryBody(); !strings.Contains(b, `"app":"shop"`) {
		t.Errorf("no app in the URL: request %s", b)
	}
	if r := run(opts{url: u}, dir); !strings.Contains(r.stderr, "loghorn: focus branch=fix-bids (this checkout)\n") {
		t.Errorf("no focus note: stderr %q", r.stderr)
	}
	if r := run(opts{url: u, focus: "branch=main"}, dir); strings.Contains(r.stderr, "focus") {
		t.Errorf("note with -focus: stderr %q", r.stderr)
	}
	if r := run(opts{url: u + "&branch=main"}, dir); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if r := run(opts{url: u, focus: "branch=x"}, dir); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if n := len(f.locates()); n != 2 {
		t.Errorf("a given focus still located: %d requests", n)
	}
	// A query for another app, or All apps, gets no focus.
	for _, app := range []string{"billing", "*"} {
		q := `{"source":"log","app":"` + app + `","range":{"from":"all"}}`
		if r := run(opts{url: "/?q=" + url.QueryEscape(q)}, dir); r.code != 0 || strings.Contains(f.queryBody(), `"focus"`) {
			t.Errorf("app %s: exit %d, request %s", app, r.code, f.queryBody())
		}
	}
	if r := run(opts{url: u}, ""); r.code != 0 || strings.Contains(f.queryBody(), `"focus"`) {
		t.Errorf("no cwd: exit %d, request %s", r.code, f.queryBody())
	}
}

// TestQueryFocusFlagHelp: the help names env= for -focus and no run=.
func TestQueryFocusFlagHelp(t *testing.T) {
	var out, errb bytes.Buffer
	cmdQuery([]string{"-h"}, cliEnv{stdout: &out, stderr: &errb})
	help := out.String() + errb.String()
	for _, want := range []string{"env=", "worktree in its\nenvironment"} {
		if !strings.Contains(help, want) {
			t.Errorf("query help lacks %q:\n%s", want, help)
		}
	}
	if strings.Contains(help, "run=") {
		t.Errorf("query help mentions run=:\n%s", help)
	}
}

// modeSocket serves, on a socket, a store holding one app span ("app-op",
// process i-app) and one test span ("test-op", process i-test, marked by
// test.case.name), both of app shop.
func modeSocket(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	st := store.New(store.ModeLive)
	at := time.Now().Add(-10 * time.Minute)
	for i, s := range []struct{ name, inst, attrs string }{
		{"app-op", "i-app", `{"http.route":"/cart"}`},
		{"test-op", "i-test", `{"test.case.name":"TestCart"}`},
	} {
		t0 := at.Add(time.Duration(i) * time.Second)
		line := fmt.Sprintf(`{"trace_id":"%032d","span_id":"%016d","parent_span_id":"","name":%q,"kind":"server","start":%q,"end":%q,"duration_ms":1000,"service.name":"shop","service.instance.id":%q,"attributes":%s}`,
			i+1, i+1, s.name, t0.Format(time.RFC3339Nano), t0.Add(time.Second).Format(time.RFC3339Nano), s.inst, s.attrs)
		r, ok := record.NormalizeSpan([]byte(line))
		if !ok {
			t.Fatalf("bad span %s", line)
		}
		r.AppKey = "shop"
		st.Add(r, time.Time{})
	}
	st.Flush()
	t.Cleanup(func() { st.Close() })
	now := time.Now()
	h := web.New(web.Options{Store: st, ConfigBase: t.TempDir(), Now: func() time.Time { return now }, PID: 4001, Port: 5001, Started: now})
	path := sockPath(t)
	ln, err := sock.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return path
}

// modeQ is a host-less page URL of shop's spans' names over all time, with
// the extra URL parameters.
func modeQ(extra string) string {
	return "/?q=" + url.QueryEscape(`{"source":"otel","app":"shop","range":{"from":"all"},"columns":["name"]}`) + extra
}

// TestQueryTestsFlag: query reads app data, and -tests test data only, in a
// URL's query and in -sql's tables alike.
func TestQueryTestsFlag(t *testing.T) {
	path := modeSocket(t)
	for _, c := range []struct {
		tests      bool
		want, lose string
	}{{false, "app-op", "test-op"}, {true, "test-op", "app-op"}} {
		r := runCLI(t, opts{url: modeQ(""), tests: c.tests}, nil, path)
		if r.code != 0 || !strings.Contains(r.stdout, c.want) || strings.Contains(r.stdout, c.lose) {
			t.Errorf("tests=%v: exit %d; stdout %q; stderr %q", c.tests, r.code, r.stdout, r.stderr)
		}
		r = runCLI(t, opts{sql: `SELECT name FROM spans`, tests: c.tests}, nil, path)
		if r.code != 0 || r.stdout != "name\n"+c.want+"\n" {
			t.Errorf("-sql tests=%v: exit %d; stdout %q; stderr %q", c.tests, r.code, r.stdout, r.stderr)
		}
		r = runCLI(t, opts{sql: `SELECT count(*) AS n FROM spans`, tests: c.tests}, nil, path)
		if r.code != 0 || r.stdout != "n\n1\n" {
			t.Errorf("-sql count tests=%v: exit %d; stdout %q; stderr %q", c.tests, r.code, r.stdout, r.stderr)
		}
		r = runCLI(t, opts{sql: `SELECT key FROM loghorn.instances WHERE kind = 'instance'`, tests: c.tests}, nil, path)
		wantKey := map[bool]string{false: "i-app", true: "i-test"}[c.tests]
		if r.code != 0 || !strings.Contains(r.stdout, wantKey) || tsvRows(r.stdout) != 1 {
			t.Errorf("-sql instances tests=%v: exit %d; stdout %q; stderr %q", c.tests, r.code, r.stdout, r.stderr)
		}
	}
	// -focus takes the mode of -tests.
	r := runCLI(t, opts{url: modeQ(""), focus: "env=*", tests: true}, nil, path)
	if r.code != 0 || !strings.Contains(r.stdout, "test-op") || strings.Contains(r.stdout, "app-op") {
		t.Errorf("-focus -tests: exit %d; stdout %q; stderr %q", r.code, r.stdout, r.stderr)
	}
}

// TestQueryURLModeMismatch: a URL whose focus names a mode runs only with
// the matching -tests; the other exits 2 naming the fix.
func TestQueryURLModeMismatch(t *testing.T) {
	path := modeSocket(t)
	for _, c := range []struct {
		extra string
		tests bool
		want  string // "" runs
	}{
		{"&env=dev/test", false, "this link is in test mode: add -tests"},
		{"&env=dev/test", true, ""},
		{"&mode=tests", false, "this link is in test mode: add -tests"},
		{"&mode=tests", true, ""},
		{"&env=dev/app", true, "this link is in app mode: drop -tests"},
		{"&env=local/dev", true, "this link is in app mode: drop -tests"},
		{"&env=dev/app", false, ""},
	} {
		r := runCLI(t, opts{url: modeQ(c.extra), tests: c.tests}, nil, path)
		if c.want == "" {
			if r.code != 0 {
				t.Errorf("%s tests=%v: exit %d; stderr %q", c.extra, c.tests, r.code, r.stderr)
			}
			continue
		}
		if r.code != 2 || !strings.Contains(r.stderr, "loghorn: "+c.want) {
			t.Errorf("%s tests=%v: exit %d; stderr %q", c.extra, c.tests, r.code, r.stderr)
		}
	}
}
