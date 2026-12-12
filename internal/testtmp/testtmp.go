// Package testtmp gives tests a short temporary root for folders that hold a
// Unix socket.
package testtmp

import (
	"os"
	"runtime"
)

// Root is where a test makes a folder for a Unix socket: "/tmp", because
// macOS's t.TempDir() paths overflow sun_path (103 bytes). Windows has no
// "/tmp", so there it is the system's temp folder, which is short on the
// GitHub runners.
func Root() string {
	if runtime.GOOS == "windows" {
		return os.TempDir()
	}
	return "/tmp"
}
