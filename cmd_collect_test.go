package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
)

// collectOutput is what the "collect-child" helper writes to stdout: bytes a
// pass-through that read lines or cleaned text would change.
const collectOutput = "one\r\n\x1b[31mtwo\x1b[0m\x00\xff\nno newline"

// collectChild is a command under collect: it prints collectOutput and exports
// one log record to whatever OTEL_EXPORTER_OTLP_* names.
func collectChild() int {
	os.Stdout.WriteString(collectOutput)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	exp, err := otlploghttp.New(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "exporter:", err)
		return 98
	}
	provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)))
	var r otellog.Record
	r.SetTimestamp(time.Now())
	r.SetBody(attribute.StringValue("hello collect"))
	provider.Logger("e2e").Emit(ctx, r)
	if err := provider.Shutdown(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "shutdown:", err)
		return 97
	}
	return 0
}

// runCollect runs 'loghorn collect' over the collect-child helper in e, checks
// its status and that the child's record reached the files, and returns what
// it printed.
func runCollect(t *testing.T, e serveEnv, extra ...string) result {
	t.Helper()
	dir := t.TempDir()
	env := append([]string{"LOGHORN_TEST_HELPER=collect-child", "OTEL_SDK_DISABLED="}, extra...)
	r := e.run(t, nil, env, "collect", "-otlp-http-port", "0", "-otlp-grpc-port", "0", "-output-dir", dir, "--", os.Args[0])
	if r.code != 0 {
		t.Fatalf("collect: code %d stderr %q", r.code, r.stderr)
	}
	logs, _ := filepath.Glob(filepath.Join(dir, "*.logs.jsonl"))
	if len(logs) != 1 || !strings.Contains(readFile(t, logs[0]), "hello collect") {
		t.Fatalf("log files %q lack the child's record; stderr %q", logs, r.stderr)
	}
	return r
}

func TestCollectUsageErrors(t *testing.T) {
	isolate(t)
	dir := filepath.Join(t.TempDir(), "out")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"collect", "--", "true"}, "loghorn: -output-dir is required: the directory to write the files to\n"},
		{[]string{"collect", "-output-dir", dir}, "loghorn: collect needs a command: loghorn collect -output-dir DIR -- <command>\n"},
		{[]string{"collect", "-nope"}, "flag provided but not defined: -nope\nrun 'loghorn help collect' for its flags\n"},
	} {
		out, stderr, code := dispatchIn(t, devNull(t), c.args...)
		if code != 2 || out != "" || stderr != c.want {
			t.Errorf("%q: code %d stdout %q stderr %q", c.args, code, out, stderr)
		}
	}
	if _, err := os.Stat(dir); err == nil {
		t.Errorf("a usage error made %s", dir)
	}
}

func TestCollectLeavesServeAlone(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	app, tests := e.count1(t, false), e.count1(t, true)
	runCollect(t, e)
	if a, b := e.count1(t, false), e.count1(t, true); a != app || b != tests {
		t.Fatalf("serve's log counts changed: app %q to %q, tests %q to %q", app, a, tests, b)
	}
}

func TestCollectStdout(t *testing.T) {
	if r := runCollect(t, newServeEnv(t)); r.stdout != collectOutput {
		t.Fatalf("stdout = %q, want %q", r.stdout, collectOutput)
	}
}

func TestCollectUnderAgent(t *testing.T) {
	r := runCollect(t, newServeEnv(t), "CLAUDECODE=1")
	if r.stdout != collectOutput || !strings.Contains(r.stderr, "loghorn: collected 1 log record") {
		t.Fatalf("stdout %q stderr %q", r.stdout, r.stderr)
	}
}
