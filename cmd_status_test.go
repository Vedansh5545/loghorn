package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/incoming"
	"github.com/jimbeveridge/loghorn/internal/serve"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
	"github.com/jimbeveridge/loghorn/internal/web"
)

const wantEnv4318 = `# OpenTelemetry clients: send logs and traces to loghorn
export OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318
export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
export OTEL_LOGS_EXPORTER=otlp
export OTEL_TRACES_EXPORTER=otlp
export OTEL_METRICS_EXPORTER=none
# gRPC exporters: OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4317 OTEL_EXPORTER_OTLP_PROTOCOL=grpc OTEL_EXPORTER_OTLP_INSECURE=true
# and per app: export OTEL_SERVICE_NAME=<your service>
`

func TestOtelEnvText(t *testing.T) {
	if got := otelEnv("http://127.0.0.1:4318", "http://127.0.0.1:4317"); got != wantEnv4318 {
		t.Fatalf("otelEnv =\n%s", got)
	}
	// A serve from before OTLP/gRPC: no gRPC line.
	noGRPC := strings.Replace(wantEnv4318, strings.Split(wantEnv4318, "\n")[6]+"\n", "", 1)
	if got := otelEnv("http://127.0.0.1:4318", ""); got != noGRPC {
		t.Fatalf("otelEnv without gRPC =\n%s", got)
	}
	exports := strings.Join(strings.Split(wantEnv4318, "\n")[1:6], "\n") + "\n"
	if got := otelExports("http://127.0.0.1:4318"); got != exports {
		t.Fatalf("otelExports =\n%s", got)
	}
}

// inProcessServe starts a serve in this process for status and ui tests and
// points LOGHORN_SOCKET, LOGHORN_DATA_DIR and HOME at its temp dirs.
func inProcessServe(t *testing.T) *serve.Server {
	t.Helper()
	e := newServeEnv(t)
	testenv.SetHome(t, e.home)
	t.Setenv("LOGHORN_DATA_DIR", e.data)
	t.Setenv("LOGHORN_SOCKET", e.socket)
	s, err := serve.Start(serve.Options{
		DataDir: e.data, Socket: e.socket, Config: config.Default(),
		ConfigBase: t.TempDir(), Version: "test", Log: &bytes.Buffer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestStatusUp(t *testing.T) {
	s := inProcessServe(t)
	held, heldSpans, err := incoming.Create(os.Getenv("LOGHORN_DATA_DIR"), incoming.Meta{RunID: "r1", Started: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	defer heldSpans.Close()
	out, errOut, code := dispatchIn(t, devNull(t), "status")
	sess := s.Session()
	for _, want := range []string{
		"serve: running (pid " + strconv.Itoa(sess.PID),
		"web: " + sess.WebURL(),
		"data: " + sess.DataDir,
		"incoming: 1 run recorded while serve was down",
		"export OTEL_EXPORTER_OTLP_ENDPOINT=" + sess.OTLPEndpoint(),
		"otlp/grpc: http://127.0.0.1:" + strconv.Itoa(sess.OTLPGRPCPort) + "\n",
		"# gRPC exporters: OTEL_EXPORTER_OTLP_ENDPOINT=" + sess.OTLPGRPCEndpoint() + " OTEL_EXPORTER_OTLP_PROTOCOL=grpc OTEL_EXPORTER_OTLP_INSECURE=true\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("status lacks %q:\n%s%s", want, out, errOut)
		}
	}
	if code != 0 || sess.OTLPGRPCPort == 0 {
		t.Fatalf("code %d, gRPC port %d", code, sess.OTLPGRPCPort)
	}
}

func TestStatusDown(t *testing.T) {
	e := newServeEnv(t)
	testenv.SetHome(t, e.home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("LOGHORN_DATA_DIR", e.data)
	t.Setenv("LOGHORN_SOCKET", e.socket)
	p := filepath.Join(e.home, ".config", "loghorn", "config.toml")
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("[serve]\notlp-http-port = 4999\notlp-grpc-port = 4998\n"), 0o644)
	out, errOut, code := dispatchIn(t, devNull(t), "status")
	if code != 1 || !strings.Contains(errOut, "loghorn serve isn't running") || !strings.Contains(out, "export OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4999\n") ||
		!strings.Contains(out, "# gRPC exporters: OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4998 ") || strings.Contains(out, "otlp/grpc:") {
		t.Fatalf("code %d stdout %q stderr %q", code, out, errOut)
	}
	if want := "data: " + e.data + "\nsocket: " + e.socket + "\n"; !strings.HasPrefix(out, want) {
		t.Fatalf("down status should start with %q:\n%s", want, out)
	}
	missing := filepath.Join(e.data, "absent")
	t.Setenv("LOGHORN_DATA_DIR", missing)
	out, _, _ = dispatchIn(t, devNull(t), "status")
	if want := "data: " + missing + " (not created yet)\n"; !strings.HasPrefix(out, want) {
		t.Fatalf("missing folder: want prefix %q:\n%s", want, out)
	}
	t.Setenv("LOGHORN_DATA_DIR", e.data)
	out, _, code = dispatchIn(t, devNull(t), "status", "-env")
	const wantEnvDown = `export OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4999
export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
export OTEL_LOGS_EXPORTER=otlp
export OTEL_TRACES_EXPORTER=otlp
export OTEL_METRICS_EXPORTER=none
`
	if code != 0 || out != wantEnvDown {
		t.Fatalf("-env down: code %d stdout %q", code, out)
	}
}

func TestStatusEnvUp(t *testing.T) {
	s := inProcessServe(t)
	out, _, code := dispatchIn(t, devNull(t), "status", "-env")
	if code != 0 || out != otelExports(s.Session().OTLPEndpoint()) {
		t.Fatalf("code %d stdout %q", code, out)
	}
}

func TestUI(t *testing.T) {
	s := inProcessServe(t)
	t.Chdir(t.TempDir()) // outside git: no repo focus in the URL
	var opened []string
	old := openBrowser
	t.Cleanup(func() { openBrowser = old })
	openBrowser = func(u string) error { opened = append(opened, u); return nil }

	_, errOut, code := dispatchIn(t, devNull(t), "ui")
	if code != 0 || len(opened) != 1 || opened[0] != s.Session().WebURL() || !strings.Contains(errOut, opened[0]) {
		t.Fatalf("ui: code %d opened %q stderr %q", code, opened, errOut)
	}
	out, _, code := dispatchIn(t, devNull(t), "ui", "-print")
	if code != 0 || out != s.Session().WebURL()+"\n" || len(opened) != 1 {
		t.Fatalf("ui -print: code %d stdout %q opened %q", code, out, opened)
	}
	openBrowser = func(string) error { return errors.New("no display") }
	_, errOut, code = dispatchIn(t, devNull(t), "ui")
	if code != 1 || !strings.Contains(errOut, "can't open a browser (no display); open "+s.Session().WebURL()+" yourself") {
		t.Fatalf("failing opener: code %d stderr %q", code, errOut)
	}
}

func TestUIServeDown(t *testing.T) {
	e := newServeEnv(t)
	t.Setenv("LOGHORN_SOCKET", e.socket)
	_, errOut, code := dispatchIn(t, devNull(t), "ui")
	if code != 1 || !strings.Contains(errOut, sock.ErrNotRunning.Error()) {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
}

// TestStatusReportsMigration: with no socket, a fresh loghorn.migrating
// says serve is upgrading the stored files; a stale one (a crashed upgrade)
// is ignored.
func TestStatusReportsMigration(t *testing.T) {
	e := newServeEnv(t)
	testenv.SetHome(t, e.home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("LOGHORN_DATA_DIR", e.data)
	t.Setenv("LOGHORN_SOCKET", e.socket)
	write := func(updated time.Time) {
		b, _ := json.Marshal(duckstore.MigrationStatus{PID: 1, Done: 1, Total: 4, File: "loghorn.duckdb", Updated: updated})
		if err := os.WriteFile(filepath.Join(e.data, duckstore.MigratingFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(time.Now())
	_, errOut, code := dispatchIn(t, devNull(t), "status")
	if code != 1 || !strings.Contains(errOut, "loghorn serve is upgrading stored records (2 of 4); try again when it finishes") {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
	write(time.Now().Add(-3 * time.Minute))
	_, errOut, code = dispatchIn(t, devNull(t), "status")
	if code != 1 || !strings.Contains(errOut, "loghorn serve isn't running") {
		t.Fatalf("stale file: code %d stderr %q", code, errOut)
	}
}

// tempSession serves a temporary store (what 'import -temp' will serve) on
// a scratch socket, set as LOGHORN_SOCKET, and returns the socket path and
// the session it reports.
func tempSession(t *testing.T) (string, sock.Session) {
	t.Helper()
	testenv.SetHome(t, t.TempDir())
	t.Setenv("LOGHORN_DATA_DIR", t.TempDir())
	path := sockPath(t)
	t.Setenv("LOGHORN_SOCKET", path)
	ln, err := sock.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 17, 18, 0, 0, 0, time.UTC)
	srv := &http.Server{Handler: web.New(web.Options{
		Temp: true, Socket: path, Source: "capture.json", Store: store.NewWithInput(store.ModeHistorical, config.Input{}),
		ConfigBase: t.TempDir(), PID: 4242, Port: 5151, Started: now, Version: "test",
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	sess, err := sock.Probe(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, sess
}

func TestStatusTempSession(t *testing.T) {
	path, sess := tempSession(t)
	if !sess.Temp || sess.Source != "capture.json" {
		t.Fatalf("session = %+v", sess)
	}
	out, errOut, code := dispatchIn(t, devNull(t), "status")
	want := "serve: a temporary store of 'loghorn import -temp' (pid 4242, since " + sess.Started.Local().Format("2006-01-02 15:04:05") + "); nothing is stored\n" +
		"source: capture.json\nsocket: " + path + "\nweb: http://127.0.0.1:5151/\n"
	if code != 0 || out != want || errOut != "" {
		t.Fatalf("code %d\nstdout %q\nwant   %q\nstderr %q", code, out, want, errOut)
	}
}

func TestRunRefusesTempSession(t *testing.T) {
	path, _ := tempSession(t)
	marker := filepath.Join(t.TempDir(), "ran")
	_, errOut, code := dispatchIn(t, devNull(t), "run", "--", "touch", marker)
	want := "loghorn: the socket " + path + " is a temporary 'loghorn import -temp' store, which takes no records; unset LOGHORN_SOCKET to record to serve\n"
	if code != 1 || errOut != want {
		t.Fatalf("code %d stderr %q; want %q", code, errOut, want)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the command ran")
	}
}
