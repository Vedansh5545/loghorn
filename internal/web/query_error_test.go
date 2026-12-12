package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

// TestQueryErrorsEchoTheQuery: every /api/query error, 400 or 500, carries
// the request exactly as sent in "query" (as JSON when it is JSON, else as
// text), beside what the error already said; a success does not.
func TestQueryErrorsEchoTheQuery(t *testing.T) {
	f := newFixture(t, pino)
	for _, c := range []struct {
		name, body string
		code       int
	}{
		{"unparsable", `{"source":`, http.StatusBadRequest},
		{"unknown source", `{"source":"nope","stream":"*"}`, http.StatusBadRequest},
		{"bad format", `{"source":"log","format":"nope"}`, http.StatusBadRequest},
	} {
		code, b := f.do(t, http.MethodPost, "/api/query", c.body, "")
		var got struct {
			Error string
			Query json.RawMessage
		}
		if err := json.Unmarshal(b, &got); err != nil || code != c.code || got.Error == "" {
			t.Fatalf("%s: %d %s; want %d with an error", c.name, code, b, c.code)
		}
		want, _ := json.Marshal(c.body) // not JSON: a string
		if json.Valid([]byte(c.body)) {
			want = []byte(c.body)
		}
		if string(got.Query) != string(want) {
			t.Errorf("%s: query = %s, want %s", c.name, got.Query, want)
		}
	}
	code, b := f.do(t, http.MethodPost, "/api/query", `{"stream":"*","source":"log"}`, "")
	var ok map[string]json.RawMessage
	if code != 200 || json.Unmarshal(b, &ok) != nil || ok["query"] != nil || ok["error"] != nil {
		t.Errorf("success = %d %.200s; want 200 without error or query", code, b)
	}
}

// TestQueryEngineErrorEchoesAndLogsTheQuery: when the engine fails (here, a
// closed database; in life, DuckDB out of memory), the 500 carries the
// query and the server logs it.
func TestQueryEngineErrorEchoesAndLogsTheQuery(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	st := store.New(store.ModeHistorical)
	if err := store.Preload(st, []string{pino}, config.Input{}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	srv := httptest.NewServer(New(Options{Store: st, ConfigBase: t.TempDir(), Logf: logf}))
	defer srv.Close()
	st.Close()
	body := `{"stream":"*","source":"log","columns":["msg"]}`
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/query", strings.NewReader(body))
	req.Header.Set("Origin", srv.URL)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var got struct {
		Error string
		Query json.RawMessage
	}
	if resp.StatusCode != http.StatusInternalServerError || json.Unmarshal(b, &got) != nil || got.Error == "" {
		t.Fatalf("= %d %s; want 500 with an error", resp.StatusCode, b)
	}
	if string(got.Query) != body {
		t.Errorf("query = %s, want %s", got.Query, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logs) != 1 || !strings.Contains(logs[0], body) || !strings.Contains(logs[0], got.Error) {
		t.Errorf("logged %q; want one line with the error and the query", logs)
	}
}
