package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

// TestStatusPrintsStorage runs status against a fake serve on the socket
// that answers /api/session and /api/storage.
func TestStatusPrintsStorage(t *testing.T) {
	e := newServeEnv(t)
	testenv.SetHome(t, e.home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("LOGHORN_DATA_DIR", e.data)
	t.Setenv("LOGHORN_SOCKET", e.socket)
	day := int(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC).Unix() / 86400)
	usage := duckstore.Usage{Bytes: 2254857830, Cap: 10 << 30, KeepDays: 60, Tags: []duckstore.TagUsage{
		{Tag: "app", Bytes: 2 << 30, Oldest: day - 5},
		{Tag: "test", Bytes: 1 << 20, Oldest: day, Capped: true},
	}}
	var mu sync.Mutex // guards usage and storage: the handler runs on serve's goroutine
	storage := true
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(sock.Session{PID: 7, Started: time.Now(), Version: "test",
			DataDir: e.data, Socket: e.socket, Port: 1, OTLPPort: 2})
	})
	mux.HandleFunc("GET /api/storage", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !storage {
			http.NotFound(w, nil)
			return
		}
		json.NewEncoder(w).Encode(usage)
	})
	l, err := sock.Listen(e.socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })

	out, errOut, code := dispatchIn(t, devNull(t), "status")
	if code != 0 {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
	want := "storage: 2.1 GiB of 10 GiB, 60 days\n  app: 2 GiB since 2026-11-28\n  test: 1 MiB since 2026-12-03 (cap)\n"
	if !strings.Contains(out, want) {
		t.Errorf("status output:\n%s\nwant it to hold:\n%s", out, want)
	}

	mu.Lock()
	usage.Cap = 0
	usage.Tags = nil
	mu.Unlock()
	if out, _, _ := dispatchIn(t, devNull(t), "status"); !strings.Contains(out, "storage: 2.1 GiB (no cap), 60 days\n") {
		t.Errorf("no cap: status output:\n%s", out)
	}

	mu.Lock()
	storage = false // a memory store, or a serve before /api/storage
	mu.Unlock()
	if out, _, _ := dispatchIn(t, devNull(t), "status"); strings.Contains(out, "storage:") {
		t.Errorf("no archive: status output:\n%s", out)
	}
}
