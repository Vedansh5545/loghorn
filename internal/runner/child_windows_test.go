//go:build windows

package runner

import (
	"bufio"
	"io"
	"strings"
	"syscall"
	"testing"
	"time"
)

func cmdExe(t *testing.T, line string) *Child {
	t.Helper()
	c, err := StartChild([]string{"cmd", "/c", line}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestWindowsExitStatus(t *testing.T) {
	c := cmdExe(t, "exit 3")
	io.Copy(io.Discard, c.Stdout())
	waitExit(t, c)
	if got := c.ExitStatus(); got != 3 {
		t.Errorf("status %d, want 3", got)
	}
}

// TestWindowsKillEndsTheTree: ping is cmd's child and holds the output pipe,
// so the pipe ends only if the kill reached it too.
func TestWindowsKillEndsTheTree(t *testing.T) {
	c := cmdExe(t, "echo ready & ping -n 60 127.0.0.1")
	br := bufio.NewReader(c.Stdout())
	if line, _ := br.ReadString('\n'); !strings.HasPrefix(line, "ready") {
		t.Fatalf("first line %q", line)
	}
	if err := c.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitExit(t, c)
	if got := c.ExitStatus(); got != killedStatus {
		t.Errorf("status %d, want %d", got, killedStatus)
	}
	done := make(chan struct{})
	go func() {
		io.Copy(io.Discard, br)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("output still open: the grandchild survived the kill")
	}
}

func TestWindowsCloseLeavesTheTreeRunning(t *testing.T) {
	c := cmdExe(t, "echo ready & ping -n 2 127.0.0.1 >nul & echo after")
	br := bufio.NewReader(c.Stdout())
	br.ReadString('\n')
	c.sys.close()
	rest, _ := io.ReadAll(br)
	if !strings.Contains(string(rest), "after") {
		t.Errorf("output after close = %q", rest)
	}
}

func waitExit(t *testing.T, c *Child) {
	t.Helper()
	select {
	case <-c.Exited():
	case <-time.After(10 * time.Second):
		t.Fatal("child did not exit")
	}
}
