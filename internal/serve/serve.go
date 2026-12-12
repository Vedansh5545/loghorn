// Package serve is loghorn serve: the one long-running process that receives
// OTLP from apps and the lines loghorn run sends, stores them in the per-user
// data folder, and serves the web page and its API on TCP and on the unix
// socket clients find it by.
//
// Start takes the data folder's lock, binds every listener, and only then
// starts serving, so a second serve, a port in use or a live socket fails
// before anything is served or written there. serve never forks: whoever
// started it (a terminal, launchd, systemd) owns its lifetime and stops it
// with SIGTERM, which ends in Close.
package serve

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/crash"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/logfile"
	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/svcconf"
	"github.com/jimbeveridge/loghorn/internal/web"
)

// Options configures a Server. Ports are used as given: 0 picks a free one.
type Options struct {
	DataDir string
	Socket  string
	WebPort int
	// OTLPPort is the OTLP/HTTP port, OTLPGRPCPort the OTLP/gRPC one.
	OTLPPort     int
	OTLPGRPCPort int
	// Config is the user-level config; its Input frames and parses what
	// arrives without a run's own settings (OTLP, stored days).
	Config     config.Config
	ConfigBase string // svcconf base for the page's saved settings
	Version    string
	Log        io.Writer // serve's own log; nil = stderr
	// LogIsTerminal says Log is a terminal: an upgrade of the stored files
	// then counts records in place on its progress line.
	LogIsTerminal bool
	// OneShot marks a serve inside 'loghorn run -serve', which stops with
	// that run; /api/session reports it so other runs can warn.
	OneShot bool
	// Host is the host.name given to OTLP whose resource names none; "" =
	// os.Hostname().
	Host string
	Now  func() time.Time // nil = time.Now

	// AdoptEvery is how often runs recorded while serve was down are adopted
	// and idle runs forgotten; 0 = a minute. SocketCheckEvery is how often the
	// socket file is checked and re-created if something deleted it; 0 = five
	// minutes.
	AdoptEvery       time.Duration
	SocketCheckEvery time.Duration

	storeOpened func() // tests: runs once the store is open, before binding
}

// PortError is a listener that could not be bound. Which is "web",
// "otlp-http" or "otlp-grpc".
type PortError struct {
	Addr, Which string
	Err         error
}

func (e *PortError) Error() string {
	return fmt.Sprintf("can't listen on %s for %s: %v", e.Addr, e.Which, e.Err)
}

func (e *PortError) Unwrap() error { return e.Err }

// Server is a running serve.
type Server struct {
	o       Options
	release func() error // releases the data folder's lock (logfile.LockDir)
	st      *store.Store
	memory  bool // st keeps records in memory only (DuckDB failed to open)
	// memoryWhy is why: the open's error, for a client refused on that account.
	memoryWhy string
	rcv       *otlp.Receiver
	router    *router
	handler   http.Handler
	webSrv    *http.Server
	session   sock.Session

	sockMu   sync.Mutex
	sockSrvs []*http.Server

	stop      chan struct{}
	stopReq   chan struct{} // closed by a stop request on the socket
	stopOnce  sync.Once
	wg        sync.WaitGroup
	closeOnce sync.Once
	closeErr  error
}

// Start opens the data folder, binds the socket and the three ports, and
// serves.
// Its errors are *logfile.LockedError (another serve has the data folder),
// *sock.LiveError (another serve answers on the socket), *PortError,
// *duckstore.NewerSchemaError or *duckstore.MigrationError (the stored
// files), or a plain error; in every case nothing is left running, bound or
// locked.
func Start(o Options) (*Server, error) {
	if o.Log == nil {
		o.Log = os.Stderr
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.AdoptEvery == 0 {
		o.AdoptEvery = time.Minute
	}
	if o.SocketCheckEvery == 0 {
		o.SocketCheckEvery = 5 * time.Minute
	}
	s := &Server{o: o, stop: make(chan struct{}), stopReq: make(chan struct{})}

	// Lock and open storage first: the lock is what makes this the only serve
	// on the folder. Everything after it is undone on failure.
	unlock, err := logfile.LockDir(o.DataDir)
	if err != nil {
		return nil, err
	}
	// Under the lock, any crash output in the folder is a gone serve's.
	// Crash output stays on while the lock is held, so every path that
	// releases it (Close, and each failure below) stops the watcher too.
	watcher := s.watchCrashes()
	release := func() error {
		watcher.Stop()
		return unlock()
	}
	s.release = release

	// Open the store before binding anything: an upgrade of the stored files
	// (a schema migration, or the one-time import of old text logs) can take
	// a while. Until then nothing is bound, so run and status find serve not
	// running at once, rather than a socket that accepts and never answers.
	if err := s.openStore(); err != nil {
		release()
		return nil, err
	}
	if o.storeOpened != nil {
		o.storeOpened()
	}
	undo := func() { closeOwned(s.st, release) }

	sockLn, err := sock.Listen(o.Socket)
	if err != nil {
		undo()
		return nil, err
	}
	closeFiles := undo
	undo = func() {
		sockLn.Close()
		closeFiles()
	}
	webLn, err := web.Listen(o.WebPort)
	if err != nil {
		undo()
		return nil, &PortError{Addr: addr(o.WebPort), Which: "web", Err: err}
	}
	otlpLn, err := net.Listen("tcp", addr(o.OTLPPort))
	if err != nil {
		webLn.Close()
		undo()
		return nil, &PortError{Addr: addr(o.OTLPPort), Which: "otlp-http", Err: err}
	}
	grpcLn, err := net.Listen("tcp", addr(o.OTLPGRPCPort))
	if err != nil {
		webLn.Close()
		otlpLn.Close()
		undo()
		return nil, &PortError{Addr: addr(o.OTLPGRPCPort), Which: "otlp-grpc", Err: err}
	}

	s.router = newRouter(s.st, o.Config.Input, o.Now)
	s.rcv = otlp.NewReceiver(s.router.otlpLog, func(l []byte) { s.router.otlpSpan(l); s.addSpan(l) }, o.Now)
	host := o.Host
	if host == "" {
		host, _ = os.Hostname()
	}
	s.rcv.SetHost(host)
	s.adopt()
	s.rcv.SetRunLines(s.router.runLine)

	webPort := webLn.Addr().(*net.TCPAddr).Port
	otlpPort := otlpLn.Addr().(*net.TCPAddr).Port
	grpcPort := grpcLn.Addr().(*net.TCPAddr).Port
	s.rcv.SetWrongTransport(func() {
		s.logf("a client sent OTLP/gRPC to the OTLP/HTTP port %d; send gRPC to %d, or use 'loghorn run -grpc'",
			otlpPort, grpcPort)
	})
	started := o.Now().Round(0) // wall clock only, as /api/session reports it
	s.session = sock.Session{
		PID: os.Getpid(), Started: started, Version: o.Version,
		DataDir: o.DataDir, Socket: o.Socket, Port: webPort, OTLPPort: otlpPort,
		OTLPGRPCPort: grpcPort, OneShot: o.OneShot, Host: host,
	}
	s.handler = web.New(web.Options{
		Store: s.st, ConfigBase: o.ConfigBase,
		PID: os.Getpid(), Port: webPort, Started: started,
		DataDir: o.DataDir, Socket: o.Socket, Version: o.Version, OTLPPort: otlpPort,
		OTLPGRPCPort: grpcPort, OneShot: o.OneShot, Host: host,
		Logf: s.logf,
	})
	s.webSrv = &http.Server{Handler: s.handler, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.webSrv.Serve(webLn) }()
	s.serveSocket(sockLn)
	otlpLns, grpcLns := []net.Listener{otlpLn}, []net.Listener{grpcLn}
	if ln := s.listenV6(otlpPort, "otlp-http"); ln != nil {
		otlpLns = append(otlpLns, ln)
	}
	if ln := s.listenV6(grpcPort, "otlp-grpc"); ln != nil {
		grpcLns = append(grpcLns, ln)
	}
	s.rcv.Serve(otlpLns...)
	s.rcv.ServeGRPC(grpcLns...)

	s.wg.Add(1)
	go s.background()
	return s, nil
}

func addr(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

// listenV6 opens [::1]:port, the IPv6 twin of an OTLP port already bound on
// 127.0.0.1, so an SDK that resolves localhost to ::1 first reaches serve. It
// is best effort: when it fails (IPv6 off, or the port taken on ::1) serve
// says so once and runs on IPv4 alone. It returns nil then.
func (s *Server) listenV6(port int, which string) net.Listener {
	a := net.JoinHostPort("::1", strconv.Itoa(port))
	ln, err := net.Listen("tcp", a)
	if err != nil {
		s.logf("not listening on %s for %s (IPv4 only): %v", a, which, err)
		return nil
	}
	return ln
}

// Session describes this serve as /api/session reports it.
func (s *Server) Session() sock.Session { return s.session }

// Close stops serving, waits for in-flight OTLP deliveries, closes the files
// and releases the data folder. The socket file goes with its listener. Safe
// to call twice.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		close(s.stop)
		s.wg.Wait()
		s.rcv.Drain(500*time.Millisecond, 3*time.Second)
		s.webSrv.Close()
		s.sockMu.Lock()
		for _, srv := range s.sockSrvs {
			srv.Close() // closing the listener unlinks the socket file
		}
		s.sockMu.Unlock()
		s.closeErr = closeOwned(s.st, s.release)
	})
	return s.closeErr
}

// closeOwned closes the store, then releases the data folder's lock. The
// lock goes last: the store drains its queue and checkpoints loghorn.duckdb
// while no other serve can take the folder.
func closeOwned(st io.Closer, release func() error) error {
	err := st.Close()
	return errors.Join(err, release())
}

// StopRequested is closed when a client asks this serve to stop over its
// socket ('loghorn service stop'); serve's command then closes it as it
// would on Ctrl-C.
func (s *Server) StopRequested() <-chan struct{} { return s.stopReq }

// socketHandler is the web handler plus sock.StopPath. Only the socket takes
// a stop: a page or any local process can reach the web port, while the
// socket is the user's own.
func (s *Server) socketHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+sock.StopPath, func(w http.ResponseWriter, r *http.Request) {
		if s.o.OneShot {
			http.Error(w, "this serve belongs to a 'loghorn run -serve' and stops with it", http.StatusConflict)
			return
		}
		s.stopOnce.Do(func() {
			s.logf("stop requested over the socket")
			close(s.stopReq)
		})
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("POST "+sock.ImportPath, s.handleImport)
	mux.HandleFunc("POST "+sock.ReplacePath, s.handleReplace)
	mux.Handle("/", s.handler)
	return mux
}

func (s *Server) serveSocket(ln net.Listener) {
	srv := &http.Server{Handler: s.socketHandler(), ReadHeaderTimeout: 10 * time.Second}
	s.sockMu.Lock()
	s.sockSrvs = append(s.sockSrvs, srv)
	s.sockMu.Unlock()
	go func() { _ = srv.Serve(ln) }()
}

// background runs the periodic work: adopting runs recorded while serve was
// down, forgetting idle runs, and putting the
// socket back if something (systemd-tmpfiles cleaning /tmp) deleted it.
func (s *Server) background() {
	defer s.wg.Done()
	adopt := time.NewTicker(s.o.AdoptEvery)
	defer adopt.Stop()
	check := time.NewTicker(s.o.SocketCheckEvery)
	defer check.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-adopt.C:
			s.adopt()
			s.router.evict(s.o.Now().Add(-idleRun))
		case <-check.C:
			s.checkSocket()
		}
	}
}

func (s *Server) checkSocket() {
	if _, err := os.Lstat(s.o.Socket); !errors.Is(err, os.ErrNotExist) {
		return
	}
	ln, err := sock.Listen(s.o.Socket)
	if err != nil {
		s.logf("socket %s was deleted and can't be re-created: %v", s.o.Socket, err)
		return
	}
	s.logf("socket %s was deleted; re-created it", s.o.Socket)
	s.serveSocket(ln)
}

// openStore opens the DuckDB files in the data folder: serve is their one
// writer, and they (with their Parquet archive) are the only copy of the
// records. The open first upgrades them (reporting progress on serve's
// log). A file from a newer loghorn or a failed upgrade is returned, failing
// the start: a store in memory would hide it, and the next start resumes the
// upgrade. If the files can't be opened for any other reason, records are
// kept in an empty store in memory for this session only.
func (s *Server) openStore() error {
	runAttrs := s.runAttrs()
	keepDays, archiveCap := s.o.Config.Serve.Retention()
	st, err := store.Open(store.Options{
		Mode: store.ModeLive, Input: s.o.Config.Input,
		Dir: s.o.DataDir, Now: s.o.Now,
		Warn:     func(m string) { fmt.Fprintln(s.o.Log, m) },
		Progress: s.o.Log, ProgressLive: s.o.LogIsTerminal,
		RunAttrs: runAttrs,
		KeepDays: keepDays, ArchiveCap: archiveCap,
	})
	if err == nil {
		s.st = st
		mem, threads := duckstore.Resources()
		s.logf("DuckDB: %d MiB of memory, %d threads", mem>>20, threads)
		return nil
	}
	if store.SchemaFailure(err) {
		return err
	}
	s.logf("DuckDB: %v; records are kept in memory for this session only, and runs recorded while serve was down stay in the incoming folder", err)
	s.memory = true
	s.memoryWhy = firstLine(err)
	s.st = store.NewWithInput(store.ModeLive, s.o.Config.Input)
	s.st.SetRunAttrs(runAttrs)
	return nil
}

// runAttrs reads each app's run attribute from its runs.toml under the
// config base, logging the files it can't read.
func (s *Server) runAttrs() map[string]string {
	if s.o.ConfigBase == "" {
		return nil
	}
	m, errs := svcconf.RunAttributes(s.o.ConfigBase)
	for _, err := range errs {
		s.logf("%v", err)
	}
	return m
}

// addSpan adds a span line to the store.
func (s *Server) addSpan(line []byte) {
	if r, ok := record.NormalizeSpan(line); ok {
		s.st.Add(r, s.o.Now())
	}
}

// adoptSpan is addSpan for a spooled span: it waits for room in the
// writer's queue rather than skip, as the spool is deleted once adopted.
func (s *Server) adoptSpan(line []byte) {
	if r, ok := record.NormalizeSpan(line); ok {
		s.st.AddWait(r, s.o.Now())
	}
}

func (s *Server) logf(format string, a ...any) {
	fmt.Fprintf(s.o.Log, "loghorn serve: "+format+"\n", a...)
}

// watchCrashes sends the runtime's crash output to the data folder (see
// package crash) and says in the log when an earlier serve crashed. A
// failure only costs the report, so it is logged, not returned.
func (s *Server) watchCrashes() *crash.Watcher {
	w, found, err := crash.Watch(s.o.DataDir)
	if err != nil {
		s.logf("not keeping crash output in the data folder: %v", err)
	}
	if len(found) > 0 {
		r := found[0]
		s.logf("serve crashed at %s; its output is in %s. 'loghorn bug' opens a GitHub issue with its stack, for you to review and submit",
			r.Time.Local().Format("2006-01-02 15:04:05"), r.Path)
	}
	return w
}
