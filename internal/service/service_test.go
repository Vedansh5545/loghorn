package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// fake records the service manager commands and answers them from fail
// (a command line prefix → its error) and loaded.
type fake struct {
	cmds   []string
	fail   map[string]error
	loaded bool
	reg    map[string]string
	spawn  [][]string
}

func (f *fake) run(name string, args ...string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.cmds = append(f.cmds, line)
	for p, err := range f.fail {
		if strings.HasPrefix(line, p) {
			return "boom output", err
		}
	}
	switch {
	case strings.HasPrefix(line, "launchctl print"):
		if !f.loaded {
			return "", errors.New("exit status 113")
		}
	case strings.HasPrefix(line, "launchctl bootstrap"):
		f.loaded = true
	case strings.HasPrefix(line, "launchctl bootout"):
		f.loaded = false
	}
	return "", nil
}

func (f *fake) Get(name string) (string, bool, error) { v, ok := f.reg[name]; return v, ok, nil }
func (f *fake) Set(name, value string) error          { f.reg[name] = value; return nil }
func (f *fake) Delete(name string) error              { delete(f.reg, name); return nil }

func newHost(t *testing.T, goos string) (Host, *fake) {
	f := &fake{reg: map[string]string{}}
	home := t.TempDir()
	env := map[string]string{"LOCALAPPDATA": filepath.Join(home, "AppData", "Local")}
	return Host{
		GOOS: goos, Home: home, UID: 501,
		Getenv:   func(k string) string { return env[k] },
		Run:      f.run,
		Registry: f,
		Spawn: func(exe string, args []string) error {
			f.spawn = append(f.spawn, append([]string{exe}, args...))
			return nil
		},
	}, f
}

var spec = Spec{
	Exe:  "/opt/my tools/loghorn",
	Args: []string{"-data", "/data/a&b <x>", "-socket", "/tmp/lh.sock"},
	Env:  map[string]string{"XDG_CONFIG_HOME": "/cfg", "XDG_STATE_HOME": "/st"},
}

func TestLaunchdInstallUninstall(t *testing.T) {
	h, f := newHost(t, "darwin")
	res, err := Install(h, spec)
	if err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(h.Home, "Library", "LaunchAgents", launchdLabel+".plist")
	if res.Path != plist || res.Log != filepath.Join(h.Home, "Library", "Logs", "loghorn", "serve.log") {
		t.Fatalf("result %+v", res)
	}
	want := []string{"launchctl print gui/501/" + launchdLabel, "launchctl bootstrap gui/501 " + plist}
	if !slices.Equal(f.cmds, want) {
		t.Fatalf("commands %q, want %q", f.cmds, want)
	}
	b, err := os.ReadFile(plist)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{
		"<string>/opt/my tools/loghorn</string>\n\t\t<string>serve</string>\n\t\t<string>-data</string>\n\t\t<string>/data/a&amp;b &lt;x&gt;</string>",
		"<key>XDG_CONFIG_HOME</key>\n\t\t<string>/cfg</string>\n\t\t<key>XDG_STATE_HOME</key>",
		"<key>SuccessfulExit</key>\n\t\t<false/>",
		"<key>StandardErrorPath</key>\n\t<string>" + res.Log + "</string>",
	} {
		if !strings.Contains(string(b), w) {
			t.Errorf("plist lacks %q:\n%s", w, b)
		}
	}
	if _, err := os.Stat(filepath.Dir(res.Log)); err != nil {
		t.Errorf("log folder: %v", err)
	}
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("plutil", "-lint", plist).CombinedOutput(); err != nil {
			t.Errorf("plutil: %v: %s", err, out)
		}
	}

	// Again: the loaded agent is booted out first.
	f.cmds = nil
	if _, err := Install(h, spec); err != nil {
		t.Fatal(err)
	}
	want = []string{"launchctl print gui/501/" + launchdLabel, "launchctl bootout gui/501/" + launchdLabel,
		"launchctl bootstrap gui/501 " + plist}
	if !slices.Equal(f.cmds, want) {
		t.Fatalf("reinstall commands %q, want %q", f.cmds, want)
	}

	f.cmds = nil
	if err := Start(h); err != nil {
		t.Fatal(err)
	}
	if f.cmds[len(f.cmds)-1] != "launchctl kickstart gui/501/"+launchdLabel {
		t.Fatalf("start commands %q", f.cmds)
	}

	if _, err := Uninstall(h); err != nil {
		t.Fatal(err)
	}
	if f.loaded || exists(plist) {
		t.Fatalf("after uninstall: loaded %v, plist exists %v", f.loaded, exists(plist))
	}
	if _, err := Uninstall(h); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("second uninstall: %v", err)
	}
	if err := Start(h); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("start after uninstall: %v", err)
	}
}

func TestLaunchdBootstrapFailureRemovesPlist(t *testing.T) {
	launchdRetry = 0
	t.Cleanup(func() { launchdRetry = 200 * time.Millisecond })
	h, f := newHost(t, "darwin")
	f.fail = map[string]error{"launchctl bootstrap": errors.New("exit status 5")}
	_, err := Install(h, spec)
	if err == nil || !strings.Contains(err.Error(), "boom output") {
		t.Fatalf("err %v", err)
	}
	if exists(launchdPlistPath(h)) {
		t.Fatal("plist left after a failed bootstrap")
	}
}

func TestSystemdInstallUninstall(t *testing.T) {
	h, f := newHost(t, "linux")
	s := spec
	s.Args = append(slices.Clone(s.Args), `50% "$HOME" \x`)
	res, err := Install(h, s)
	if err != nil {
		t.Fatal(err)
	}
	unit := filepath.Join(h.Home, ".config", "systemd", "user", "loghorn.service")
	if res.Path != unit {
		t.Fatalf("path %s", res.Path)
	}
	want := []string{"systemctl --user daemon-reload", "systemctl --user enable loghorn.service",
		"systemctl --user restart loghorn.service"}
	if !slices.Equal(f.cmds, want) {
		t.Fatalf("commands %q", f.cmds)
	}
	b, _ := os.ReadFile(unit)
	wantUnit := `[Unit]
Description=loghorn serve: the store for local apps' logs and traces

[Service]
ExecStart="/opt/my tools/loghorn" "serve" "-data" "/data/a&b <x>" "-socket" "/tmp/lh.sock" "50%% \"$$HOME\" \\x"
Environment="XDG_CONFIG_HOME=/cfg"
Environment="XDG_STATE_HOME=/st"
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
`
	if string(b) != wantUnit {
		t.Fatalf("unit:\n%s", b)
	}
	f.cmds = nil
	if _, err := Uninstall(h); err != nil {
		t.Fatal(err)
	}
	if exists(unit) || !slices.Equal(f.cmds, []string{"systemctl --user disable --now loghorn.service", "systemctl --user daemon-reload"}) {
		t.Fatalf("uninstall: unit exists %v, commands %q", exists(unit), f.cmds)
	}
	if _, err := Uninstall(h); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("second uninstall: %v", err)
	}
}

func TestSystemdUnitFollowsXDGConfigHome(t *testing.T) {
	h, _ := newHost(t, "linux")
	cfg := filepath.Join(h.Home, "cfg")
	h.Getenv = func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return cfg
		}
		return ""
	}
	if got := systemdUnitPath(h); got != filepath.Join(cfg, "systemd", "user", "loghorn.service") {
		t.Fatal(got)
	}
}

func TestSystemdWithoutUserManager(t *testing.T) {
	h, f := newHost(t, "linux")
	f.fail = map[string]error{"systemctl --user daemon-reload": errors.New("exit status 1")}
	_, err := Install(h, spec)
	if !errors.Is(err, errNoUserSystemd) {
		t.Fatalf("err %v", err)
	}
	if exists(systemdUnitPath(h)) {
		t.Fatal("unit left behind")
	}
}

func TestWindowsInstallStartUninstall(t *testing.T) {
	h, f := newHost(t, "windows")
	s := Spec{Exe: `C:\Program Files\loghorn\loghorn.exe`, Args: []string{"-data", `\\srv\share\lh data\`}}
	res, err := Install(h, s)
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(h.Home, "AppData", "Local", "loghorn", "logs", "serve.log")
	if res.Log != log {
		t.Fatalf("log %s", res.Log)
	}
	line := f.reg["loghorn"]
	if !strings.HasPrefix(line, `"C:\Program Files\loghorn\loghorn.exe" service start -log `) {
		t.Fatalf("run line %s", line)
	}
	if len(f.spawn) != 0 {
		t.Fatal("install spawned serve itself")
	}
	if err := Start(h); err != nil {
		t.Fatal(err)
	}
	want := []string{s.Exe, "serve", "-log", log, "-data", `\\srv\share\lh data\`}
	if len(f.spawn) != 1 || !slices.Equal(f.spawn[0], want) {
		t.Fatalf("spawned %q, want %q", f.spawn, want)
	}
	if _, err := Uninstall(h); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.reg["loghorn"]; ok {
		t.Fatal("Run value left")
	}
	if _, err := Uninstall(h); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("second uninstall: %v", err)
	}
	if err := Start(h); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("start: %v", err)
	}
}

func TestWindowsStartRefusesAForeignValue(t *testing.T) {
	h, f := newHost(t, "windows")
	f.reg["loghorn"] = `"C:\other.exe" --tray`
	if err := Start(h); err == nil || len(f.spawn) != 0 {
		t.Fatalf("err %v, spawned %q", err, f.spawn)
	}
}

func TestWindowsQuoteRoundTrip(t *testing.T) {
	words := []string{`C:\Program Files\x.exe`, "plain", "", `\\srv\share`, `\\srv\sp ace\`, `a"b`,
		`tail\`, `C:\a b\\`, "tab\there", `q\"x`}
	var q []string
	for _, w := range words {
		q = append(q, windowsQuote(w))
	}
	if got := windowsSplit(strings.Join(q, " ")); !slices.Equal(got, words) {
		t.Fatalf("round trip\n got %q\nwant %q\nline %s", got, words, strings.Join(q, " "))
	}
}

func TestUnsupported(t *testing.T) {
	h, _ := newHost(t, "plan9")
	if _, err := Install(h, spec); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	if _, err := Install(h, Spec{}); err == nil {
		t.Fatal("empty exe accepted")
	}
}
