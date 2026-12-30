package testenv

import (
	"math/rand/v2"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
)

// FreePort's range lies below the ephemeral ports (from 32768 on Linux, 49152
// on macOS and Windows).
const (
	firstPort = 20000
	portCount = 10000
)

// nextPort starts at random, so test binaries that run at once try different
// ports.
var nextPort = func() *atomic.Uint32 {
	var n atomic.Uint32
	n.Store(rand.Uint32N(portCount))
	return &n
}()

// FreePort returns a port that is free on 127.0.0.1, for a test that must name
// a port before the program under test binds it. A port from Listen(":0")
// won't do: once closed, the system may hand it to any other listener or
// outgoing connection before the program binds it. No port is returned twice
// in a test binary.
func FreePort(t testing.TB) int {
	t.Helper()
	for range portCount {
		port := firstPort + int(nextPort.Add(1)%portCount)
		ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			continue
		}
		ln.Close()
		return port
	}
	t.Fatalf("no free port in %d-%d", firstPort, firstPort+portCount-1)
	return 0
}
