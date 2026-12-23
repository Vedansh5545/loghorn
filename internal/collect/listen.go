package collect

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/jimbeveridge/loghorn/internal/otlp"
)

// The ports an OpenTelemetry SDK sends to when it isn't told where: an app
// with a fixed address, or whose OTEL_* variables a tool dropped, is captured
// all the same. Tests set them to 0, any free port.
var httpPort, grpcPort = 4318, 4317

// listen opens httpPort and grpcPort on loopback. Each takes both protocols,
// and endpoint, for the command's variables, is the one grpc calls for. When
// that one isn't free, endpoint has a free port instead; the other is only for
// apps that send to it unasked, so nothing stands in for it. notes say what
// was not free.
func listen(grpc bool) (endpoint string, lns []net.Listener, notes []string, err error) {
	main, other := httpPort, grpcPort
	if grpc {
		main, other = other, main
	}
	ln, busy := listenPort("127.0.0.1", main)
	if busy != nil {
		if ln, err = otlp.Listen(); err != nil {
			return "", nil, nil, err
		}
		notes = append(notes, fmt.Sprintf("port %d %v; using %d, which OTEL_EXPORTER_OTLP_ENDPOINT says. An app that sends to %[1]d anyway is not captured",
			main, busy, ln.Addr().(*net.TCPAddr).Port))
	} else if v6, err := listenPort("::1", main); err == nil && main != 0 {
		lns = append(lns, v6)
	}
	endpoint = "http://" + ln.Addr().String()
	lns = append(lns, ln)
	if other == 0 {
		return endpoint, lns, notes, nil
	}
	if ln, busy = listenPort("127.0.0.1", other); busy != nil {
		return endpoint, lns, append(notes, fmt.Sprintf("port %d %v; an app that sends to it is not captured", other, busy)), nil
	}
	lns = append(lns, ln)
	if v6, err := listenPort("::1", other); err == nil {
		lns = append(lns, v6)
	}
	return endpoint, lns, notes, nil
}

// listenPort opens port on host. The error reads on from "port N".
//
// macOS lets a loopback address be bound under a listener on all interfaces
// (a Collector, a container's published port) and would take its traffic, so a
// port that answers counts as in use.
func listenPort(host string, port int) (net.Listener, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	if port != 0 {
		if c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
			c.Close()
			return nil, errors.New("is in use")
		}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("can't be used (%w)", err)
	}
	return ln, nil
}
