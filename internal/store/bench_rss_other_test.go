//go:build !windows

package store

import (
	"runtime"
	"syscall"
	"testing"
)

func logPeakRSS(t *testing.T) {
	var ru syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	rss := ru.Maxrss // bytes on macOS, KiB on Linux
	if runtime.GOOS == "linux" {
		rss <<= 10
	}
	t.Logf("peak RSS of the test process: %d MB", rss>>20)
}
