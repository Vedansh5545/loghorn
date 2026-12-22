package shipper

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/sock"
)

// importServer serves h on a unix socket under /tmp (short enough for
// macOS's sun_path; Windows has no /tmp, so its temp dir there) and returns
// its path.
func importServer(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	base := "/tmp"
	if runtime.GOOS == "windows" {
		base = ""
	}
	dir, err := os.MkdirTemp(base, "lhimp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return path
}

func TestImportStreamsHeaderThenLines(t *testing.T) {
	var got []string
	path := importServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != sock.ImportPath {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		sc := bufio.NewScanner(r.Body)
		for sc.Scan() {
			got = append(got, sc.Text())
		}
		w.Write([]byte(`{"records":1,"spans":1,"skipped":0}`))
	})
	s, err := Import(path, sock.ImportHeader{App: "a", RunID: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Line([]byte("a")); err != nil {
		t.Fatal(err)
	}
	if err := s.Span([]byte(`{"name":"x"}`)); err != nil {
		t.Fatal(err)
	}
	res, err := s.Close()
	if err != nil {
		t.Fatal(err)
	}
	if res.Records != 1 || res.Spans != 1 || res.Skipped != 0 {
		t.Errorf("result %+v", res)
	}
	want := []string{`{"app":"a","run_id":"r1"}`, `{"line":"a"}`, `{"span":{"name":"x"}}`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("body lines %q, want %q", got, want)
	}
}

func TestImportBlocksUntilRead(t *testing.T) {
	var n int
	path := importServer(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		b, _ := io.ReadAll(r.Body)
		n = len(b)
		w.Write([]byte(`{"records":1}`))
	})
	s, err := Import(path, sock.ImportHeader{App: "a"})
	if err != nil {
		t.Fatal(err)
	}
	big := []byte(strings.Repeat("x", 1<<20))
	if err := s.Line(big); err != nil {
		t.Fatal(err)
	}
	res, err := s.Close()
	if err != nil {
		t.Fatal(err)
	}
	if res.Records != 1 || n < 1<<20 {
		t.Errorf("records %d, server read %d bytes", res.Records, n)
	}
}

func TestImportServerError(t *testing.T) {
	path := importServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "store is in memory only", http.StatusServiceUnavailable)
	})
	s, err := Import(path, sock.ImportHeader{App: "a"})
	if err != nil {
		t.Fatal(err)
	}
	// The refusal may reach a Line before Close; either way Close reports it.
	_ = s.Line([]byte("a"))
	_, err = s.Close()
	if err == nil || !strings.Contains(err.Error(), "store is in memory only") {
		t.Fatalf("Close error %v", err)
	}
}

func TestImportBrokenConnection(t *testing.T) {
	path := importServer(t, func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 16)
		r.Body.Read(buf)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	})
	s, err := Import(path, sock.ImportHeader{App: "a"})
	if err != nil {
		t.Fatal(err)
	}
	var lineErr error
	for i := 0; i < 1000 && lineErr == nil; i++ {
		lineErr = s.Line([]byte(strings.Repeat("x", 1024)))
		time.Sleep(time.Millisecond)
	}
	_, closeErr := s.Close()
	if lineErr == nil && closeErr == nil {
		t.Fatal("a broken connection returned no error")
	}
}
