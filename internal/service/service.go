// Package service installs 'loghorn serve' as a per-user login service: a
// launchd agent on macOS, a systemd user unit on Linux and a Run entry in the
// user's registry on Windows. Each runs serve as the user who installed it
// and needs no administrator rights.
package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Spec is the serve a service runs.
type Spec struct {
	// Exe is the absolute path of the loghorn binary.
	Exe string
	// Args follow "serve": the flags install saw set by the environment
	// (-data, -socket), so the service finds the same folder and socket.
	Args []string
	// Env is passed to serve where the platform can carry it (launchd,
	// systemd): the XDG folders set when installing.
	Env map[string]string
}

// Host is what the platform code reaches outside the process; tests replace
// it.
type Host struct {
	GOOS string
	Home string
	UID  int
	// Getenv reads the installing environment (XDG_CONFIG_HOME, LOCALAPPDATA).
	Getenv func(string) string
	// Run runs a service manager command (launchctl, systemctl) and returns
	// its combined output.
	Run func(name string, args ...string) (string, error)
	// Registry is the user's Run key (Windows only).
	Registry Registry
	// Spawn starts exe with args and environment env (nil: this
	// process's) detached from this process, with no window (Windows only).
	Spawn func(exe string, args, env []string) error
	// SpawnEnv is the environment Start gives the serve it spawns (Windows);
	// nil passes this process's.
	SpawnEnv []string
	// WaitExit waits up to d for process pid to exit and reports whether it
	// did (Windows only: a stopped serve's files are free only then).
	WaitExit func(pid int, d time.Duration) bool
	// Kill ends process pid at once (Windows only): the last resort for a
	// serve too old to take a stop request.
	Kill func(pid int) error
}

// Registry reads and writes values of
// HKCU\Software\Microsoft\Windows\CurrentVersion\Run.
type Registry interface {
	Get(name string) (string, bool, error)
	Set(name, value string) error
	Delete(name string) error
}

// Result says what Install or Uninstall did, for the person who ran it.
type Result struct {
	// Path is the file or registry value written or removed.
	Path string
	// Log is where the service's serve writes its log ("" when not known).
	Log string
	// Notes are extra lines to print.
	Notes []string
}

// ErrNotInstalled is Uninstall's and Start's answer when there is no service.
var ErrNotInstalled = errors.New("the loghorn service isn't installed")

// ErrUnsupported is returned on a platform with no per-user service manager.
var ErrUnsupported = errors.New("loghorn can't install a login service on this platform")

// Install writes the service, enables it at login and starts it now,
// replacing (and first stopping) one installed before.
func Install(h Host, s Spec) (Result, error) {
	if s.Exe == "" {
		return Result{}, errors.New("no loghorn binary to run")
	}
	switch h.GOOS {
	case "darwin":
		return launchdInstall(h, s)
	case "linux":
		return systemdInstall(h, s)
	case "windows":
		return windowsInstall(h, s)
	}
	return Result{}, ErrUnsupported
}

// Uninstall stops the service and removes it. With nothing installed it
// returns ErrNotInstalled and changes nothing.
func Uninstall(h Host) (Result, error) {
	switch h.GOOS {
	case "darwin":
		return launchdUninstall(h)
	case "linux":
		return systemdUninstall(h)
	case "windows":
		return windowsUninstall(h)
	}
	return Result{}, ErrUnsupported
}

// Start starts the installed service now, if it isn't running.
func Start(h Host) error {
	switch h.GOOS {
	case "darwin":
		return launchdStart(h)
	case "linux":
		return systemdStart(h)
	case "windows":
		return windowsStart(h)
	}
	return ErrUnsupported
}

// ErrStopBySocket is Stop's answer on Windows, which has no service manager
// to stop serve: the caller asks the serve on the service's socket
// (ServeArgs) to stop.
var ErrStopBySocket = errors.New("on Windows, serve is stopped through its socket")

// Stop stops the service's serve now, leaving the service installed: the next
// login or Start runs it again. A service installed but not running is no
// error.
func Stop(h Host) error {
	switch h.GOOS {
	case "darwin":
		return launchdStop(h)
	case "linux":
		return systemdStop(h)
	case "windows":
		return ErrStopBySocket
	}
	return ErrUnsupported
}

// ServeArgs is what the installed service passes serve after "serve" (on
// Windows read back from the Run entry), for the caller to find its socket.
// Only Windows needs it; elsewhere it returns ErrUnsupported.
func ServeArgs(h Host) ([]string, error) {
	if h.GOOS != "windows" {
		return nil, ErrUnsupported
	}
	line, ok, err := h.Registry.Get(windowsRunValue)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotInstalled
	}
	_, args, err := windowsServeCommand(line)
	if err != nil {
		return nil, err
	}
	return args[1:], nil
}

// writeFile writes data to path through a temporary file in the same folder,
// creating the folder, so a failed write leaves the old file whole.
func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// exists reports whether path exists; an error other than not-exist counts
// as existing, so the caller goes on and reports the real error.
func exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, os.ErrNotExist)
}

// commandError words a failed service manager command with its output.
func commandError(err error, out string, name string, args ...string) error {
	out = strings.TrimSpace(out)
	cmd := strings.Join(append([]string{name}, args...), " ")
	if out == "" {
		return fmt.Errorf("%s: %w", cmd, err)
	}
	return fmt.Errorf("%s: %w: %s", cmd, err, out)
}

// run runs a service manager command and words its failure.
func (h Host) run(name string, args ...string) error {
	out, err := h.Run(name, args...)
	if err != nil {
		return commandError(err, out, name, args...)
	}
	return nil
}
