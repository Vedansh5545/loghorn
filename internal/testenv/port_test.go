package testenv

import (
	"net"
	"strconv"
	"testing"
)

// The system must not be able to hand out a returned port, and a test that
// asks for three gets three.
func TestFreePort(t *testing.T) {
	seen := map[int]bool{}
	for range 200 {
		p := FreePort(t)
		if p >= 32768 {
			t.Fatalf("port %d is in the ephemeral range", p)
		}
		if seen[p] {
			t.Fatalf("port %d returned twice", p)
		}
		seen[p] = true
	}
}

func TestFreePortSkipsBusy(t *testing.T) {
	next := firstPort + int((nextPort.Load()+1)%portCount)
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(next)))
	if err != nil {
		t.Skipf("port %d is taken already", next)
	}
	defer ln.Close()
	if p := FreePort(t); p == next {
		t.Fatalf("returned the busy port %d", p)
	}
}
