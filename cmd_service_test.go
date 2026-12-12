package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/service"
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
		}, nil
	}
	return &cmds, &spawned
}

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
	if code != 0 || !strings.Contains(out, "loghorn service install|uninstall|start") {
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
