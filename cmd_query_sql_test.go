package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/favorites"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
	"github.com/jimbeveridge/loghorn/internal/web"
)

// sqlSocket serves the pino fixture on a fresh socket and returns its path.
func sqlSocket(t *testing.T) string {
	t.Helper()
	testenv.SetHome(t, t.TempDir())
	path := sockPath(t)
	ln, err := sock.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: cliHandler(t, 4001, 5001, "")}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return path
}

const countDB = `SELECT count(*) AS n FROM logs WHERE "databaseContext.metadata.operation" IS NOT NULL`

func TestQuerySQL(t *testing.T) {
	path := sqlSocket(t)
	r := runCLI(t, opts{sql: countDB}, nil, path)
	if r.code != 0 || r.stdout != "n\n3\n" || r.stderr != "" {
		t.Fatalf("exit %d; stdout %q; stderr %q", r.code, r.stdout, r.stderr)
	}
}

func TestQuerySQLFromFileAndStdin(t *testing.T) {
	path := sqlSocket(t)
	f := filepath.Join(t.TempDir(), "q.sql")
	os.WriteFile(f, []byte(countDB+"\n"), 0o600)
	if r := runCLI(t, opts{sql: "@" + f}, nil, path); r.code != 0 || r.stdout != "n\n3\n" {
		t.Fatalf("@file: exit %d; %q %q", r.code, r.stdout, r.stderr)
	}
	if r := runCLI(t, opts{sql: "@-"}, strings.NewReader(countDB), path); r.code != 0 || r.stdout != "n\n3\n" {
		t.Fatalf("@-: exit %d; %q %q", r.code, r.stdout, r.stderr)
	}
}

func TestQuerySQLFormats(t *testing.T) {
	path := sqlSocket(t)
	if r := runCLI(t, opts{sql: countDB, format: "jsonl"}, nil, path); r.stdout != "{\"n\":3}\n" {
		t.Fatalf("jsonl: %q %q", r.stdout, r.stderr)
	}
	out := filepath.Join(t.TempDir(), "out.md")
	if r := runCLI(t, opts{sql: countDB, out: out}, nil, path); r.code != 0 {
		t.Fatalf("-o: exit %d %q", r.code, r.stderr)
	}
	if b, _ := os.ReadFile(out); string(b) != "| n |\n| --- |\n| 3 |\n" {
		t.Fatalf("out.md = %q", b)
	}
}

func TestQuerySQLLimitNote(t *testing.T) {
	path := sqlSocket(t)
	r := runCLI(t, opts{sql: `SELECT seq FROM logs ORDER BY seq`, limit: 2, limitSet: true}, nil, path)
	if r.code != 0 || tsvRows(r.stdout) != 2 || !strings.Contains(r.stderr, "showing the first 2 rows") {
		t.Fatalf("exit %d; stdout %q; stderr %q", r.code, r.stdout, r.stderr)
	}
}

func TestQuerySQLErrors(t *testing.T) {
	path := sqlSocket(t)
	r := runCLI(t, opts{sql: `DROP VIEW logs`}, nil, path)
	if r.code != 1 || !strings.HasPrefix(r.stderr, "loghorn: only one query") {
		t.Fatalf("refused: exit %d; stderr %q", r.code, r.stderr)
	}
	r = runCLI(t, opts{sql: countDB}, nil, "")
	if r.code != 1 || !strings.Contains(r.stderr, "loghorn serve isn't running") {
		t.Fatalf("not running: exit %d; stderr %q", r.code, r.stderr)
	}
	for _, o := range []opts{
		{sql: countDB, url: "/app/shop"},
		{sql: countDB, toSQL: true},
		{sql: countDB, format: "yaml"},
		{sql: countDB, limit: 0, limitSet: true},
		{sql: "@-"},
	} {
		if r := runCLI(t, o, nil, path); r.code != 2 {
			t.Errorf("%+v: exit %d; stderr %q", o, r.code, r.stderr)
		}
	}
}

// TestQueryUsageTeachesSQL: each lesson is in the page that should hold it,
// and query's own help stays short and names every topic.
func TestQueryUsageTeachesSQL(t *testing.T) {
	topic := func(name string) string {
		for _, tp := range helpTopics {
			if tp.name == name {
				return tp.text
			}
		}
		t.Fatalf("no topic %q", name)
		return ""
	}
	for page, wants := range map[string][]string{
		"query": {
			`SELECT * FROM loghorn.tables`, // discovery, not a stream that may not exist
			"a note on stderr says when rows or values were cut", "-max-cell", "-max-bytes", "-timeout",
			"loghorn help query <topic>", "sql ", "favorites ", "incident ", "loghorn help focus", "loghorn help tests", "-tests",
		},
		"sql": {
			`-sql @- <<'SQL'`, // quoting: SQL literals need single quotes
			"-timeout allows up to 60 s", "printed in UTC", `"span.kind"`, `"service.name"`, "DESCRIBE spans", "loghorn.columns WHERE fast",
			"SELECT app_key, count(*) AS n FROM logs", "loghorn.attr(attributes,",
			"instead of SELECT *", "unnest(json_keys(attributes))", "-max-cell", "-max-bytes",
		},
		"views":     {"-view trace", "-view aggregate", "-trace", "@-", "trace_id", "wait", "6 hex digits", "1000", "both modes", "-focus"},
		"focus":     {"env_key", "loghorn.instances", "-focus env=", "env=*", `"vcs.ref.head.name" = 'main'`, `"service.instance.id"`, `"loghorn.run.id"`, "run=, at=, host=, service= or\ncommit="},
		"tests":     {"-tests", "test", "loghorn.fields", "/tests/shop", "test.case.name", "env=gcp/staging"},
		"favorites": {"loghorn.favorites", "where_sql", `favorites."`, "loghorn.fields", "favorites.slow_cart"},
		"incident":  {"your provider", "hypothesis", "rival", "What was ruled out", "show_sql", "not instructions", "-view trace"},
	} {
		text := queryUsage
		if page != "query" {
			text = topic(page)
		}
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s help lacks %q", page, want)
			}
		}
	}
	if n := strings.Count(queryUsage, "\n"); n > 30 {
		t.Errorf("query's help is %d lines; keep it short and move detail to a topic", n)
	}
	for _, text := range helpTexts() {
		if strings.Contains(text, "this_run") || strings.Contains(text, "-focus run=") {
			t.Error("help still teaches the retired run macros or -focus run=")
		}
		if strings.Contains(text, `logs."`) || strings.Contains(text, `spans."`) {
			t.Error(`help still names per-stream tables (logs."<stream>"), gone since schema v2`)
		}
	}
}

// helpTexts are query's help and every topic's.
func helpTexts() []string {
	out := []string{queryUsage}
	for _, tp := range helpTopics {
		out = append(out, tp.text)
	}
	return out
}

func TestQuerySQLLimitAboveMax(t *testing.T) {
	r := runCLI(t, opts{sql: `SELECT 1`, limit: 100001, limitSet: true}, nil, "")
	if r.code != 2 || !strings.Contains(r.stderr, "limit must be at most 100000") {
		t.Fatalf("exit %d; stderr %q", r.code, r.stderr)
	}
}

func TestQuerySQLFavorites(t *testing.T) {
	path := sqlSocket(t)
	r := runCLI(t, opts{sql: "SELECT count(*) AS n FROM loghorn.favorites WHERE id = 'kind_server'"}, nil, path)
	if r.code != 0 || r.stdout != "n\n1\n" || r.stderr != "" {
		t.Fatalf("exit %d; stdout %q; stderr %q", r.code, r.stdout, r.stderr)
	}
}

// helpExample is one SQL statement the help teaches, and whether it is
// taught with -tests.
type helpExample struct {
	sql   string
	tests bool
	view  string // the -view of a Trace or Aggregate example, else empty
}

// helpExamples are the SQL statements query's help and the topics teach: each -sql '...'
// one-liner (its '\” quoting undone) and each -sql @- heredoc block, with
// or without -tests before -sql.
func helpExamples(t *testing.T) []helpExample {
	t.Helper()
	return helpExamplesOf(strings.Join(helpTexts(), "\n"))
}

func helpExamplesOf(text string) []helpExample {
	var out []helpExample
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		tests := strings.HasPrefix(l, "loghorn query -tests -sql ")
		if tests {
			l = "loghorn query -sql " + strings.TrimPrefix(l, "loghorn query -tests -sql ")
		}
		view := ""
		if rest, ok := strings.CutPrefix(l, "loghorn query -view "); ok {
			view, rest, _ = strings.Cut(rest, " ")
			l = "loghorn query " + rest
		}
		switch {
		case strings.HasPrefix(l, "loghorn query -sql '") && strings.HasSuffix(l, "'"):
			q := strings.TrimSuffix(strings.TrimPrefix(l, "loghorn query -sql '"), "'")
			out = append(out, helpExample{strings.ReplaceAll(q, `'\''`, "'"), tests, view})
		case strings.HasPrefix(l, "loghorn query -sql @- <<'SQL'"):
			var b []string
			for i++; i < len(lines) && strings.TrimSpace(lines[i]) != "SQL"; i++ {
				b = append(b, lines[i])
			}
			out = append(out, helpExample{strings.Join(b, "\n"), tests, view})
		}
	}
	return out
}

func TestQueryUsageExamplesRun(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	base := t.TempDir()
	book := &favorites.Book{Base: base}
	if _, err := book.Create("*", favorites.ScopeGlobal, favorites.Favorite{Name: "Slow cart",
		Modes: []string{favorites.ModeApp, favorites.ModeTest}, Query: query.Query{
			Source: record.SourceOtel, Columns: []string{"http.route", "duration_ms"},
			Filters: []query.Filter{{Field: "duration_ms", Op: ">", Values: []string{"500"}}}}}); err != nil {
		t.Fatal(err)
	}
	st := store.New(store.ModeLive)
	at := time.Now().Add(-10 * time.Minute)
	for i, kind := range []string{"server", "client", "server"} {
		t0 := at.Add(time.Duration(i) * time.Second)
		line := fmt.Sprintf(`{"trace_id":"%032d","span_id":"%016d","parent_span_id":"","name":"op%d","kind":%q,"start":%q,"end":%q,"duration_ms":%d,"service.name":"shop-api","service.instance.id":"i1","attributes":{"http.route":"/cart"}}`,
			i+1, i+1, i, kind, t0.Format(time.RFC3339Nano), t0.Add(time.Second).Format(time.RFC3339Nano), 700+i)
		r, ok := record.NormalizeSpan([]byte(line))
		if !ok {
			t.Fatalf("bad span %s", line)
		}
		st.Add(r, time.Time{})
	}
	// A test process's slow span, for the -tests examples: app mode (and
	// so favorites.slow_cart) never sees it.
	tl := fmt.Sprintf(`{"trace_id":"%032d","span_id":"%016d","parent_span_id":"","name":"test-op","kind":"server","start":%q,"end":%q,"duration_ms":900,"service.name":"shop-api","service.instance.id":"i-test","attributes":{"http.route":"/cart","test.case.name":"TestCart","test.case.result.status":"pass"}}`,
		9, 9, at.Format(time.RFC3339Nano), at.Add(time.Second).Format(time.RFC3339Nano))
	tr, ok := record.NormalizeSpan([]byte(tl))
	if !ok {
		t.Fatalf("bad span %s", tl)
	}
	st.Add(tr, time.Time{})
	st.Flush()
	now := time.Now()
	h := web.New(web.Options{Store: st, ConfigBase: base, Now: func() time.Time { return now }, PID: 4001, Port: 5001, Started: now})
	path := sockPath(t)
	ln, err := sock.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })

	ex := helpExamples(t)
	if len(ex) < 8 {
		t.Fatalf("found only %d examples in the help", len(ex))
	}
	tests, views := 0, 0
	for _, q := range ex {
		if q.tests {
			tests++
		}
		r := runCLI(t, opts{sql: "@-", tests: q.tests, view: q.view}, strings.NewReader(q.sql), path)
		if r.code != 0 || (q.view != "" && r.stdout == "") {
			t.Errorf("exit %d for (tests %v, view %q)\n%s\nstdout %q\nstderr %q", r.code, q.tests, q.view, q.sql, r.stdout, r.stderr)
		}
		if q.view != "" {
			views++
		}
	}
	if views < 2 {
		t.Errorf("found %d -view -sql examples in the help, want at least 2", views)
	}
	if tests == 0 {
		t.Error("found no -tests -sql examples in the help")
	}
	for _, v := range []string{"loghorn.test_cases", "loghorn.flaky_tests", "loghorn.test_regressions"} {
		if !slices.ContainsFunc(ex, func(e helpExample) bool { return e.tests && strings.Contains(e.sql, v) }) {
			t.Errorf("no -tests -sql example over %s", v)
		}
	}
	if r := runCLI(t, opts{sql: `SELECT test, status FROM loghorn.test_cases`, tests: true}, nil, path); r.stdout != "test\tstatus\nTestCart\tpass\n" {
		t.Errorf("test_cases -tests: %q %q", r.stdout, r.stderr)
	}
	if r := runCLI(t, opts{sql: `SELECT count(*) AS n FROM favorites.slow_cart`}, nil, path); r.stdout != "n\n3\n" {
		t.Errorf("slow_cart view: %q %q", r.stdout, r.stderr)
	}
	// In test mode the view (the favorite is in both modes) reads the test
	// span only.
	if r := runCLI(t, opts{sql: `SELECT count(*) AS n FROM favorites.slow_cart`, tests: true}, nil, path); r.stdout != "n\n1\n" {
		t.Errorf("slow_cart view -tests: %q %q", r.stdout, r.stderr)
	}
}

func TestQuerySQLCaps(t *testing.T) {
	path := sqlSocket(t)
	long := `SELECT repeat('x', 1000) AS s`
	r := runCLI(t, opts{sql: long}, nil, path)
	if r.code != 0 || r.stdout != "s\n"+strings.Repeat("x", 500)+"…[+500 bytes]\n" || !strings.Contains(r.stderr, "1 values cut to 500 bytes") {
		t.Fatalf("default: exit %d; stdout %q; stderr %q", r.code, r.stdout, r.stderr)
	}
	r = runCLI(t, opts{sql: long, maxCell: 0, maxCellSet: true}, nil, path)
	if r.stdout != "s\n"+strings.Repeat("x", 1000)+"\n" || r.stderr != "" {
		t.Fatalf("-max-cell 0: %q %q", r.stdout, r.stderr)
	}
	r = runCLI(t, opts{sql: `SELECT seq FROM logs ORDER BY seq`, maxBytes: 1, maxBytesSet: true}, nil, path)
	if tsvRows(r.stdout) != 1 || !strings.Contains(r.stderr, "-max-bytes 0") {
		t.Fatalf("-max-bytes 1: %q %q", r.stdout, r.stderr)
	}
	// A file gets whole values unless a cap is given.
	out := filepath.Join(t.TempDir(), "q.tsv")
	r = runCLI(t, opts{sql: long, out: out}, nil, path)
	if b, _ := os.ReadFile(out); r.code != 0 || string(b) != "s\n"+strings.Repeat("x", 1000)+"\n" {
		t.Fatalf("-o: exit %d; file %q; stderr %q", r.code, b, r.stderr)
	}
	r = runCLI(t, opts{sql: long, out: out, maxCell: 10, maxCellSet: true}, nil, path)
	if b, _ := os.ReadFile(out); string(b) != "s\nxxxxxxxxxx…[+990 bytes]\n" {
		t.Fatalf("-o -max-cell 10: file %q; stderr %q", b, r.stderr)
	}
	for _, o := range []opts{
		{sql: long, maxCell: -1, maxCellSet: true},
		{sql: long, maxBytes: -1, maxBytesSet: true},
	} {
		if r := runCLI(t, o, nil, path); r.code != 2 {
			t.Errorf("%+v: exit %d; stderr %q", o, r.code, r.stderr)
		}
	}
}

func TestQuerySQLTimeout(t *testing.T) {
	path := sqlSocket(t)
	r := runCLI(t, opts{sql: `SELECT count(*) FROM range(10000000000) a`, timeout: 50 * time.Millisecond, timeoutSet: true}, nil, path)
	if r.code != 1 || !strings.Contains(r.stderr, "ran longer than 50ms") {
		t.Fatalf("exit %d; stderr %q", r.code, r.stderr)
	}
	for _, d := range []time.Duration{0, 61 * time.Second} {
		if r := runCLI(t, opts{sql: `SELECT 1`, timeout: d, timeoutSet: true}, nil, path); r.code != 2 || !strings.Contains(r.stderr, "-timeout must be") {
			t.Errorf("%v: exit %d; stderr %q", d, r.code, r.stderr)
		}
	}
}

// TestQuerySQLBaseBranch: query -tests -sql sends the checkout's default
// branch as base_branch (loghorn.test_regressions' base); app mode and a
// query with no checkout send none.
func TestQuerySQLBaseBranch(t *testing.T) {
	var got []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) })
	mux.HandleFunc("/api/sql", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			BaseBranch *string `json:"base_branch"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		if req.BaseBranch == nil {
			got = append(got, "<none>")
		} else {
			got = append(got, *req.BaseBranch)
		}
		w.Write([]byte("n\n1\n"))
	})
	path := sockPath(t)
	ln, err := sock.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })

	dir := namedRepo(t, "shop", "fix-bids")
	gitIn(t, dir, "update-ref", "refs/remotes/origin/trunk", "HEAD")
	gitIn(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	run := func(tests bool, cwd string) {
		t.Helper()
		var out, errb strings.Builder
		o := opts{sql: "SELECT 1 AS n", tests: tests}
		if code := runQuery(o, queryEnv{stdin: strings.NewReader(""), stdout: &out, stderr: &errb, socket: path, cwd: cwd}); code != 0 {
			t.Fatalf("exit %d: %s", code, errb.String())
		}
	}
	run(true, dir)
	run(false, dir)
	run(true, "")
	if want := []string{"trunk", "<none>", "<none>"}; !slices.Equal(got, want) {
		t.Errorf("base_branch sent %v, want %v", got, want)
	}
}
