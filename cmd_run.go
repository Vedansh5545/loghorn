package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/datadir"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/identity"
	"github.com/jimbeveridge/loghorn/internal/incoming"
	"github.com/jimbeveridge/loghorn/internal/ingest"
	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/recorder"
	"github.com/jimbeveridge/loghorn/internal/runner"
	"github.com/jimbeveridge/loghorn/internal/serve"
	"github.com/jimbeveridge/loghorn/internal/shipper"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/svcconf"
	"github.com/jimbeveridge/loghorn/internal/wrap"
)

const runUsage = `Usage: loghorn run [flags] [--] <command> [args...]
       <command> | loghorn run [flags]

Run a command, passing its stdout and stderr through unchanged and exiting
with its status, and record its output with loghorn serve; or record piped
input, copying it to stdout. The command's OpenTelemetry SDK is pointed at
serve too. Flags go before the command: everything from the command on is the
command's. To store a finished log or file instead, use 'loghorn import'.

With no serve running, run fails before starting the command, unless -spool
(or [run] spool = true in the user config) records the run to the data folder
for serve to adopt when it next starts.

With -serve and no serve running, run starts one inside itself for this run,
on the usual data folder, socket and ports, and keeps serving the web view
after the command exits, until Ctrl-C or SIGTERM (when stdin is a terminal;
without one it stops with the run). Its exit status is still the command's.
An AI coding agent's run ignores -serve unless LOGHORN_ALLOW_AGENT=1.
`

// runFlags registers run's local flags on fs into o.
func runFlags(fs *flag.FlagSet, o *opts) {
	fs.BoolVar(&o.filter, "filter", false, "print only important records to stdout instead of everything")
	fs.BoolVar(&o.notify, "notify", false, "fire a desktop notification when fresh errors occur")
	fs.DurationVar(&o.notifyMaxAge, "notify-max-age", time.Second, "skip notifications for errors older than this (by their log timestamp; not applied to plain-text lines)")
	fs.DurationVar(&o.notifyReset, "notify-reset", 15*time.Second, "end an error burst after this quiet gap, so the next error notifies again")
	fs.BoolVar(&o.notifySound, "notify-sound", true, "play the system alert sound with notifications (with -notify)")
	fs.DurationVar(&o.grace, "shutdown-grace", 5*time.Second, "after forwarding SIGTERM to the command, SIGKILL it this much later")
}

// runTarget is where a run's records go: sink gets each framed line, childEnv
// is the command's environment (nil = loghorn's own), and finish runs once the
// input has ended.
type runTarget struct {
	sink     func([]byte)
	childEnv []string
	finish   func()
	// attach, when set, is called with the run's recorder before the command
	// starts: the incoming target stores the command's own OTLP through it,
	// which turns on the recorder's dedupe of its JSON stdout lines.
	attach func(*recorder.Recorder)
}

func cmdRun(args []string, env cliEnv) int {
	fs := newFlagSet("run", runUsage, env)
	var o opts
	runFlags(fs, &o)
	service := fs.String("service", "", "service name for the recorded output (default the command's OTEL_SERVICE_NAME, else <repo>-<command>)")
	oneShot := fs.Bool("serve", false, "with no serve running, start one inside run for this run and keep serving the web view until Ctrl-C")
	spoolFlag := fs.Bool("spool", false, "when serve isn't running, record this run to the data folder for serve to adopt when it starts, instead of failing; does nothing when serve answers (default [run] spool)")
	grpc := fs.Bool("grpc", false, "point the command's OpenTelemetry SDK at serve's OTLP/gRPC port, for apps whose code builds a gRPC exporter")
	pos, code, ok := parseCmd(fs, args, false)
	if !ok {
		return code
	}
	o.args = pos
	if len(pos) == 0 && !stdinHasInput(env.stdin) {
		return usageError(env, "run needs a command (loghorn run -- <command>) or piped input")
	}
	spool, code, ok := spoolMode(fs, *spoolFlag, env)
	if !ok {
		return code
	}
	cfg, _, cwd, code, ok := loadRepoConfig(env)
	if !ok {
		return code
	}
	runID := otlp.NewRunID(time.Now())
	svc := runService(*service, os.Environ(), cwd, pos)
	host, _ := os.Hostname()
	g, inGit := identity.ReadGit(cwd)
	ident := identity.Run(os.Environ(), host, g, inGit)

	// Decide where records go before anything starts.
	path := sock.DefaultPath()
	var target runTarget
	var srv *serve.Server
	sess, err := sock.Probe(path)
	agent := ""
	if err != nil && *oneShot {
		agent = runningUnderAgent()
	}
	switch {
	case err == nil || !*oneShot:
	case agent != "":
		tail := "Without a running serve this run fails; rerun with -spool to spool it to the data folder."
		if spool {
			tail = "Spooling this run to the data folder instead, for serve to adopt."
		}
		fmt.Fprint(env.stderr, agentServeMessage("loghorn: ignoring -serve", agent, tail))
	case errors.Is(err, sock.ErrNotRunning):
		var serr error
		if srv, serr = startOneShot(env.stderr); serr == nil {
			sess, err = srv.Session(), nil
		} else if again, perr := sock.Probe(path); perr == nil {
			// Another serve started meanwhile: use it.
			sess, err = again, nil
		} else {
			fmt.Fprintln(env.stderr, "loghorn: can't start serve: "+serr.Error())
		}
	default:
		fmt.Fprintln(env.stderr, "loghorn: -serve ignored: something is on the socket but isn't answering")
	}
	if err == nil && sess.Temp {
		fmt.Fprintf(env.stderr, "loghorn: the socket %s is a temporary 'loghorn import -temp' store, which takes no records; unset LOGHORN_SOCKET to record to serve\n", path)
		return 1
	}
	if err == nil && srv == nil && sess.OneShot {
		fmt.Fprintf(env.stderr, "loghorn: warning: the running serve is the one inside another 'loghorn run -serve' (pid %d); it stops when that run ends, and this run's records after that are lost. Start 'loghorn serve' for one that stays up.\n", sess.PID)
	}
	if err == nil {
		target = connectServe(sess, svc, runID, ident, cfg.Input, *grpc, env.stderr)
	} else {
		var code int
		if target, code, ok = serveDown(path, err, spool, len(pos) == 0, incoming.Meta{
			RunID: runID, App: svc, Input: cfg.Input, Started: time.Now(), Attrs: attrMap(ident),
		}, ident, *grpc, env.stderr); !ok {
			return code
		}
	}

	rec := recorder.New(recorder.Options{
		Sink: target.sink, Input: cfg.Input, Live: true, Alert: notifier(o, env.stderr),
		DedupeAfterOTLP: target.attach != nil,
	})
	if target.attach != nil {
		target.attach(rec)
	}
	// A one-shot serve listens for its stop signals for the whole run, so
	// none falls to the default action (which would skip srv.Close) in the
	// gap between the command's signal handling and the post-run wait.
	var sig *oneShotSignals
	if srv != nil {
		sig = newOneShotSignals()
	}
	var status int
	if len(pos) > 0 {
		status = runChild(o, cfg, rec, target, env, sig.childExited)
	} else {
		pipeDone := sig.stopDuringPipe(srv, target, env.stderr)
		err := wrap.Pipe(env.stdin, wrap.Options{
			Recorder:  rec,
			Frame:     configuredFrame(cfg),
			StripANSI: true,
			Filter:    o.filter,
			Stdout:    env.stdout,
			Stderr:    env.stderr,
		})
		pipeDone()
		target.finish()
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn: input error:", err)
			status = 1
		}
	}
	if srv != nil {
		sig.serveUntilStopped(srv, term.IsTerminal(int(env.stdin.Fd())), env.stderr)
	}
	return status
}

// startOneShot starts serve inside run, as 'loghorn serve' would with no
// flags: the user-level config's ports, the default data folder and socket.
// Its error is worded for the person (see startError).
func startOneShot(log io.Writer) (*serve.Server, error) {
	cfg, cfgPath, err := config.LoadUser()
	if err != nil {
		return nil, err
	}
	dataDir, err := datadir.Dir()
	if err != nil {
		return nil, err
	}
	base, err := svcconf.BaseFromEnv()
	if err != nil {
		return nil, err
	}
	ports := cfg.Serve.Resolved()
	srv, err := serve.Start(serve.Options{
		DataDir: dataDir, Socket: sock.DefaultPath(),
		WebPort: ports.Web, OTLPPort: ports.OTLPHTTP, OTLPGRPCPort: ports.OTLPGRPC,
		Config: cfg, ConfigBase: base, Version: version(), Log: log, OneShot: true,
		LogIsTerminal: isTerminal(log),
	})
	if err != nil {
		return nil, errors.New(startError(err, cfgPath))
	}
	return srv, nil
}

// oneShotSignals holds a one-shot serve's stop signals. term (SIGTERM,
// SIGHUP) means stop now, even mid-run: run forwards those to the command, and
// whoever sent them wants run gone too. A Ctrl-C (intr) while the command runs
// stops the command (the terminal delivers it there) and, once the command has
// exited, serve too: one Ctrl-C ends the whole run. Only a command that exits
// on its own leaves serve up for browsing, until the next Ctrl-C. A nil
// *oneShotSignals does nothing.
type oneShotSignals struct {
	term, intr  chan os.Signal
	interrupted bool // a Ctrl-C arrived while the command ran
}

func newOneShotSignals() *oneShotSignals {
	s := &oneShotSignals{term: make(chan os.Signal, 1), intr: make(chan os.Signal, 1)}
	signal.Notify(s.term, syscall.SIGTERM, syscall.SIGHUP)
	signal.Notify(s.intr, os.Interrupt)
	return s
}

// childExited runs as soon as the command has exited, before run's own signal
// forwarding stops, and notes whether a Ctrl-C ended the run.
func (s *oneShotSignals) childExited() {
	if s == nil {
		return
	}
	select {
	case <-s.intr:
		s.interrupted = true
	default:
	}
}

// stopDuringPipe ends run when a stop signal arrives while piped input is
// still being read: it flushes what was read, closes serve, and exits with the
// shell's status for the signal. The returned func stops the watch.
func (s *oneShotSignals) stopDuringPipe(srv *serve.Server, target runTarget, stderr io.Writer) func() {
	if s == nil {
		return func() {}
	}
	done := make(chan struct{})
	quit := make(chan struct{})
	go func() {
		defer close(quit)
		var got os.Signal
		select {
		case got = <-s.term:
		case got = <-s.intr:
		case <-done:
			return
		}
		target.finish()
		s.closeServe(srv, stderr)
		os.Exit(128 + signalNumber(got))
	}()
	return func() {
		close(done)
		<-quit
	}
}

// serveUntilStopped keeps a one-shot serve up after its run, so the run can
// be browsed, until Ctrl-C, SIGTERM or SIGHUP, then closes it. A TERM or HUP
// that arrived during the run closes it at once, and so does having no
// terminal on stdin: nobody there could press Ctrl-C, and a script or CI job
// would wait forever.
func (s *oneShotSignals) serveUntilStopped(srv *serve.Server, interactive bool, stderr io.Writer) {
	select {
	case <-s.term:
		s.closeServe(srv, stderr)
		return
	default:
	}
	if s.interrupted {
		s.closeServe(srv, stderr)
		return
	}
	if !interactive {
		fmt.Fprintln(stderr, "loghorn: no terminal to stop serve from, so it stops with the run; the run is stored. Start 'loghorn serve' to browse it.")
		s.closeServe(srv, stderr)
		return
	}
	fmt.Fprintf(stderr, "loghorn: the command exited; still serving %s so you can browse the run. Ctrl-C to stop.\n", srv.Session().WebURL())
	select {
	case <-s.term:
	case <-s.intr:
	}
	s.closeServe(srv, stderr)
}

// closeServe stops listening for signals, so a second Ctrl-C during a slow
// close kills run outright, then closes serve.
func (s *oneShotSignals) closeServe(srv *serve.Server, stderr io.Writer) {
	signal.Stop(s.term)
	signal.Stop(s.intr)
	if err := srv.Close(); err != nil {
		fmt.Fprintln(stderr, "loghorn: closing serve:", err)
	}
}

func signalNumber(sig os.Signal) int {
	if n, ok := sig.(syscall.Signal); ok {
		return int(n)
	}
	return 2
}

// runChild runs the command with the target's environment and records its
// output, returning its exit status (127 when it can't be found).
func runChild(o opts, cfg config.Config, rec *recorder.Recorder, target runTarget, env cliEnv, exited func()) int {
	sigs, stop := wrap.NotifySignals()
	// creack/pty has no Windows support: there the child gets pipes.
	usePTY := runtime.GOOS != "windows" && term.IsTerminal(int(os.Stdout.Fd()))
	child, err := runner.StartChild(o.args, runner.Options{PTY: usePTY, Env: target.childEnv})
	if err != nil {
		stop()
		target.finish()
		fmt.Fprintln(env.stderr, "loghorn:", err)
		if errors.Is(err, exec.ErrNotFound) {
			return 127 // the shell's status for a command that can't be found
		}
		return 1
	}
	var terminal *os.File
	if usePTY {
		terminal = os.Stdout
	}
	status := wrap.Run(child, wrap.Options{
		Recorder:  rec,
		Frame:     configuredFrame(cfg),
		StripANSI: true,
		Filter:    o.filter,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
		Grace:     o.grace,
		Signals:   sigs,
		Terminal:  terminal,
		Countdown: countdownTo(env.stderr),
		Name:      filepath.Base(o.args[0]),
	})
	exited()
	stop()
	child.Close()
	target.finish()
	return status
}

// connectServe sends the run's records to serve and points the command's
// OpenTelemetry SDK at serve's OTLP port: the gRPC one with grpc, unless that
// serve predates OTLP/gRPC, in which case it warns and uses the HTTP one.
// ident (identity.Run) goes on the run's resource and into the command's
// OTEL_RESOURCE_ATTRIBUTES.
func connectServe(sess sock.Session, svc, runID string, ident []otlp.ResourceAttr, in config.Input, grpc bool, stderr io.Writer) runTarget {
	sh := shipper.New(sess.OTLPEndpoint(), shipper.Resource{Service: svc, RunID: runID, Input: in, Attrs: ident}, func(err error) {
		fmt.Fprintf(stderr, "loghorn: serve stopped answering (%v); output still passes through\n", err)
	})
	fmt.Fprintf(stderr, "loghorn: recording to serve as %s (run %s); web view at %s\n", svc, runID, sess.WebURL())
	childEnv := otlp.ChildEnv(os.Environ(), sess.OTLPEndpoint(), runID, ident, false)
	switch {
	case !grpc:
	case sess.OTLPGRPCPort == 0:
		fmt.Fprintf(stderr, "loghorn: serve %s doesn't accept OTLP/gRPC; restart it to record this command's OTLP\n", sess.Version)
	default:
		childEnv = otlp.ChildEnv(os.Environ(), sess.OTLPGRPCEndpoint(), runID, ident, true)
	}
	return runTarget{
		sink:     sh.Line,
		childEnv: childEnv,
		finish: func() {
			if n := sh.Close(3 * time.Second); n > 0 {
				fmt.Fprintf(stderr, "loghorn: %d lines were not recorded\n", n)
			}
		},
	}
}

// spoolMode resolves whether run spools when serve isn't running: the -spool
// flag when given, else the user-level [run] spool, else no.
func spoolMode(fs *flag.FlagSet, flagValue bool, env cliEnv) (spool bool, code int, ok bool) {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == "spool" })
	if set {
		return flagValue, 0, true
	}
	cfg, _, err := config.LoadUser()
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return false, 2, false
	}
	return cfg.Run.Spool, 0, true
}

// serveDown is the target when serve doesn't answer. Without spool it stops
// before the command starts, or before piped input is read (ok false, code
// 1). With spool it records the run to the data folder's incoming/ for serve
// to adopt, with a warning, and stops the same way when that can't be set up.
func serveDown(path string, err error, spool, piped bool, m incoming.Meta, ident []otlp.ResourceAttr, grpc bool, stderr io.Writer) (runTarget, int, bool) {
	why := notRunningMessage(path)
	dataDir, derr := datadir.Dir()
	if derr == nil {
		if n, ok := upgrading(dataDir); ok {
			why = "loghorn serve is upgrading stored records " + n
		}
	}
	if !errors.Is(err, sock.ErrNotRunning) {
		why = fmt.Sprintf("serve on %s: %v", path, err)
	}
	what := "running the command"
	if piped {
		what = "reading the piped input"
	}
	if !spool {
		fmt.Fprintf(stderr, "loghorn: %s.\nNot %s. Rerun with -spool to record it to the data folder until serve starts, or set [run] spool = true.\n", why, what)
		return runTarget{}, 1, false
	}
	if derr == nil {
		var t runTarget
		if t, derr = connectIncoming(dataDir, m, ident, grpc, stderr); derr == nil {
			return t, 0, true
		}
	}
	fmt.Fprintf(stderr, "loghorn: %s, and this run can't be spooled (%v); not %s\n", why, derr, what)
	return runTarget{}, 1, false
}

// connectIncoming records the run into its own folder under the data folder's
// incoming/, and receives the command's own OTLP on a private port, storing
// it there too. With grpc it also receives OTLP/gRPC on a second private port
// and points the command at that one; the HTTP port stays, for the hint when a
// command sends gRPC without -grpc. ident goes into the command's
// OTEL_RESOURCE_ATTRIBUTES (m.Attrs holds it for serve's adoption).
func connectIncoming(dataDir string, m incoming.Meta, ident []otlp.ResourceAttr, grpc bool, stderr io.Writer) (runTarget, error) {
	logs, spans, err := incoming.Create(dataDir, m)
	if err != nil {
		return runTarget{}, err
	}
	ln, err := otlp.Listen()
	if err != nil {
		spans.Close()
		logs.Close()
		return runTarget{}, err
	}
	var gln net.Listener
	if grpc {
		if gln, err = otlp.Listen(); err != nil {
			ln.Close()
			spans.Close()
			logs.Close()
			return runTarget{}, err
		}
	}
	dir := filepath.Join(dataDir, incoming.Dir, m.RunID)
	why := "serve isn't running"
	if n, ok := upgrading(dataDir); ok {
		why = "serve is upgrading stored records " + n
	}
	fmt.Fprintf(stderr, "loghorn: warning: %s; spooling this run to %s until serve starts and adopts it. Apps sending OTLP on their own aren't recorded meanwhile.\n", why, dir)

	var logOnce, spanOnce sync.Once
	sink := func(rec []byte) {
		if err := logs.Write(ingest.CompactRecord(rec)); err != nil {
			logOnce.Do(func() { fmt.Fprintln(stderr, "loghorn: log file stopped:", err) })
		}
	}
	var hintOnce sync.Once
	childEnv := otlp.ChildEnv(os.Environ(), "http://"+ln.Addr().String(), m.RunID, ident, false)
	if grpc {
		childEnv = otlp.ChildEnv(os.Environ(), "http://"+gln.Addr().String(), m.RunID, ident, true)
	}
	var rcv *otlp.Receiver
	return runTarget{
		sink:     sink,
		childEnv: childEnv,
		attach: func(rec *recorder.Recorder) {
			rcv = otlp.NewReceiver(rec.OTLP, func(line []byte) {
				if err := spans.Write(line); err != nil {
					spanOnce.Do(func() { fmt.Fprintln(stderr, "loghorn: span file stopped:", err) })
				}
			}, nil)
			rcv.SetHost(m.Attrs[record.AttrHost])
			rcv.SetWrongTransport(func() {
				hintOnce.Do(func() {
					fmt.Fprintln(stderr, "loghorn: the command sent OTLP over gRPC; rerun with -grpc to record it")
				})
			})
			rcv.Serve(ln)
			if gln != nil {
				rcv.ServeGRPC(gln)
			}
		},
		finish: func() {
			if rcv != nil {
				// Deliveries must finish before the files close.
				rcv.Drain(500*time.Millisecond, 3*time.Second)
			} else {
				ln.Close()
				if gln != nil {
					gln.Close()
				}
			}
			spans.Close()
			logs.Close()
		},
	}, nil
}

// countdownTo returns stderr for wrap's shutdown countdown when it is a
// terminal, where a line can be rewritten in place; nil otherwise.
func countdownTo(stderr io.Writer) io.Writer {
	if isTerminal(stderr) {
		return stderr
	}
	return nil
}

// notRunningMessage is every client's word for a serve that doesn't answer.
func notRunningMessage(path string) string {
	return fmt.Sprintf("loghorn serve isn't running (no answer on %s); start it with 'loghorn serve' or install it with 'loghorn service install'", path)
}

// downMessage is notRunningMessage, or, while serve upgrades the stored
// files (and so isn't bound yet), says so.
func downMessage(path string) string {
	if dir, err := datadir.Dir(); err == nil {
		if n, ok := upgrading(dir); ok {
			return "loghorn serve is upgrading stored records " + n + "; try again when it finishes"
		}
	}
	return notRunningMessage(path)
}

// upgrading reports an upgrade of dataDir's stored files in progress (see
// duckstore.ReadMigrating) as "(2 of 4)": the file being upgraded of all.
func upgrading(dataDir string) (string, bool) {
	st, ok := duckstore.ReadMigrating(dataDir, time.Now())
	if !ok {
		return "", false
	}
	return fmt.Sprintf("(%d of %d)", min(st.Done+1, st.Total), st.Total), true
}

// isTerminal reports whether w is a terminal.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
