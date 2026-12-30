package web

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/pageurl"
)

const aggregateSpans = "../../testdata/web/aggregate.jsonl"

// showFixture is a fixture whose handler also answers on a unix socket.
type showFixture struct {
	*fixture
	sock *http.Client
}

func newShowFixture(t *testing.T, files ...string) showFixture {
	t.Helper()
	return newShowFixtureWith(t, func(*Options) {}, files...)
}

func newShowFixtureWith(t *testing.T, mod func(*Options), files ...string) showFixture {
	t.Helper()
	f := newFixtureWith(t, mod, files...)
	path := filepath.Join(shortTemp(t), "s.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: f.srv.Config.Handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return showFixture{f, unixClient(path)}
}

// show posts body to /api/show on the socket.
func (f showFixture) show(t *testing.T, body string) (int, shownJSON, string) {
	t.Helper()
	resp, err := f.sock.Post("http://loghorn/api/show", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var got shownJSON
	if resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, got, string(b)
}

// openPage opens a page's event stream and returns the ids of the views
// offered to it. It returns once the server counts the page as open.
func (f showFixture) openPage(t *testing.T) <-chan string { return f.openPageAt(t, "") }

// openPageAt is openPage with the stream's parameters, "?live=1".
func (f showFixture) openPageAt(t *testing.T, params string) <-chan string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, f.srv.URL+"/api/events"+params, nil)
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	ids, ready := make(chan string, 4), make(chan bool)
	go func() {
		event := ""
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if v, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
				event = v
			}
			if v, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				switch event {
				case "instance":
					close(ready)
				case "show":
					ids <- v
				}
			}
		}
	}()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("no instance event")
	}
	return ids
}

// takes answers every view offered on ids with body, as the page does, and
// sends the URLs it got.
func (f showFixture) takes(ids <-chan string, body string) <-chan string {
	urls := make(chan string, 4)
	go func() {
		for id := range ids {
			req, _ := http.NewRequest(http.MethodPost, f.srv.URL+"/api/show/"+id, strings.NewReader(body))
			req.Header.Set("Origin", f.srv.URL)
			resp, err := f.srv.Client().Do(req)
			if err != nil {
				return
			}
			var got struct{ URL string }
			_ = json.NewDecoder(resp.Body).Decode(&got)
			resp.Body.Close()
			urls <- got.URL
		}
	}()
	return urls
}

func TestPageHub(t *testing.T) {
	var h pageHub
	now := time.Now()
	ctx := context.Background()
	if _, ok := h.offer(ctx, "/a", time.Minute); ok {
		t.Error("an offer with no page open was answered")
	}
	second := h.join(20)
	first := h.join(10) // connects later, but was used before
	go func() { h.take(<-second, takeRequest{Hidden: true}, now) }()
	if got, ok := h.offer(ctx, "/a", time.Minute); !ok || !got.Hidden {
		t.Errorf("offer = %+v, %v; want the last page's answer", got, ok)
	}
	if len(first) != 0 {
		t.Error("the page used before got the offer too")
	}
	// Nobody answers: withdrawn, so a late page can't show it as well.
	if _, ok := h.offer(ctx, "/b", time.Millisecond); ok {
		t.Error("an unanswered offer was answered")
	}
	if u, ok := h.take(<-second, takeRequest{}, now); ok {
		t.Errorf("a withdrawn offer gave %q", u)
	}
	h.leave(second)
	go func() { h.take(<-first, takeRequest{}, now) }()
	if _, ok := h.offer(ctx, "/c", time.Minute); !ok {
		t.Error("the page left open got no offer")
	}
	// Offers made at once all reach the page.
	many := h.join(30)
	go func() {
		for id := range many {
			h.take(id, takeRequest{}, now)
		}
	}()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, ok := h.offer(ctx, "/d", time.Minute); !ok {
				t.Error("an offer made beside others was dropped")
			}
		})
	}
	wg.Wait()
	close(many)
	if len(h.offers) != 0 {
		t.Errorf("%d offers left", len(h.offers))
	}
}

// TestShowOpenPage: the last page opened takes the view, and the answer
// counts what it selects.
func TestShowOpenPage(t *testing.T) {
	f := newShowFixture(t, aggregateSpans)
	old := f.openPage(t)
	urls := f.takes(f.openPage(t), `{"hidden":true}`)
	code, got, body := f.show(t, `{"source":"otel","app":"*","range":{"from":"all"},"filters":[{"field":"name","op":"=","values":["GET /orders"]}],"view":"table","groupBy":["name"]}`)
	if code != http.StatusOK || !got.Shown || !got.Hidden || got.Busy || got.Matched == 0 || len(got.Notes) != 0 {
		t.Fatalf("%d %s", code, body)
	}
	if u := <-urls; u != got.URL {
		t.Errorf("the page got %q, the caller %q", u, got.URL)
	}
	if len(old) != 0 {
		t.Error("the older page got the view too")
	}
	var res struct{ Matched int }
	f.postJSON(t, "/api/query", `{"source":"otel","app":"*","range":{"from":"all"},"filters":[{"field":"name","op":"=","values":["GET /orders"]}]}`, &res)
	if res.Matched != got.Matched {
		t.Errorf("matched %d; the page's own query matches %d", got.Matched, res.Matched)
	}
}

// TestShowNotTaken: a busy page keeps its state, and with no page (or one
// that doesn't answer) the caller is told to open the URL.
func TestShowNotTaken(t *testing.T) {
	old := showWait
	showWait = 50 * time.Millisecond
	t.Cleanup(func() { showWait = old })
	const body = `{"source":"otel","app":"*","range":{"from":"all"}}`
	f := newShowFixture(t, aggregateSpans)
	if code, got, b := f.show(t, body); code != http.StatusOK || got.Shown || got.Busy || got.URL == "" {
		t.Errorf("no page: %d %s", code, b)
	}
	ids := f.openPage(t)
	if _, got, b := f.show(t, body); got.Shown || got.Busy {
		t.Errorf("a silent page: %s", b)
	}
	code, b := f.do(t, http.MethodPost, "/api/show/"+<-ids, `{}`, "")
	wantError(t, code, http.StatusGone, b)
	showWait = 5 * time.Second
	urls := f.takes(ids, `{"busy":true}`)
	if _, got, b := f.show(t, body); got.Shown || !got.Busy {
		t.Errorf("a busy page: %s", b)
	}
	if u := <-urls; u != "" {
		t.Errorf("the busy page got %q", u)
	}
}

// TestShowURL: the URL reads back as the query and focus that were counted.
func TestShowURL(t *testing.T) {
	f := newShowFixture(t, aggregateSpans)
	parse := func(body string) pageurl.Page {
		t.Helper()
		code, got, b := f.show(t, body)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, code, b)
		}
		u, err := url.Parse(got.URL)
		if err != nil {
			t.Fatal(err)
		}
		p, err := pageurl.Parse(u)
		if err != nil || p.String() != got.URL {
			t.Fatalf("%s: %q isn't the page's URL: %q, %v", body, got.URL, p, err)
		}
		// A favorite open would let the page's Save replace it with the view.
		if p.Fav == nil || *p.Fav != "" {
			t.Errorf("%s: %q opens a favorite", body, got.URL)
		}
		return p
	}
	env := func(p pageurl.Page) string {
		if p.Env == nil {
			return "none"
		}
		return *p.Env
	}
	p := parse(`{"source":"otel","app":"api-server","range":{"from":"all"},"focus":{}}`)
	if p.App != "api-server" || p.Tests || env(p) != "*" || !p.Query.Sort.Desc || len(p.Query.Columns) == 0 {
		t.Errorf("every environment: %q", p)
	}
	if p = parse(`{"source":"otel","app":"api-server","range":{"from":"all"},"focus":{"tests":true}}`); !p.Tests {
		t.Errorf("test mode: %q", p)
	}
	if p = parse(`{"source":"otel","app":"*","range":{"from":"all"}}`); p.App != "*" || p.Env != nil {
		t.Errorf("every app: %q", p)
	}
	// With no focus sent, the URL names the default the count used.
	if p = parse(`{"source":"otel","app":"api-server","range":{"from":"all"}}`); env(p) == "none" || env(p) == "*" {
		t.Errorf("the app's default environment: %q", p)
	}
	// The page has no repo in its focus, so none narrows the count.
	_, all, _ := f.show(t, `{"source":"otel","app":"api-server","range":{"from":"all"},"focus":{}}`)
	if _, got, b := f.show(t, `{"source":"otel","app":"api-server","range":{"from":"all"},"focus":{"repo":"https://example.com/x"}}`); got.Matched != all.Matched || got.Scope != "" {
		t.Errorf("a repo: %s; want %d matched", b, all.Matched)
	}
	p = parse(`{"source":"otel","app":"*","range":{"from":"1h"},"view":"graph","groupBy":["name"],"filters":[{"field":"name","op":"=","values":["a","b"]},{"field":"service.name","op":"not-like","values":["x%","y"]}]}`)
	if fs := p.Query.Filters; p.Query.View != "graph" || p.Query.Range.From != "1h" || len(fs) != 2 || len(fs[0].Values) != 2 || fs[1].Op != "not-like" || len(fs[1].Values) != 2 {
		t.Errorf("filters with several values: %q", p)
	}
	if p = parse(`{"source":"log","app":"*","range":{"from":"all"}}`); p.Query.Source != "log" || !slices.Contains(p.Query.Columns, "message") {
		t.Errorf("logs: %q", p)
	}
	p = parse(`{"source":"otel","app":"*","view":"trace","trace":{"ids":["a1000000000000000000000000000000","feed"]}}`)
	if p.Query.View != "trace" || p.Trace.Op != "in" || len(p.Trace.IDs) != 2 {
		t.Errorf("trace: %q", p)
	}
	if p = parse(`{"source":"otel","app":"*","view":"aggregate","range":{"from":"all"}}`); p.Query.View != "aggregate" {
		t.Errorf("aggregate: %q", p)
	}
}

// TestLiveStreamTakesViews: a page in Live gets views on its one stream too.
func TestLiveStreamTakesViews(t *testing.T) {
	f := newShowFixture(t, aggregateSpans)
	urls := f.takes(f.openPageAt(t, "?live=1&used=5"), `{}`)
	if _, got, b := f.show(t, `{"source":"otel","app":"*","range":{"from":"all"}}`); !got.Shown || <-urls != got.URL {
		t.Errorf("Live: %s", b)
	}
}

func TestShowNotes(t *testing.T) {
	f := newShowFixture(t, aggregateSpans)
	_, got, b := f.show(t, `{"source":"otel","app":"*","range":{"from":"all"},"groupBy":["nope"],"filters":[{"field":"nope","op":"=","values":["1"]}]}`)
	if got.Matched != 0 || !slices.Contains(got.Notes, "no record has a field named nope") {
		t.Errorf("unknown field: %s", b)
	}
	_, got, b = f.show(t, `{"source":"otel","app":"*","range":{"from":"all"},"focus":{"tests":true}}`)
	if got.Matched != 0 || !got.Tests || len(got.Notes) != 1 || !strings.Contains(got.Notes[0], "no test records at all") {
		t.Errorf("empty mode: %s", b)
	}
	_, got, b = f.show(t, `{"source":"otel","app":"*","view":"trace","trace":{"ids":["a1000000000000000000000000000000","feed"]}}`)
	if got.Matched == 0 || !slices.Contains(got.Notes, "no records with trace id feed") {
		t.Errorf("missing trace: %s", b)
	}
	_, got, b = f.show(t, `{"source":"otel","app":"nosuch","range":{"from":"all"}}`)
	if got.Matched != 0 || len(got.Notes) != 1 || !strings.Contains(got.Notes[0], `app "nosuch" has no such records`) {
		t.Errorf("unknown app: %s", b)
	}
	if _, got, b = f.show(t, `{"source":"otel","app":"api-server","focus":{},"range":{"from":"2001-01-01T00:00:00Z","to":"2001-01-02T00:00:00Z"}}`); got.Matched != 0 || len(got.Notes) != 0 {
		t.Errorf("a known app with nothing in range: %s", b)
	}
	_, got, _ = f.show(t, `{"source":"otel","app":"*","view":"trace","trace":{"ids":["a1000000000000000000000000000000"]}}`)
	// The page drops repeated ids, so they count once.
	n := got.Matched
	_, got, b = f.show(t, `{"source":"otel","app":"*","view":"trace","trace":{"ids":["a1000000000000000000000000000000","A1000000000000000000000000000000"]}}`)
	if got.Matched != n || len(got.Notes) != 0 {
		t.Errorf("a repeated trace id: %s; want %d matched", b, n)
	}
}

func TestShowRefuses(t *testing.T) {
	f := newShowFixture(t, aggregateSpans)
	many := `"a"`
	for i := range maxTraceIDs {
		many += fmt.Sprintf(`,"b%d"`, i)
	}
	for _, c := range []struct {
		body string
		code int
		want string
	}{
		{`{`, 400, "bad query"},
		{`{"source":"otel","app":"*","filters":[{"field":"duration_ms","op":">","values":["fast"]}]}`, 400, "duration_ms"},
		{`{"source":"otel","app":"*","view":"pie"}`, 400, "view"},
		{`{"source":"log","app":"*","view":"aggregate"}`, 400, "needs spans"},
		{`{"source":"otel","app":"*","view":"aggregate","search":"x"}`, 400, "use a filter"},
		{`{"source":"otel","app":"*","limit":50000}`, 400, "limit 50000"},
		{`{"source":"otel","app":"*","limit":-4}`, 400, "limit -4"},
		{`{"source":"otel","app":"*","view":"trace"}`, 400, "trace ids"},
		{`{"source":"otel","app":"*","view":"trace","trace":{"ids":[` + many + `]}}`, 400, "trace ids"},
		{`{"source":"otel","app":"*","view":"trace","trace":{"ids":["feed"]}}`, 404, "no records"},
		{`{"source":"otel","app":"api-server","focus":{"env":"prod/nope"}}`, 400, "it has "},
	} {
		if code, _, b := f.show(t, c.body); code != c.code || !strings.Contains(b, c.want) {
			t.Errorf("%s: %d %s; want %d and %q", c.body, code, b, c.code, c.want)
		}
	}
	// A web page, even loghorn's own, can't drive the view.
	code, b := f.do(t, http.MethodPost, "/api/show", `{"source":"otel","app":"*"}`, "")
	wantError(t, code, http.StatusForbidden, b)
	code, b = f.do(t, http.MethodPost, "/api/show/x", `{}`, "http://evil.example")
	wantError(t, code, http.StatusForbidden, b)
	// Another site's page can't pose as the last used one.
	req, _ := http.NewRequest(http.MethodGet, f.srv.URL+"/api/events?used=9999999999999", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("a cross-site stream: %d", resp.StatusCode)
	}
	if got := (&unknownEnvError{env: "x", app: "a", have: []string{"p\n\x1b[31m\u202e"}}).Error(); strings.ContainsAny(got, "\n\x1b\u202e") {
		t.Errorf("a recorded name isn't quoted: %q", got)
	}
}
