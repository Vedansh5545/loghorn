package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/pageurl"
)

// markerLog is a log whose every value holds MARKER.
func markerLog(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "marker.log")
	line := `{"time":"2026-11-17T17:00:01Z","severity":"ERROR","message":"MARKER charge failed","user":"MARKER","labels":{"schema":"app"},"service":{"name":"api"}}` + "\n"
	if err := os.WriteFile(path, []byte(strings.Repeat(line, 3)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func showSQLBody(t *testing.T, text string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"view": "sql", "sql": sqlView{Text: text, Title: "What failed"}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sqlOfURL is the view and SQL that a page URL opens, and its page.
func sqlOfURL(t *testing.T, u string) (string, sqlView, pageurl.Page) {
	t.Helper()
	parsed, err := url.Parse(u)
	if err != nil {
		t.Fatal(err)
	}
	p, err := pageurl.Parse(parsed)
	if err != nil || p.String() != u {
		t.Fatalf("%s isn't the page's URL: %s, %v", u, p, err)
	}
	return p.Query.View, sqlView{Text: p.SQL.Text, Title: p.SQL.Title, Base: p.SQL.Base, Chart: (*chartSpec)(p.SQL.Chart)}, p
}

// TestShowNamesAppMode: a view of app data says so in its URL. A page opened
// on it would else take the mode the app was last seen in, maybe Tests, and
// show other rows than were counted.
func TestShowNamesAppMode(t *testing.T) {
	f := newShowFixture(t, markerLog(t))
	for body, want := range map[string]string{
		`{"view":"sql","sql":{"text":"SELECT 1"}}`:                                                 "app",
		`{"view":"sql","sql":{"text":"SELECT 1"},"focus":{"tests":true}}`:                          "tests",
		`{"source":"log","app":"api","range":{"from":"all","to":"now"}}`:                           "app",
		`{"source":"log","app":"*","range":{"from":"all","to":"now"},"focus":{}}`:                  "app",
		`{"source":"log","app":"api","range":{"from":"all","to":"now"},"focus":{"branch":"main"}}`: "app",
	} {
		code, got, out := f.show(t, body)
		if code != http.StatusOK {
			t.Errorf("%s: %d %s", body, code, out)
			continue
		}
		u, err := url.Parse(got.URL)
		if err != nil {
			t.Fatal(err)
		}
		if mode, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/"); mode != want {
			t.Errorf("%s: %s, want mode %s", body, got.URL, want)
		}
	}
}

// takeHeld opens url, "/?show=<id>", as a new tab does.
func (f showFixture) takeHeld(t *testing.T, open string) (int, string) {
	t.Helper()
	id, ok := strings.CutPrefix(open, "/?show=")
	if !ok || id == "" {
		t.Fatalf("open = %q", open)
	}
	code, b := f.do(t, http.MethodPost, "/api/show/"+id, `{}`, "")
	var got struct{ URL string }
	_ = json.Unmarshal(b, &got)
	return code, got.URL
}

func TestShowSQL(t *testing.T) {
	f := newShowFixture(t, markerLog(t))
	urls := f.takes(f.openPage(t), `{}`)
	const text = `SELECT message, "user" FROM logs`
	code, got, body := f.show(t, showSQLBody(t, text))
	if code != http.StatusOK || !got.Shown || got.Matched != 3 || got.Truncated || got.Open != "" || !slices.Equal(got.Columns, []string{"message", "user"}) {
		t.Fatalf("%d %s", code, body)
	}
	if strings.Contains(body, "MARKER") {
		t.Errorf("the answer holds a record: %s", body)
	}
	u := <-urls
	if view, sql, p := sqlOfURL(t, u); u != got.URL || view != "sql" || sql.Text != text || sql.Title != "What failed" || p.Tests || p.App != "" {
		t.Errorf("the page got %q, the caller %q", u, got.URL)
	}

	code, got, body = f.show(t, `{"view":"sql","focus":{"tests":true},"sql":{"text":"SELECT seq FROM logs"}}`)
	if _, _, p := sqlOfURL(t, got.URL); code != http.StatusOK || !got.Tests || got.Matched != 0 || len(got.Notes) != 1 || !p.Tests {
		t.Errorf("test mode: %d %s", code, body)
	}
	if _, got, body = f.show(t, showSQLBody(t, `SELECT seq FROM logs, range(1000)`)); got.Matched != 1000 || !got.Truncated {
		t.Errorf("cut: %s", body)
	}
}

// TestShowSQLHeld: a view that no page took waits for a new tab, which takes
// it once and in time.
func TestShowSQLHeld(t *testing.T) {
	var now atomic.Int64
	now.Store(time.Date(2026, 11, 17, 18, 0, 0, 0, time.UTC).UnixNano())
	f := newShowFixtureWith(t, func(o *Options) {
		o.Now = func() time.Time { return time.Unix(0, now.Load()).UTC() }
	}, markerLog(t))
	show := func() shownJSON {
		t.Helper()
		code, got, body := f.show(t, showSQLBody(t, `SELECT seq FROM logs`))
		if code != http.StatusOK || got.Shown {
			t.Fatalf("%d %s", code, body)
		}
		return got
	}
	got := show()
	if code, u := f.takeHeld(t, got.Open); code != http.StatusOK || u != got.URL {
		t.Errorf("taken: %d %q, want %q", code, u, got.URL)
	}
	if code, _ := f.takeHeld(t, got.Open); code != http.StatusGone {
		t.Errorf("taken twice: %d", code)
	}
	got = show()
	now.Add(int64(59 * time.Second))
	if code, _ := f.takeHeld(t, got.Open); code != http.StatusOK {
		t.Errorf("after 59 s: %d", code)
	}
	got = show()
	now.Add(int64(61 * time.Second))
	if code, _ := f.takeHeld(t, got.Open); code != http.StatusGone {
		t.Errorf("after 61 s: %d", code)
	}
}

// TestShowStale: a page about to reload gets a URL that holds the view for
// the page it becomes, whatever the view.
func TestShowStale(t *testing.T) {
	f := newShowFixture(t, markerLog(t))
	urls := f.takes(f.openPage(t), `{"stale":true}`)
	for _, body := range []string{showSQLBody(t, `SELECT seq FROM logs`), `{"source":"log","app":"*","range":{"from":"all"}}`} {
		code, got, b := f.show(t, body)
		if code != http.StatusOK || !got.Shown || got.Open != "" {
			t.Fatalf("%d %s", code, b)
		}
		open := <-urls
		if code, u := f.takeHeld(t, open); code != http.StatusOK || u != got.URL {
			t.Errorf("taken: %d %q, want %q", code, u, got.URL)
		}
		if code, _ := f.takeHeld(t, open); code != http.StatusGone {
			t.Errorf("taken twice: %d", code)
		}
	}
}

// TestShowSQLErrors: a refused query says why, unless the message could hold
// a record's value.
func TestShowSQLErrors(t *testing.T) {
	f := newShowFixture(t, markerLog(t))
	for text, want := range map[string]string{
		``:                                      "empty",
		`DELETE FROM logs`:                      "only one query",
		`SELECT * FROM read_csv('/etc/passwd')`: "read_csv is not allowed",
		`SELECT nope FROM logs`:                 `"nope" not found`,
		`SELECT CAST(message AS INT) FROM logs`: "Conversion Error",
		`SELECT error('Binder Error: ' || message) FROM logs`:  "loghorn query -sql",
		`SELECT error(message) FROM logs ORDER BY seq LIMIT 1`: "loghorn query -sql",
		`PIVOT logs ON message USING count(*)`:                 "",
	} {
		code, _, body := f.show(t, showSQLBody(t, text))
		if code != http.StatusBadRequest || !strings.Contains(strings.ReplaceAll(body, `\"`, `"`), want) || strings.Contains(body, "MARKER") {
			t.Errorf("%s: %d %s", text, code, body)
		}
	}
	if _, _, body := f.show(t, showSQLBody(t, `SELECT CAST(message AS INT) FROM logs`)); !strings.Contains(body, "loghorn query -sql") {
		t.Errorf("no way to the message: %s", body)
	}
	code, b := f.do(t, http.MethodPost, "/api/show", showSQLBody(t, `SELECT 1`), "")
	wantError(t, code, http.StatusForbidden, b)
}
