//go:build !windows

package runner

import (
	"bufio"
	"strings"
	"syscall"
	"testing"

	"github.com/creack/pty"
)

func TestPTYIsATerminal(t *testing.T) {
	c := sh(t, "test -t 1 && echo tty1; test -t 2 && echo tty2 >&2", Options{PTY: true})
	if c.Stderr() != nil {
		t.Error("Stderr() should be nil in PTY mode")
	}
	got := readAll(t, c.Stdout()) // io.ReadAll fails the test on any non-EOF error
	if !strings.Contains(got, "tty1") || !strings.Contains(got, "tty2") {
		t.Errorf("output = %q", got)
	}
}

func TestSameProcessGroup(t *testing.T) {
	c := sh(t, "sleep 5", Options{})
	defer c.Signal(syscall.SIGKILL)
	pg, err := syscall.Getpgid(c.Pid())
	if err != nil {
		t.Fatal(err)
	}
	if pg != syscall.Getpgrp() {
		t.Errorf("child pgid %d, loghorn pgid %d", pg, syscall.Getpgrp())
	}
}

func TestSignalReachesChild(t *testing.T) {
	c := sh(t, "trap 'echo got; exit 7' TERM; echo ready; while :; do sleep 0.05; done", Options{})
	br := bufio.NewReader(c.Stdout())
	if line, _ := br.ReadString('\n'); line != "ready\n" {
		t.Fatalf("first line %q", line)
	}
	if err := c.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, br); !strings.Contains(got, "got") {
		t.Errorf("output = %q", got)
	}
	wait(t, c)
	if c.ExitStatus() != 7 {
		t.Errorf("status %d", c.ExitStatus())
	}
	if err := c.Signal(syscall.SIGTERM); err != nil {
		t.Errorf("Signal after exit = %v", err)
	}
}

func TestInheritSize(t *testing.T) {
	m, s, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	defer s.Close()
	if err := pty.Setsize(m, &pty.Winsize{Rows: 40, Cols: 100}); err != nil {
		t.Fatal(err)
	}
	c := sh(t, "sleep 0.2; stty size <&1", Options{PTY: true})
	if err := c.InheritSize(s); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, c.Stdout()); !strings.Contains(got, "40 100") {
		t.Errorf("output = %q", got)
	}
}
