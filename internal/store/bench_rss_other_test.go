//go:build !windows

package store

import (
	"runtime"
	"syscall"
	"testing"
)

// peakRSS is the test process's peak resident set size in bytes. The
// engine's memory limit is SELECT current_setting('memory_limit').
func peakRSS() int64 {
	var ru syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	rss := int64(ru.Maxrss) // bytes on macOS, KiB on Linux
	if runtime.GOOS == "linux" {
		rss <<= 10
	}
	return rss
}

func logPeakRSS(t *testing.T) {
	t.Logf("peak RSS of the test process: %d MB", peakRSS()>>20)
}
