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
	"github.com/jimbeveridge/loghorn/internal/record"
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
	// The answer follows the sink's commit: the rows are readable at once
	// (Synced covers only the live writer's queue, not imports).
	if got := len(records(s)); got != len(lines) {
		t.Errorf("right after the 200, %d of %d lines readable", got, len(lines))
	}
}

// TestImportSeenRightAfterAnswer: every line is readable as soon as the 200
// comes, and still once, no more, after the idle publish has moved them to
// import files and removed the scratch file.
func TestImportSeenRightAfterAnswer(t *testing.T) {
	o := testOpts(t)
	s := start(t, o)
	s.st.SetImportIdle(50 * time.Millisecond)
	lines := make([]string, 50)
	for i := range lines {
		lines[i] = lineOf(fmt.Sprintf("seen %d", i))
	}
	code, body, res := postImport(t, s, sock.ImportHeader{App: "capture", RunID: "seen"}, append(lines, `{"span":`+importSpan+`}`)...)
	if code != 200 || res.Records != len(lines) || res.Spans != 1 {
		t.Fatalf("got %d %q %+v", code, body, res)
	}
	want := len(lines) + 1
	if got := len(records(s)); got != want {
		t.Fatalf("right after the 200, %d of %d records readable", got, want)
	}
	dir := filepath.Join(o.DataDir, duckstore.ImportDir)
	waitFor(t, "the idle publish to empty "+dir, func() bool {
		ents, err := os.ReadDir(dir)
		return err == nil && len(ents) == 0
	})
	if got := len(records(s)); got != want {
		t.Errorf("after the publish, %d records readable, want %d", got, want)
	}
}

// TestImportRefusedRecordCounted: a record the sink refuses for its own
// data is skipped, counted in the answer, and the rest are stored.
func TestImportRefusedRecordCounted(t *testing.T) {
	s := start(t, testOpts(t))
	s.st.SetRejectRow(func(r record.Record) bool { return strings.Contains(string(r.Raw), "bad one") })
	code, body, res := postImport(t, s, sock.ImportHeader{App: "capture", RunID: "rej"},
		lineOf("good one"), lineOf("bad one"), lineOf("good two"))
	if code != 200 || res.Skipped != 1 || res.Records != 3 {
		t.Fatalf("got %d %q %+v; want 200 with one skipped", code, body, res)
	}
	if got := stored(s); got != "good one\ngood two\n" {
		t.Errorf("stored %q", got)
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

// TestReplaceArtifacts: over the socket, a request that names only artifacts
// deletes their earlier copy.
func TestReplaceArtifacts(t *testing.T) {
	s := start(t, testOpts(t))
	send := func(msg string) sock.ImportResult {
		t.Helper()
		line := func(extra string) string {
			return lineOf(`{"message":"` + msg + `","otel.resource.gh.artifact_id":"21"` + extra + `}`)
		}
		mark := func(event string) string {
			return line(`,"otel.scope.name":"loghorn.import","event.name":"loghorn.import.` + event + `"`)
		}
		code, body, res := postImport(t, s, sock.ImportHeader{App: "r", RunID: msg}, mark("started"), line(""), mark("finished"))
		if code != 200 || res.Records != 3 {
			t.Fatalf("got %d %q %+v", code, body, res)
		}
		return res
	}
	send("old")
	res := send("new")
	b, err := json.Marshal(sock.ReplaceRequest{ArtifactIDs: []string{"21"}, Before: res.FirstID})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := sock.ClientWait(s.o.Socket, time.Minute).Post("http://loghorn"+sock.ReplacePath, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got sock.ReplaceResult
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != 200 || got.Removed != 3 {
		t.Fatalf("status %d, %+v, %v; want 3 removed", resp.StatusCode, got, err)
	}
	left := records(s)
	for _, r := range left {
		if strings.Contains(string(r.Raw), `"old"`) {
			t.Errorf("still stored: %s", r.Raw)
		}
	}
	if len(left) != 3 {
		t.Errorf("%d records left, want 3", len(left))
	}
}

// A time printed only in part is completed from the header's reference, and
// from serve's clock when the client sends none.
func TestImportRefTime(t *testing.T) {
	const line = "I1120 10:00:00.000000    1234 server.go:42] started"
	day := func(y, m, d int) time.Time { return time.Date(y, time.Month(m), d, 12, 0, 0, 0, time.Local) }
	for name, c := range map[string]struct {
		ref  time.Time
		want string
	}{
		"file time":   {day(2026, 1, 5), "2025-11-20"},
		"serve clock": {time.Time{}, "2026-11-20"},
	} {
		t.Run(name, func(t *testing.T) {
			o := testOpts(t)
			o.Now = func() time.Time { return day(2027, 1, 5) }
			s := start(t, o)
			code, body, res := postImport(t, s, sock.ImportHeader{App: "capture", RunID: "r", RefTime: c.ref}, lineOf(line))
			if code != 200 || res.Records != 1 {
				t.Fatalf("got %d %q %+v", code, body, res)
			}
			recs := records(s)
			if len(recs) != 1 {
				t.Fatalf("stored %d records, want 1", len(recs))
			}
			if got := recs[0].Time.In(time.Local).Format(time.DateOnly); got != c.want {
				t.Errorf("stored on %s, want %s", got, c.want)
			}
		})
	}
}
