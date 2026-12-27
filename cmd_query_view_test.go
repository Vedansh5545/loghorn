package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
	"github.com/jimbeveridge/loghorn/internal/web"
)

// vTID is the fixture's trace i: 6 distinct leading hex digits, then zeros.
func vTID(i int) string { return fmt.Sprintf("%06x%026x", 0xc00000+i, 0) }

// ambA and ambB share the prefix "dddddd".
const (
	ambA = "dddddd1" + "0000000000000000000000000"
	ambB = "dddddd2" + "0000000000000000000000000"
)

// vSpans is n traces of a "GET /cart" root with one "SELECT cart" child each
// (trace i starts n-i seconds after 17:00, so start order is the reverse of
// ID order), plus the two traces of a "GET /shared" root that share a prefix.
func vSpans(n int) []string {
	var lines []string
	base := time.Date(2026, 11, 17, 17, 0, 0, 0, time.UTC)
	add := func(tid, name string, i int, start time.Time) {
		at := func(ms int) string { return start.Add(time.Duration(ms) * time.Millisecond).Format(time.RFC3339Nano) }
		lines = append(lines,
			fmt.Sprintf(`{"trace_id":%q,"span_id":"%016x","name":%q,"kind":"server","start":%q,"end":%q,"duration_ms":100,"service.name":"shop-api"}`,
				tid, 2*i+1, name, at(0), at(100)),
			fmt.Sprintf(`{"trace_id":%q,"span_id":"%016x","parent_span_id":"%016x","name":"SELECT cart","kind":"client","start":%q,"end":%q,"duration_ms":%d,"service.name":"shop-api"}`,
				tid, 2*i+2, 2*i+1, at(10), at(30+i), 20+i))
	}
	for i := range n {
		add(vTID(i), "GET /cart", i, base.Add(time.Duration(n-i)*time.Second))
	}
	add(ambA, "GET /shared", n, base)
	add(ambB, "GET /shared", n+1, base)
	return lines
}

// viewSocket serves a store of vSpans(n) on a fresh socket and returns its
// path.
func viewSocket(t *testing.T, n int) string {
	t.Helper()
	return viewSocketOf(t, vSpans(n))
}

// viewSocketOf serves a store of the span lines on a fresh socket and
// returns its path.
func viewSocketOf(t *testing.T, lines []string) string {
	t.Helper()
	testenv.SetHome(t, t.TempDir())
	file := filepath.Join(t.TempDir(), "spans.jsonl")
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := store.New(store.ModeHistorical)
	if err := store.Preload(st, []string{file}, config.Input{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Date(2026, 11, 17, 18, 0, 0, 0, time.UTC)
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

// viewURL is a host-less page URL whose q is the JSON text.
func viewURL(q string) string { return pageQ(q) }

// prefixes is the first 6 digits of traces 0..n-1.
func prefixes(n int) []string {
	var out []string
	for i := range n {
		out = append(out, vTID(i)[:6])
	}
	return out
}

func TestQueryViewTraceFlag(t *testing.T) {
	path := viewSocket(t, 3)
	r := runCLI(t, opts{trace: vTID(1)[:6]}, nil, path)
	if r.code != 0 || !strings.Contains(r.stdout, "GET /cart") || !strings.Contains(r.stdout, "SELECT cart") {
		t.Fatalf("exit %d; stdout %q; stderr %q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, "loghorn: 1 prefix → 1 trace") {
		t.Errorf("stderr %q", r.stderr)
	}
	if strings.Contains(r.stdout, "loghorn:") {
		t.Errorf("a note on stdout: %q", r.stdout)
	}
	full := runCLI(t, opts{view: "trace", trace: vTID(1)}, nil, path)
	if full.code != 0 || full.stdout != r.stdout || strings.Contains(full.stderr, "prefix") {
		t.Errorf("full ID: exit %d; stdout %q; stderr %q", full.code, full.stdout, full.stderr)
	}
}

func TestQueryViewAggregateFlag(t *testing.T) {
	path := viewSocket(t, 3)
	ids := prefixes(3)
	a := runCLI(t, opts{view: "aggregate", trace: strings.Join(ids, ",")}, nil, path)
	if a.code != 0 || !strings.Contains(a.stdout, "GET /cart") {
		t.Fatalf("list: exit %d; stdout %q; stderr %q", a.code, a.stdout, a.stderr)
	}
	file := filepath.Join(t.TempDir(), "ids.txt")
	if err := os.WriteFile(file, []byte(strings.Join(ids, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := runCLI(t, opts{view: "aggregate", trace: "@" + file}, nil, path)
	c := runCLI(t, opts{view: "aggregate", trace: "@-"}, strings.NewReader(strings.Join(ids, "\n")+"\n"), path)
	for name, r := range map[string]cliResult{"@file": b, "@-": c} {
		if r.code != 0 || r.stdout != a.stdout {
			t.Errorf("%s: exit %d; stdout %q, want %q; stderr %q", name, r.code, r.stdout, a.stdout, r.stderr)
		}
	}
}

func TestQueryViewShuffledSet(t *testing.T) {
	path := viewSocket(t, 4)
	ids := prefixes(4)
	in := strings.Join(ids, ",")
	messy := " " + strings.ToUpper(ids[2]) + ", " + vTID(0) + "\n" + ids[3] + " " + ids[1] + "," + ids[2] + ",\n" + ids[0] + ","
	for _, view := range []string{"trace", "aggregate"} {
		a := runCLI(t, opts{view: view, trace: in}, nil, path)
		b := runCLI(t, opts{view: view, trace: messy}, nil, path)
		if a.code != 0 || b.code != 0 || a.stdout != b.stdout {
			t.Errorf("%s: exit %d/%d; stdout %q vs %q; stderr %q", view, a.code, b.code, a.stdout, b.stdout, b.stderr)
		}
		if !strings.Contains(b.stderr, "5 prefixes → 4 traces") {
			t.Errorf("%s: stderr %q", view, b.stderr)
		}
	}
}

// aggQ is a page-shaped Aggregate URL's q over every app and all time, with
// the filters (JSON) and any more top-level keys.
func aggQ(filters, more string) string {
	return `{"view":"aggregate","app":"*","range":{"from":"all"},"filters":` + filters + more + `}`
}

func TestQueryViewURLMatchesFlags(t *testing.T) {
	path := viewSocket(t, 3)
	ids := prefixes(3)
	idsJSON := `["` + strings.Join(ids, `","`) + `"]`
	full := `["` + vTID(2) + `","` + vTID(0) + `","` + vTID(1) + `"]`
	traceURL := viewURL(`{"view":"trace","trace":{"ids":` + idsJSON + `,"op":"in"}}`)
	// The page's Aggregate view of the same traces: a trace_id in filter.
	aggURL := viewURL(aggQ(`[{"field":"trace_id","op":"in","values":`+full+`}]`, ""))
	for _, f := range []string{"tsv", "csv", "md", "json", "jsonl"} {
		for _, c := range []struct{ view, url string }{{"trace", traceURL}, {"aggregate", aggURL}} {
			byFlag := runCLI(t, opts{view: c.view, trace: strings.Join(ids, ","), format: f}, nil, path)
			byURL := runCLI(t, opts{url: c.url, format: f}, nil, path)
			if byFlag.code != 0 || byURL.code != 0 || byFlag.stdout != byURL.stdout || byURL.stdout == "" {
				t.Errorf("%s %s: exit %d/%d; flag %q; url %q; stderr %q", c.view, f, byFlag.code, byURL.code, byFlag.stdout, byURL.stdout, byURL.stderr)
			}
		}
	}
	// A test-mode Trace URL needs no -tests, and reads the traces whole in
	// both modes, so it prints what the app-mode one does.
	testTrace := viewURL(`{"view":"trace","focus":{"tests":true},"trace":{"ids":` + idsJSON + `,"op":"in"}}`)
	if !strings.Contains(testTrace, "/tests") {
		t.Fatalf("not a test-mode URL: %s", testTrace)
	}
	appRun, testRun := runCLI(t, opts{url: traceURL}, nil, path), runCLI(t, opts{url: testTrace}, nil, path)
	if testRun.code != 0 || testRun.stdout == "" || testRun.stdout != appRun.stdout {
		t.Errorf("test-mode Trace URL: exit %d; stdout %q, want %q; stderr %q", testRun.code, testRun.stdout, appRun.stdout, testRun.stderr)
	}
	byName := runCLI(t, opts{url: viewURL(aggQ(`[{"field":"name","op":"=","values":["GET /cart"]}]`, ""))}, nil, path)
	if byName.code != 0 || !strings.Contains(byName.stdout, "GET /cart") || !strings.Contains(byName.stdout, "SELECT cart") || strings.Contains(byName.stdout, "GET /shared") {
		t.Errorf("by name: exit %d; stdout %q; stderr %q", byName.code, byName.stdout, byName.stderr)
	}
	// -focus narrows an Aggregate URL of one app (All apps has no focus), as
	// it does the other views: no environment matches, nothing to merge.
	app := runCLI(t, opts{sql: `SELECT DISTINCT app_key FROM spans`}, nil, path)
	appKey := strings.TrimSpace(strings.TrimPrefix(app.stdout, "app_key\n"))
	if app.code != 0 || appKey == "" || strings.Contains(appKey, "\n") {
		t.Fatalf("app: exit %d; stdout %q; stderr %q", app.code, app.stdout, app.stderr)
	}
	byApp := viewURL(`{"view":"aggregate","app":"` + appKey + `","range":{"from":"all"},"filters":[{"field":"name","op":"=","values":["GET /cart"]}]}`)
	if r := runCLI(t, opts{url: byApp}, nil, path); r.code != 0 || !strings.Contains(r.stdout, "SELECT cart") {
		t.Errorf("by name in %s: exit %d; stdout %q; stderr %q", appKey, r.code, r.stdout, r.stderr)
	}
	r := runCLI(t, opts{url: byApp, focus: "env=nowhere/none"}, nil, path)
	if r.code != 1 || strings.Contains(r.stdout, "SELECT cart") || !strings.Contains(r.stderr, "no traces match") {
		t.Errorf("by name with -focus: exit %d; stdout %q; stderr %q", r.code, r.stdout, r.stderr)
	}
	// An Aggregate URL keeps its mode: a test-mode link reads only
	// test data (none here), with or without -tests.
	testURL := viewURL(aggQ(`[{"field":"name","op":"=","values":["GET /cart"]}]`, `,"focus":{"tests":true}`))
	if r := runCLI(t, opts{url: testURL}, nil, path); r.code != 1 || !strings.Contains(r.stderr, "no traces match") {
		t.Errorf("test-mode URL: exit %d; stderr %q", r.code, r.stderr)
	}
	if r := runCLI(t, opts{url: testURL, tests: true}, nil, path); r.code != 1 || !strings.Contains(r.stderr, "no traces match") {
		t.Errorf("test-mode URL with -tests: exit %d; stdout %q; stderr %q", r.code, r.stdout, r.stderr)
	}
}

// TestQueryViewAggregateBothModes: -view aggregate -trace merges an
// app-mode and a test-mode trace, without -tests.
func TestQueryViewAggregateBothModes(t *testing.T) {
	lines := vSpans(2)
	for i := 2; i < 4; i++ { // trace 1's two spans
		lines[i] = strings.Replace(lines[i], `"service.name"`, `"test.case.name":"case","service.name"`, 1)
	}
	path := viewSocketOf(t, lines)
	r := runCLI(t, opts{view: "aggregate", trace: vTID(0) + "," + vTID(1), format: "json"}, nil, path)
	if r.code != 0 || !strings.Contains(r.stdout, `"traces": 2,`) || !strings.Contains(r.stdout, vTID(0)) || !strings.Contains(r.stdout, vTID(1)) {
		t.Errorf("exit %d; stdout %q; stderr %q", r.code, r.stdout, r.stderr)
	}
}

func TestQueryViewSQL(t *testing.T) {
	path := viewSocket(t, 3)
	want := runCLI(t, opts{view: "aggregate", trace: strings.Join(prefixes(3), ",")}, nil, path)
	r := runCLI(t, opts{view: "aggregate", sql: `SELECT trace_id FROM spans WHERE name = 'GET /cart'`}, nil, path)
	if r.code != 0 || r.stdout != want.stdout {
		t.Errorf("aggregate: exit %d; stdout %q, want %q; stderr %q", r.code, r.stdout, want.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, "-sql picked 3 traces") {
		t.Errorf("stderr %q", r.stderr)
	}
	r = runCLI(t, opts{view: "trace", sql: `SELECT 1 AS x`}, nil, path)
	if r.code != 2 || r.stdout != "" || !strings.Contains(r.stderr, "trace_id") {
		t.Errorf("no trace_id: exit %d; stdout %q; stderr %q", r.code, r.stdout, r.stderr)
	}
}

func TestQueryViewUsage(t *testing.T) {
	path := viewSocket(t, 2)
	ok := vTID(0)[:6]
	var many []string
	for i := range 1001 {
		many = append(many, fmt.Sprintf("%032x", 0xa0000000+i))
	}
	traceURL := viewURL(`{"view":"trace","trace":{"ids":["` + ok + `"],"op":"in"}}`)
	for _, c := range []struct {
		name string
		o    opts
		want string
	}{
		{"aggregate alone", opts{view: "aggregate"}, "-view aggregate needs -trace or -sql; run 'loghorn help query views'"},
		{"bad view", opts{view: "table", trace: ok}, `-view is trace or aggregate, not "table"`},
		{"trace and sql", opts{trace: ok, sql: "SELECT 1"}, "-trace or -sql, not both"},
		{"trace with URL", opts{trace: ok, url: traceURL}, "drop -view and -trace"},
		{"yaml", opts{view: "trace", trace: ok, format: "yaml"}, "-view prints tsv, csv, md, json or jsonl, not yaml"},
		{"short", opts{trace: "4bf9"}, `trace ID prefix "4bf9": give at least 6 hex digits`},
		{"ambiguous", opts{trace: "dddddd"}, `trace ID prefix "dddddd" matches several traces (` + ambA + ", " + ambB + "); give more digits"},
		{"tests", opts{trace: ok, tests: true}, "drop -tests"},
		{"limit", opts{view: "trace", trace: ok, limit: 3, limitSet: true}, "-limit doesn't apply"},
		{"to-sql", opts{view: "trace", trace: ok, toSQL: true}, "-to-sql doesn't apply"},
		{"focus", opts{view: "aggregate", trace: ok, focus: "env=local/dev"}, "drop -focus"},
		{"max-cell", opts{view: "trace", trace: ok, maxCell: 3, maxCellSet: true}, "-max-cell doesn't apply"},
		{"max-bytes", opts{view: "trace", trace: ok, maxBytes: 3, maxBytesSet: true}, "-max-bytes doesn't apply"},
		{"URL limit", opts{url: traceURL, limit: 3, limitSet: true}, "-limit doesn't apply"},
		{"URL to-sql", opts{url: traceURL, toSQL: true}, "-to-sql doesn't apply"},
		{"URL focus with IDs", opts{url: traceURL, focus: "env=local/dev"}, "drop -focus"},
		{"aggregate URL limit", opts{url: viewURL(aggQ(`[]`, "")), limit: 3, limitSet: true}, "-limit doesn't apply"},
		{"aggregate URL max-bytes", opts{url: viewURL(aggQ(`[]`, "")), maxBytes: 3, maxBytesSet: true}, "-max-bytes doesn't apply"},
		{"aggregate URL yaml", opts{url: viewURL(aggQ(`[]`, "")), format: "yaml"}, "-view prints tsv, csv, md, json or jsonl, not yaml"},
		{"URL no IDs", opts{url: viewURL(`{"view":"trace","trace":{"ids":[],"op":"in"}}`)}, "the URL's Trace view names no trace"},
		{"over the bound", opts{view: "trace", trace: strings.Join(many, ",")}, "1001 traces; at most 1000 can be exported at once: narrow the set"},
	} {
		r := runCLI(t, c.o, nil, path)
		if r.code != 2 || r.stdout != "" || !strings.Contains(r.stderr, "loghorn: ") || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%s: exit %d; stdout %q; stderr %q, want %q", c.name, r.code, r.stdout, r.stderr, c.want)
		}
	}
}

func TestQueryViewNoMatch(t *testing.T) {
	path := viewSocket(t, 2)
	r := runCLI(t, opts{trace: "abcdef"}, nil, path)
	if r.code != 1 || r.stdout != "" || !strings.Contains(r.stderr, `loghorn: no trace ID starts with "abcdef"`) {
		t.Errorf("exit %d; stdout %q; stderr %q", r.code, r.stdout, r.stderr)
	}
}

func TestQueryViewTimeoutLeavesFile(t *testing.T) {
	path := viewSocket(t, 25)
	ids := strings.Join(prefixes(25), ",")
	out := filepath.Join(t.TempDir(), "out.tsv")
	r := runCLI(t, opts{view: "trace", trace: ids, timeout: time.Minute, timeoutSet: true, out: out}, nil, path)
	if r.code != 0 {
		t.Fatalf("-timeout 1m: exit %d; stderr %q", r.code, r.stderr)
	}
	os.Remove(out)
	urlIDs := `["` + strings.Join(prefixes(25), `","`) + `"]`
	for name, o := range map[string]opts{
		"flags":         {view: "aggregate", trace: ids},
		"URL":           {url: viewURL(`{"view":"trace","trace":{"ids":` + urlIDs + `}}`)},
		"aggregate URL": {url: viewURL(aggQ(`[{"field":"name","op":"=","values":["GET /cart"]}]`, ""))},
	} {
		o.timeout, o.timeoutSet, o.out = time.Millisecond, true, out
		r := runCLI(t, o, nil, path)
		if r.code != 1 || r.stdout != "" || !strings.Contains(r.stderr, "pass -timeout") {
			t.Errorf("%s: exit %d; stdout %q; stderr %q", name, r.code, r.stdout, r.stderr)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("%s: -o file left: %v", name, err)
		}
	}
	r = runCLI(t, opts{url: viewURL(`{"source":"otel","range":{"from":"all"}}`), timeout: time.Second, timeoutSet: true}, nil, path)
	if r.code != 2 || !strings.Contains(r.stderr, "apply to -sql only") {
		t.Errorf("Samples URL: exit %d; stderr %q", r.code, r.stderr)
	}
}
