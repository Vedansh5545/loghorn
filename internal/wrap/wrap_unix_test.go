//go:build !windows

package wrap

import (
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSIGWINCHWithoutTerminal(t *testing.T) {
	rec, _ := newRec(t)
	var out, errb lockedBuf
	sigs := make(chan os.Signal, 1)
	ch := runAsync(start(t, `sleep 0.2; exit 3`, true), Options{Recorder: rec, Stdout: &out, Stderr: &errb, Signals: sigs})
	sigs <- syscall.SIGWINCH
	if got := waitStatus(t, ch, 5*time.Second); got != 3 {
		t.Fatalf("status %d, want 3", got)
	}
}

func TestPTYPassThrough(t *testing.T) {
	rec, s := newRec(t)
	var out, errb lockedBuf
	Run(start(t, `printf 'x\ny\n'; echo e >&2`, true), Options{Recorder: rec, StripANSI: true, Stdout: &out, Stderr: &errb})
	got := strings.ReplaceAll(out.String(), "\r\n", "\n")
	if !strings.Contains(got, "x\ny\n") || !strings.Contains(got, "e\n") {
		t.Fatalf("stdout %q", out.String())
	}
	if errb.String() != "" {
		t.Fatalf("stderr %q, want empty under a pty", errb.String())
	}
	if recs := s.all(); !slices.Equal(recs, []string{"x", "y", "e"}) {
		t.Fatalf("sink %q", recs)
	}
}

// The Review Focus case: loghorn handles SIGINT through signal.Notify, so the
// child starts with the default disposition, not an inherited SIG_IGN.
func TestChildGetsDefaultSIGINT(t *testing.T) {
	sigs, stop := NotifySignals()
	defer stop()
	rec, _ := newRec(t)
	var out, errb lockedBuf
	ch := runAsync(start(t, `kill -INT $$; sleep 2; exit 0`, false), Options{Recorder: rec, Stdout: &out, Stderr: &errb, Signals: sigs})
	if got := waitStatus(t, ch, time.Second); got != 130 {
		t.Fatalf("status %d, want 130", got)
	}
}

func TestSIGTERMForwarded(t *testing.T) {
	rec, _ := newRec(t)
	var out, errb lockedBuf
	sigs := make(chan os.Signal, 1)
	ch := runAsync(start(t, `trap 'echo got; exit 7' TERM; echo ready; while :; do sleep 0.05; done`, false),
		Options{Recorder: rec, Stdout: &out, Stderr: &errb, Signals: sigs, Grace: 5 * time.Second})
	waitFor(t, &out, "ready")
	sigs <- syscall.SIGTERM
	if got := waitStatus(t, ch, 5*time.Second); got != 7 {
		t.Fatalf("status %d, want 7", got)
	}
	if !strings.Contains(out.String(), "got") {
		t.Fatalf("stdout %q lacks the trap's output", out.String())
	}
}

func TestSIGHUPForwarded(t *testing.T) {
	rec, _ := newRec(t)
	var out, errb lockedBuf
	sigs := make(chan os.Signal, 1)
	ch := runAsync(start(t, `trap 'exit 9' HUP; echo ready; while :; do sleep 0.05; done`, false),
		Options{Recorder: rec, Stdout: &out, Stderr: &errb, Signals: sigs})
	waitFor(t, &out, "ready")
	sigs <- syscall.SIGHUP
	if got := waitStatus(t, ch, 5*time.Second); got != 9 {
		t.Fatalf("status %d, want 9", got)
	}
}

// killedStatus is the exit status of a child that loghorn killed.
const killedStatus = 128 + int(syscall.SIGKILL)
