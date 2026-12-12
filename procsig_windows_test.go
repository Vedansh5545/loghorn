//go:build windows

package main

import (
	"os"
	"os/exec"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

// inGroup starts cmd in a process group of its own, so interrupt can send it
// Ctrl-Break without reaching the test. Call it before Start.
func inGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP
}

// interrupt sends Ctrl-Break to cmd's group, which Go delivers as
// os.Interrupt: Windows' Ctrl-C for a process started by inGroup.
func interrupt(cmd *exec.Cmd) error {
	return windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(cmd.Process.Pid))
}

// terminate is interrupt: Windows has no SIGTERM to send.
func terminate(cmd *exec.Cmd) error { return interrupt(cmd) }

// ttyStdin gives a command a terminal on stdin: the test's console (Windows
// has no pty). A test run with no console is skipped.
func ttyStdin(t *testing.T) *os.File {
	t.Helper()
	f, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no console to give the command: %v", err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}
