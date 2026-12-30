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
// all the same.
const defaultHTTPPort, defaultGRPCPort = 4318, 4317

var errInUse = errors.New("is in use")

// listen opens o's two ports on loopback. Each takes both protocols, and
// endpoint, for the command's variables, is the one o.GRPC calls for. When that
// one isn't free, or is 0, endpoint has a free port instead; the other is only for
// apps that send to it unasked, so nothing stands in for it. notes say what
// was not free.
func listen(o Options) (endpoint string, lns []net.Listener, notes []string, err error) {
	main, other := o.HTTPPort, o.GRPCPort
	if o.GRPC {
		main, other = other, main
	}
	for i, port := range []int{main, other} {
		if port == 0 || i == 1 && port == main {
			continue
		}
		ln, err := listenPort("127.0.0.1", port)
		if err != nil {
			notes = append(notes, fmt.Sprintf("port %d %v; an app that always sends there is not captured", port, err))
			continue
		}
		lns = append(lns, ln)
		if port == main {
			endpoint = "http://" + ln.Addr().String()
		}
		// For an app that takes localhost to be ::1. Without IPv6 there is
		// nothing to say.
		if ln, err = listenPort("::1", port); err == nil {
			lns = append(lns, ln)
		} else if errors.Is(err, errInUse) {
			notes = append(notes, fmt.Sprintf("port %d %v on [::1]; an app that always sends to localhost may not be captured", port, err))
		}
	}
	if endpoint == "" {
		ln, err := otlp.Listen()
		if err != nil {
			for _, ln := range lns {
				ln.Close()
			}
			return "", nil, nil, err
		}
		lns = append(lns, ln)
		endpoint = "http://" + ln.Addr().String()
		if main != 0 {
			notes = append(notes, "OTEL_EXPORTER_OTLP_ENDPOINT is "+endpoint+" instead")
		}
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
	if c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
		c.Close()
		return nil, errInUse
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("can't be used (%w)", err)
	}
	return ln, nil
}
