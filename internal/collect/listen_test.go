package collect

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
)

// freePorts returns two ports that are free on 127.0.0.1.
func freePorts(t *testing.T) (http, grpc int) {
	t.Helper()
	a, b := occupy(t, "127.0.0.1", 0), occupy(t, "127.0.0.1", 0)
	defer a.Close()
	defer b.Close()
	return a.Addr().(*net.TCPAddr).Port, b.Addr().(*net.TCPAddr).Port
}

func occupy(t *testing.T, host string, port int) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

// An app with collect's addresses in its code is captured, on either port.
func TestRunFixedAddress(t *testing.T) {
	httpPort, grpcPort := freePorts(t)
	cleanEnv(t, "fixed")
	urls := []string{fmt.Sprintf("http://127.0.0.1:%d", httpPort), fmt.Sprintf("http://localhost:%d", grpcPort)}
	if ln, err := net.Listen("tcp", "[::1]:0"); err == nil {
		ln.Close()
		urls = append(urls, fmt.Sprintf("http://[::1]:%d", httpPort))
	}
	t.Setenv(markVar, strings.Join(urls, " "))
	dir := t.TempDir()
	status, stderr := runOn(t, httpPort, grpcPort, dir)
	if status != 0 {
		t.Fatalf("status = %d; stderr:\n%s", status, stderr)
	}
	if s := readSummary(t, dir); s.LogRecords != len(urls) {
		t.Errorf("%d log records, want %d", s.LogRecords, len(urls))
	}
	if strings.Contains(stderr, "loghorn: port ") {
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
		{"HTTP, its port taken", false, true, false, 2},
		{"gRPC, its port taken", true, false, true, 2},
		{"HTTP, the other taken", false, false, true, 1},
		{"HTTP, both taken", false, true, true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpPort, grpcPort := freePorts(t)
			if tc.httpBusy {
				occupy(t, "127.0.0.1", httpPort)
			}
			if tc.grpcBusy {
				occupy(t, "127.0.0.1", grpcPort)
			}
			endpoint, lns, notes, err := listen(Options{GRPC: tc.grpc, HTTPPort: httpPort, GRPCPort: grpcPort})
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

// With only ::1 taken the endpoint stands, and a note says what may be lost.
func TestListenIPv6Taken(t *testing.T) {
	httpPort, grpcPort := freePorts(t)
	if ln, err := net.Listen("tcp", "[::1]:0"); err != nil {
		t.Skip("no IPv6 loopback")
	} else {
		ln.Close()
	}
	occupy(t, "::1", httpPort)
	endpoint, lns, notes, err := listen(Options{HTTPPort: httpPort, GRPCPort: grpcPort})
	if err != nil {
		t.Fatal(err)
	}
	for _, ln := range lns {
		defer ln.Close()
	}
	if want := fmt.Sprintf("http://127.0.0.1:%d", httpPort); endpoint != want {
		t.Errorf("endpoint = %s, want %s", endpoint, want)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "[::1]") {
		t.Errorf("notes = %q, want one about [::1]", notes)
	}
}

// 0 asks for a free port without a word, and leaves the other alone. One port
// for both is opened once.
func TestListenChosenPorts(t *testing.T) {
	_, grpcPort := freePorts(t)
	for _, o := range []Options{{}, {GRPCPort: grpcPort}, {HTTPPort: grpcPort, GRPCPort: grpcPort}} {
		endpoint, lns, notes, err := listen(o)
		if err != nil {
			t.Fatal(err)
		}
		for _, ln := range lns {
			ln.Close()
		}
		fixed := fmt.Sprintf("http://127.0.0.1:%d", grpcPort)
		if len(notes) != 0 || (endpoint == fixed) != (o.HTTPPort != 0) {
			t.Errorf("listen(%+v): endpoint %s, notes %q", o, endpoint, notes)
		}
	}
}

func TestRunPortsTaken(t *testing.T) {
	httpPort, grpcPort := freePorts(t)
	occupy(t, "127.0.0.1", httpPort)
	occupy(t, "127.0.0.1", grpcPort)
	cleanEnv(t, "sdk")
	dir := t.TempDir()
	status, stderr := runOn(t, httpPort, grpcPort, dir)
	if s := readSummary(t, dir); status != 0 || s.LogRecords != 1 || s.Spans != 1 {
		t.Errorf("status %d, %d log records and %d spans, want 0, 1 and 1", status, s.LogRecords, s.Spans)
	}
	if want := fmt.Sprintf("port %d is in use", httpPort); !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderr)
	}
}
