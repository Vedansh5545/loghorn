package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/export"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
	"github.com/jimbeveridge/loghorn/internal/trace"
)

// viewTID is the trace ID of view fixture trace i: six distinct leading
// digits, then zeros.
func viewTID(i int) string { return fmt.Sprintf("%06x%026x", 0xc00000+i, 0) }

// viewSpans is n traces of a root span named name (trace i starts n-i
// seconds after 17:00, so start order is the reverse of ID order) with one
// child each.
func viewSpans(n int, name string, first int) []string {
	var lines []string
	base := time.Date(2026, 11, 17, 17, 0, 0, 0, time.UTC)
	for i := first; i < first+n; i++ {
		tid := viewTID(i)
		start := base.Add(time.Duration(first+n-i) * time.Second)
		at := func(ms int) string { return start.Add(time.Duration(ms) * time.Millisecond).Format(time.RFC3339Nano) }
		lines = append(lines,
			fmt.Sprintf(`{"trace_id":%q,"span_id":"%016x","name":%q,"kind":"server","start":%q,"end":%q,"duration_ms":100,"service.name":"shop-api"}`,
				tid, 2*i+1, name, at(0), at(100)),
			fmt.Sprintf(`{"trace_id":%q,"span_id":"%016x","parent_span_id":"%016x","name":"SELECT cart","kind":"client","start":%q,"end":%q,"duration_ms":%d,"service.name":"shop-api"}`,
				tid, 2*i+2, 2*i+1, at(10), at(30+i), 20+i))
	}
	return lines
}

// viewServer serves a store of the span lines over TCP (httptest) and on a
// unix socket, one handler for both.
func viewServer(t *testing.T, lines []string) (*httptest.Server, *http.Client) {
	t.Helper()
	testenv.SetHome(t, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	file := filepath.Join(t.TempDir(), "spans.jsonl")
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := store.New(store.ModeHistorical)
	if err := store.Preload(st, []string{file}, config.Input{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 17, 18, 0, 0, 0, time.UTC)
	h := New(Options{Store: st, ConfigBase: t.TempDir(), Now: func() time.Time { return now }})
	tcp := httptest.NewServer(h)
	t.Cleanup(tcp.Close)
	base := "/tmp" // macOS's t.TempDir() is too long for a socket's path
	if runtime.GOOS == "windows" {
		base = "" // it has no /tmp
	}
	dir, err := os.MkdirTemp(base, "lhv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return tcp, unixClient(path)
}

type viewAnswer struct {
	code        int
	body, note  string
	contentType string
}

// postView posts req (marshalled) to /api/view: over TCP when c is nil.
func postView(t *testing.T, tcp *httptest.Server, c *http.Client, req any) viewAnswer {
	t.Helper()
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	u := "http://loghorn/api/view"
	if c == nil {
		c, u = tcp.Client(), tcp.URL+"/api/view"
	}
	r, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	if c == tcp.Client() {
		r.Header.Set("Origin", tcp.URL)
	}
	resp, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return viewAnswer{resp.StatusCode, string(body), resp.Header.Get("X-Loghorn-Note"), resp.Header.Get("Content-Type")}
}

// postBody posts body to path over TCP, as the page does, and returns the
// 200 answer.
func postBody(t *testing.T, tcp *httptest.Server, path string, body []byte) []byte {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, tcp.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", tcp.URL)
	resp, err := tcp.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("POST %s = %d %s", path, resp.StatusCode, b)
	}
	return b
}

func getBody(t *testing.T, tcp *httptest.Server, path string) []byte {
	t.Helper()
	resp, err := tcp.Client().Get(tcp.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s = %d %s", path, resp.StatusCode, b)
	}
	return b
}

// tsvCell is the value of column col in data row row (0: the first after
// the header) of a TSV body.
func tsvCell(t *testing.T, body string, row int, col string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	head := strings.Split(lines[0], "\t")
	for i, h := range head {
		if h == col && row+1 < len(lines) {
			return strings.Split(lines[row+1], "\t")[i]
		}
	}
	t.Fatalf("no column %q row %d in %q", col, row, body)
	return ""
}

func TestViewTraceAPI(t *testing.T) {
	tcp, _ := viewServer(t, viewSpans(2, "GET /cart", 0))
	ids := []string{viewTID(0)[:6], viewTID(1)[:6]}
	got := postView(t, tcp, nil, map[string]any{"view": "trace", "ids": ids})
	if got.code != 200 || !strings.HasPrefix(got.contentType, "text/tab-separated-values") {
		t.Fatalf("%d %s %q", got.code, got.contentType, got.body)
	}
	if got.note != "2 prefixes → 2 traces" {
		t.Errorf("note %q", got.note)
	}
	// Trace 1 starts first; each has a root and a child.
	lines := strings.Split(strings.TrimSuffix(got.body, "\n"), "\n")
	if len(lines) != 5 || tsvCell(t, got.body, 0, "trace_id") != viewTID(1) || tsvCell(t, got.body, 2, "trace_id") != viewTID(0) {
		t.Fatalf("body %q", got.body)
	}

	var ts []trace.Trace
	for _, id := range []string{viewTID(0), viewTID(1)} {
		var tr trace.Trace
		if err := json.Unmarshal(getBody(t, tcp, "/api/trace?trace="+id), &tr); err != nil {
			t.Fatal(err)
		}
		ts = append(ts, tr)
	}
	var want bytes.Buffer
	if err := export.WriteTraces(&want, export.JSON, ts); err != nil {
		t.Fatal(err)
	}
	got = postView(t, tcp, nil, map[string]any{"view": "trace", "format": "json", "ids": []string{viewTID(0), viewTID(1)}})
	if got.code != 200 || got.body != want.String() {
		t.Fatalf("json %d:\n%s\nwant\n%s", got.code, got.body, want.String())
	}
	if got.note != "" {
		t.Errorf("full IDs: note %q", got.note)
	}
}

func TestViewAggregateAPI(t *testing.T) {
	tcp, _ := viewServer(t, viewSpans(25, "GET /cart", 0))
	var ids []string
	for i := range 25 {
		ids = append(ids, viewTID(i))
	}
	got := postView(t, tcp, nil, map[string]any{"view": "aggregate", "ids": ids})
	if got.code != 200 || tsvCell(t, got.body, 0, "traces") != "25" || tsvCell(t, got.body, 0, "name") != "GET /cart" {
		t.Fatalf("by ids: %d %q note %q", got.code, got.body, got.note)
	}

	// An Aggregate URL's query merges what /api/aggregate merges for it.
	q := json.RawMessage(`{"source":"otel","app":"*","range":{"from":"all","to":"now"},"filters":[{"field":"name","op":"=","values":["GET /cart"]}],"view":"aggregate"}`)
	var op trace.Operation
	if err := json.Unmarshal(postBody(t, tcp, "/api/aggregate", q), &op); err != nil {
		t.Fatal(err)
	}
	byQuery := postView(t, tcp, nil, map[string]any{"view": "aggregate", "format": "json", "query": q})
	ids25 := exportedIDs(t, byQuery)
	if op.Traces != 25 || !slices.Equal(ids25, slices.Sorted(slices.Values(op.TraceIDs))) {
		t.Errorf("by query: %s\npage: %+v", byQuery.body, op)
	}
	// It lists the traces in ID order, as an export by ID does.
	byIDs := postView(t, tcp, nil, map[string]any{"view": "aggregate", "format": "json", "ids": ids})
	if !slices.Equal(ids25, ids) || byQuery.body != byIDs.body {
		t.Errorf("by query:\n%s\nby ids:\n%s", byQuery.body, byIDs.body)
	}
}

// exportedIDs is the trace_ids of a JSON aggregate export.
func exportedIDs(t *testing.T, got viewAnswer) []string {
	t.Helper()
	var op struct {
		TraceIDs []string `json:"trace_ids"`
	}
	if got.code != 200 || json.Unmarshal([]byte(got.body), &op) != nil {
		t.Fatalf("%d: %s", got.code, got.body)
	}
	return op.TraceIDs
}

// TestViewQueryMatchesIDs: a page-shaped Aggregate query whose filter is
// trace_id in <the IDs> exports exactly what the IDs do, in every format.
func TestViewQueryMatchesIDs(t *testing.T) {
	tcp, _ := viewServer(t, append(viewSpans(4, "GET /cart", 0), viewSpans(2, "GET /other", 4)...))
	ids := []string{viewTID(3), viewTID(0), viewTID(4)}
	q := `{"source":"otel","app":"*","range":{"from":"all","to":"now"},"filters":[{"field":"trace_id","op":"in","values":["` + strings.Join(ids, `","`) + `"]}],"view":"aggregate"}`
	for _, f := range viewFormats {
		byQuery := postView(t, tcp, nil, map[string]any{"view": "aggregate", "format": f, "query": json.RawMessage(q)})
		byIDs := postView(t, tcp, nil, map[string]any{"view": "aggregate", "format": f, "ids": ids})
		if byQuery.code != 200 || byIDs.code != 200 || byQuery.body != byIDs.body || byQuery.note != byIDs.note {
			t.Errorf("%s: %d %d\n%s\nnote %q\n---\n%s\nnote %q", f, byQuery.code, byIDs.code, byQuery.body, byQuery.note, byIDs.body, byIDs.note)
		}
	}
}

// TestViewIDsReadBothModes: an aggregate by ID merges an app-mode and a
// test-mode trace; an Aggregate URL's query stays in its focus's mode.
func TestViewIDsReadBothModes(t *testing.T) {
	lines := viewSpans(2, "GET /cart", 0)
	lines[2] = strings.Replace(lines[2], `"service.name"`, `"test.case.name":"case","service.name"`, 1)
	lines[3] = strings.Replace(lines[3], `"service.name"`, `"test.case.name":"case","service.name"`, 1)
	tcp, _ := viewServer(t, lines)
	got := postView(t, tcp, nil, map[string]any{"view": "aggregate", "ids": []string{viewTID(0), viewTID(1)}})
	if got.code != 200 || tsvCell(t, got.body, 0, "traces") != "2" {
		t.Fatalf("by ids: %d %q note %q", got.code, got.body, got.note)
	}
	for _, c := range []struct{ focus, want string }{{"", viewTID(0)}, {`,"focus":{"tests":true}`, viewTID(1)}} {
		q := `{"source":"otel","app":"*","range":{"from":"all"},"filters":[{"field":"name","op":"=","values":["GET /cart"]}]` + c.focus + `}`
		got := postView(t, tcp, nil, map[string]any{"view": "aggregate", "format": "json", "query": json.RawMessage(q)})
		if ids := exportedIDs(t, got); !slices.Equal(ids, []string{c.want}) {
			t.Errorf("focus %q: %s", c.focus, got.body)
		}
	}
}

// TestViewAggregateByIDWithoutSpans: a resolved trace that has logs but no
// span is named as missing; the others merge.
func TestViewAggregateByIDWithoutSpans(t *testing.T) {
	logOnly := viewTID(9)
	lines := append(viewSpans(2, "GET /cart", 0),
		fmt.Sprintf(`{"timestamp":"2026-11-17T17:00:00Z","severity":"INFO","message":"no span","trace_id":%q}`, logOnly))
	tcp, _ := viewServer(t, lines)
	got := postView(t, tcp, nil, map[string]any{"view": "aggregate", "format": "json", "ids": []string{viewTID(0), logOnly, viewTID(1)}})
	var op struct {
		TraceIDs []string `json:"trace_ids"`
		Missing  []string `json:"missing"`
	}
	if got.code != 200 || json.Unmarshal([]byte(got.body), &op) != nil {
		t.Fatalf("%d: %s", got.code, got.body)
	}
	if !slices.Equal(op.TraceIDs, []string{viewTID(0), viewTID(1)}) || !slices.Equal(op.Missing, []string{logOnly}) {
		t.Errorf("merged %v missing %v", op.TraceIDs, op.Missing)
	}
	if want := "no root found in " + logOnly; !strings.Contains(got.note, want) {
		t.Errorf("note %q, want %q", got.note, want)
	}
}

// TestViewOriginGuard: off the socket an export by ID needs no Origin (the
// CLI sends none), but a foreign one is refused.
func TestViewOriginGuard(t *testing.T) {
	tcp, _ := viewServer(t, viewSpans(1, "GET /cart", 0))
	body := `{"view":"trace","ids":["` + viewTID(0) + `"]}`
	for _, c := range []struct {
		origin string
		code   int
	}{{"", 200}, {"http://evil.example", 403}, {tcp.URL, 200}} {
		r, err := http.NewRequest(http.MethodPost, tcp.URL+"/api/view", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		resp, err := tcp.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.code {
			t.Errorf("origin %q: %d %s", c.origin, resp.StatusCode, b)
		}
	}
}

func TestViewSQLPicks(t *testing.T) {
	tcp, sock := viewServer(t, append(viewSpans(3, "GET /cart", 0), viewSpans(2, "GET /other", 3)...))
	sql := "SELECT trace_id FROM spans WHERE name = 'GET /cart'"
	got := postView(t, tcp, sock, map[string]any{"view": "aggregate", "sql": sql})
	byIDs := postView(t, tcp, sock, map[string]any{"view": "aggregate", "ids": []string{viewTID(0), viewTID(1), viewTID(2)}})
	if got.code != 200 || got.body != byIDs.body || tsvCell(t, got.body, 0, "traces") != "3" {
		t.Fatalf("sql %d %q; ids %q", got.code, got.body, byIDs.body)
	}
	if got.note != "-sql picked 3 traces" {
		t.Errorf("note %q", got.note)
	}
	// An upper-case alias, NULLs and repeated rows.
	got = postView(t, tcp, sock, map[string]any{"view": "trace", "sql": "SELECT CASE WHEN name = 'GET /cart' THEN upper(trace_id) END AS TRACE_ID FROM spans"})
	if got.code != 200 || got.note != "-sql picked 3 traces" || strings.Count(got.body, "\n") != 7 {
		t.Fatalf("awkward rows %d %q note %q", got.code, got.body, got.note)
	}
	// A picked ID with no records is named in a note.
	got = postView(t, tcp, sock, map[string]any{"view": "trace", "sql": fmt.Sprintf("SELECT '%s' AS trace_id UNION ALL SELECT '%s'", viewTID(0), viewTID(99))})
	if got.code != 200 || got.note != "-sql picked 2 traces; no records for "+viewTID(99) {
		t.Fatalf("missing %d note %q", got.code, got.note)
	}

	off := postView(t, tcp, nil, map[string]any{"view": "aggregate", "sql": sql})
	if off.code != http.StatusForbidden {
		t.Errorf("off the socket: %d %s", off.code, off.body)
	}
	for _, tc := range []struct {
		sql   string
		code  int
		usage bool
		msg   string
	}{
		{"SELECT name FROM spans", 400, true, store.ErrNoTraceID.Error()},
		{"SELECT trace_id FROM spans WHERE name = 'none'", 404, false, "the query picked no traces"},
	} {
		got := postView(t, tcp, sock, map[string]any{"view": "aggregate", "sql": tc.sql})
		wantViewError(t, got, tc.code, tc.usage, tc.msg)
	}
}

func wantViewError(t *testing.T, got viewAnswer, code int, usage bool, msg string) {
	t.Helper()
	var e struct {
		Error string
		Usage bool
	}
	_ = json.Unmarshal([]byte(got.body), &e)
	if got.code != code || e.Usage != usage || e.Error != msg {
		t.Errorf("= %d %s; want %d usage %v %q", got.code, got.body, code, usage, msg)
	}
}

func TestViewErrors(t *testing.T) {
	lines := viewSpans(2, "GET /cart", 0)
	for _, tid := range []string{"4bf9a1c2", "4bf9a1d0"} {
		full := tid + strings.Repeat("0", 32-len(tid))
		lines = append(lines, fmt.Sprintf(`{"trace_id":%q,"span_id":"00000000000000aa","name":"GET /cart","start":"2026-11-17T17:00:00Z","end":"2026-11-17T17:00:01Z","duration_ms":1000,"kind":"server","service.name":"shop-api"}`, full))
	}
	tcp, sock := viewServer(t, lines)
	var many []string
	for i := range 1001 {
		many = append(many, fmt.Sprintf("%06x", 0x100000+i))
	}
	for _, tc := range []struct {
		req   map[string]any
		code  int
		usage bool
		msg   string
	}{
		{map[string]any{"view": "graph", "ids": []string{viewTID(0)}}, 400, true, `-view is trace or aggregate, not "graph"`},
		{map[string]any{"view": "trace", "format": "yaml", "ids": []string{viewTID(0)}}, 400, true, "-view prints tsv, csv, md, json or jsonl, not yaml"},
		{map[string]any{"view": "trace", "ids": []string{viewTID(0)}, "sql": "SELECT 1"}, 400, true, "give the traces one way: trace IDs, a -sql query or an Aggregate URL's query, not more than one"},
		{map[string]any{"view": "aggregate", "ids": []string{viewTID(0)}, "query": map[string]any{"source": "otel"}}, 400, true, "give the traces one way: trace IDs, a -sql query or an Aggregate URL's query, not more than one"},
		{map[string]any{"view": "trace", "query": map[string]any{"source": "otel"}}, 400, true, "a query picks the traces of the aggregate view only; the trace view takes trace IDs"},
		{map[string]any{"view": "aggregate", "query": map[string]any{"source": "log"}}, 400, false, "aggregate needs spans"},
		{map[string]any{"view": "aggregate", "query": map[string]any{"source": "otel", "app": "*", "range": map[string]string{"from": "all"}, "filters": []map[string]any{{"field": "name", "op": "=", "values": []string{"nope"}}}}}, 404, false, "no traces match"},
		{map[string]any{"view": "trace"}, 400, true, "give the traces: trace IDs or a -sql query"},
		{map[string]any{"view": "trace", "ids": []string{" ", ","}}, 400, true, "give the traces: trace IDs or a -sql query"},
		{map[string]any{"view": "aggregate"}, 400, true, "give the traces: trace IDs or a -sql query"},
		{map[string]any{"view": "trace", "ids": []string{"4bf9"}}, 400, true, `trace ID prefix "4bf9": give at least 6 hex digits`},
		{map[string]any{"view": "trace", "ids": []string{"4bf9a1"}}, 400, true, `trace ID prefix "4bf9a1" matches several traces (4bf9a1c2000000000000000000000000, 4bf9a1d0000000000000000000000000); give more digits`},
		{map[string]any{"view": "aggregate", "ids": []string{"abcdef"}}, 404, false, `no trace ID starts with "abcdef"`},
		{map[string]any{"view": "trace", "ids": many}, 400, true, "1001 traces; at most 1000 can be exported at once: narrow the set"},
	} {
		wantViewError(t, postView(t, tcp, sock, tc.req), tc.code, tc.usage, tc.msg)
	}
}

func TestViewOrderIndependent(t *testing.T) {
	tcp, _ := viewServer(t, viewSpans(6, "GET /cart", 0))
	var ids []string
	for i := range 6 {
		ids = append(ids, viewTID(i))
	}
	shuffled := append([]string(nil), ids...)
	rand.New(rand.NewSource(1)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	shuffled = append(shuffled, strings.ToUpper(ids[2]), ids[4][:8])
	for _, view := range []string{"trace", "aggregate"} {
		for _, f := range viewFormats {
			a := postView(t, tcp, nil, map[string]any{"view": view, "format": f, "ids": ids})
			b := postView(t, tcp, nil, map[string]any{"view": view, "format": f, "ids": shuffled})
			if a.code != 200 || b.code != 200 || a.body != b.body {
				t.Errorf("%s %s: %d %d\n%s\n---\n%s", view, f, a.code, b.code, a.body, b.body)
			}
		}
	}
}

func TestViewTimeout(t *testing.T) {
	tcp, _ := viewServer(t, viewSpans(25, "GET /cart", 0))
	var ids []string
	for i := range 25 {
		ids = append(ids, viewTID(i)[:6])
	}
	for _, view := range []string{"trace", "aggregate"} {
		got := postView(t, tcp, nil, map[string]any{"view": view, "ids": ids, "timeout_ms": 1})
		wantViewError(t, got, 400, false, "the export ran longer than 1ms and was stopped; pass -timeout (at most 1m0s)")
	}
	got := postView(t, tcp, nil, map[string]any{"view": "trace", "ids": ids, "timeout_ms": 61000})
	if got.code != 400 || !strings.Contains(got.body, `"usage":true`) {
		t.Errorf("over the maximum: %d %s", got.code, got.body)
	}
}
