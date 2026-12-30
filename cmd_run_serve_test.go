package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/duckstore/duckstoretest"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

// userPorts writes this environment's user config with the given [serve]
// ports, so a serve started by run -serve stays off 4380, 4318 and 4317.
func (e serveEnv) userPorts(t *testing.T, web, otlp, grpc int) {
	t.Helper()
	p := filepath.Join(e.home, ".config", "loghorn", "config.toml")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "[serve]\nweb-port = " + strconv.Itoa(web) + "\notlp-http-port = " + strconv.Itoa(otlp) +
		"\notlp-grpc-port = " + strconv.Itoa(grpc) + "\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunServeOneShot(t *testing.T) {
	e := newServeEnv(t)
	e.userPorts(t, testenv.FreePort(t), testenv.FreePort(t), testenv.FreePort(t))
	cmd := e.cmd(t, context.Background(), "run", "-serve", "--", "sh", "-c",
		`echo '{"labels":{"schema":"app"},"message":"one-shot"}'; exit 3`)
	cmd.Env = append(cmd.Env, "XDG_CONFIG_HOME=")
	cmd.Stdin = ttyStdin(t) // waiting for Ctrl-C needs a terminal
	out := newWatchWriter("Ctrl-C to stop")
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	select {
	case <-out.seen:
	case <-time.After(10 * time.Second):
		t.Fatalf("no serving line; stderr %q", out.String())
	}
	if _, err := sock.Probe(e.socket); err != nil {
		t.Fatalf("the one-shot serve doesn't answer: %v", err)
	}
	e.waitLog(t, `"message":"one-shot"`)

	terminate(cmd)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("run -serve did not stop on SIGTERM")
	}
	if code := cmd.ProcessState.ExitCode(); code != 3 {
		t.Fatalf("exit %d; want the command's 3; stderr %q", code, out.String())
	}
	if _, err := os.Lstat(e.socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left behind: %v", err)
	}
}

func TestRunServeUsesRunningServe(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	r := e.run(t, nil, nil, "run", "-serve", "--", "echo", "hi")
	if r.code != 0 || !strings.Contains(r.stderr, "recording to serve as") || strings.Contains(r.stderr, "until Ctrl-C") {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
}

func TestRunServeStartFailureFallsBack(t *testing.T) {
	e := newServeEnv(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	e.userPorts(t, testenv.FreePort(t), busy.Addr().(*net.TCPAddr).Port, testenv.FreePort(t))
	r := e.run(t, nil, []string{"XDG_CONFIG_HOME="}, "run", "-serve", "-spool", "--", "echo", "hi")
	if r.code != 0 || r.stdout != "hi\n" || !strings.Contains(r.stderr, "can't start serve") || !strings.Contains(r.stderr, "is in use") {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
}

// A one-shot serve that can't start, without -spool, fails the run before
// the command starts.
func TestRunServeStartFailureWithoutSpoolFails(t *testing.T) {
	e := newServeEnv(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	e.userPorts(t, testenv.FreePort(t), busy.Addr().(*net.TCPAddr).Port, testenv.FreePort(t))
	marker := filepath.Join(t.TempDir(), "ran")
	r := e.run(t, nil, []string{"XDG_CONFIG_HOME="}, "run", "-serve", "--", "touch", marker)
	if r.code != 1 || !strings.Contains(r.stderr, "can't start serve") || !strings.Contains(r.stderr, "Rerun with -spool") {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the command ran")
	}
}

// waitExit waits up to 10 s for cmd to exit after a signal and checks that the
// one-shot serve's socket is gone.
func (e serveEnv) waitExit(t *testing.T, cmd *exec.Cmd, stderr *watchWriter) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("run -serve kept running after the signal; stderr %q", stderr.String())
	}
	if _, err := os.Lstat(e.socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left behind: %v", err)
	}
}

func TestRunServeTermDuringCommandStops(t *testing.T) {
	unixOnly(t, "Windows has no SIGTERM to forward; TestRunServeOneCtrlCStopsAll covers Ctrl-Break")
	e := newServeEnv(t)
	e.userPorts(t, testenv.FreePort(t), testenv.FreePort(t), testenv.FreePort(t))
	cmd := e.cmd(t, context.Background(), "run", "-serve", "--", "sh", "-c", "echo started; sleep 30")
	cmd.Env = append(cmd.Env, "XDG_CONFIG_HOME=")
	errw := newWatchWriter("recording to serve")
	cmd.Stderr = errw
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	<-errw.seen
	e.waitLog(t, "started")
	cmd.Process.Signal(syscall.SIGTERM) // forwarded to the command; run must not linger
	e.waitExit(t, cmd, errw)
	if strings.Contains(errw.String(), "until Ctrl-C") {
		t.Fatalf("run kept serving after SIGTERM: %q", errw.String())
	}
}

func TestRunServePipeSignalStops(t *testing.T) {
	e := newServeEnv(t)
	e.userPorts(t, testenv.FreePort(t), testenv.FreePort(t), testenv.FreePort(t))
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close()
	cmd := e.cmd(t, context.Background(), "run", "-serve")
	cmd.Env = append(cmd.Env, "XDG_CONFIG_HOME=")
	cmd.Stdin = pr
	errw := newWatchWriter("recording to serve")
	cmd.Stderr = errw
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pr.Close()
	defer cmd.Process.Kill()
	<-errw.seen
	pw.WriteString("piped\n")
	e.waitLog(t, "piped")
	interrupt(cmd)
	e.waitExit(t, cmd, errw)
}

// One Ctrl-C ends both the command and the one-shot serve: the serve was up
// (and recording) while the command ran.
func TestRunServeOneCtrlCStopsAll(t *testing.T) {
	e := newServeEnv(t)
	e.userPorts(t, testenv.FreePort(t), testenv.FreePort(t), testenv.FreePort(t))
	cmd := e.cmd(t, context.Background(), "run", "-serve", "-shutdown-grace", "300ms", "--", "sh", "-c", "echo started; sleep 30")
	cmd.Env = append(cmd.Env, "XDG_CONFIG_HOME=")
	cmd.Stdin = ttyStdin(t)
	errw := newWatchWriter("recording to serve")
	cmd.Stderr = errw
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	<-errw.seen
	e.waitLog(t, "started")
	if _, err := sock.Probe(e.socket); err != nil {
		t.Fatalf("serve isn't up while the command runs: %v", err)
	}
	interrupt(cmd) // Ctrl-C (the shell child ignores it here; the grace kills it)
	e.waitExit(t, cmd, errw)
	if strings.Contains(errw.String(), "Ctrl-C to stop") {
		t.Fatalf("run kept serving after Ctrl-C: %q", errw.String())
	}
}

// A run that finds another run's one-shot serve warns that it may go away,
// with or without -serve, and status says which kind of serve is up.
func TestRunWarnsOnOtherRunsOneShot(t *testing.T) {
	e := newServeEnv(t)
	e.userPorts(t, testenv.FreePort(t), testenv.FreePort(t), testenv.FreePort(t))
	cmd := e.cmd(t, context.Background(), "run", "-serve", "--", "sh", "-c", "echo started; sleep 30")
	cmd.Env = append(cmd.Env, "XDG_CONFIG_HOME=")
	errw := newWatchWriter("recording to serve")
	cmd.Stderr = errw
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	select {
	case <-errw.seen:
	case <-time.After(10 * time.Second):
		t.Fatalf("no recording line; stderr %q", errw.String())
	}
	if strings.Contains(errw.String(), "warning") {
		t.Fatalf("the run that owns serve warned: %q", errw.String())
	}
	want := "inside another 'loghorn run -serve' (pid " + strconv.Itoa(cmd.Process.Pid) + ")"
	for _, args := range [][]string{{"run", "-serve", "--", "echo", "hi"}, {"run", "--", "echo", "hi"}} {
		r := e.run(t, nil, nil, args...)
		if r.code != 0 || r.stdout != "hi\n" || !strings.Contains(r.stderr, want) || !strings.Contains(r.stderr, "recording to serve as") {
			t.Fatalf("%v: code %d stdout %q stderr %q", args, r.code, r.stdout, r.stderr)
		}
	}
	if r := e.run(t, nil, nil, "status"); !strings.Contains(r.stdout, "serve: running inside 'loghorn run -serve'") {
		t.Fatalf("status stdout %q", r.stdout)
	}
	terminate(cmd)
	e.waitExit(t, cmd, errw)
}

// v1Data writes e's data folder as schema 1 left it: a record of today in
// loghorn.duckdb and one of yesterday's in an archive. It returns the
// archive's path.
func (e serveEnv) v1Data(t *testing.T) string {
	t.Helper()
	now, y := time.Now(), time.Now().AddDate(0, 0, -1)
	row := func(at time.Time) duckstoretest.V1Row {
		return duckstoretest.V1Row{Time: at, Source: "log", Service: "default", Stream: "app",
			Raw: `{"timestamp":"` + at.UTC().Format(time.RFC3339) + `","labels":{"schema":"app"},"message":"stored"}`}
	}
	if err := duckstoretest.WriteV1(e.data, []duckstoretest.V1Row{row(now)}, map[time.Time][]duckstoretest.V1Row{y: {row(y)}}); err != nil {
		t.Fatal(err)
	}
	return duckstoretest.ArchivePath(e.data, y)
}

// TestRunServeMigratesBeforeChild: the one-shot serve upgrades the stored
// files before run starts the command.
func TestRunServeMigratesBeforeChild(t *testing.T) {
	e := newServeEnv(t)
	e.userPorts(t, testenv.FreePort(t), testenv.FreePort(t), testenv.FreePort(t))
	e.v1Data(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := e.cmd(t, ctx, "run", "-serve", "--", "sh", "-c", "echo child-started")
	cmd.Env = append(cmd.Env, "XDG_CONFIG_HOME=", "LOGHORN_ALLOW_AGENT=1")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out // one writer: one pipe, in order
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v; output %q", err, out.String())
	}
	s := out.String()
	done, child := strings.Index(s, "loghorn: upgrade done"), strings.Index(s, "child-started")
	if done < 0 || child < 0 || done > child {
		t.Fatalf("want the upgrade done before the command starts; output %q", s)
	}
	if !strings.Contains(s, "upgrading stored records to schema") {
		t.Errorf("no upgrade header; output %q", s)
	}
}

// TestRunServeNewerSchemaStillRunsChild: a stored file from a newer loghorn
// fails the one-shot serve, but run still runs the command (spooling it,
// with -spool) and exits with its code.
func TestRunServeNewerSchemaStillRunsChild(t *testing.T) {
	e := newServeEnv(t)
	e.userPorts(t, testenv.FreePort(t), testenv.FreePort(t), testenv.FreePort(t))
	arch := e.v1Data(t)
	if err := duckstoretest.StampArchive(arch, duckstore.SchemaVersion+1); err != nil {
		t.Fatal(err)
	}
	r := e.run(t, nil, []string{"XDG_CONFIG_HOME=", "LOGHORN_ALLOW_AGENT=1"}, "run", "-serve", "-spool", "--", "sh", "-c", "echo child-ran; exit 3")
	if r.code != 3 || !strings.Contains(r.stdout, "child-ran") {
		t.Fatalf("code %d stdout %q stderr %q; want the command run, exit 3", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, "loghorn: can't start serve: "+arch+fmt.Sprintf(" was written by a newer loghorn (schema %d;", duckstore.SchemaVersion+1)) {
		t.Errorf("stderr %q; want the newer-schema error", r.stderr)
	}
	if _, err := os.Stat(arch); err != nil {
		t.Errorf("the newer archive: %v", err)
	}
}

// TestRunStampsIdentity: run in a git checkout gives its child host and git
// identity in OTEL_RESOURCE_ATTRIBUTES, and serve stores the captured line
// with the same fields.
func TestRunStampsIdentity(t *testing.T) {
	repo := gitRepo(t, "fix-bids")
	e := newServeEnv(t)
	e.startServe(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := e.cmd(t, ctx, "run", "--", "sh", "-c",
		`echo "attrs=$OTEL_RESOURCE_ATTRIBUTES"; echo '{"labels":{"schema":"app"},"message":"stamped"}'`)
	cmd.Dir = repo
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("run: %v; stderr %q", err, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "vcs.ref.head.name=fix-bids") || !strings.Contains(out, "host.name=") {
		t.Fatalf("child's OTEL_RESOURCE_ATTRIBUTES: %q", out)
	}
	e.waitLog(t, `"message":"stamped"`, `"vcs.ref.head.name":"fix-bids"`, `"host.name":`)
}
