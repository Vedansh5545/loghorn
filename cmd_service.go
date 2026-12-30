package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/datadir"
	"github.com/jimbeveridge/loghorn/internal/service"
	"github.com/jimbeveridge/loghorn/internal/sock"
)

const serviceUsage = `Usage: loghorn service install|uninstall|start|stop

Run 'loghorn serve' in the background as you, from login on, with no
administrator rights:
  macOS    a launchd agent (~/Library/LaunchAgents); log in ~/Library/Logs/loghorn
  Linux    a systemd user unit (~/.config/systemd/user); log in the user journal
  Windows  a Run entry in your registry (HKCU); log in %LOCALAPPDATA%\loghorn\logs

  install    install the service and start it; again to update it (a new
             binary, or LOGHORN_DATA_DIR or LOGHORN_SOCKET changed)
  uninstall  stop the service and remove it
  start      start the installed service now (on Windows, what login runs)
  stop       stop the service's serve now; login or start runs it again (on
             Windows, it stops the serve answering on the service's socket)

install records this loghorn binary's path, and LOGHORN_DATA_DIR,
LOGHORN_SOCKET, XDG_CONFIG_HOME and XDG_STATE_HOME when set. Like serve, it
refuses to run from an AI coding agent's shell; the others don't.
While a serve you started by hand holds the data folder, the service's serve
retries (every 10 s on macOS, 5 s on Linux) and takes over when it stops.
`

// serviceHost is the machine the service command changes; tests replace it.
var serviceHost = service.DefaultHost

// serviceWait is how long install and start wait for serve to answer.
var serviceWait = 10 * time.Second

// serviceExe finds the binary the service runs; tests replace it.
var serviceExe = os.Executable

func cmdService(args []string, env cliEnv) int {
	var pos []string
	if len(args) > 0 && args[0] == "start" {
		// On Windows the Run entry records serve's flags after "start"
		// (service.Start reads them back from the registry): not ours.
		pos = args[:1]
	} else {
		fs := newFlagSet("service", serviceUsage, env)
		p, code, ok := parseCmd(fs, args, true)
		if !ok {
			return code
		}
		pos = p
	}
	if len(pos) == 1 && pos[0] == "all" {
		return printHelp([]string{"service"}, false, env)
	}
	if len(pos) != 1 {
		return usageError(env, "service takes one of install, uninstall, start, stop; run 'loghorn help service'")
	}
	switch pos[0] {
	case "install":
		// install adds a login item: kept for people, as serve is.
		if v := runningUnderAgent(); v != "" {
			fmt.Fprint(env.stderr, agentServeMessage("loghorn service install: not installing", v,
				"Run 'loghorn service install' yourself in a terminal."))
			return 2
		}
	case "start", "uninstall", "stop":
		// start hands serve to the service manager (or on Windows starts it
		// detached, as the service's), so it outlives no agent's shell.
	default:
		return usageError(env, "unknown service command %q; it takes install, uninstall, start or stop", pos[0])
	}
	h, err := serviceHost()
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn service:", err)
		return 1
	}
	// The serve Start spawns (Windows) is the service's, not the shell's:
	// without the agent variables, or it refuses to start.
	h.SpawnEnv = withoutAgentVars(os.Environ())
	switch pos[0] {
	case "install":
		return serviceInstall(h, env)
	case "uninstall":
		return serviceUninstall(h, env)
	case "stop":
		return serviceStop(h, env)
	}
	return serviceStart(h, env, socketIn(args[1:]))
}

// socketIn is the -socket a serve command line carries (the service's
// spec, or the Run entry's flags after 'service start'), else the default.
func socketIn(args []string) string {
	for i, a := range args {
		name := strings.TrimLeft(a, "-")
		if !strings.HasPrefix(a, "-") {
			continue
		}
		if name == "socket" && i+1 < len(args) {
			return args[i+1]
		}
		if v, ok := strings.CutPrefix(name, "socket="); ok {
			return v
		}
	}
	return sock.DefaultPath()
}

// stableExe is exe by a path that outlives an upgrade. Homebrew installs in
// <prefix>/Cellar/loghorn/<version>/bin, which os.Executable names on Linux
// (it follows <prefix>/bin's link) and brew upgrade deletes;
// <prefix>/opt/loghorn links to the current version.
func stableExe(exe string) string {
	keg := filepath.Dir(filepath.Dir(exe))
	rack := filepath.Dir(keg)
	cellar := filepath.Dir(rack)
	if filepath.Base(cellar) != "Cellar" {
		return exe
	}
	opt := filepath.Join(filepath.Dir(cellar), "opt", filepath.Base(rack), "bin", filepath.Base(exe))
	a, errA := os.Stat(exe)
	b, errB := os.Stat(opt)
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		return exe
	}
	return opt
}

// serviceSpec is the serve the service runs: this binary, with the
// environment's data folder, socket and XDG folders made explicit, since a
// service doesn't start from the user's shell.
func serviceSpec(goos string) (service.Spec, error) {
	exe, err := serviceExe()
	if err != nil {
		return service.Spec{}, fmt.Errorf("finding loghorn's own path: %w", err)
	}
	if strings.Contains(exe, "go-build") {
		return service.Spec{}, fmt.Errorf("%s is a temporary build ('go run'); install from a built loghorn", exe)
	}
	s := service.Spec{Exe: stableExe(exe), Env: map[string]string{}}
	if d := os.Getenv(datadir.EnvVar); d != "" {
		if d, err = filepath.Abs(d); err != nil {
			return service.Spec{}, err
		}
		s.Args = append(s.Args, "-data", d)
	}
	if p := os.Getenv(sock.EnvVar); p != "" {
		if p, err = filepath.Abs(p); err != nil {
			return service.Spec{}, err
		}
		s.Args = append(s.Args, "-socket", p)
	}
	if goos != "windows" {
		for _, k := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME"} {
			if v := os.Getenv(k); v != "" {
				s.Env[k] = v
			}
		}
	}
	return s, nil
}

func serviceInstall(h service.Host, env cliEnv) int {
	spec, err := serviceSpec(h.GOOS)
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn service install:", err)
		return 1
	}
	path := socketIn(spec.Args)
	before, _ := sock.Probe(path)
	res, err := service.Install(h, spec)
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn service install:", err)
		return 1
	}
	fmt.Fprintln(env.stdout, "loghorn service install: installed "+res.Path)
	if res.Log != "" {
		fmt.Fprintln(env.stdout, "serve's log: "+res.Log)
	}
	for _, n := range res.Notes {
		fmt.Fprintln(env.stdout, n)
	}
	if h.GOOS == "windows" {
		// The Run key starts nothing now: start it here, unless a serve
		// already holds the socket.
		if before.PID != 0 {
			fmt.Fprintf(env.stdout, "serve is already running (pid %d); the service starts it at your next login\n", before.PID)
			return 0
		}
		if err := service.Start(h); err != nil {
			fmt.Fprintln(env.stderr, "loghorn service install: starting serve:", err)
			return 1
		}
	}
	return reportStarted(env, path, before.PID)
}

// reportStarted waits for a serve other than pid old to answer and says
// where it is. A serve with pid old still answering (one started by hand) is
// told apart: the service's keeps retrying until it stops.
func reportStarted(env cliEnv, path string, old int) int {
	deadline := time.Now().Add(serviceWait)
	var s sock.Session
	for {
		var err error
		s, err = sock.Probe(path)
		if err == nil && s.PID != old {
			fmt.Fprintf(env.stdout, "serve is running (pid %d): %s\n", s.PID, s.WebURL())
			return 0
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if s.PID != 0 && s.PID == old {
		fmt.Fprintf(env.stdout, "another serve (pid %d) still holds %s; the service's serve starts once it stops\n", old, path)
		return 0
	}
	fmt.Fprintf(env.stdout, "serve hasn't answered on %s yet; it may still be opening the store, or see its log\n", path)
	return 0
}

func serviceUninstall(h service.Host, env cliEnv) int {
	// Windows: the Run entry names the socket; read it before it goes.
	var args []string
	if h.GOOS == "windows" {
		args, _ = service.ServeArgs(h)
	}
	res, err := service.Uninstall(h)
	if errors.Is(err, service.ErrNotInstalled) {
		fmt.Fprintln(env.stdout, "loghorn service uninstall: the service isn't installed")
		if h.GOOS == "windows" {
			if s, err := sock.Probe(sock.DefaultPath()); err == nil && !s.OneShot {
				fmt.Fprintf(env.stdout, "serve (pid %d) is still running; 'loghorn service stop' stops it\n", s.PID)
			}
		}
		return 0
	}
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn service uninstall:", err)
		return 1
	}
	fmt.Fprintln(env.stdout, "loghorn service uninstall: removed "+res.Path)
	if h.GOOS == "windows" {
		// No service manager stopped serve: ask it to.
		return stopBySocket(h, env, "loghorn service uninstall", socketIn(args))
	}
	return 0
}

// serviceStopWait is how long stop waits for a Windows serve to exit after
// taking the request: it drains OTLP and checkpoints the store first.
var serviceStopWait = 30 * time.Second

func serviceStop(h service.Host, env cliEnv) int {
	const what = "loghorn service stop"
	err := service.Stop(h)
	switch {
	case errors.Is(err, service.ErrStopBySocket):
		// Stop the serve on the service's socket, or on the default one when
		// no service is installed: an installer stops a serve run by hand
		// from the files it replaces, too.
		args, err := service.ServeArgs(h)
		if err != nil && !errors.Is(err, service.ErrNotInstalled) {
			fmt.Fprintln(env.stderr, what+":", err)
			return 1
		}
		return stopBySocket(h, env, what, socketIn(args))
	case errors.Is(err, service.ErrNotInstalled):
		fmt.Fprintln(env.stdout, what+": the service isn't installed")
		return 0
	case err != nil:
		fmt.Fprintln(env.stderr, what+":", err)
		return 1
	}
	fmt.Fprintln(env.stdout, what+": stopped serve; your next login or 'loghorn service start' runs it again")
	return 0
}

// stopBySocket asks the serve on path to stop and waits for its process to
// exit, so its files (and the binary) are free when it returns 0.
func stopBySocket(h service.Host, env cliEnv, what, path string) int {
	s, err := sock.Probe(path)
	if errors.Is(err, sock.ErrNotRunning) {
		fmt.Fprintln(env.stdout, what+": serve isn't running")
		return 0
	}
	if err != nil {
		fmt.Fprintln(env.stderr, what+":", err)
		return 1
	}
	ended := false
	if err := sock.RequestStop(path); err != nil {
		// A serve from before the stop request (an older loghorn) can only
		// be ended: DuckDB replays its log at the next open.
		if !errors.Is(err, sock.ErrStopUnsupported) || h.Kill == nil {
			fmt.Fprintln(env.stderr, what+":", err)
			return 1
		}
		if err := h.Kill(s.PID); err != nil {
			fmt.Fprintf(env.stderr, "%s: serve (pid %d) is too old to take a stop, and ending it failed: %v\n", what, s.PID, err)
			return 1
		}
		ended = true
	}
	if h.WaitExit != nil && !h.WaitExit(s.PID, serviceStopWait) {
		fmt.Fprintf(env.stderr, "%s: serve (pid %d) took the stop but is still closing after %s; see its log\n", what, s.PID, serviceStopWait)
		return 1
	}
	if ended {
		fmt.Fprintf(env.stdout, "%s: ended serve (pid %d), which was too old to take a stop\n", what, s.PID)
		return 0
	}
	fmt.Fprintf(env.stdout, "%s: stopped serve (pid %d)\n", what, s.PID)
	return 0
}

func serviceStart(h service.Host, env cliEnv, path string) int {
	before, _ := sock.Probe(path)
	if before.PID != 0 {
		fmt.Fprintf(env.stdout, "loghorn service start: serve is already running (pid %d): %s\n", before.PID, before.WebURL())
		return 0
	}
	err := service.Start(h)
	if errors.Is(err, service.ErrNotInstalled) {
		fmt.Fprintln(env.stderr, "loghorn service start: the service isn't installed; run 'loghorn service install'")
		return 1
	}
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn service start:", err)
		return 1
	}
	return reportStarted(env, path, 0)
}
