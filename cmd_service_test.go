package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/service"
	"github.com/jimbeveridge/loghorn/internal/sock"
)

type fakeRun struct{ m map[string]string }

func (r fakeRun) Get(n string) (string, bool, error) { v, ok := r.m[n]; return v, ok, nil }
func (r fakeRun) Set(n, v string) error              { r.m[n] = v; return nil }
func (r fakeRun) Delete(n string) error              { delete(r.m, n); return nil }

// fakeService points the service command at a fake machine of goos: a temp
// home, no real launchctl or systemctl, a socket nothing answers on.
func fakeService(t *testing.T, goos string) (*[]string, *[][]string) {
	t.Helper()
	for _, kv := range noAgent {
		k, _, _ := strings.Cut(kv, "=")
		t.Setenv(k, "")
	}
	t.Setenv("LOGHORN_SOCKET", noSocket())
	t.Setenv("LOGHORN_DATA_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	home := t.TempDir()
	var cmds []string
	var spawned [][]string
	loaded := false
	reg := fakeRun{m: map[string]string{}}
	oldHost, oldWait, oldExe := serviceHost, serviceWait, serviceExe
	t.Cleanup(func() { serviceHost, serviceWait, serviceExe = oldHost, oldWait, oldExe })
	serviceWait = 0
	serviceExe = func() (string, error) { return "/usr/local/bin/loghorn", nil }
	serviceHost = func() (service.Host, error) {
		return service.Host{
			GOOS: goos, Home: home, UID: 501,
			Getenv: func(k string) string {
				if k == "LOCALAPPDATA" {
					return filepath.Join(home, "AppData", "Local")
				}
				return ""
			},
			Run: func(name string, args ...string) (string, error) {
				line := strings.Join(append([]string{name}, args...), " ")
				cmds = append(cmds, line)
				switch {
				case strings.HasPrefix(line, "launchctl print") && !loaded:
					return "", os.ErrNotExist
				case strings.HasPrefix(line, "launchctl bootstrap"):
					loaded = true
				case strings.HasPrefix(line, "launchctl bootout"):
					loaded = false
				}
				return "", nil
			},
			Registry: reg,
			Spawn: func(exe string, args, env []string) error {
				lastSpawnEnv = env
				spawned = append(spawned, append([]string{exe}, args...))
				return nil
			},
			WaitExit: func(pid int, d time.Duration) bool { return !serveHangs },
			Kill: func(pid int) error {
				killed = append(killed, pid)
				return nil
			},
		}, nil
	}
	return &cmds, &spawned
}

// serveHangs makes the fake's WaitExit report a serve that never exits.
var serveHangs bool

// killed lists the pids the fake's Kill ended.
var killed []int

func runSvc(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := cmdService(args, cliEnv{stdout: &out, stderr: &errb})
	return code, out.String(), errb.String()
}

// lastSpawnEnv is the environment of the fake's last spawn.
var lastSpawnEnv []string

// install adds a login item, so it is kept for people; start and uninstall
// work under an agent, and the serve start spawns carries no agent marks.
func TestServiceUnderAgent(t *testing.T) {
	cmds, spawned := fakeService(t, "windows")
	if code, _, errs := runSvc("install"); code != 0 {
		t.Fatalf("install: %d %q", code, errs)
	}
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("AI_AGENT", "x")
	n := len(*cmds)
	if code, _, errs := runSvc("install"); code != 2 || !strings.Contains(errs, "not installing") {
		t.Fatalf("install under agent: code %d, stderr %q", code, errs)
	}
	if len(*cmds) != n {
		t.Fatalf("ran %q", (*cmds)[n:])
	}
	if code, _, errs := runSvc("start"); code != 0 || len(*spawned) != 2 {
		t.Fatalf("start: %d %q, spawned %q", code, errs, *spawned)
	}
	if lastSpawnEnv == nil || slices.ContainsFunc(lastSpawnEnv, func(kv string) bool {
		return strings.HasPrefix(kv, "CLAUDECODE=") || strings.HasPrefix(kv, "AI_AGENT=")
	}) || !slices.ContainsFunc(lastSpawnEnv, func(kv string) bool { return strings.HasPrefix(kv, "LOGHORN_SOCKET=") }) {
		t.Fatalf("spawn env %q", lastSpawnEnv)
	}
	if code, out, _ := runSvc("uninstall"); code != 0 || !strings.Contains(out, "removed") {
		t.Fatalf("uninstall: %d %q", code, out)
	}
}

func TestServiceUsage(t *testing.T) {
	fakeService(t, "darwin")
	for _, args := range [][]string{nil, {"bogus"}, {"install", "extra"}} {
		if code, _, _ := runSvc(args...); code != 2 {
			t.Errorf("%q: code %d", args, code)
		}
	}
	code, out, _ := runSvc("-h")
	if code != 0 || !strings.Contains(out, "loghorn service install|uninstall|start|stop") {
		t.Fatalf("help: %d %q", code, out)
	}
}

func TestServiceInstallDarwin(t *testing.T) {
	cmds, _ := fakeService(t, "darwin")
	data := t.TempDir()
	t.Setenv("LOGHORN_DATA_DIR", data)
	t.Setenv("XDG_CONFIG_HOME", "/my/cfg")
	code, out, errs := runSvc("install")
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if !strings.Contains(out, "installed ") || !strings.Contains(out, "serve hasn't answered") {
		t.Fatalf("stdout %q", out)
	}
	if !slices.ContainsFunc(*cmds, func(c string) bool { return strings.HasPrefix(c, "launchctl bootstrap gui/501 ") }) {
		t.Fatalf("commands %q", *cmds)
	}
	plist := strings.TrimSpace(strings.SplitN(strings.SplitN(out, "installed ", 2)[1], "\n", 2)[0])
	b, err := os.ReadFile(plist)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"<string>/usr/local/bin/loghorn</string>", "<string>-data</string>\n\t\t<string>" + data,
		"<string>-socket</string>", "<key>XDG_CONFIG_HOME</key>\n\t\t<string>/my/cfg</string>"} {
		if !strings.Contains(string(b), w) {
			t.Errorf("plist lacks %q", w)
		}
	}
	if code, out, _ := runSvc("uninstall"); code != 0 || !strings.Contains(out, "removed "+plist) {
		t.Fatalf("uninstall: %d %q", code, out)
	}
}

// brew upgrade deletes the versioned Cellar folder that os.Executable names on
// Linux: the service records the opt link, which follows the upgrade.
func TestServiceRecordsHomebrewOptPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Homebrew has no Windows")
	}
	prefix := t.TempDir()
	keg := filepath.Join(prefix, "Cellar", "loghorn", "1.2.3")
	exe := filepath.Join(keg, "bin", "loghorn")
	opt := filepath.Join(prefix, "opt", "loghorn")
	for _, d := range []string{filepath.Dir(exe), filepath.Dir(opt)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(exe, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeService(t, "linux")
	serviceExe = func() (string, error) { return exe, nil }
	recorded := func(want string) {
		t.Helper()
		s, err := serviceSpec("linux")
		if err != nil || s.Exe != want {
			t.Errorf("Exe = %q, %v; want %q", s.Exe, err, want)
		}
	}
	recorded(exe) // no opt link: the path as it is
	if err := os.Symlink(keg, opt); err != nil {
		t.Fatal(err)
	}
	recorded(filepath.Join(opt, "bin", "loghorn"))
	// An older keg's binary is not the one opt names.
	old := filepath.Join(prefix, "Cellar", "loghorn", "1.0.0", "bin", "loghorn")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	exe = old
	recorded(old)
}

func TestServiceRefusesGoRun(t *testing.T) {
	fakeService(t, "linux")
	serviceExe = func() (string, error) { return "/tmp/go-build123/b001/exe/loghorn", nil }
	if code, _, errs := runSvc("install"); code != 1 || !strings.Contains(errs, "go run") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestServiceWindowsStartsServeNow(t *testing.T) {
	_, spawned := fakeService(t, "windows")
	code, _, errs := runSvc("install")
	if code != 0 || len(*spawned) != 1 {
		t.Fatalf("code %d, stderr %q, spawned %q", code, errs, *spawned)
	}
	got := (*spawned)[0]
	if got[0] != "/usr/local/bin/loghorn" || got[1] != "serve" || got[2] != "-log" || !slices.Contains(got, "-socket") {
		t.Fatalf("spawned %q", got)
	}
	// What login runs: 'service start' with the Run entry's flags after it.
	if code, _, errs := runSvc("start", "-log", "x", "-socket", "y"); code != 0 || len(*spawned) != 2 {
		t.Fatalf("start: %d %q", code, errs)
	}
	if code, _, _ := runSvc("uninstall"); code != 0 {
		t.Fatal("uninstall")
	}
	if code, _, errs := runSvc("start"); code != 1 || !strings.Contains(errs, "isn't installed") {
		t.Fatalf("start after uninstall: %d %q", code, errs)
	}
}

func TestSocketIn(t *testing.T) {
	t.Setenv("LOGHORN_SOCKET", "/tmp/default.sock")
	for args, want := range map[string]string{
		"-log x -socket /tmp/a.sock": "/tmp/a.sock",
		"--socket=/tmp/b.sock":       "/tmp/b.sock",
		"-data d":                    "/tmp/default.sock",
		"-socket":                    "/tmp/default.sock",
	} {
		if got := socketIn(strings.Fields(args)); got != want {
			t.Errorf("socketIn(%q) = %q, want %q", args, got, want)
		}
	}
}

// stoppableServe answers /api/session as serve pid 42 on a socket of its own,
// which LOGHORN_SOCKET names, and counts stop requests.
func stoppableServe(t *testing.T) *int { return fakeStopServe(t, true) }

// fakeStopServe is stoppableServe, or with canStop false a serve from before
// the stop request (404 on it).
func fakeStopServe(t *testing.T, canStop bool) *int {
	t.Helper()
	path := sockPath(t)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	stops := new(int)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(sock.Session{PID: 42, Port: 4380})
	})
	mux.HandleFunc("POST "+sock.StopPath, func(w http.ResponseWriter, r *http.Request) {
		if !canStop {
			http.NotFound(w, r)
			return
		}
		*stops++
		w.WriteHeader(http.StatusAccepted)
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	t.Setenv("LOGHORN_SOCKET", path)
	return stops
}

func TestServiceStopWindows(t *testing.T) {
	fakeService(t, "windows")
	if code, out, errs := runSvc("stop"); code != 0 || !strings.Contains(out, "serve isn't running") {
		t.Fatalf("nothing running: %d %q %q", code, out, errs)
	}
	stops := stoppableServe(t)
	// Not installed: the serve on the default socket is stopped all the same.
	if code, out, errs := runSvc("stop"); code != 0 || !strings.Contains(out, "stopped serve (pid 42)") || *stops != 1 {
		t.Fatalf("stop: %d %q %q, %d stops", code, out, errs, *stops)
	}
	serveHangs = true
	t.Cleanup(func() { serveHangs = false })
	if code, _, errs := runSvc("stop"); code != 1 || !strings.Contains(errs, "still closing") {
		t.Fatalf("hung serve: %d %q", code, errs)
	}
}

func TestServiceUninstallStopsServeOnWindows(t *testing.T) {
	fakeService(t, "windows")
	stops := stoppableServe(t) // before install, which records its socket
	if code, _, errs := runSvc("install"); code != 0 {
		t.Fatalf("install: %d %q", code, errs)
	}
	t.Setenv("LOGHORN_SOCKET", noSocket()) // uninstall must use the recorded one
	code, out, errs := runSvc("uninstall")
	if code != 0 || !strings.Contains(out, "removed") || !strings.Contains(out, "stopped serve (pid 42)") || *stops != 1 {
		t.Fatalf("uninstall: %d %q %q, %d stops", code, out, errs, *stops)
	}
}

func TestServiceStopDarwinAndLinux(t *testing.T) {
	for goos, want := range map[string]string{
		"darwin": "launchctl bootout gui/501/com.github.jimbeveridge.loghorn",
		"linux":  "systemctl --user stop loghorn.service",
	} {
		t.Run(goos, func(t *testing.T) {
			cmds, _ := fakeService(t, goos)
			if code, out, _ := runSvc("stop"); code != 0 || !strings.Contains(out, "isn't installed") {
				t.Fatalf("not installed: %d %q", code, out)
			}
			if code, _, errs := runSvc("install"); code != 0 {
				t.Fatalf("install: %d %q", code, errs)
			}
			n := len(*cmds)
			code, out, errs := runSvc("stop")
			if code != 0 || !strings.Contains(out, "stopped serve") {
				t.Fatalf("stop: %d %q %q", code, out, errs)
			}
			if !slices.Contains((*cmds)[n:], want) {
				t.Fatalf("ran %q; want %q", (*cmds)[n:], want)
			}
		})
	}
}

func TestServiceStopEndsAnOldServeOnWindows(t *testing.T) {
	fakeService(t, "windows")
	killed = nil
	t.Cleanup(func() { killed = nil })
	fakeStopServe(t, false)
	code, out, errs := runSvc("stop")
	if code != 0 || !strings.Contains(out, "ended serve (pid 42)") || !slices.Equal(killed, []int{42}) {
		t.Fatalf("stop: %d %q %q, killed %v", code, out, errs, killed)
	}
}

func TestServiceUninstallNotInstalledNamesARunningServe(t *testing.T) {
	fakeService(t, "windows")
	stoppableServe(t)
	code, out, _ := runSvc("uninstall")
	if code != 0 || !strings.Contains(out, "isn't installed") || !strings.Contains(out, "'loghorn service stop' stops it") {
		t.Fatalf("uninstall: %d %q", code, out)
	}
}
