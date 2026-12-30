package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

// TestStoreErrorsAreServerErrors: when DuckDB fails (here, a closed
// database), each endpoint answers 500 with the error, not 404 "no record
// with that seq", an empty list, or 400 (review §3).
func TestStoreErrorsAreServerErrors(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	st := store.New(store.ModeHistorical)
	if err := store.Preload(st, []string{pino}, config.Input{}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(Options{Store: st, ConfigBase: t.TempDir()}))
	defer srv.Close()
	st.Close()
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/apps?source=log", ""},
		{"GET", "/api/favorites?source=log", ""},
		{"GET", "/api/record?seq=1", ""},
		{"GET", "/api/trace?trace=0af7651916cd43dd8448eb211c80319c", ""},
		{"GET", "/api/trace?span=a000000000000001", ""},
		{"POST", "/api/aggregate", `{"source":"otel","app":"*","range":{"from":"all"}}`},
		{"POST", "/api/query", `{"stream":"*","source":"log"}`},
	} {
		req, _ := http.NewRequest(c.method, srv.URL+c.path, strings.NewReader(c.body))
		req.Header.Set("Origin", srv.URL)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("%s %s: %d, want 500", c.method, c.path, resp.StatusCode)
		}
	}
}

// TestSessionAnswersWhenCountFails: /api/session is how clients find serve
// (sock.Probe), so it answers 200 with serve's identity even when counting
// the records fails, and reports the failure in error.
func TestSessionAnswersWhenCountFails(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	st := store.New(store.ModeLive)
	srv := httptest.NewServer(New(Options{Store: st, ConfigBase: t.TempDir(), PID: os.Getpid(), Port: 4380,
		Socket: "/tmp/x.sock", DataDir: "/tmp/data", Version: "v1", Started: time.Now()}))
	defer srv.Close()
	st.Close()
	resp, err := srv.Client().Get(srv.URL + "/api/session")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		PID     int    `json:"pid"`
		Port    int    `json:"port"`
		Socket  string `json:"socket"`
		DataDir string `json:"dataDir"`
		Version string `json:"version"`
		Mode    string `json:"mode"`
		Count   int    `json:"count"`
		Error   string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || got.PID == 0 || got.Port == 0 || got.Error == "" {
		t.Fatalf("status %d, %+v", resp.StatusCode, got)
	}
	if got.Socket == "" || got.DataDir == "" || got.Version == "" || got.Mode == "" || got.Count != 0 {
		t.Errorf("identity incomplete: %+v", got)
	}
}

// TestTooManyBucketsIsABadRequest: how many buckets a graph needs depends on
// the records found, so Validate can't refuse it; it is still the request's
// fault (pick a coarser bucket), so it answers 400, not 500.
func TestTooManyBucketsIsABadRequest(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	log := filepath.Join(t.TempDir(), "two.log")
	lines := `{"severity":"INFO","time":"2026-11-17T17:00:00Z","logging.googleapis.com/labels":{"schema":"app"},"message":"a"}
{"severity":"INFO","time":"2026-11-17T19:00:00Z","logging.googleapis.com/labels":{"schema":"app"},"message":"b"}
`
	if err := os.WriteFile(log, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	st := store.New(store.ModeHistorical)
	defer st.Close()
	if err := store.Preload(st, []string{log}, config.Input{}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(Options{Store: st, ConfigBase: t.TempDir()}))
	defer srv.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/api/query",
		strings.NewReader(`{"app":"*","source":"log","range":{"from":"all"},"view":"graph","bucket":"1s"}`))
	req.Header.Set("Origin", srv.URL)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(b), "coarser") {
		t.Fatalf("%d %s, want 400 asking for a coarser bucket", resp.StatusCode, b)
	}
}
