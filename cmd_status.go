package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/crash"
	"github.com/jimbeveridge/loghorn/internal/datadir"
	"github.com/jimbeveridge/loghorn/internal/incoming"
	"github.com/jimbeveridge/loghorn/internal/sock"
)

const statusUsage = `Usage: loghorn status [-env]

Show whether loghorn serve is running, where it listens and keeps its data,
any runs recorded while it was down, and the environment an OpenTelemetry
app needs to send to it. Exits 1 when serve isn't running. -env prints only
the export lines, for eval "$(loghorn status -env)".
`

// otelExports is the environment an OpenTelemetry SDK needs to send logs and
// traces to endpoint. Metrics are off: serve discards them.
func otelExports(endpoint string) string {
	return "export OTEL_EXPORTER_OTLP_ENDPOINT=" + endpoint + `
export OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
export OTEL_LOGS_EXPORTER=otlp
export OTEL_TRACES_EXPORTER=otlp
export OTEL_METRICS_EXPORTER=none
`
}

// otelEnv is otelExports with a heading, the gRPC alternative (left out
// when grpcEndpoint is "", a serve from before OTLP/gRPC) and the per-app
// line.
func otelEnv(endpoint, grpcEndpoint string) string {
	grpc := ""
	if grpcEndpoint != "" {
		grpc = "# gRPC exporters: OTEL_EXPORTER_OTLP_ENDPOINT=" + grpcEndpoint +
			" OTEL_EXPORTER_OTLP_PROTOCOL=grpc OTEL_EXPORTER_OTLP_INSECURE=true\n"
	}
	return "# OpenTelemetry clients: send logs and traces to loghorn\n" +
		otelExports(endpoint) + grpc +
		"# and per app: export OTEL_SERVICE_NAME=<your service>\n"
}

func cmdStatus(args []string, env cliEnv) int {
	fs := newFlagSet("status", statusUsage, env)
	envOnly := fs.Bool("env", false, "print only the OpenTelemetry export lines")
	pos, code, ok := parseCmd(fs, args, true)
	if !ok {
		return code
	}
	if len(pos) > 0 {
		return usageError(env, "status takes no arguments")
	}
	path := sock.DefaultPath()
	sess, err := sock.Probe(path)
	up := err == nil

	endpoint, grpcEndpoint := "", ""
	if up {
		endpoint = sess.OTLPEndpoint()
		if sess.OTLPGRPCPort != 0 {
			grpcEndpoint = sess.OTLPGRPCEndpoint()
		}
	} else {
		cfg, _, cerr := config.LoadUser()
		if cerr != nil {
			fmt.Fprintln(env.stderr, "loghorn:", cerr)
			return 2
		}
		ports := cfg.Serve.Resolved()
		endpoint = "http://127.0.0.1:" + strconv.Itoa(ports.OTLPHTTP)
		grpcEndpoint = "http://127.0.0.1:" + strconv.Itoa(ports.OTLPGRPC)
	}
	if *envOnly {
		fmt.Fprint(env.stdout, otelExports(endpoint))
		return 0
	}

	if up && sess.Temp {
		fmt.Fprintf(env.stdout, "serve: a temporary store of 'loghorn import -temp' (pid %d, since %s); nothing is stored\nsource: %s\nsocket: %s\nweb: %s\n",
			sess.PID, sess.Started.Local().Format("2006-01-02 15:04:05"), sess.Source, sess.Socket, sess.WebURL())
		return 0
	}
	dataDir := sess.DataDir
	if up {
		inside := ""
		if sess.OneShot {
			inside = " inside 'loghorn run -serve', until that run ends"
		}
		fmt.Fprintf(env.stdout, "serve: running%s (pid %d, since %s, version %s)\n",
			inside, sess.PID, sess.Started.Local().Format("2006-01-02 15:04:05"), sess.Version)
		fmt.Fprintf(env.stdout, "data: %s\nsocket: %s\nweb: %s\notlp/http: %s\n",
			sess.DataDir, sess.Socket, sess.WebURL(), sess.OTLPEndpoint())
		if sess.OTLPGRPCPort != 0 {
			fmt.Fprintf(env.stdout, "otlp/grpc: %s\n", sess.OTLPGRPCEndpoint())
		}
		fmt.Fprint(env.stdout, storageLines(path))
	} else {
		if errors.Is(err, sock.ErrNotRunning) {
			fmt.Fprintln(env.stderr, "loghorn: "+notRunningMessage(path))
		} else {
			fmt.Fprintf(env.stderr, "loghorn: serve on %s: %v\n", path, err)
		}
		dataDir = downDataLine(env, path)
	}
	if line := incomingSummary(dataDir); line != "" {
		fmt.Fprintln(env.stdout, line)
	}
	if line := crashSummary(dataDir, time.Now()); line != "" {
		fmt.Fprintln(env.stdout, line)
	}
	fmt.Fprintln(env.stdout)
	fmt.Fprint(env.stdout, otelEnv(endpoint, grpcEndpoint))
	if !up {
		return 1
	}
	return 0
}

// downDataLine prints where serve would keep its data and listen, for a
// serve that isn't running, and returns the data folder ("" when unknown).
func downDataLine(env cliEnv, socket string) string {
	dir, err := datadir.Dir()
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return ""
	}
	note := ""
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		note = " (not created yet)"
	}
	fmt.Fprintf(env.stdout, "data: %s%s\nsocket: %s\n", dir, note, socket)
	return dir
}

// incomingSummary describes the runs recorded while serve was down, or "".
func incomingSummary(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	list, err := incoming.List(dataDir)
	if err != nil || len(list) == 0 {
		return ""
	}
	runs := "runs"
	if len(list) == 1 {
		runs = "run"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "incoming: %d %s recorded while serve was down", len(list), runs)
	if t := list[0].Meta.Started; !t.IsZero() {
		fmt.Fprintf(&b, ", oldest %s", t.Local().Format(stampFor(t)))
	}
	return b.String()
}

// crashRecent is how long status mentions a crash.
const crashRecent = 7 * 24 * time.Hour

// crashSummary points at 'loghorn bug' when serve crashed in the last week,
// or is "".
func crashSummary(dataDir string, now time.Time) string {
	if dataDir == "" {
		return ""
	}
	r, ok, err := crash.Latest(dataDir)
	if err != nil || !ok || now.Sub(r.Time) > crashRecent {
		return ""
	}
	return fmt.Sprintf("crash: serve crashed at %s; 'loghorn bug' reports it", r.Time.Local().Format(stampFor(r.Time)))
}

// stampFor shows a time of day for today, and the date otherwise.
func stampFor(t time.Time) string {
	if y, m, d := t.Local().Date(); time.Now().Year() == y && time.Now().Month() == m && time.Now().Day() == d {
		return "15:04"
	}
	return "2006-01-02 15:04"
}
