package collect

import (
	"fmt"
	"net"
	"strings"
	"testing"
)

// usePorts makes collect's default ports two that are free on 127.0.0.1.
func usePorts(t *testing.T) {
	t.Helper()
	oldHTTP, oldGRPC := httpPort, grpcPort
	t.Cleanup(func() { httpPort, grpcPort = oldHTTP, oldGRPC })
	a, b := occupy(t, 0), occupy(t, 0)
	httpPort, grpcPort = a.Addr().(*net.TCPAddr).Port, b.Addr().(*net.TCPAddr).Port
	a.Close()
	b.Close()
}

func occupy(t *testing.T, port int) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

// An app with OpenTelemetry's own addresses in its code is captured, on
// either port.
func TestRunDefaultPorts(t *testing.T) {
	usePorts(t)
	cleanEnv(t, "fixed")
	urls := []string{fmt.Sprintf("http://127.0.0.1:%d", httpPort), fmt.Sprintf("http://localhost:%d", grpcPort)}
	if ln, err := net.Listen("tcp", "[::1]:0"); err == nil {
		ln.Close()
		urls = append(urls, fmt.Sprintf("http://[::1]:%d", httpPort))
	}
	t.Setenv(markVar, strings.Join(urls, " "))
	dir := t.TempDir()
	status, stderr := run(t, dir)
	if status != 0 {
		t.Fatalf("status = %d; stderr:\n%s", status, stderr)
	}
	if s := readSummary(t, dir); s.LogRecords != len(urls) {
		t.Errorf("%d log records, want %d", s.LogRecords, len(urls))
	}
	if strings.Contains(stderr, "port") {
		t.Errorf("stderr speaks of ports with both free:\n%s", stderr)
	}
}

// The command's endpoint is the default port of its protocol, or a free one.
func TestListenEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name               string
		grpc               bool
		httpBusy, grpcBusy bool
		notes              int
	}{
		{"HTTP", false, false, false, 0},
		{"gRPC", true, false, false, 0},
		{"HTTP, its port taken", false, true, false, 1},
		{"gRPC, its port taken", true, false, true, 1},
		{"HTTP, the other taken", false, false, true, 1},
		{"HTTP, both taken", false, true, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usePorts(t)
			if tc.httpBusy {
				occupy(t, httpPort)
			}
			if tc.grpcBusy {
				occupy(t, grpcPort)
			}
			endpoint, lns, notes, err := listen(tc.grpc)
			if err != nil {
				t.Fatal(err)
			}
			for _, ln := range lns {
				defer ln.Close()
			}
			port, busy := httpPort, tc.httpBusy
			if tc.grpc {
				port, busy = grpcPort, tc.grpcBusy
			}
			def := fmt.Sprintf("http://127.0.0.1:%d", port)
			if (endpoint == def) == busy {
				t.Errorf("endpoint %s, with %s taken: %v", endpoint, def, busy)
			}
			if len(notes) != tc.notes {
				t.Errorf("notes = %q, want %d", notes, tc.notes)
			}
		})
	}
}

func TestRunPortsTaken(t *testing.T) {
	usePorts(t)
	occupy(t, httpPort)
	occupy(t, grpcPort)
	cleanEnv(t, "sdk")
	dir := t.TempDir()
	status, stderr := run(t, dir)
	if s := readSummary(t, dir); status != 0 || s.LogRecords != 1 || s.Spans != 1 {
		t.Errorf("status %d, %d log records and %d spans, want 0, 1 and 1", status, s.LogRecords, s.Spans)
	}
	if want := fmt.Sprintf("port %d is in use", httpPort); !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderr)
	}
}
