package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/sock"
)

const importSpan = `{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"a000000000000001","name":"chat","kind":"client","start":"2026-11-17T17:01:01.000Z","end":"2026-11-17T17:01:02.500Z","duration_ms":1500,"attributes":{},"service.name":"demo-svc"}`

// postImport sends an import body (the header, then each given body line) to
// the socket and returns the status, the answer's body and its decoded result.
func postImport(t *testing.T, s *Server, h sock.ImportHeader, body ...string) (int, string, sock.ImportResult) {
	t.Helper()
	var b bytes.Buffer
	hb, _ := json.Marshal(h)
	b.Write(hb)
	b.WriteByte('\n')
	for _, l := range body {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return postImportBody(t, s, &b)
}

func postImportBody(t *testing.T, s *Server, body io.Reader) (int, string, sock.ImportResult) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://loghorn"+sock.ImportPath, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	resp, err := sock.ClientWait(s.o.Socket, time.Minute).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var res sock.ImportResult
	if resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(data, &res); err != nil {
			t.Fatalf("answer %q: %v", data, err)
		}
	}
	return resp.StatusCode, string(data), res
}

func lineOf(s string) string {
	b, _ := json.Marshal(map[string]string{"line": s})
	return string(b)
}

func TestImportStoresLinesWithHeader(t *testing.T) {
	s := start(t, testOpts(t))
	h := sock.ImportHeader{App: "capture", RunID: "run-1", Attrs: map[string]string{"host.name": "h1"}}
	code, body, res := postImport(t, s, h,
		lineOf(`{"service.name":"own","message":"json line"}`),
		lineOf("plain line"))
	if code != 200 || res.Records != 2 || res.Spans != 0 || res.Skipped != 0 {
		t.Fatalf("got %d %q %+v", code, body, res)
	}
	recs := records(s)
	if len(recs) != 2 {
		t.Fatalf("stored %d records, want 2", len(recs))
	}
	for _, r := range recs {
		switch {
		case strings.Contains(string(r.Raw), "json line"):
			if r.AppKey != "own" {
				t.Errorf("JSON line app = %q, want its own service.name", r.AppKey)
			}
		case strings.Contains(string(r.Raw), "plain line"):
			if r.AppKey != "capture" || r.Fields["loghorn.run.id"] != "run-1" {
				t.Errorf("plain line = app %q fields %v", r.AppKey, r.Fields)
			}
		default:
			t.Errorf("unexpected record %q", r.Raw)
		}
	}
}

func TestImportSpans(t *testing.T) {
	s := start(t, testOpts(t))
	code, body, res := postImport(t, s, sock.ImportHeader{App: "capture", RunID: "r"},
		`{"span":`+importSpan+`}`, `{"span":{"x":1}}`, `not json`)
	if code != 200 || res.Spans != 1 || res.Skipped != 2 || res.Records != 0 {
		t.Fatalf("got %d %q %+v", code, body, res)
	}
	recs := records(s)
	if len(recs) != 1 || recs[0].Fields["name"] != "chat" {
		t.Fatalf("stored %+v", recs)
	}
}

func TestImportNotOnWebPort(t *testing.T) {
	s := start(t, testOpts(t))
	url := fmt.Sprintf("http://127.0.0.1:%d%s", s.Session().Port, sock.ImportPath)
	hb, _ := json.Marshal(sock.ImportHeader{App: "a"})
	body := string(hb) + "\n" + lineOf("through the web port") + "\n"
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	// The page's own Origin passes the web guard, so only a missing route
	// can refuse the request.
	req.Header.Set("Origin", fmt.Sprintf("http://127.0.0.1:%d", s.Session().Port))
	req.Header.Set("Content-Type", "application/x-ndjson")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 && resp.StatusCode != 405 {
		t.Errorf("web port answered %d, want no such route", resp.StatusCode)
	}
	if n := len(records(s)); n != 0 {
		t.Errorf("%d records stored through the web port", n)
	}
}

func TestImportUnderTinyQueue(t *testing.T) {
	s := start(t, testOpts(t))
	s.st.SetMaxQueue(1)
	// Every line past the first waits for room; with a queue of one each is
	// its own write, so 2000 outlasted the client's minute on Windows CI.
	const n = 300
	lines := make([]string, n)
	for i := range lines {
		lines[i] = lineOf(fmt.Sprintf("line %d", i))
	}
	code, body, res := postImport(t, s, sock.ImportHeader{App: "capture", RunID: "big"}, lines...)
	if code != 200 || res.Records != n {
		t.Fatalf("got %d %q %+v", code, body, res)
	}
	if got := len(records(s)); got != n {
		t.Fatalf("stored %d of %d lines", got, n)
	}
}

func TestImportAnswersAfterCommit(t *testing.T) {
	s := start(t, testOpts(t))
	s.st.SetMaxQueue(1)
	lines := make([]string, 300)
	for i := range lines {
		lines[i] = lineOf(fmt.Sprintf("line %d", i))
	}
	code, body, _ := postImport(t, s, sock.ImportHeader{App: "capture", RunID: "c"}, lines...)
	if code != 200 {
		t.Fatalf("got %d %q", code, body)
	}
	if !s.st.Synced() {
		t.Error("the 200 came before everything was written")
	}
}

func TestImportTestsAttr(t *testing.T) {
	s := start(t, testOpts(t))
	h := sock.ImportHeader{App: "capture", RunID: "t", Attrs: map[string]string{"loghorn.test": "true"}}
	code, body, res := postImport(t, s, h, lineOf(`{"message":"json one"}`), lineOf("plain one"))
	if code != 200 || res.Records != 2 {
		t.Fatalf("got %d %q %+v", code, body, res)
	}
	if !s.st.HasMode(context.Background(), true) {
		t.Error("no test data stored")
	}
	if s.st.HasMode(context.Background(), false) {
		t.Error("app data stored; both lines should be test data")
	}
	for _, r := range records(s) {
		if strings.Contains(string(r.Raw), "json one") && !strings.Contains(string(r.Raw), "loghorn.test") {
			t.Errorf("JSON line lacks the key in _raw: %s", r.Raw)
		}
	}
}

func TestImportMemoryServe503(t *testing.T) {
	o := testOpts(t)
	if err := os.Mkdir(filepath.Join(o.DataDir, duckstore.FileName), 0o700); err != nil {
		t.Fatal(err)
	}
	s := start(t, o)
	if !s.memory {
		t.Fatalf("store not in memory; log = %s", o.Log.(*syncBuf).String())
	}
	code, body, _ := postImport(t, s, sock.ImportHeader{App: "a"}, lineOf("x"))
	if code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", code)
	}
	if !strings.HasPrefix(body, "serve's store is in memory only (") || !strings.Contains(body, "); not importing, as the records would be lost when it stops") {
		t.Errorf("body = %q", body)
	}
	if n := len(records(s)); n != 0 {
		t.Errorf("%d records stored in a memory serve", n)
	}
}
