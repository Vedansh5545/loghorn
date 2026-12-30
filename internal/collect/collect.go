package collect

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/term"
	"google.golang.org/protobuf/proto"

	"github.com/jimbeveridge/loghorn/internal/identity"
	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/runner"
)

// Options is one collect.
type Options struct {
	Prog string // the program's name, for usage errors
	Dir  string // where the files go; made if missing
	GRPC bool   // the command's SDK is told to use gRPC
	// Where to listen; 0 is a free port. Flags sets OpenTelemetry's defaults.
	HTTPPort, GRPCPort int
	Args               []string  // the command
	Stderr             io.Writer // collect's own messages
}

// Flags registers collect's flags on fs into o.
func Flags(fs *flag.FlagSet, o *Options) {
	fs.StringVar(&o.Dir, "output-dir", "", "write the files to `DIR`, made if missing; files already in it are left alone (required)")
	fs.BoolVar(&o.GRPC, "grpc", false, "tell the command's OpenTelemetry SDK to use gRPC instead of HTTP; an app whose code picks its exporter works either way")
	fs.IntVar(&o.HTTPPort, "otlp-http-port", defaultHTTPPort, "OTLP/HTTP port; 0 picks a free one, or with -grpc opens none, as when the port is taken")
	fs.IntVar(&o.GRPCPort, "otlp-grpc-port", defaultGRPCPort, "OTLP/gRPC port; 0 picks a free one, or without -grpc opens none, as when the port is taken")
}

// Usage is collect's help, without its flags, for the program named prog.
func Usage(prog string) string {
	return `Usage: ` + prog + ` collect -output-dir DIR [flags] [--] <command> [args...]

Run a command, receive the OpenTelemetry logs, spans and metrics it exports,
and write them to files, exiting with the command's status. The command's own
stdout and stderr pass through and are not recorded. It needs no serve, and
is meant for CI. Flags go before the command: everything from the command on
is the command's.

The command's OpenTelemetry SDK is pointed at collect through the standard
OTEL_* variables. collect listens on this machine only, on OpenTelemetry's
default ports 4318 and 4317; when the one it needs is taken, it uses a free
port and says so. A command that opens one of those ports itself needs collect
on another: set -otlp-http-port or -otlp-grpc-port.

Each signal that arrives gets a file of OTLP/JSON, one export request per
line, and a summary file says how the run ended:

  <run ID>.logs.jsonl
  <run ID>.traces.jsonl
  <run ID>.metrics.jsonl
  <run ID>.collect.json

On GitHub Actions the job's ID follows the run ID, as in
<run ID>.<job ID>.logs.jsonl. In a matrix job, the GitHub action adds the
matrix values to it, as in <run ID>.<job ID>-2.logs.jsonl.

Every record carries the host, the git checkout, the GitHub Actions run and
whatever OTEL_RESOURCE_ATTRIBUTES sets, unless the app sets the same key.

Example:

  ` + prog + ` collect -output-dir otel-out -- npm test
`
}

// Check returns the usage error in o, if there is one.
func (o Options) Check() error {
	switch {
	case o.Dir == "":
		return errors.New("-output-dir is required: the directory to write the files to")
	case len(o.Args) == 0:
		return fmt.Errorf("collect needs a command: %s collect -output-dir DIR -- <command>", o.Prog)
	case o.HTTPPort < 0 || o.HTTPPort > 65535:
		return fmt.Errorf("-otlp-http-port must be 0 to 65535, not %d", o.HTTPPort)
	case o.GRPCPort < 0 || o.GRPCPort > 65535:
		return fmt.Errorf("-otlp-grpc-port must be 0 to 65535, not %d", o.GRPCPort)
	}
	return nil
}

// labelVar holds a matrix job's label for the file names. The GitHub action
// sets it, to what it puts in the artifact's name.
const labelVar = "LOGHORN_CI_LABEL"

// How long Run waits, once the command has ended, for what it left in flight:
// until no request has come for drainIdle, and at most drainMax.
const (
	drainIdle = 500 * time.Millisecond
	drainMax  = 3 * time.Second
)

// Run runs o.Args with its telemetry captured to files in o.Dir, and returns
// the exit status: the command's, 127 when there is no such command, or 1 when
// collect can't be set up, before the command starts. Losing telemetry is a
// warning, never a status.
func Run(o Options) int {
	say := func(format string, args ...any) {
		fmt.Fprintf(o.Stderr, "loghorn: "+format+"\n", args...)
	}
	environ := os.Environ()
	host, _ := os.Hostname()
	g, inGit := identity.ReadGit(".")
	ident := identity.Collect(environ, host, g, inGit)
	started := time.Now()
	id := newID(started)
	attrs := attributes(environ, ident, id)

	// Everything that can fail comes before the command starts.
	dir, err := filepath.Abs(o.Dir)
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err != nil {
		say("%v", err)
		return 1
	}
	job := os.Getenv("GITHUB_JOB")
	if label := os.Getenv(labelVar); job != "" && label != "" {
		job += "-" + label // the job's ID is the same for every matrix entry
	}
	name := stem(id, job)
	sumPath := filepath.Join(dir, name+".collect.json")
	sum := summary{Version: 1, RunID: id, Started: toSecond(started), Resource: map[string]string{}}
	for _, a := range attrs {
		sum.Resource[a.Key] = a.Value
	}
	if err := sum.write(sumPath); err != nil {
		say("%v", err)
		return 1
	}
	endpoint, lns, notes, err := listen(o)
	if err != nil {
		_ = os.Remove(sumPath) // a summary without an end means a killed collect
		say("%v", err)
		return 1
	}

	out := newFiles(dir, name)
	var refused, cutOff atomic.Int64
	var warn sync.Once
	recv := otlp.NewCaptureReceiver(func(sig otlp.Signal, req proto.Message) error {
		otlp.FillResource(req, attrs)
		err := out.capture(sig, req)
		if err != nil {
			warn.Do(func() { say("warning: can't write telemetry: %v", err) })
		}
		return err
	}, func() { refused.Add(1) }, func() { cutOff.Add(1) })
	say("collecting OTLP to %s (run %s)", o.Dir, id)
	for _, note := range notes {
		say("%s", note)
	}
	recv.ServeBoth(lns...)

	// Taken before the command starts and until the summary is written, so none
	// ends collect without it. Notify, not Ignore: an ignored signal stays
	// ignored in the command.
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	env := otlp.CollectEnv(environ, endpoint, id, ident, o.GRPC)
	env = slices.DeleteFunc(env, func(kv string) bool { // meant for collect alone
		return strings.HasPrefix(kv, identity.MatrixVar+"=") || strings.HasPrefix(kv, labelVar+"=")
	})
	status, startErr := runCommand(o.Args, env, sigs)

	// Only after Drain is nothing capturing.
	recv.Drain(drainIdle, drainMax)
	if err := out.close(); err != nil {
		say("warning: closing the files: %v", err)
	}
	n := out.counts()
	sum.Ended, sum.ExitStatus = toSecond(time.Now()), &status
	sum.LogRecords, sum.Spans, sum.Metrics = n.Logs, n.Spans, n.Metrics
	sum.RefusedRequests, sum.CutOffRequests = int(refused.Load()), int(cutOff.Load())
	sum.SpansMissingParent, sum.FailedWrites = n.MissingParent, n.FailedWrites
	if err := sum.write(sumPath); err != nil {
		say("warning: can't write the summary: %v", err)
	}

	if sum.FailedWrites > 0 {
		say("warning: %s could not be written", counted(sum.FailedWrites, "request"))
	}
	if sum.RefusedRequests > 0 {
		say("warning: refused %s, too large or malformed", counted(sum.RefusedRequests, "request"))
	}
	switch sum.CutOffRequests {
	case 0:
	case 1:
		say("warning: 1 request was cut off or came too late; its records may be missing")
	default:
		say("warning: %s were cut off or came too late; their records may be missing", counted(sum.CutOffRequests, "request"))
	}
	switch sum.SpansMissingParent {
	case 0:
	case 1:
		say("warning: 1 span has a parent that never arrived; the capture may be incomplete")
	default:
		say("warning: %s have a parent that never arrived; the capture may be incomplete", counted(sum.SpansMissingParent, "span"))
	}
	switch {
	case startErr != nil:
		say("%v", startErr)
	case n == counts{} && sum.RefusedRequests == 0 && sum.CutOffRequests == 0:
		say("warning: no telemetry arrived; check that the app starts an OpenTelemetry SDK, and that OTEL_SDK_DISABLED isn't true")
	default:
		say("collected %s, %s and %s", counted(n.Logs, "log record"), counted(n.Spans, "span"), counted(n.Metrics, "metric point"))
	}
	return status
}

// runCommand runs argv on collect's own stdin, stdout and stderr, forwards sigs
// to it and returns its exit status. err is why it could not be started, status then being the
// shell's 127 for a command that doesn't exist, or 1.
func runCommand(argv, env []string, sigs <-chan os.Signal) (status int, err error) {
	child, err := runner.StartChild(argv, runner.Options{Inherit: true, Env: env})
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return 127, err
		}
		return 1, err
	}
	defer child.Close()
	// At a terminal, Ctrl-C reaches the command directly.
	atTerminal := term.IsTerminal(int(os.Stdin.Fd()))
	for {
		select {
		case <-child.Exited():
			return child.ExitStatus(), nil
		case s := <-sigs:
			if sig, ok := s.(syscall.Signal); ok && (sig != syscall.SIGINT || !atTerminal) {
				_ = child.Signal(sig)
			}
		}
	}
}

// attributes is what every resource collect writes carries, unless the app set
// the key: the user's OTEL_RESOURCE_ATTRIBUTES by key, with OTEL_SERVICE_NAME
// as service.name, then ident, then the run ID. A user's loghorn.run.id is
// another run's (a collect under loghorn run) and is left out.
func attributes(environ []string, ident []otlp.ResourceAttr, runID string) []otlp.ResourceAttr {
	const service, runKey = "service.name", "loghorn.run.id"
	env := map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	user := otlp.ParseResourceAttrs(env["OTEL_RESOURCE_ATTRIBUTES"])
	if name := env["OTEL_SERVICE_NAME"]; name != "" {
		user[service] = name
	}
	if user[service] == "" {
		delete(user, service) // no name to put in place of unknown_service
	}
	delete(user, runKey)
	delete(user, "")

	var out []otlp.ResourceAttr
	seen := map[string]bool{}
	add := func(k, v string) {
		// One string that isn't UTF-8 would fail the encoding of every request.
		k, v = strings.ToValidUTF8(k, "\uFFFD"), strings.ToValidUTF8(v, "\uFFFD")
		if !seen[k] {
			seen[k] = true
			out = append(out, otlp.ResourceAttr{Key: k, Value: v})
		}
	}
	for _, k := range slices.Sorted(maps.Keys(user)) {
		add(k, user[k])
	}
	for _, a := range ident {
		add(a.Key, a.Value)
	}
	add(runKey, runID)
	return out
}

func toSecond(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }

// counted is n and the noun, plural unless n is 1: "1 span", "1,204 spans".
func counted(n int, noun string) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if n != 1 {
		noun += "s"
	}
	return s + " " + noun
}
