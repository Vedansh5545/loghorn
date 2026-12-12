package service

import (
	"os"
	"os/exec"
	"runtime"
)

// DefaultHost is the running machine: the user's home and uid, real
// launchctl or systemctl, and on Windows the user's registry.
func DefaultHost() (Host, error) {
	home, err := os.UserHomeDir()
	if err != nil && runtime.GOOS != "windows" {
		return Host{}, err
	}
	h := Host{
		GOOS: runtime.GOOS, Home: home, UID: os.Getuid(), Getenv: os.Getenv,
		Run: func(name string, args ...string) (string, error) {
			out, err := exec.Command(name, args...).CombinedOutput()
			return string(out), err
		},
	}
	addWindows(&h)
	return h, nil
}
