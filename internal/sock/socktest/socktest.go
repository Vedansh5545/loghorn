// Package socktest gives tests short folders for unix sockets.
package socktest

import (
	"os"
	"runtime"
	"testing"
)

// Base is where tests make socket folders: /tmp, since a macOS t.TempDir()
// path overflows sun_path (103 bytes); Windows has no /tmp, and its temp
// folder is short enough.
func Base() string {
	if runtime.GOOS == "windows" {
		return os.TempDir()
	}
	return "/tmp"
}

// Dir makes a new folder under Base, removed when the test ends.
func Dir(t testing.TB, prefix string) string {
	t.Helper()
	d, err := os.MkdirTemp(Base(), prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}
