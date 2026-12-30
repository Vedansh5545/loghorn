package web

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

// sqlServer serves a store of n app records on a unix socket.
func sqlServer(t *testing.T, n int) (*http.Client, *store.Store) {
	t.Helper()
	return sqlServerBase(t, n, t.TempDir())
}

// sqlServerBase is sqlServer with the favorites under base.
func sqlServerBase(t *testing.T, n int, base string) (*http.Client, *store.Store) {
	t.Helper()
	testenv.SetHome(t, t.TempDir())
	st := store.New(store.ModeLive)
	for i := 0; i < n; i++ {
		line := `{"time":"2026-11-17T17:00:0` + string(rune('0'+i%10)) + `Z","severity":"ERROR","message":"boom","labels":{"schema":"app"}}`
		r, ok := record.Normalize(adapter.New(config.Input{}).ParseLine([]byte(line)), config.Input{})
		if !ok {
			t.Fatal(line)
		}
		st.Add(r, time.Time{})
	}
	st.Flush() // a query waits only briefly for them
	path := filepath.Join(shortTemp(t), "s.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: New(Options{Store: st, ConfigBase: base})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return unixClient(path), st
}

func postSQL(t *testing.T, c *http.Client, url, body string) (*http.Response, string) {
	t.Helper()
	resp, err := c.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func TestSQLOverSocket(t *testing.T) {
	c, _ := sqlServer(t, 3)
	resp, body := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT severity_text, count(*) AS n FROM logs GROUP BY ALL"}`)
	if resp.StatusCode != 200 || body != "severity_text\tn\nERROR\t3\n" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/tab-separated-values") {
		t.Fatalf("Content-Type %q", ct)
	}
	resp, body = postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT count(*) AS n FROM logs","format":"jsonl"}`)
	if resp.StatusCode != 200 || body != "{\"n\":3}\n" {
		t.Fatalf("jsonl: %d %q", resp.StatusCode, body)
	}
}

func TestSQLNoteWhenCut(t *testing.T) {
	c, _ := sqlServer(t, 5)
	resp, body := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT seq FROM logs ORDER BY seq","limit":2}`)
	if resp.StatusCode != 200 || strings.Count(body, "\n") != 3 {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	if note := resp.Header.Get("X-Loghorn-Note"); note != "showing the first 2 rows; add a LIMIT or pass -limit for more" {
		t.Fatalf("note %q", note)
	}
	resp, _ = postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT seq FROM logs"}`)
	if note := resp.Header.Get("X-Loghorn-Note"); note != "" {
		t.Fatalf("note on an uncut answer: %q", note)
	}
}

func TestSQLErrors(t *testing.T) {
	c, _ := sqlServer(t, 1)
	for body, want := range map[string]string{
		`{"sql":"DROP VIEW logs"}`:           "only one query",
		`{"sql":"SELECT nope FROM logs"}`:    "nope",
		`{"sql":"SELECT 1","format":"yaml"}`: "not supported",
		`{"sql":""}`:                         "sql is required",
		`{"sql":"SELECT 1","limit":-1}`:      "limit",
		`not json`:                           "bad request",
	} {
		resp, got := postSQL(t, c, "http://loghorn/api/sql", body)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(got, want) {
			t.Errorf("%s: %d %s (want 400 with %q)", body, resp.StatusCode, got, want)
		}
	}
}

func TestSQLRefusedOverTCP(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	st := store.New(store.ModeLive)
	srv := httptest.NewServer(New(Options{Store: st, ConfigBase: t.TempDir()}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/sql", strings.NewReader(`{"sql":"SELECT 1"}`))
	req.Header.Set("Origin", "http://"+host)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "socket") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

func TestSQLLimitAboveMax(t *testing.T) {
	c, _ := sqlServer(t, 1)
	resp, got := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT 1","limit":100001}`)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(got, "limit must be at most 100000") {
		t.Fatalf("%d %s", resp.StatusCode, got)
	}
	if resp, got := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT 1","limit":100000}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("limit at the max: %d %s", resp.StatusCode, got)
	}
}

func TestSQLCapsCells(t *testing.T) {
	c, _ := sqlServer(t, 3)
	resp, body := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT raw FROM logs","max_cell":20}`)
	lines := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	if resp.StatusCode != 200 || len(lines) != 4 {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	for _, l := range lines[1:] {
		if !strings.HasPrefix(l, `{"time":"2026-11-17`) || !strings.Contains(l, "…[+") {
			t.Fatalf("not cut: %q", l)
		}
	}
	if note := resp.Header.Get("X-Loghorn-Note"); note != "3 values cut to 20 bytes; pass -max-cell 0 to see them whole" {
		t.Fatalf("note %q", note)
	}
	// A cut JSON value is a string, so the answer still parses.
	resp, body = postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT attributes FROM logs LIMIT 1","format":"jsonl","max_cell":10}`)
	var row map[string]any
	if err := json.Unmarshal([]byte(body), &row); err != nil || !strings.Contains(row["attributes"].(string), "…[+") {
		t.Fatalf("%d %q %v", resp.StatusCode, body, err)
	}
	// 0 is no cap; the default (500) cuts none of these short lines.
	for _, req := range []string{`{"sql":"SELECT raw FROM logs","max_cell":0}`, `{"sql":"SELECT raw FROM logs"}`} {
		resp, body = postSQL(t, c, "http://loghorn/api/sql", req)
		if strings.Contains(body, "…[+") || resp.Header.Get("X-Loghorn-Note") != "" {
			t.Fatalf("%s: %q note %q", req, body, resp.Header.Get("X-Loghorn-Note"))
		}
	}
}

func TestSQLCapsBytes(t *testing.T) {
	c, _ := sqlServer(t, 5)
	// "seq\n" is 4 bytes and each row is about 2 more.
	resp, body := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT seq % 10 AS seq FROM logs ORDER BY seq","max_bytes":9,"limit":3}`)
	if resp.StatusCode != 200 || tsvLines(body) != 3 {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	if note := resp.Header.Get("X-Loghorn-Note"); note != "showing the first 2 rows, about 9 bytes; select fewer or narrower columns, or pass -max-bytes 0 for all" {
		t.Fatalf("note %q", note)
	}
	// Only the rows shown count toward the values cut.
	resp, body = postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT raw FROM logs","max_cell":20,"max_bytes":80}`)
	if note := resp.Header.Get("X-Loghorn-Note"); tsvLines(body) != 3 || !strings.HasSuffix(note, "; 2 values cut to 20 bytes; pass -max-cell 0 to see them whole") {
		t.Fatalf("%q note %q", body, note)
	}
	// The first row is kept even when it alone is over the cap.
	resp, body = postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT raw FROM logs","max_bytes":1}`)
	if tsvLines(body) != 2 || !strings.Contains(resp.Header.Get("X-Loghorn-Note"), "first 1 rows") {
		t.Fatalf("%q note %q", body, resp.Header.Get("X-Loghorn-Note"))
	}
	resp, body = postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT raw FROM logs","max_bytes":0}`)
	if tsvLines(body) != 6 || resp.Header.Get("X-Loghorn-Note") != "" {
		t.Fatalf("no cap: %q note %q", body, resp.Header.Get("X-Loghorn-Note"))
	}
	for _, req := range []string{`{"sql":"SELECT 1","max_cell":-1}`, `{"sql":"SELECT 1","max_bytes":-1}`} {
		if resp, _ := postSQL(t, c, "http://loghorn/api/sql", req); resp.StatusCode != 400 {
			t.Fatalf("%s: %d", req, resp.StatusCode)
		}
	}
}

func tsvLines(s string) int { return strings.Count(s, "\n") }

func TestCapCellsRuneBoundary(t *testing.T) {
	rows := [][]any{{"héllo", json.RawMessage(`{"a":1}`), int64(123456)}}
	if n := capCells(rows, 2); len(n) != 1 || n[0] != 2 {
		t.Fatalf("cut %v", n)
	}
	if rows[0][0] != "h…[+5 bytes]" || rows[0][1] != `{"…[+5 bytes]` || rows[0][2] != int64(123456) {
		t.Fatalf("%q", rows[0])
	}
}

// TestSQLBesideASlowQuery: a query on the tables that a slow one reads runs
// beside it; one on the other mode's tables waits, for its own timeout only,
// and is told that it never started.
func TestSQLBesideASlowQuery(t *testing.T) {
	c, _ := sqlServer(t, 1)
	slow := make(chan string, 1)
	go func() {
		resp, err := c.Post("http://loghorn/api/sql", "application/json",
			strings.NewReader(`{"sql":"SELECT count(*) FROM range(10000000000) a, range(1000) b","timeout_ms":4000}`))
		if err != nil {
			slow <- err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		slow <- string(b)
	}()
	time.Sleep(500 * time.Millisecond) // it holds the app tables by now
	if resp, body := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT 1 AS n","timeout_ms":2500}`); resp.StatusCode != 200 || body != "n\n1\n" {
		t.Errorf("same tables: %d %q", resp.StatusCode, body)
	}
	if resp, body := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT 1 AS n","tests":true,"timeout_ms":100}`); resp.StatusCode != 400 || !strings.Contains(body, "didn't start: it waited 100ms") {
		t.Errorf("other tables: %d %q", resp.StatusCode, body)
	}
	select {
	case body := <-slow:
		t.Fatalf("the slow query ended before the checks did: %q", body)
	default:
	}
	if body := <-slow; !strings.Contains(body, "ran longer than 4s") {
		t.Errorf("slow query: %q", body)
	}
}

func TestSQLTimeout(t *testing.T) {
	c, _ := sqlServer(t, 1)
	resp, body := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT count(*) FROM range(10000000000) a","timeout_ms":50}`)
	if resp.StatusCode != 400 || !strings.Contains(body, "ran longer than 50ms") || !strings.Contains(body, "-timeout (at most 1m0s)") || !strings.Contains(body, "bound seq") {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	for _, req := range []string{`{"sql":"SELECT 1","timeout_ms":-1}`, `{"sql":"SELECT 1","timeout_ms":60001}`} {
		if resp, body := postSQL(t, c, "http://loghorn/api/sql", req); resp.StatusCode != 400 || !strings.Contains(body, "timeout must be") {
			t.Fatalf("%s: %d %q", req, resp.StatusCode, body)
		}
	}
	if resp, body := postSQL(t, c, "http://loghorn/api/sql", `{"sql":"SELECT 1 AS n","timeout_ms":60000}`); resp.StatusCode != 200 || body != "n\n1\n" {
		t.Fatalf("60 s: %d %q", resp.StatusCode, body)
	}
}
