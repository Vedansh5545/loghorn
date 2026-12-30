package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/otlp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

// helperVar makes the test binary run as a command that collect starts, or as
// collect itself ("collect", whose own command is then the helper named by
// childVar).
const (
	helperVar = "LOGHORN_COLLECT_HELPER"
	childVar  = "LOGHORN_COLLECT_CHILD"
	dirVar    = "LOGHORN_COLLECT_DIR"
	markVar   = "LOGHORN_COLLECT_MARK"
	statusVar = "LOGHORN_COLLECT_STATUS"
)

func TestMain(m *testing.M) {
	if name := os.Getenv(helperVar); name != "" {
		if err := runHelper(name); err != nil {
			fmt.Fprintln(os.Stderr, name+":", err)
			os.Exit(99)
		}
		status, _ := strconv.Atoi(os.Getenv(statusVar))
		os.Exit(status)
	}
	os.Exit(m.Run())
}

func runHelper(name string) error {
	mark := func() error { return os.WriteFile(os.Getenv(markVar), nil, 0o600) }
	switch name {
	case "exit":
		return nil
	case "mark":
		return mark()
	case "collect":
		os.Setenv(helperVar, os.Getenv(childVar))
		args := os.Args[1:]
		if len(args) == 0 {
			args = os.Args[:1]
		}
		os.Exit(Run(Options{Prog: "loghorn", Dir: os.Getenv(dirVar), Args: args, Stderr: os.Stderr}))
	case "sdk":
		return sendSDK()
	case "unwritable-sdk":
		if err := os.Chmod(os.Getenv(dirVar), 0o500); err != nil {
			return err
		}
		_ = sendSDK() // its exports fail
		return nil
	case "post":
		return postAll()
	case "fixed":
		// Apps that ignore OTEL_EXPORTER_OTLP_ENDPOINT.
		for _, u := range strings.Fields(os.Getenv(markVar)) {
			os.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", u)
			if err := post("logs", logJSON(u)); err != nil {
				return err
			}
		}
		return nil
	case "malformed":
		if err := post("logs", "{"); err == nil {
			return errors.New("a malformed request was accepted")
		}
		return nil
	case "cut-off":
		addr := strings.TrimPrefix(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"), "http://")
		c, err := net.Dial("tcp", addr)
		if err != nil {
			return err
		}
		_, err = io.WriteString(c, "POST /v1/logs HTTP/1.1\r\nHost: "+addr+
			"\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n"+`{"resource`)
		return errors.Join(err, c.Close())
	case "orphan":
		return post("traces", `{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10",`+
			`"spanId":"0102030405060708","parentSpanId":"1112131415161718","flags":256,"name":"x"}]}]}]}`)
	case "twenty":
		for i := range 20 {
			if err := post("logs", logJSON(strconv.Itoa(i))); err != nil {
				return err
			}
		}
		if err := mark(); err != nil {
			return err
		}
		// Alive until collect is gone, and then not much longer.
		for start := time.Now(); time.Since(start) < 30*time.Second && post("logs", `{}`) == nil; {
			time.Sleep(50 * time.Millisecond)
		}
		return nil
	case "one-then-killed":
		if err := post("logs", logJSON("kept")); err != nil {
			return err
		}
		self, err := os.FindProcess(os.Getpid())
		if err != nil {
			return err
		}
		if err := self.Kill(); err != nil {
			return err
		}
		time.Sleep(10 * time.Second)
		return errors.New("still alive")
	case "leave-sender":
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), helperVar+"=sender")
		if err := cmd.Start(); err != nil {
			return err
		}
		// Gone only once the sender has got through.
		for start := time.Now(); time.Since(start) < 10*time.Second; time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(os.Getenv(markVar)); err == nil {
				return nil
			}
		}
		return errors.New("the sender never sent")
	case "sender":
		for start := time.Now(); time.Since(start) < 20*time.Second; time.Sleep(50 * time.Millisecond) {
			if err := post("logs", logJSON("late")); err != nil {
				return nil // collect has gone
			}
			if err := mark(); err != nil {
				return err
			}
		}
		return nil
	}
	return errors.New("unknown helper")
}

// sendSDK sends a span over gRPC and a log record over HTTP, configured only by
// the environment, and flushes them as an app does at exit.
func sendSDK() error {
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {}))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	texp, err := otlptracegrpc.New(ctx)
	if err != nil {
		return err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(texp))
	_, span := tp.Tracer("app").Start(ctx, "work")
	span.End()
	lexp, err := otlploghttp.New(ctx)
	if err != nil {
		return err
	}
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewBatchProcessor(lexp)))
	var r otellog.Record
	r.SetTimestamp(time.Now())
	r.SetBody(attribute.StringValue("hello"))
	lp.Logger("app").Emit(ctx, r)
	return errors.Join(tp.Shutdown(ctx), lp.Shutdown(ctx))
}

func post(signal, body string) error {
	client := http.Client{Timeout: 5 * time.Second}
	resp, err := client.Post(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")+"/v1/"+signal, "application/json", strings.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: status %d", signal, resp.StatusCode)
	}
	return nil
}

func logJSON(body string) string {
	return `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"body":{"stringValue":"` + body + `"}}]}]}]}`
}

// postAll sends one request of each signal by hand, ignoring
// OTEL_RESOURCE_ATTRIBUTES. Each has the same four resources.
func postAll() error {
	attr := func(k, v string) string {
		return `"resource":{"attributes":[{"key":"` + k + `","value":{"stringValue":"` + v + `"}}]},`
	}
	resources := []string{"", attr("team", "own"), attr("service.name", "unknown_service:node"), attr("service.name", "mine")}
	for _, s := range []struct{ signal, list, scope string }{
		{"logs", "resourceLogs", `"scopeLogs":[{"logRecords":[{"body":{"stringValue":"x"}}]}]`},
		{"traces", "resourceSpans", `"scopeSpans":[{"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"x"}]}]`},
		{"metrics", "resourceMetrics", `"scopeMetrics":[{"metrics":[{"name":"x","gauge":{"dataPoints":[{"asInt":"1"}]}}]}]`},
	} {
		var items []string
		for _, r := range resources {
			items = append(items, "{"+r+s.scope+"}")
		}
		if err := post(s.signal, `{"`+s.list+`":[`+strings.Join(items, ",")+`]}`); err != nil {
			return err
		}
	}
	return nil
}

// cleanEnv removes what a CI job or a developer's shell sets that changes what
// collect writes, and makes helper the command's part.
func cleanEnv(t *testing.T, helper string) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "OTEL_") || strings.HasPrefix(k, "GITHUB_") || strings.HasPrefix(k, "LOGHORN_CI_") {
			t.Setenv(k, "") // restores it after the test
			os.Unsetenv(k)
		}
	}
	t.Setenv(helperVar, helper)
}

// run runs collect in this process on args, or on the helper with none.
func run(t *testing.T, dir string, args ...string) (status int, stderr string) {
	t.Helper()
	return runOn(t, 0, 0, dir, args...)
}

// runOn is run on the given ports. The default ones may be a serve's.
func runOn(t *testing.T, httpPort, grpcPort int, dir string, args ...string) (status int, stderr string) {
	t.Helper()
	if len(args) == 0 {
		args = os.Args[:1]
	}
	var b bytes.Buffer
	status = Run(Options{Prog: "loghorn", Dir: dir, Args: args, Stderr: &b, HTTPPort: httpPort, GRPCPort: grpcPort})
	for line := range strings.Lines(b.String()) {
		if !strings.HasPrefix(line, "loghorn: ") {
			t.Errorf("stderr line %q does not start with loghorn: ", line)
		}
	}
	return status, b.String()
}

// only returns the one file in dir whose name ends in suffix.
func only(t *testing.T, dir, suffix string) string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, "*"+suffix))
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 1 {
		t.Fatalf("files *%s = %v, want one", suffix, m)
	}
	return m[0]
}

func readSummary(t *testing.T, dir string) summary {
	t.Helper()
	b, err := os.ReadFile(only(t, dir, ".collect.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s summary
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func assertEnded(t *testing.T, s summary, status int) {
	t.Helper()
	if s.Ended.IsZero() || s.ExitStatus == nil || *s.ExitStatus != status {
		t.Errorf("summary = %+v, want ended with status %d", s, status)
	}
}

// resources returns the attributes of every resource in the only file of sig.
func resources(t *testing.T, dir string, sig otlp.Signal) []map[string]string {
	t.Helper()
	var out []map[string]string
	add := func(r *resourcepb.Resource) {
		m := map[string]string{}
		for _, kv := range r.GetAttributes() {
			if _, ok := m[kv.Key]; ok {
				t.Errorf("%s: attribute %s is there twice", sig, kv.Key)
			}
			m[kv.Key] = kv.GetValue().GetStringValue()
		}
		out = append(out, m)
	}
	decode := func(line string, m proto.Message) {
		if err := otlp.UnmarshalJSON([]byte(line), m); err != nil {
			t.Fatal(err)
		}
	}
	for _, line := range lines(t, only(t, dir, "."+sig.String()+".jsonl")) {
		switch sig {
		case otlp.Logs:
			var m collogspb.ExportLogsServiceRequest
			decode(line, &m)
			for _, r := range m.ResourceLogs {
				add(r.Resource)
			}
		case otlp.Traces:
			var m coltracepb.ExportTraceServiceRequest
			decode(line, &m)
			for _, r := range m.ResourceSpans {
				add(r.Resource)
			}
		case otlp.Metrics:
			var m colmetricspb.ExportMetricsServiceRequest
			decode(line, &m)
			for _, r := range m.ResourceMetrics {
				add(r.Resource)
			}
		}
	}
	return out
}

func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs Unix signals")
	}
}

func TestRunStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		exit string // the helper's status
		args []string
		want int
		unix bool
	}{
		{name: "success", exit: "0", want: 0},
		{name: "failure", exit: "3", want: 3},
		{name: "killed", args: []string{"sh", "-c", "kill -TERM $$"}, want: 143, unix: true},
		{name: "not found", args: []string{"no-such-command-xyz"}, want: 127},
		{name: "no such path", args: []string{filepath.Join(t.TempDir(), "missing")}, want: 127},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unix {
				skipOnWindows(t)
			}
			cleanEnv(t, "exit")
			t.Setenv(statusVar, tc.exit)
			dir := filepath.Join(t.TempDir(), "a", "out")
			status, stderr := run(t, dir, tc.args...)
			if status != tc.want {
				t.Errorf("status = %d, want %d; stderr:\n%s", status, tc.want, stderr)
			}
			s := readSummary(t, dir)
			assertEnded(t, s, tc.want)
			if want := "loghorn: collecting OTLP to " + dir + " (run " + s.RunID + ")\n"; !strings.HasPrefix(stderr, want) {
				t.Errorf("stderr = %q, want it to start %q", stderr, want)
			}
		})
	}
}

func TestRunDirIsAFile(t *testing.T) {
	cleanEnv(t, "mark")
	mark := filepath.Join(t.TempDir(), "mark")
	t.Setenv(markVar, mark)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	status, stderr := run(t, file)
	if status != 1 || stderr == "" {
		t.Errorf("status = %d, stderr = %q; want 1 and a reason", status, stderr)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("the command was started")
	}
}

func TestRunCapturesSDK(t *testing.T) {
	cleanEnv(t, "sdk")
	t.Setenv("GITHUB_JOB", "unit tests")
	dir := t.TempDir()
	status, stderr := run(t, dir)
	if status != 0 {
		t.Fatalf("status = %d; stderr:\n%s", status, stderr)
	}
	s := readSummary(t, dir)
	for _, sig := range []otlp.Signal{otlp.Logs, otlp.Traces} {
		rs := resources(t, dir, sig)
		if len(rs) != 1 || rs[0]["loghorn.run.id"] != s.RunID {
			t.Errorf("%s resources = %v, want one with run ID %s", sig, rs, s.RunID)
		}
		if want := s.RunID + ".unit-tests." + sig.String() + ".jsonl"; filepath.Base(only(t, dir, "."+sig.String()+".jsonl")) != want {
			t.Errorf("no file named %s", want)
		}
	}
	if s.LogRecords != 1 || s.Spans != 1 || s.Metrics != 0 {
		t.Errorf("summary = %+v, want 1 log record and 1 span", s)
	}
	if want := "loghorn: collected 1 log record, 1 span and 0 metric points\n"; !strings.HasSuffix(stderr, want) {
		t.Errorf("stderr = %q, want it to end %q", stderr, want)
	}
	if strings.Contains(stderr, "never arrived") {
		t.Errorf("stderr = %q, want no missing parent", stderr)
	}
}

// A matrix job's label is in the file names and its values are attributes. The
// variables that carry them don't reach the command.
func TestRunMatrix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	cleanEnv(t, "")
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_JOB", "integration")
	t.Setenv("LOGHORN_CI_MATRIX", `{"shard":2}`)
	t.Setenv("LOGHORN_CI_LABEL", "2")
	dir := t.TempDir()
	status, stderr := run(t, dir, "sh", "-c", `[ -z "${LOGHORN_CI_MATRIX+x}${LOGHORN_CI_LABEL+x}" ]`)
	if status != 0 {
		t.Errorf("the command sees LOGHORN_CI_MATRIX or LOGHORN_CI_LABEL (status %d); stderr:\n%s", status, stderr)
	}
	s := readSummary(t, dir)
	if got := s.Resource["github.matrix.shard"]; got != "2" {
		t.Errorf("github.matrix.shard = %q, want 2", got)
	}
	if got, want := filepath.Base(only(t, dir, ".collect.json")), s.RunID+".integration-2.collect.json"; got != want {
		t.Errorf("the summary is %s, want %s", got, want)
	}
}

func TestRunFillsAttributes(t *testing.T) {
	cleanEnv(t, "post")
	// %FF is not valid UTF-8, which a protobuf string must be.
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "team=payments,note=a%20b,service.name=other,loghorn.run.id=outer,bad=%FF")
	t.Setenv("OTEL_SERVICE_NAME", "api")
	dir := t.TempDir()
	status, stderr := run(t, dir)
	if status != 0 {
		t.Fatalf("status = %d; stderr:\n%s", status, stderr)
	}
	s := readSummary(t, dir)
	for k, want := range map[string]string{
		"team": "payments", "note": "a b", "service.name": "api", "loghorn.run.id": s.RunID, "bad": "\uFFFD",
	} {
		if s.Resource[k] != want {
			t.Errorf("summary resource %s = %q, want %q", k, s.Resource[k], want)
		}
	}
	with := func(k, v string) map[string]string {
		m := maps.Clone(s.Resource)
		m[k] = v
		return m
	}
	want := []map[string]string{s.Resource, with("team", "own"), s.Resource, with("service.name", "mine")}
	for _, sig := range []otlp.Signal{otlp.Logs, otlp.Traces, otlp.Metrics} {
		if got := resources(t, dir, sig); !reflect.DeepEqual(got, want) {
			t.Errorf("%s resources = %v, want %v", sig, got, want)
		}
	}
	if s.LogRecords != 4 || s.Spans != 4 || s.Metrics != 4 {
		t.Errorf("summary = %+v, want 4 of each signal", s)
	}
}

func TestAttributes(t *testing.T) {
	ident := []otlp.ResourceAttr{{Key: "host.name", Value: "h"}, {Key: "zone", Value: "ident"}}
	for _, tc := range []struct {
		name    string
		environ []string
		want    []otlp.ResourceAttr
	}{
		{"none", nil, []otlp.ResourceAttr{{Key: "host.name", Value: "h"}, {Key: "zone", Value: "ident"}, {Key: "loghorn.run.id", Value: "id"}}},
		{
			"sorted, user first, own run ID",
			[]string{"OTEL_RESOURCE_ATTRIBUTES=zone=z,loghorn.run.id=outer,=nokey,empty=,app=a"},
			[]otlp.ResourceAttr{{Key: "app", Value: "a"}, {Key: "empty"}, {Key: "zone", Value: "z"}, {Key: "host.name", Value: "h"}, {Key: "loghorn.run.id", Value: "id"}},
		},
		{
			"empty service name is none",
			[]string{"OTEL_RESOURCE_ATTRIBUTES=service.name=", "OTEL_SERVICE_NAME="},
			[]otlp.ResourceAttr{{Key: "host.name", Value: "h"}, {Key: "zone", Value: "ident"}, {Key: "loghorn.run.id", Value: "id"}},
		},
		{
			"empty OTEL_SERVICE_NAME leaves the attribute",
			[]string{"OTEL_RESOURCE_ATTRIBUTES=service.name=api", "OTEL_SERVICE_NAME="},
			[]otlp.ResourceAttr{{Key: "service.name", Value: "api"}, {Key: "host.name", Value: "h"}, {Key: "zone", Value: "ident"}, {Key: "loghorn.run.id", Value: "id"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := attributes(tc.environ, ident, "id"); !slices.Equal(got, tc.want) {
				t.Errorf("attributes = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRunNothingReceived(t *testing.T) {
	cleanEnv(t, "exit")
	_, stderr := run(t, t.TempDir())
	last := stderr[strings.LastIndex(strings.TrimSuffix(stderr, "\n"), "\n")+1:]
	for _, want := range []string{"loghorn: warning: ", "OpenTelemetry SDK", "OTEL_SDK_DISABLED"} {
		if !strings.Contains(last, want) {
			t.Errorf("last line = %q, want it to contain %q", last, want)
		}
	}
}

func TestRunRefusedRequest(t *testing.T) {
	cleanEnv(t, "malformed")
	dir := t.TempDir()
	status, stderr := run(t, dir)
	if status != 0 {
		t.Errorf("status = %d", status)
	}
	if want := "loghorn: warning: refused 1 request, "; !strings.Contains(stderr, want) {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	if s := readSummary(t, dir); s.RefusedRequests != 1 {
		t.Errorf("summary = %+v, want 1 refused request", s)
	}
}

func TestRunCutOffRequest(t *testing.T) {
	cleanEnv(t, "cut-off")
	dir := t.TempDir()
	status, stderr := run(t, dir)
	if status != 0 {
		t.Errorf("status = %d", status)
	}
	if want := "loghorn: warning: 1 request was cut off or came too late; its records may be missing\n"; !strings.Contains(stderr, want) {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	for _, not := range []string{"no telemetry arrived", "refused"} {
		if strings.Contains(stderr, not) {
			t.Errorf("stderr = %q, want no %q", stderr, not)
		}
	}
	if s := readSummary(t, dir); s.CutOffRequests != 1 || s.RefusedRequests != 0 {
		t.Errorf("summary = %+v, want 1 request cut off and none refused", s)
	}
}

func TestRunMissingParent(t *testing.T) {
	cleanEnv(t, "orphan")
	dir := t.TempDir()
	status, stderr := run(t, dir)
	if status != 0 {
		t.Errorf("status = %d", status)
	}
	want := "loghorn: warning: 1 span has a parent that never arrived; the capture may be incomplete\n"
	before, _, _ := strings.Cut(stderr, "loghorn: collected")
	if !strings.Contains(before, want) || before == stderr {
		t.Errorf("stderr = %q, want %q before the collected line", stderr, want)
	}
	if s := readSummary(t, dir); s.SpansMissingParent != 1 {
		t.Errorf("summary = %+v, want 1 span with a missing parent", s)
	}
}

// startCollect starts collect in its own process, on args or the helper child.
func startCollect(t *testing.T, dir, child string, args ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	cleanEnv(t, "collect")
	t.Setenv(childVar, child)
	t.Setenv(dirVar, dir)
	cmd := exec.Command(os.Args[0], args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd, &stderr
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	for start := time.Now(); time.Since(start) < 15*time.Second; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	t.Fatalf("%s never appeared", path)
}

func TestRunForwardsSIGTERM(t *testing.T) {
	skipOnWindows(t)
	for name, sig := range map[string]syscall.Signal{"TERM": syscall.SIGTERM, "HUP": syscall.SIGHUP, "INT": syscall.SIGINT} {
		t.Run(name, func(t *testing.T) {
			dir, mark := t.TempDir(), filepath.Join(t.TempDir(), "mark")
			t.Setenv(markVar, mark)
			// It gives up by itself, so a lost signal fails the test and
			// leaves nothing behind. Stdin is not a terminal, so INT too.
			script := `trap 'exit 5' ` + name + `; : > "$` + markVar + `"; i=0; while [ $i -lt 200 ]; do sleep 0.05; i=$((i+1)); done`
			cmd, stderr := startCollect(t, dir, "", "sh", "-c", script)
			waitForFile(t, mark)
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			if got := cmd.ProcessState.ExitCode(); got != 5 {
				t.Errorf("status = %d, want 5; stderr:\n%s", got, stderr)
			}
			assertEnded(t, readSummary(t, dir), 5)
		})
	}
}

func TestRunSignalWhileDraining(t *testing.T) {
	skipOnWindows(t)
	dir, mark := t.TempDir(), filepath.Join(t.TempDir(), "mark")
	t.Setenv(markVar, mark)
	cmd, stderr := startCollect(t, dir, "leave-sender")
	waitForFile(t, mark)
	// The command ends at once, or after 1 s when built with -race, which sleeps
	// at exit. Its sender then keeps collect draining for 3 s.
	time.Sleep(2 * time.Second)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if got := cmd.ProcessState.ExitCode(); got != 0 {
		t.Errorf("status = %d, want the command's 0; stderr:\n%s", got, stderr)
	}
	assertEnded(t, readSummary(t, dir), 0)
}

func TestRunKilled(t *testing.T) {
	skipOnWindows(t)
	dir, mark := t.TempDir(), filepath.Join(t.TempDir(), "mark")
	t.Setenv(markVar, mark)
	cmd, _ := startCollect(t, dir, "twenty")
	waitForFile(t, mark)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if got := lines(t, only(t, dir, ".logs.jsonl")); len(got) != 20 {
		t.Errorf("lines = %d, want 20", len(got))
	} else {
		for _, line := range got {
			if !json.Valid([]byte(line)) {
				t.Errorf("line %q is not whole", line)
			}
		}
	}
	if s := readSummary(t, dir); !s.Ended.IsZero() || s.ExitStatus != nil {
		t.Errorf("summary = %+v, want no end", s)
	}
}

func TestRunChildKilled(t *testing.T) {
	skipOnWindows(t)
	cleanEnv(t, "one-then-killed")
	dir := t.TempDir()
	if status, stderr := run(t, dir); status != 137 {
		t.Errorf("status = %d, want 137; stderr:\n%s", status, stderr)
	}
	if got := lines(t, only(t, dir, ".logs.jsonl")); len(got) != 1 || !strings.Contains(got[0], "kept") {
		t.Errorf("lines = %q, want the one sent", got)
	}
	assertEnded(t, readSummary(t, dir), 137)
}

func TestRunLeftoverSender(t *testing.T) {
	skipOnWindows(t)
	cleanEnv(t, "leave-sender")
	t.Setenv(markVar, filepath.Join(t.TempDir(), "mark"))
	dir := t.TempDir()
	start := time.Now()
	status, stderr := run(t, dir)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("collect took %v, want at most 5s", took)
	}
	if status != 0 {
		t.Errorf("status = %d; stderr:\n%s", status, stderr)
	}
	s := readSummary(t, dir)
	assertEnded(t, s, 0)
	if got := lines(t, only(t, dir, ".logs.jsonl")); len(got) != s.LogRecords || len(got) < 2 {
		t.Errorf("lines = %d, summary has %d; want the same, and what came after the command's end", len(got), s.LogRecords)
	}
}

func TestRunFailedWrites(t *testing.T) {
	skipOnWindows(t)
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	cleanEnv(t, "unwritable-sdk")
	dir := t.TempDir()
	t.Setenv(dirVar, dir)
	t.Setenv(statusVar, "4")
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	start := time.Now()
	status, stderr := run(t, dir)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("collect took %v, want at most 5s", took)
	}
	if status != 4 {
		t.Errorf("status = %d, want the command's 4", status)
	}
	if n := strings.Count(stderr, "loghorn: warning: can't write telemetry: "); n != 1 {
		t.Errorf("the reason is given %d times, want once; stderr:\n%s", n, stderr)
	}
	if want := "loghorn: warning: 2 requests could not be written"; !strings.Contains(stderr, want) {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		o    Options
		want string
	}{
		{Options{Prog: "loghorn-ci", Args: []string{"x"}}, "-output-dir is required: the directory to write the files to"},
		{Options{Prog: "loghorn-ci", Dir: "d"}, "collect needs a command: loghorn-ci collect -output-dir DIR -- <command>"},
		{Options{Prog: "loghorn-ci", Dir: "d", Args: []string{"x"}}, ""},
		{Options{Prog: "loghorn-ci", Dir: "d", Args: []string{"x"}, HTTPPort: 65536}, "-otlp-http-port must be 0 to 65535, not 65536"},
		{Options{Prog: "loghorn-ci", Dir: "d", Args: []string{"x"}, GRPCPort: -1}, "-otlp-grpc-port must be 0 to 65535, not -1"},
	} {
		got := ""
		if err := tc.o.Check(); err != nil {
			got = err.Error()
		}
		if got != tc.want {
			t.Errorf("Check(%+v) = %q, want %q", tc.o, got, tc.want)
		}
	}
}

func TestFlags(t *testing.T) {
	var o Options
	fs := flag.NewFlagSet("collect", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	Flags(fs, &o)
	if err := fs.Parse([]string{"-output-dir", "my out", "-grpc", "-otlp-http-port", "0", "--", "go", "test", "-v"}); err != nil {
		t.Fatal(err)
	}
	if o.Dir != "my out" || !o.GRPC || o.HTTPPort != 0 || o.GRPCPort != 4317 || !slices.Equal(fs.Args(), []string{"go", "test", "-v"}) {
		t.Errorf("options = %+v, args = %v", o, fs.Args())
	}
	if u := Usage("loghorn-ci"); !strings.HasPrefix(u, "Usage: loghorn-ci collect -output-dir DIR [flags] [--] <command> [args...]\n") {
		t.Errorf("usage = %q", u)
	}
}

func TestCounted(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{{0, "0 spans"}, {1, "1 span"}, {999, "999 spans"}, {1204, "1,204 spans"}, {1234567, "1,234,567 spans"}} {
		if got := counted(tc.n, "span"); got != tc.want {
			t.Errorf("counted(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}
