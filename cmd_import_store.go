package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/jimbeveridge/loghorn/internal/capture"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/ingest"
	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/recorder"
	"github.com/jimbeveridge/loghorn/internal/shipper"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/wrap"
)

// importTarget probes the serve a stored import goes to, before anything is
// read or fetched. Serve down, an erroring socket and a Temp store are
// reported on stderr and ok is false, with the exit status in code.
func importTarget(env cliEnv) (path string, sess sock.Session, code int, ok bool) {
	path = sock.DefaultPath()
	sess, err := sock.Probe(path)
	switch {
	case errors.Is(err, sock.ErrNotRunning):
		fmt.Fprintf(env.stderr, "loghorn: %s.\n", downMessage(path))
		fmt.Fprintln(env.stderr, "Not importing. Start serve, or rerun with -temp for a temporary store that stores nothing.")
		return path, sess, 1, false
	case err != nil:
		fmt.Fprintf(env.stderr, "loghorn: serve on %s: %v\n", path, err)
		return path, sess, 1, false
	case sess.Temp:
		fmt.Fprintf(env.stderr, "loghorn: %s is a temporary 'loghorn import -temp' store; not importing into it\n", path)
		return path, sess, 1, false
	}
	return path, sess, 0, true
}

// importHeader is the request's first line: the app of records that name
// none, the import's run id, serve-side input settings and the attributes
// every log line gets. A span line is stored as it is, so it must carry its
// own (ghtrace writes them).
func importHeader(app, runID string, in config.Input, attrs map[string]string) sock.ImportHeader {
	h := sock.ImportHeader{App: app, RunID: runID, Attrs: attrs}
	// config.Input is plain data, so Marshal cannot fail.
	if b, err := json.Marshal(in); err == nil {
		h.Input = b
	}
	return h
}

// storeLog stores a file or stdin in the serve at path: it frames the data as
// run does and streams each record to serve, which answers once they are
// committed. A folder, or a file of telemetry, goes to storeTelemetry instead.
// The summary goes to stderr only.
func storeLog(o importOpts, path string, sess sock.Session, cfg config.Config, env cliEnv) int {
	var data io.Reader
	frame := configuredFrame(cfg)
	var joinQuiet time.Duration
	switch o.src.kind {
	case "dir":
		return storeDir(o, path, sess, cfg, env)
	case "file":
		f, err := os.Open(o.src.value)
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return 1
		}
		defer f.Close()
		src, err := capture.OpenFile(o.src.value)
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return 1
		}
		if !src.Empty() {
			return storeTelemetry(src, o, path, sess, cfg, env)
		}
		data = f
		joinQuiet = -1
		if storedLogName(o.src.value) {
			frame = ingest.Stored
		}
	default:
		data = env.stdin
	}
	app := importApp(o.app, o.src, "")
	runID := otlp.NewRunID(time.Now())
	var attrs map[string]string
	if o.tests {
		attrs = map[string]string{"loghorn.test": "true"}
	}
	stream, err := shipper.Import(path, importHeader(app, runID, cfg.Input, attrs))
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return 1
	}
	// The first send error ends the import at once, even while the input is
	// still being read (a live stdin may never end).
	sendErr := make(chan error, 1)
	rec := recorder.New(recorder.Options{Input: cfg.Input, Sink: func(line []byte) {
		if err := stream.Line(line); err != nil {
			select {
			case sendErr <- err:
			default:
			}
		}
	}})
	done := make(chan error, 1)
	go func() {
		done <- wrap.Pipe(data, wrap.Options{Recorder: rec, Frame: frame, JoinQuiet: joinQuiet, Stdout: io.Discard})
	}()
	var perr error
	select {
	case perr = <-done:
		select {
		case perr2 := <-sendErr:
			perr = perr2
		default:
		}
	case perr = <-sendErr:
	}
	if perr != nil {
		// No Close: it would report what was sent as a finished import.
		fmt.Fprintln(env.stderr, "loghorn:", perr)
		fmt.Fprintln(env.stderr, "loghorn: what serve already stored is kept; importing again stores it again")
		return 1
	}
	res, err := stream.Close()
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return 1
	}
	mode, url := "as app "+app, sess.WebURL()
	if o.tests {
		mode, url = "as test data in app "+app, url+"?mode=tests"
	}
	fmt.Fprintf(env.stderr, "loghorn: stored %s from %s %s (import %s); web view at %s\n",
		count(res.Records, "record"), importName(o.src, ghjob.Ref{}), mode, runID, url)
	if res.Skipped > 0 {
		fmt.Fprintf(env.stderr, "loghorn: %s skipped\n", count(res.Skipped, "line"))
	}
	return 0
}
