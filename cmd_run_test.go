package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/sock"
)

// run runs the binary to completion (at most 30 s) in this environment, in a
// fresh directory, with stdin (nil = /dev/null) and extra environment.
func (e serveEnv) run(t *testing.T, stdin io.Reader, extraEnv []string, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := e.cmd(t, ctx, args...)
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		t.Fatalf("running loghorn %q: %v", args, err)
	}
	if ctx.Err() != nil {
		t.Fatalf("loghorn %q timed out; stderr:\n%s", args, stderr.String())
	}
	return result{stdout: stdout.String(), stderr: stderr.String(), code: cmd.ProcessState.ExitCode()}
}

// readFile returns a file's contents, or "" when it doesn't exist.
func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

// waitFile waits up to 5 s for path to contain every want, and returns it.
func waitFile(t *testing.T, path string, want ...string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s := readFile(t, path)
		ok := true
		for _, w := range want {
			ok = ok && strings.Contains(s, w)
		}
		if ok {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s lacks some of %q:\n%s", path, want, s)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// stored is what the running serve has stored: the raw lines of its logs,
// then of its spans, one per line, as /api/sql answers them.
func (e serveEnv) stored(t *testing.T) string {
	t.Helper()
	var out strings.Builder
	for _, q := range []string{"SELECT raw FROM logs ORDER BY seq", "SELECT raw FROM spans ORDER BY seq"} {
		body, _ := json.Marshal(map[string]any{"sql": q, "limit": 10000})
		resp, err := sock.Client(e.socket).Post("http://loghorn/api/sql", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("/api/sql %q: %d %s", q, resp.StatusCode, b)
		}
		out.Write(b)
	}
	return out.String()
}

// waitLog waits up to 5 s for what serve stored to contain every want, and
// returns it.
func (e serveEnv) waitLog(t *testing.T, want ...string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s := e.stored(t)
		ok := true
		for _, w := range want {
			ok = ok && strings.Contains(s, w)
		}
		if ok {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve's records lack some of %q:\n%s", want, s)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRunRecordsToServe(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	errLine := `{"labels":{"schema":"app"},"severity":"ERROR","message":"x"}`
	r := e.run(t, nil, nil, "run", "--", "sh", "-c", "echo '"+errLine+"'; echo plain; exit 3")
	if r.code != 3 || r.stdout != errLine+"\nplain\n" {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, "recording to serve as") || !strings.Contains(r.stderr, "web view at http://127.0.0.1:") {
		t.Fatalf("stderr = %q", r.stderr)
	}
	// serve tags a run's JSON lines with its service and run id.
	e.waitLog(t, `"labels":{"schema":"app"},"severity":"ERROR","message":"x"}`+"\n", "plain\n", `"loghorn.run.id":`)
}

func TestRunChildOTLPReachesServe(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	r := e.run(t, nil, []string{"LOGHORN_TEST_HELPER=otel-child", "OTEL_SERVICE_NAME=e2e"}, "run", "--", os.Args[0])
	if r.code != 3 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	log := e.waitLog(t, "hello otel", "plain before", "plain after", `"message":"before"`, "e2e.span")
	time.Sleep(300 * time.Millisecond)
	if log = e.stored(t); strings.Contains(log, `"message":"after"`) {
		t.Fatalf("a JSON stdout line was stored after the child's own OTLP arrived:\n%s", log)
	}
}

func TestRunGRPCChildOTLPReachesServe(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	r := e.run(t, nil, []string{"LOGHORN_TEST_HELPER=otel-grpc-child", "OTEL_SERVICE_NAME=e2e"}, "run", "-grpc", "--", os.Args[0])
	if r.code != 3 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	log := e.waitLog(t, "hello otel", "plain before", "plain after", `"message":"before"`, "e2e.span")
	time.Sleep(300 * time.Millisecond)
	if log = e.stored(t); strings.Contains(log, `"message":"after"`) {
		t.Fatalf("a JSON stdout line was stored after the child's own OTLP arrived:\n%s", log)
	}
}

func TestRunGRPCOldServeWarns(t *testing.T) {
	e := newServeEnv(t)
	got := make(chan struct{}, 1)
	otlpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		select {
		case got <- struct{}{}:
		default:
		}
	}))
	defer otlpSrv.Close()
	otlpPort := otlpSrv.Listener.Addr().(*net.TCPAddr).Port
	ln, err := sock.Listen(e.socket)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/session", func(w http.ResponseWriter, r *http.Request) {
		// A serve from before OTLP/gRPC: no otlpGrpcPort.
		json.NewEncoder(w).Encode(map[string]any{
			"pid": os.Getpid(), "version": "v0.old", "dataDir": e.data, "socket": e.socket,
			"port": otlpPort, "otlpPort": otlpPort,
		})
	})
	hs := &http.Server{Handler: mux}
	go hs.Serve(ln)
	defer hs.Close()
	r := e.run(t, nil, nil, "run", "-grpc", "--", "echo", "hi")
	if r.code != 0 || r.stdout != "hi\n" {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, "doesn't accept OTLP/gRPC; restart it") {
		t.Fatalf("stderr = %q", r.stderr)
	}
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the command's stdout never reached the OTLP server")
	}
}

func TestRunPipeToServe(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	p := filepath.Join(t.TempDir(), "in.log")
	os.WriteFile(p, []byte("one\ntwo\n"), 0o644)
	f, _ := os.Open(p)
	defer f.Close()
	r := e.run(t, f, nil, "run")
	if r.code != 0 || r.stdout != "one\ntwo\n" {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	e.waitLog(t, "one\n", "two\n")
}

func TestRunServeDiesMidRun(t *testing.T) {
	e := newServeEnv(t)
	srv, _ := e.startServe(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	gate := filepath.Join(t.TempDir(), "go") // the rest is printed once serve is gone
	cmd := e.cmd(t, ctx, "run", "--", "sh", "-c",
		`echo first; while [ ! -e "$GATE" ]; do sleep 0.01; done; i=0; while [ $i -lt 2000 ]; do echo line$i; i=$((i+1)); done`)
	cmd.Env = append(cmd.Env, "GATE="+gate)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	e.waitLog(t, "first\n")
	srv.Process.Signal(syscall.SIGKILL)
	srv.Wait() // startServe's process: serve is gone before the child goes on
	os.WriteFile(gate, nil, 0o644)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("run: %v; stderr %q", err, stderr.String())
	}
	if n := strings.Count(stdout.String(), "\n"); n != 2001 {
		t.Fatalf("stdout has %d lines; want 2001", n)
	}
	if c := strings.Count(stderr.String(), "serve stopped answering"); c != 1 {
		t.Fatalf("stderr warns %d times; want once:\n%s", c, stderr.String())
	}
}

func TestRunFilterStillLocal(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	info := `{"severity":"INFO","message":"i"}`
	errLine := `{"severity":"ERROR","message":"e"}`
	r := e.run(t, nil, nil, "run", "-filter", "--", "sh", "-c", "echo '"+info+"'; echo '"+errLine+"'")
	if r.code != 0 || r.stdout != errLine+"\n" {
		t.Fatalf("code %d stdout %q", r.code, r.stdout)
	}
	e.waitLog(t, `"severity":"INFO","message":"i"}`, `"severity":"ERROR","message":"e"}`)
}

// incomingDirs lists the run folders under the data folder's incoming/.
func (e serveEnv) incomingDirs(t *testing.T) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(e.data, "incoming"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range ents {
		out = append(out, filepath.Join(e.data, "incoming", d.Name()))
	}
	return out
}

func TestServeDownSpool(t *testing.T) {
	e := newServeEnv(t)
	r := e.run(t, nil, nil, "run", "-spool", "--", "echo", "hi")
	if r.code != 0 || r.stdout != "hi\n" || !strings.Contains(r.stderr, "loghorn: warning: serve isn't running; spooling this run to "+filepath.Join(e.data, "incoming")) {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	dirs := e.incomingDirs(t)
	if len(dirs) != 1 || !strings.Contains(readFile(t, filepath.Join(dirs[0], "loghorn.log")), "hi\n") {
		t.Fatalf("incoming = %v", dirs)
	}
	e.startServe(t)
	e.waitLog(t, "hi\n")
	if dirs := e.incomingDirs(t); len(dirs) != 0 {
		t.Fatalf("not adopted: %v", dirs)
	}
}

// With serve answering, -spool does nothing: the run goes to serve and
// nothing is spooled.
func TestSpoolIgnoredWhenServeRuns(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	r := e.run(t, nil, nil, "run", "-spool", "--", "echo", "spool-ignored")
	if r.code != 0 || r.stdout != "spool-ignored\n" || strings.Contains(r.stderr, "spool") {
		t.Fatalf("code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	e.waitLog(t, "spool-ignored\n")
	if dirs := e.incomingDirs(t); len(dirs) != 0 {
		t.Fatalf("spooled with serve running: %v", dirs)
	}
}

func TestServeDownChildOTLPRecorded(t *testing.T) {
	e := newServeEnv(t)
	r := e.run(t, nil, []string{"LOGHORN_TEST_HELPER=otel-child", "OTEL_SERVICE_NAME=e2e"}, "run", "-spool", "--", os.Args[0])
	if r.code != 3 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	dirs := e.incomingDirs(t)
	if len(dirs) != 1 {
		t.Fatalf("incoming = %v", dirs)
	}
	waitFile(t, filepath.Join(dirs[0], "loghorn.log"), "hello otel", "plain before")
	waitFile(t, filepath.Join(dirs[0], "loghorn.traces.jsonl"), "e2e.span")
}

func TestServeDownGRPCChildOTLPRecorded(t *testing.T) {
	e := newServeEnv(t)
	r := e.run(t, nil, []string{"LOGHORN_TEST_HELPER=otel-grpc-child", "OTEL_SERVICE_NAME=e2e"}, "run", "-spool", "-grpc", "--", os.Args[0])
	if r.code != 3 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	dirs := e.incomingDirs(t)
	if len(dirs) != 1 {
		t.Fatalf("incoming = %v", dirs)
	}
	waitFile(t, filepath.Join(dirs[0], "loghorn.log"), "hello otel", "plain before")
	waitFile(t, filepath.Join(dirs[0], "loghorn.traces.jsonl"), "e2e.span")
}

func TestRunWithoutGRPCHintsOnGRPCChild(t *testing.T) {
	e := newServeEnv(t)
	r := e.run(t, nil, []string{"LOGHORN_TEST_HELPER=otel-grpc-child", "OTEL_SERVICE_NAME=e2e"}, "run", "-spool", "--", os.Args[0])
	if r.code != 3 {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if n := strings.Count(r.stderr, "the command sent OTLP over gRPC; rerun with -grpc"); n != 1 {
		t.Fatalf("hint printed %d times; want once:\n%s", n, r.stderr)
	}
}

// Without -spool, a run with serve down fails before the command starts,
// and says how to spool instead.
func TestServeDownFails(t *testing.T) {
	e := newServeEnv(t)
	marker := filepath.Join(t.TempDir(), "ran")
	r := e.run(t, nil, nil, "run", "--", "touch", marker)
	if r.code != 1 || !strings.Contains(r.stderr, "loghorn serve isn't running") || !strings.Contains(r.stderr, "Rerun with -spool") {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the command ran")
	}
	if dirs := e.incomingDirs(t); len(dirs) != 0 {
		t.Fatalf("spooled without -spool: %v", dirs)
	}
}

func TestSpoolFromUserConfig(t *testing.T) {
	e := newServeEnv(t)
	p := filepath.Join(e.home, ".config", "loghorn", "config.toml")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("[run]\nspool = true\n"), 0o644)
	r := e.run(t, nil, []string{"XDG_CONFIG_HOME="}, "run", "--", "echo", "hi")
	if r.code != 0 || len(e.incomingDirs(t)) != 1 || !strings.Contains(r.stderr, "spooling this run") {
		t.Fatalf("code %d stderr %q incoming %v", r.code, r.stderr, e.incomingDirs(t))
	}
	// -spool=false overrides the config.
	marker := filepath.Join(t.TempDir(), "ran")
	r = e.run(t, nil, []string{"XDG_CONFIG_HOME="}, "run", "-spool=false", "--", "touch", marker)
	if r.code != 1 || !strings.Contains(r.stderr, "Rerun with -spool") {
		t.Fatalf("-spool=false: code %d stderr %q", r.code, r.stderr)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("-spool=false: the command ran")
	}
}

// -spool that can't set up its folder fails the run rather than running the
// command unrecorded.
func TestSpoolSetupFailureFails(t *testing.T) {
	e := newServeEnv(t)
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "ran")
	r := e.run(t, nil, []string{"LOGHORN_DATA_DIR=" + notDir}, "run", "-spool", "--", "touch", marker)
	if r.code != 1 || !strings.Contains(r.stderr, "this run can't be spooled") || !strings.Contains(r.stderr, "not running the command") {
		t.Fatalf("code %d stderr %q", r.code, r.stderr)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the command ran")
	}
}

// Piped input with serve down is neither read nor recorded without -spool;
// with it, it is copied through and spooled.
func TestServeDownPipe(t *testing.T) {
	e := newServeEnv(t)
	r := e.run(t, strings.NewReader("one\n"), nil, "run")
	if r.code != 1 || r.stdout != "" || !strings.Contains(r.stderr, "Not reading the piped input. Rerun with -spool") {
		t.Fatalf("no -spool: code %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	r = e.run(t, strings.NewReader("one\n"), nil, "run", "-spool")
	if r.code != 0 || r.stdout != "one\n" || len(e.incomingDirs(t)) != 1 {
		t.Fatalf("-spool: code %d stdout %q stderr %q incoming %v", r.code, r.stdout, r.stderr, e.incomingDirs(t))
	}
}

func TestServeDownTwoRuns(t *testing.T) {
	e := newServeEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a := e.cmd(t, ctx, "run", "-spool", "--", "sh", "-c", "echo a; sleep 1")
	b := e.cmd(t, ctx, "run", "-spool", "--", "sh", "-c", "echo b; sleep 1")
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	if err := a.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := b.Wait(); err != nil {
		t.Fatal(err)
	}
	if dirs := e.incomingDirs(t); len(dirs) != 2 {
		t.Fatalf("incoming = %v; want two folders", dirs)
	}
}
