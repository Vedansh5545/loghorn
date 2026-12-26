package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/sock/socktest"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

// serveEnv is an isolated environment for a serve and its clients: HOME,
// data folder and a socket path short enough for sun_path.
type serveEnv struct {
	home, data, socket string
}

func newServeEnv(t *testing.T) serveEnv {
	t.Helper()
	sdir := socktest.Dir(t, "lh")
	return serveEnv{home: t.TempDir(), data: t.TempDir(), socket: filepath.Join(sdir, "s.sock")}
}

// environ is os.Environ() without the AI-agent markers (the tests themselves
// may run under one), with this env's HOME, LOGHORN_DATA_DIR and
// LOGHORN_SOCKET appended, so they win.
func (e serveEnv) environ() []string {
	env := append(append(os.Environ(), noAgent...), testenv.HomeEnv(e.home)...)
	return append(env, "LOGHORN_DATA_DIR="+e.data, "LOGHORN_SOCKET="+e.socket)
}

// cmd returns the binary's command in this environment.
func (e serveEnv) cmd(t *testing.T, ctx context.Context, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(ctx, buildLoghorn(t), args...)
	inGroup(cmd)
	cmd.Env = e.environ()
	cmd.Dir = t.TempDir()
	return cmd
}

// startServe runs `loghorn serve` on ephemeral ports until the test ends and
// waits until its socket answers.
func (e serveEnv) startServe(t *testing.T, extra ...string) (*exec.Cmd, *lockedBuf) {
	t.Helper()
	args := append([]string{"serve", "-web-port", "0", "-otlp-http-port", "0", "-otlp-grpc-port", "0"}, extra...)
	cmd := e.cmd(t, context.Background(), args...)
	stderr := &lockedBuf{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		terminate(cmd)
		// Never hang a run on a serve that didn't stop.
		stopped := time.AfterFunc(15*time.Second, func() { cmd.Process.Kill() })
		cmd.Wait()
		stopped.Stop()
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := sock.Probe(e.socket); err == nil {
			return cmd, stderr
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve did not answer on %s; stderr:\n%s", e.socket, stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// lockedBuf is a bytes.Buffer safe to read while a process writes to it.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestServeCommand(t *testing.T) {
	e := newServeEnv(t)
	cmd, stderr := e.startServe(t)
	// serve prints its addresses after the socket startServe waits for answers.
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(stderr.String(), "loghorn serve: web http://127.0.0.1:") {
		if time.Now().After(deadline) {
			t.Fatalf("no web address line; stderr:\n%s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := terminate(cmd); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve exited with %v; stderr:\n%s", err, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not stop on SIGTERM")
	}
	if _, err := os.Lstat(e.socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left behind: %v", err)
	}
}

// TestServeStopRequestExitsCleanly stops a real serve the way 'service stop'
// and 'service uninstall' do on Windows (and an installer before it replaces
// the files): with the socket's stop request. serve must exit 0 in the time
// stop waits, remove its socket, release the data folder, and keep what it
// stored.
func TestServeStopRequestExitsCleanly(t *testing.T) {
	e := newServeEnv(t)
	cmd, stderr := e.startServe(t)
	r := e.run(t, nil, nil, "run", "--", "sh", "-c",
		`echo '{"labels":{"schema":"app"},"message":"before-stop"}'`)
	if r.code != 0 {
		t.Fatalf("run: code %d stderr %q", r.code, r.stderr)
	}
	e.waitLog(t, `"message":"before-stop"`)

	if err := sock.RequestStop(e.socket); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve exited with %v; stderr:\n%s", err, stderr.String())
		}
	case <-time.After(serviceStopWait):
		t.Fatalf("serve still running %s after the stop request; stderr:\n%s", serviceStopWait, stderr.String())
	}
	if !strings.Contains(stderr.String(), "loghorn serve: stopped") {
		t.Errorf("stderr lacks the stop line:\n%s", stderr.String())
	}
	if _, err := os.Lstat(e.socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left behind: %v", err)
	}

	// The data folder's lock is free and the store reopens with the record.
	e.startServe(t)
	if !strings.Contains(e.stored(t), `"message":"before-stop"`) {
		t.Fatal("the record stored before the stop is gone")
	}
}

func TestServePortInUseMessage(t *testing.T) {
	e := newServeEnv(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	for _, flag := range []string{"-otlp-http-port", "-otlp-grpc-port"} {
		ports := map[string]string{"-otlp-http-port": "0", "-otlp-grpc-port": "0", flag: port}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := e.cmd(t, ctx, "serve", "-web-port", "0",
			"-otlp-http-port", ports["-otlp-http-port"], "-otlp-grpc-port", ports["-otlp-grpc-port"])
		out, _ := cmd.CombinedOutput()
		cancel()
		if cmd.ProcessState.ExitCode() != 1 {
			t.Fatalf("%s: exit %d; output:\n%s", flag, cmd.ProcessState.ExitCode(), out)
		}
		for _, want := range []string{"127.0.0.1:" + port + " is in use", flag, "[serve] " + flag[1:]} {
			if !strings.Contains(string(out), want) {
				t.Fatalf("%s: output lacks %q:\n%s", flag, want, out)
			}
		}
	}
}

func TestServeBadConfigExit2(t *testing.T) {
	e := newServeEnv(t)
	p := filepath.Join(e.home, ".config", "loghorn", "config.toml")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("[serve]\nweb-port = 70000\n"), 0o644)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := e.cmd(t, ctx, "serve")
	cmd.Env = append(cmd.Env, "XDG_CONFIG_HOME=")
	out, _ := cmd.CombinedOutput()
	if cmd.ProcessState.ExitCode() != 2 || !strings.Contains(string(out), "web-port") {
		t.Fatalf("exit %d; output:\n%s", cmd.ProcessState.ExitCode(), out)
	}
}

func TestRunPassesChildFlags(t *testing.T) {
	r := runLoghorn(t, t.TempDir(), nil, "run", "-spool", "sh", "-c", "echo $0", "-filter")
	if r.code != 0 || r.stdout != "-filter\n" {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
}

func TestShortcuts(t *testing.T) {
	// The -- shortcut is run: with no serve and no -spool it refuses.
	r := runLoghorn(t, t.TempDir(), nil, "--", "echo", "hi")
	if r.code != 1 || !strings.Contains(r.stderr, "Rerun with -spool") {
		t.Fatalf("-- shortcut: code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	r = runLoghorn(t, t.TempDir(), nil, "http://127.0.0.1:1/app/shop")
	if r.code != 1 {
		t.Fatalf("URL shortcut: code %d stderr %q; want 1 (connection refused)", r.code, r.stderr)
	}
}
