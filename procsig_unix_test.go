//go:build !windows

package main

import (
	"github.com/creack/pty"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

// inGroup readies cmd for interrupt; nothing to do on Unix.
func inGroup(*exec.Cmd) {}

// interrupt is Ctrl-C: SIGINT.
func interrupt(cmd *exec.Cmd) error { return cmd.Process.Signal(syscall.SIGINT) }

// terminate is SIGTERM. End an import child with it, not Kill, which leaks
// /tmp/loghorn-*.sock; then assert the socket is gone.
func terminate(cmd *exec.Cmd) error { return cmd.Process.Signal(syscall.SIGTERM) }

// ttyStdin gives a command a terminal on stdin.
func ttyStdin(t *testing.T) *os.File {
	t.Helper()
	ptmx, pts, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ptmx.Close(); pts.Close() })
	return pts
}
