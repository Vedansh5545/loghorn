package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jimbeveridge/loghorn/internal/capture"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/ingest"
	"github.com/jimbeveridge/loghorn/internal/pageurl"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/recorder"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/wrap"
)

// tempStore is 'loghorn import -temp”s store: an in-memory store with a web
// port and, once loaded, its own socket, which every client reaches through
// LOGHORN_SOCKET.
type tempStore struct {
	ws       *webServer
	sockPath string
	sockSrv  *http.Server
	ln       net.Listener   // nil until listen succeeds; only then is sockPath ours to remove
	command  []string       // the command run against it, for /api/stop's refusal
	sigs     chan os.Signal // signal.Notify'd from just before the socket exists
	once     sync.Once
	serving  bool          // -serve: /api/stop ends it (202) instead of refusing (409)
	stop     chan struct{} // closed by an accepted /api/stop
	stopOnce sync.Once
}

// tempLoad is what a -temp loader filled.
type tempLoad struct {
	ws     *webServer
	from   string // the load line's source: a file's name, "stdin", "run N", "job N"
	spans  int    // spans added
	github bool   // GitHub records, which are test data
}

// tempSocketDir is where the temporary socket goes: /tmp, short and where
// serve's own socket is (macOS's $TMPDIR is about 50 bytes before the name),
// and os.TempDir() on Windows, which has no /tmp.
func tempSocketDir() string {
	if runtime.GOOS == "windows" {
		return os.TempDir()
	}
	return "/tmp"
}

// tempSocketPath draws a path for the temporary socket,
// /tmp/loghorn-<10 digits>.sock, drawing again while the path exists (a live
// temporary store, or one a SIGKILL left), up to 10 times.
func tempSocketPath() (string, error) {
	dir := tempSocketDir()
	for range 10 {
		p := filepath.Join(dir, fmt.Sprintf("loghorn-%010d.sock", rand.Int64N(10_000_000_000)))
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			return p, nil
		}
	}
	return "", fmt.Errorf("no free socket name in %s after 10 tries", dir)
}

// listen binds the socket, after the load, and serves on it what serve's
// socket serves: the web handler, plus POST sock.StopPath.
func (t *tempStore) listen() error {
	ln, err := sock.Listen(t.sockPath)
	if err != nil {
		return err
	}
	t.ln = ln
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+sock.StopPath, func(w http.ResponseWriter, r *http.Request) {
		if t.serving {
			w.WriteHeader(http.StatusAccepted)
			if f, ok := w.(http.Flusher); ok {
				f.Flush() // the 202 is out before cleanup closes the connection
			}
			t.stopOnce.Do(func() { close(t.stop) })
			return
		}
		http.Error(w, fmt.Sprintf("this store belongs to 'loghorn import -temp -- %s' and ends with that command", strings.Join(t.command, " ")), http.StatusConflict)
	})
	mux.Handle("/", t.ws.handler)
	t.sockSrv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = t.sockSrv.Serve(ln) }()
	return nil
}

// cleanup closes the socket's and the web port's servers (Close, not
// Shutdown: a page holds /api/events open), closes the store and removes the
// socket. Closing the listener unlinks it; the Remove covers one that did
// not. It is the one way out of -temp once the socket exists, called from
// the normal path and after a signal alike; it runs once.
func (t *tempStore) cleanup() {
	t.once.Do(func() {
		if t.sigs != nil {
			signal.Stop(t.sigs)
		}
		if t.sockSrv != nil {
			t.sockSrv.Close()
		}
		t.ws.close()
		if st := t.ws.store(); st != nil {
			_ = st.Close()
		}
		if t.ln != nil {
			_ = os.Remove(t.sockPath)
		}
	})
}

// notifySignals starts taking the signals -temp handles, before the socket
// exists: SIGINT and SIGQUIT are ignored (the terminal delivers them to the
// command, which shares import's process group; a handled signal is reset to
// its default in the child, an ignored one would stay ignored), and SIGTERM
// and SIGHUP are forwarded to the command.
func (t *tempStore) notifySignals() {
	t.sigs = make(chan os.Signal, 8)
	signal.Notify(t.sigs, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP)
}

// forwarded reports whether import passes sig on to the command.
func forwarded(sig os.Signal) bool { return sig == syscall.SIGTERM || sig == syscall.SIGHUP }

// runTempCommand runs argv against the temporary store: import's stdin,
// stdout and stderr, its environment with LOGHORN_SOCKET replaced, in
// import's process group. It returns the command's status: 128+N when signal
// N killed it, 127 when it can't be found, 1 when it can't be started. A
// SIGTERM or SIGHUP that came before the command started ends it unstarted,
// with the signal's status.
func runTempCommand(t *tempStore, argv []string, env cliEnv) int {
	if t.sigs == nil {
		t.notifySignals()
	}
	if s, ok := pendingStop(t.sigs); ok {
		return 128 + signalNumber(s)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = env.stdin, env.stdout, env.stderr
	cmd.Env = append(withoutEnv(os.Environ(), "LOGHORN_SOCKET"), "LOGHORN_SOCKET="+t.sockPath)
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		if errors.Is(err, exec.ErrNotFound) {
			return 127 // the shell's status for a command that can't be found
		}
		return 1
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case s := <-t.sigs:
			if forwarded(s) {
				_ = cmd.Process.Signal(s)
			}
		case err := <-done:
			return commandStatus(cmd, err)
		}
	}
}

// pendingStop reports a SIGTERM or SIGHUP already received, dropping any
// SIGINT or SIGQUIT before it.
func pendingStop(sigs chan os.Signal) (os.Signal, bool) {
	for {
		select {
		case s := <-sigs:
			if forwarded(s) {
				return s, true
			}
		default:
			return nil, false
		}
	}
}

// commandStatus is a finished command's exit status as a shell gives it.
func commandStatus(cmd *exec.Cmd, err error) int {
	ps := cmd.ProcessState
	if ps == nil {
		if err != nil {
			return 1
		}
		return 0
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}

// withoutEnv is env without the entries for key.
func withoutEnv(env []string, key string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		if !strings.HasPrefix(e, key+"=") {
			out = append(out, e)
		}
	}
	return out
}

// loadLine is what -temp prints on stderr once the load ends: how much came
// from where, and in which mode. A GitHub load passes app "" (its app is
// the repository's name, and the mode is what matters); tests is how many of
// the records are test data, which a client must ask for, and asTests is -tests,
// the mode when there are none.
func loadLine(n, spans int, from string, app string, asTests bool, tests duckstore.ModeCount) string {
	what := count(n, "record")
	if spans > 0 {
		what += " and " + count(spans, "span")
	}
	nTests := tests.Logs + tests.Spans
	var mode string
	switch {
	case app == "":
		mode = "as test data (add -tests to query them)"
	case nTests > 0 && nTests < n+spans:
		mode = "as app " + app + ", but " + modePart(tests.Logs, tests.Spans, "record") + " as test data (add -tests to query them)"
	case nTests > 0 || asTests:
		mode = "as test data in app " + app + " (add -tests to query them)"
	default:
		mode = "as app " + app
	}
	return fmt.Sprintf("loghorn: loaded %s from %s, %s", what, from, mode)
}

// count is plural with thousands separators: "220,117 records".
func count(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	digits := strconv.Itoa(n)
	var b strings.Builder
	for i, c := range digits {
		if i > 0 && c != '-' && digits[i-1] != '-' && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String() + " " + word
}

// importTemp is import -temp -- <command>: draw the socket path, load the
// source into a temporary store (the web port is bound first; a failure
// exits, and no socket exists yet), bind the socket, print the load line,
// run the command against it, clean up, and return the command's status.
func importTemp(o importOpts, cfg config.Config, cwd string, env cliEnv) int {
	sockPath, err := tempSocketPath()
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return 1
	}
	var load tempLoad
	var code int
	if o.src.kind == "gh-since" {
		load, code = tempSince(o, sockPath, cfg, cwd, env)
	} else if o.src.kind == "gh-run" && (o.gh.allJobs || o.gh.trace) {
		load, code = tempGHRun(o, sockPath, cfg, cwd, env)
	} else {
		load, code = tempLog(o, sockPath, cfg, cwd, env)
	}
	t := &tempStore{ws: load.ws, sockPath: sockPath, command: o.command}
	if code != 0 {
		t.cleanup()
		return code
	}
	st := load.ws.store()
	st.Flush()
	n := 0
	if in, err := st.Info(); err == nil {
		n = in.Count - load.spans
	}
	app := importApp(o.app, o.src, "")
	if load.github {
		app = ""
	}
	t.serving = o.serve
	t.stop = make(chan struct{})
	t.notifySignals()
	if err := t.listen(); err != nil {
		t.cleanup()
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return 1
	}
	inApp, tests, err := st.CountModes()
	if err != nil {
		t.cleanup()
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return 1
	}
	fmt.Fprintln(env.stderr, loadLine(n, load.spans, load.from, app, o.tests, tests))
	if o.serve {
		return serveTemp(t, inApp, tests, o.tests, env)
	}
	status := runTempCommand(t, o.command, env)
	t.cleanup()
	return status
}

// serveTemp is -temp -serve once the load line is out: the socket path alone
// on stdout (what a script captures), the web view and a query line on
// stderr, then it keeps the store up until SIGINT, SIGTERM, SIGHUP or an
// accepted POST /api/stop, cleans up and returns 0. It serves whether or not
// stdin is a terminal, and makes no agent check: it only reads.
func serveTemp(t *tempStore, app, tests duckstore.ModeCount, asTests bool, env cliEnv) int {
	fmt.Fprintln(env.stdout, t.sockPath)
	if f, ok := env.stdout.(interface{ Sync() error }); ok {
		_ = f.Sync()
	}
	url, flag := tempLink(t.ws.url, app, false), ""
	none := duckstore.ModeCount{}
	switch {
	case tests == none && !asTests:
	case app == none:
		url, flag = tempLink(t.ws.url, tests, true), " -tests"
	default:
		url += " (test data: " + tempLink(t.ws.url, tests, true) + ")"
	}
	fmt.Fprintf(env.stderr, "loghorn: web view at %s\n", url)
	fmt.Fprintln(env.stderr, "loghorn: query it with")
	fmt.Fprintf(env.stderr, "  LOGHORN_SOCKET=%s loghorn query -sql%s 'SELECT count(*) FROM logs'\n", t.sockPath, flag)
	fmt.Fprintf(env.stderr, "loghorn: serving until Ctrl-C (pid %d); nothing is stored\n", os.Getpid())
	for {
		select {
		case s := <-t.sigs:
			if s == syscall.SIGQUIT {
				continue // the terminal's quit is not a stop
			}
		case <-t.stop:
		}
		t.cleanup()
		return 0
	}
}

// tempLink is the page on web of a mode holding n: its logs, of every app,
// when it has no spans, because the page opens in Spans; else the mode as it
// opens.
func tempLink(web string, n duckstore.ModeCount, tests bool) string {
	switch {
	case n.Logs > 0 && n.Spans == 0:
		return pageLink(web, pageurl.NewLogs("*", tests).String())
	case tests:
		return testsLink(web)
	}
	return web
}

// tempLog loads one finished log into the temporary store: a file, stdin,
// or a GitHub job (a run's first failed job, for a run, after the run's
// artifacts), or the telemetry of a folder or file. A GitHub fetch failure
// exits, before the web port is bound.
func tempLog(o importOpts, sockPath string, cfg config.Config, cwd string, env cliEnv) (tempLoad, int) {
	var data io.Reader
	var src *capture.Source // telemetry in a folder or file
	var ref ghjob.Ref
	var job ghjob.Job
	frame := configuredFrame(cfg)
	mode := store.ModeHistorical
	// A file or a downloaded job log is complete, so a pending trace waits
	// for the next record, not for a timer; stdin is live and keeps the
	// default quiet flush.
	var joinQuiet time.Duration
	var refTime time.Time // the file's modification time; other input has none
	repo := ""
	name := importName(o.src, ghjob.Ref{})
	load := tempLoad{from: name}
	switch o.src.kind {
	case "dir":
		d, err := capture.OpenDir(o.src.value)
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", ghjob.CleanText(err.Error()))
			return load, 1
		}
		defer d.Close()
		if d.Empty() {
			return load, noTelemetry(o.src.value, env.stderr)
		}
		src = d
		name = ghjob.CleanText(cmp.Or(dirApp(o.src.value), o.src.value))
		load.from = name
	case "file":
		f, err := os.Open(o.src.value)
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return load, 1
		}
		defer f.Close()
		found, err := capture.OpenFile(o.src.value)
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return load, 1
		}
		defer found.Close()
		if !found.Empty() {
			src = found
		}
		fi, err := f.Stat()
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return load, 1
		}
		refTime = fi.ModTime()
		data = f
		joinQuiet = -1
		if storedLogName(o.src.value) {
			// A stored day can mix producers (JSON lines, then YAML
			// documents), so it is framed record by record.
			frame = ingest.Stored
		}
	case "stdin":
		data = env.stdin
	case "gh-job", "gh-run":
		var logBytes []byte
		ref, job, logBytes = fetchGHLog(o.src, env.stderr)
		repo = job.Repo()
		if repo == "" {
			repo = ref.Repo
		}
		l := &ghLog{name: ghjob.CleanText(job.Name), id: strconv.FormatInt(job.ID, 10), failed: job.Failed(), attrs: jobAttrs(ref.Host, repo, job)}
		data = bytes.NewReader(ghLogData(logBytes, l))
		name = importName(o.src, ref)
		load.from = "job " + ref.Job
		load.github = true
		mode = store.ModeGHJob
		joinQuiet = -1
	}
	app := importApp(o.app, o.src, repo)

	// Listen before reading, so a port in use fails before the work is done.
	load.ws = startView(o.webPort, cwd, name, mode, cfg.Input, sockPath, true)
	st := load.ws.store()
	st.SetFallbackApp(app)
	if src != nil {
		return load, loadCaptures(st, src, &load, o, cfg, env.stderr)
	}
	if o.src.kind == "gh-run" {
		// The run was parsed by fetchGHLog, which exits when it can't be.
		run, _ := ghjob.ParseRun(o.src.value)
		dir, done, err := importTempDir()
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return load, 1
		}
		defer done()
		from := artifactSource{app: app, fill: runAttrs(ref.Host, repo, []ghjob.Job{job})}
		dup, n, err := loadArtifacts(st, run, o, from, cfg, dir, env.stderr)
		done() // the downloads are gone before the command runs
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return load, 1
		}
		load.spans = n.spans
		fmt.Fprint(env.stderr, expiredLine(n.expired))
		log, _ := io.ReadAll(data) // a bytes.Reader: it can't fail
		log, dropped := dup.filter(log, cfg.Input)
		loadDups(dropped, env.stderr)
		data = bytes.NewReader(log)
	}
	rec := recorder.New(recorder.Options{Store: st, Input: cfg.Input, App: app, Wait: true, Ref: refTime})
	if o.tests && !load.github {
		// Every record of the file carries loghorn.test: a JSON record in
		// its own text (TagRecord), a plain line through the store's
		// recorder. A Sink-only recorder frames the input, as the stored
		// client does.
		tags := map[string]string{"loghorn.test": "true"}
		storeRec := recorder.New(recorder.Options{Store: st, Input: cfg.Input, App: app, Attrs: tags, Wait: true, Ref: refTime})
		rec = recorder.New(recorder.Options{Input: cfg.Input, Sink: func(line []byte) {
			storeRec.Line(ingest.TagRecord(line, "", "", tags))
		}})
	}
	if err := wrap.Pipe(data, wrap.Options{Recorder: rec, Frame: frame, JoinQuiet: joinQuiet, Stdout: io.Discard}); err != nil {
		fmt.Fprintln(env.stderr, "loghorn:", err)
		return load, 1
	}
	return load, 0
}

// loadTelemetry loads the telemetry of t into st, a temporary store: log
// records through a recorder, spans as they are. There are no import records.
func loadTelemetry(st *store.Store, t telemetry, cfg config.Config) (capture.Stats, error) {
	rec := recorder.New(recorder.Options{Store: st, Input: cfg.Input, App: t.app, Wait: true})
	return t.src.Read(capture.Options{Clean: t.clean, Set: t.set, Fill: t.fill, SkipRuns: t.skip}, capture.Sink{
		Log: func(line []byte) error {
			rec.Line(line)
			if t.onLog != nil {
				t.onLog(line)
			}
			return nil
		},
		Span: func(line []byte) error {
			if r, ok := record.NormalizeSpan(line); ok {
				st.AddWait(r, time.Now())
			}
			return nil
		},
	})
}

// loadCaptures loads the telemetry of a folder or file, src, and returns
// import's status so far.
func loadCaptures(st *store.Store, src *capture.Source, load *tempLoad, o importOpts, cfg config.Config, stderr io.Writer) int {
	t := localTelemetry(src, o)
	s, err := loadTelemetry(st, t, cfg)
	if err != nil {
		fmt.Fprintln(stderr, "loghorn:", ghjob.CleanText(err.Error()))
		return 1
	}
	load.spans = s.Spans
	if s.Logs+s.Spans == 0 {
		return nothingStored(t.label, "", "", s, stderr)
	}
	if leftOut(s, noMetrics) != "" {
		fmt.Fprintln(stderr, "loghorn:", telemetryLine(t.label, 0, s))
	}
	if w := t.incomplete(s.RunIDs); w != "" {
		fmt.Fprintln(stderr, "loghorn: warning:", w)
	}
	return 0
}

// loadArtifacts loads into st the telemetry of run's artifacts, unless
// -gh-no-artifacts, within what is left of -gh-max-mb. The artifacts are
// downloaded to dir and removed once loaded. It returns the keys of the log
// records, which the run's job logs, loaded after, are filtered by. GitHub's
// rate limit keeps what was fetched and stops the budget; an error is a
// download that can't be read back.
func loadArtifacts(st *store.Store, run ghjob.RunRef, o importOpts, from artifactSource, cfg config.Config, dir string, stderr io.Writer) (dup dupKeys, n artifactCounts, err error) {
	if o.gh.noArtifacts {
		return dup, n, nil
	}
	var got []fetchedArtifact
	limited := o.gh.budget.rateLimited()
	if !limited {
		var limit error // errRateLimit: fetchArtifacts returns no other
		got, n, limit = fetchArtifacts(run, importIndex{}, o, dir, stderr)
		limited = limit != nil
	}
	if limited {
		o.gh.budget.stop()
		fmt.Fprintf(stderr, "loghorn: warning: GitHub's API rate limit is used up; run %s's artifacts were not all read\n", run.Run)
	}
	for _, f := range got {
		if f.path == "" {
			continue // no telemetry
		}
		if err := loadArtifact(st, run, f, from, cfg, &n, &dup, stderr); err != nil {
			return dup, n, err
		}
	}
	return dup, n, nil
}

// loadArtifact is sendArtifact for a temporary store.
func loadArtifact(st *store.Store, run ghjob.RunRef, f fetchedArtifact, from artifactSource, cfg config.Config, n *artifactCounts, dup *dupKeys, stderr io.Writer) error {
	defer func() { _ = os.Remove(f.path) }()
	t, err := artifactTelemetry(run, f, from)
	if err != nil {
		return err
	}
	defer t.src.Close()
	t.onLog = dup.add
	s, err := loadTelemetry(st, t, cfg)
	if err != nil {
		return fmt.Errorf("can't load %s: %s", t.label, ghjob.CleanText(err.Error()))
	}
	noteArtifact(t.label, f.bytes, s, t.incomplete(s.RunIDs), n, stderr)
	return nil
}

// loadDups says how many job-log lines were left to an artifact's copy.
func loadDups(n int, stderr io.Writer) {
	if n > 0 {
		fmt.Fprintf(stderr, "loghorn: %s also in an artifact, not loaded twice\n", count(n, "job-log line"))
	}
}
