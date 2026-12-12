//go:build !windows

package wrap

import (
	"os"
	"syscall"
)

// resizeSignals are the signals that say the terminal's window size changed.
var resizeSignals = []os.Signal{syscall.SIGWINCH}
