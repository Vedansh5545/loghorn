// Package web serves the query view: an embedded page and a JSON API over the
// session store. It listens on loopback only and refuses any request whose
// Host is not the listener's own loopback address (DNS rebinding) and any
// write whose Origin is not the page's own (cross-site requests).
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jimbeveridge/loghorn/internal/export"
	"github.com/jimbeveridge/loghorn/internal/favorites"
	"github.com/jimbeveridge/loghorn/internal/jsoncolor"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/schema"
	"github.com/jimbeveridge/loghorn/internal/sqlcolor"
	"github.com/jimbeveridge/loghorn/internal/sqlfmt"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/svcconf"
	"github.com/jimbeveridge/loghorn/internal/trace"
)

//go:embed static
var embedded embed.FS

// maxBody caps request bodies (schemas, queries, favorites).
const maxBody = 1 << 20

// Options configures the handler.
type Options struct {
	Store *store.Store
	// ConfigBase holds the per-app config: <ConfigBase>/services/<key>/
	// (svcconf.Dir) with its favorites and field settings.
	ConfigBase string
	Now        func() time.Time // nil means time.Now

	// Instance identity, reported by /api/session so a CLI can pick among
	// running instances: process id, working directory, TCP port and start time.
	PID     int
	Cwd     string
	Port    int
	Started time.Time

	// loghorn serve's identity, also reported by /api/session: its data
	// folder, socket, version and OTLP/HTTP and OTLP/gRPC ports (0 for a
	// view without one).
	DataDir      string
	Socket       string
	Version      string
	OTLPPort     int
	OTLPGRPCPort int
	OneShot      bool // started inside 'loghorn run -serve'
	// Source names what a non-live view opened (a file's base name,
	// "stdin", a GitHub job): /api/session reports it and the page shows it
	// beside the title. Empty for serve.
	Source string
	// Temp marks the store of 'loghorn import -temp': /api/session reports
	// it, so 'run' refuses it and 'status' says so, and /api/focus/locate
	// drops the checkout's repo and branch when nothing matches.
	Temp bool
	// Host is serve's own host.name (what it gives OTLP that names none):
	// /api/session reports it, and /api/focus/locate prefers it by default.
	Host string

	// Logf logs one line per notable event (a favorites folder converted
	// from v1); nil is silent.
	Logf func(format string, args ...any)
}

type server struct {
	o      Options
	static fs.FS
	// book holds the favorites; its own lock serialises their writes.
	book    *favorites.Book
	writeMu sync.Mutex // serialises field settings writes
	// instance is new for every handler, so for every serve process: each
	// response carries it (instanceHeader), /api/events streams it, and the
	// page offers a reload when it changes (serve restarted, say by air
	// after a rebuild).
	instance string
	// pages are the pages holding /api/events, which POST /api/show shows a
	// view on.
	pages pageHub
}

// instanceHeader names the response header that carries server.instance.
const instanceHeader = "X-Loghorn-Instance"

func newInstance() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// Listen opens a TCP listener on 127.0.0.1:port (0 picks a free port).
func Listen(port int) (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}

// New returns the HTTP handler for the query view.
func New(o Options) http.Handler {
	if o.Now == nil {
		o.Now = time.Now
	}
	sub, err := fs.Sub(embedded, "static")
	if err != nil {
		panic(err) // the embed directive guarantees static/ exists
	}
	s := &server{o: o, static: sub, book: &favorites.Book{Base: o.ConfigBase, Logf: o.Logf},
		instance: newInstance()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	// The page's URLs (internal/pageurl): the page itself reads the rest.
	for _, mode := range []string{"/app", "/tests"} {
		mux.HandleFunc("GET "+mode, s.index)
		mux.HandleFunc("GET "+mode+"/{app}", s.index)
		mux.HandleFunc("GET "+mode+"/{app}/{name}", s.index)
	}
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(sub)))
	mux.HandleFunc("GET /api/session", s.session)
	mux.HandleFunc("GET /api/events", s.events)
	mux.HandleFunc("POST /api/show", s.show)
	mux.HandleFunc("POST /api/show/{id}", s.takeShow)
	mux.HandleFunc("GET /api/storage", s.storage)
	mux.HandleFunc("GET /api/apps", s.apps)
	mux.HandleFunc("GET /api/schema", s.getSchema)
	mux.HandleFunc("PUT /api/schema", s.putSchema)
	mux.HandleFunc("POST /api/query", s.query)
	mux.HandleFunc("POST /api/live", s.live)
	mux.HandleFunc("POST /api/sql", s.sql)
	mux.HandleFunc("POST /api/sql/view", s.sqlForPage)
	mux.HandleFunc("GET /api/record", s.record)
	mux.HandleFunc("GET /api/context", s.context)
	mux.HandleFunc("GET /api/trace", s.trace)
	mux.HandleFunc("POST /api/aggregate", s.aggregate)
	mux.HandleFunc("POST /api/view", s.view)
	mux.HandleFunc("GET /api/traces/resolve", s.resolveTraces)
	mux.HandleFunc("GET /api/focus/facets", s.focusFacets)
	mux.HandleFunc("GET /api/focus/locate", s.focusLocate)
	mux.HandleFunc("GET /api/favorites", s.listFavorites)
	mux.HandleFunc("POST /api/favorites", s.createFavorite)
	mux.HandleFunc("PUT /api/favorites/{scope}/{id}", s.updateFavorite)
	mux.HandleFunc("PATCH /api/favorites/{scope}/{id}", s.markFavorite)
	mux.HandleFunc("DELETE /api/favorites/{scope}/{id}", s.deleteFavorite)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	return s.guard(mux)
}

// guard enforces the loopback Host on every request and the page's own
// Origin on every non-GET request. POST /api/query and POST /api/view alone
// may omit Origin (a curl client, 'loghorn query'); a present, foreign Origin
// is refused everywhere. Requests on
// the per-user unix socket skip both checks: those guard against a browser
// page reaching the TCP port, and a browser cannot reach the socket (its 0700
// directory is the access control).
func (s *server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !onUnixSocket(r) {
			port := listenerPort(r)
			if port == "" || (r.Host != "127.0.0.1:"+port && r.Host != "localhost:"+port) {
				writeError(w, http.StatusForbidden, "forbidden host")
				return
			}
		}
		if !onUnixSocket(r) && r.Method != http.MethodGet && r.Method != http.MethodHead {
			origin := r.Header.Get("Origin")
			exempt := origin == "" && r.Method == http.MethodPost && (r.URL.Path == "/api/query" || r.URL.Path == "/api/view")
			if !exempt && origin != "http://"+r.Host {
				writeError(w, http.StatusForbidden, "forbidden origin")
				return
			}
		}
		w.Header().Set(instanceHeader, s.instance)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

// onUnixSocket reports whether the request arrived on a unix socket listener.
func onUnixSocket(r *http.Request) bool {
	_, ok := r.Context().Value(http.LocalAddrContextKey).(*net.UnixAddr)
	return ok
}

// listenerPort is the port of the local address the request arrived on, or
// "" when the server did not record one (the guard then refuses).
func listenerPort(r *http.Request) string {
	a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || a == nil {
		return ""
	}
	_, port, err := net.SplitHostPort(a.String())
	if err != nil {
		return ""
	}
	return port
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func decode(r *http.Request, v any) error {
	return json.NewDecoder(r.Body).Decode(v)
}

func (s *server) index(w http.ResponseWriter, r *http.Request) {
	b, err := fs.ReadFile(s.static, "index.html")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

// allApps is the app value that means every app (read only).
const allApps = "*"

// rawAppParam is ?app=, else the old ?service= (kept for one release, for
// old links and clients); "" when neither is given.
func rawAppParam(r *http.Request) string {
	q := r.URL.Query()
	if q.Has("app") {
		return q.Get("app")
	}
	return q.Get("service")
}

// appParam is ?app= (or the old ?service=), with "" meaning
// record.DefaultApp.
func appParam(r *http.Request) string {
	return orDefault(rawAppParam(r))
}

func orDefault(app string) string {
	if app == "" {
		return record.DefaultApp
	}
	return app
}

// saveApp is the ?app= a write applies to. All apps can't be written: it
// writes a 400 and returns false.
func saveApp(w http.ResponseWriter, r *http.Request) (string, bool) {
	app := appParam(r)
	if app == allApps {
		writeError(w, http.StatusBadRequest, "Choose an app to save")
		return "", false
	}
	return app, true
}

// appDir is the config directory of one app (never allApps).
func (s *server) appDir(app string) string {
	return svcconf.Dir(s.o.ConfigBase, app)
}

// timePtr is nil for the zero time, so JSON shows null rather than year 1.
func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

type sessionJSON struct {
	Mode       store.Mode `json:"mode"`
	Earliest   *time.Time `json:"earliest"`
	Latest     *time.Time `json:"latest"`
	Count      int        `json:"count"`
	ConfigBase string     `json:"configBase"`
	PID        int        `json:"pid"`
	Cwd        string     `json:"cwd"`
	Port       int        `json:"port"`
	Started    time.Time  `json:"started"`
	Version    string     `json:"version"`
	DataDir    string     `json:"dataDir"`
	Socket     string     `json:"socket"`
	OTLPPort   int        `json:"otlpPort"`
	OTLPGRPC   int        `json:"otlpGrpcPort,omitempty"`
	OneShot    bool       `json:"oneShot,omitempty"`
	Host       string     `json:"host"`
	Source     string     `json:"source,omitempty"`
	Temp       bool       `json:"temp,omitempty"`
	// Error is why the counts are missing (zero): the store couldn't be
	// read.
	Error string `json:"error,omitempty"`
}

// session answers 200 with serve's identity even when the store can't be
// read (counts zero, the reason in error): sock.Probe finds serve here.
func (s *server) session(w http.ResponseWriter, r *http.Request) {
	in, err := s.o.Store.Info()
	msg := ""
	if err != nil {
		msg = err.Error()
		in = store.Info{Mode: in.Mode}
	}
	writeJSON(w, http.StatusOK, sessionJSON{Error: msg,
		Mode: in.Mode, Earliest: timePtr(in.Earliest),
		Latest: timePtr(in.Latest), Count: in.Count, ConfigBase: s.o.ConfigBase,
		PID: s.o.PID, Cwd: s.o.Cwd, Port: s.o.Port, Started: s.o.Started,
		Version: s.o.Version, DataDir: s.o.DataDir, Socket: s.o.Socket, OTLPPort: s.o.OTLPPort,
		OTLPGRPC: s.o.OTLPGRPCPort, OneShot: s.o.OneShot, Host: s.o.Host, Source: s.o.Source, Temp: s.o.Temp,
	})
}

// events answers GET /api/events with a Server-Sent Events stream: an
// "instance" event at once, then a "show" event for each view offered to this
// page (see show), until the client leaves or serve closes. With ?live=1 a
// "data" event, what the writer has stored, follows at once and again whenever
// that changes, checked every liveTick. The page holds the stream while
// visible, and the last used page while hidden too; when serve restarts the
// stream drops, EventSource reconnects after retry, and the new instance
// arrives.
// Callers stop the HTTP server with Close, which ends open streams;
// Shutdown would wait for them. used is when the page was last used, in ms.
// Another site's page gets no stream: it can't read one, but would be offered
// the views meant for loghorn's page.
func (s *server) events(w http.ResponseWriter, r *http.Request) {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		writeError(w, http.StatusForbidden, "forbidden origin")
		return
	}
	used, _ := strconv.ParseInt(r.URL.Query().Get("used"), 10, 64) // none: never used
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	offers := s.pages.join(used) // before the first event: a page that has it can be offered a view
	defer s.pages.leave(offers)
	if _, err := fmt.Fprintf(w, "retry: 1000\nevent: instance\ndata: %s\n\n", s.instance); err != nil {
		return
	}
	rc := http.NewResponseController(w)
	if err := rc.Flush(); err != nil {
		return
	}
	send := func(event string, data any) bool {
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	var last liveData
	stored := func(first bool) bool {
		st := s.o.Store.LiveState()
		d := liveData{st.Written, st.Skipped}
		if !first && d == last {
			return true
		}
		last = d
		b, err := json.Marshal(d)
		return err == nil && send("data", b)
	}
	var ticks <-chan time.Time // none without live
	if r.URL.Query().Get("live") == "1" {
		tick := time.NewTicker(liveTick)
		defer tick.Stop()
		ticks = tick.C
		if !stored(true) {
			return
		}
	}
	for ok := true; ok; {
		select {
		case <-r.Context().Done():
			return
		case id := <-offers:
			ok = send("show", id)
		case <-ticks:
			ok = stored(false)
		}
	}
}

// liveTick is how often a live event stream looks for new data, and so bounds
// its events to 4 a second.
const liveTick = 250 * time.Millisecond

// liveData is the "data" event of GET /api/events?live=1.
type liveData struct {
	Written int64 `json:"written"`
	Skipped int   `json:"skipped"`
}

type appCountJSON struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

// rangeParam resolves the optional ?from=&to= (query range values). On a
// bad value it writes a 400 and returns false.
func (s *server) rangeParam(w http.ResponseWriter, r *http.Request) (from, to time.Time, ok bool) {
	rng := query.Range{From: r.URL.Query().Get("from"), To: r.URL.Query().Get("to")}
	from, to, err := rng.Resolve(s.o.Now())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return from, to, false
	}
	return from, to, true
}

// apps counts the records of every app, for one source, in the mode
// ?tests=1 names (else app mode), within the ?from=&to= range.
func (s *server) apps(w http.ResponseWriter, r *http.Request) {
	src, ok := sourceParam(w, r)
	if !ok {
		return
	}
	from, to, ok := s.rangeParam(w, r)
	if !ok {
		return
	}
	sc, err := s.o.Store.Apps(src, r.URL.Query().Get("tests") == "1", from, to)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := struct {
		Apps []appCountJSON `json:"apps"`
	}{make([]appCountJSON, 0, len(sc))}
	for _, c := range sc {
		out.Apps = append(out.Apps, appCountJSON{c.Name, c.Count})
	}
	writeJSON(w, http.StatusOK, out)
}

// effective returns the effective schema of source's records within app:
// the inferred schema (cached by the store until the data changes) with the
// app's saved field settings applied, and for logs schema.OriginalPath, which
// a record holds only when the log carries the field itself. For allApps it infers over every app and applies no saved
// settings. source must already be parsed (record.ParseSource).
func (s *server) effective(app, source string) (schema.Schema, error) {
	inferred, err := s.o.Store.Schema(app, source)
	if err != nil {
		return schema.Schema{}, err
	}
	var saved []schema.Field
	if app != allApps {
		saved, err = schema.LoadFields(s.appDir(app), source)
		if err != nil {
			return schema.Schema{}, err
		}
	}
	if !schema.IsOriginal(source, schema.OriginalPath) {
		return schema.Effective(inferred, saved), nil
	}
	sch := schema.Effective(withOriginal(inferred), saved)
	// It is text whatever a log's own values or a saved type say: that is how
	// it is read. A type saved for it also saved that type's visualizer
	// (schema.MergeFields), which stays.
	i := slices.IndexFunc(sch.Fields, isOriginalField)
	f := &sch.Fields[i]
	f.Type = schema.TString
	if !schema.ValidUnit(f.Type, f.Unit) {
		f.Unit = ""
	}
	if f.Label == "" {
		f.Label = schema.OriginalLabel
	}
	return sch, nil
}

func isOriginalField(f schema.Field) bool { return f.Path == schema.OriginalPath }

// withOriginal is a log schema with schema.OriginalPath as a string field,
// shown as message is by default. The store's schema is cached, so its fields
// are copied, not changed.
func withOriginal(sch schema.Schema) schema.Schema {
	sch.Fields = slices.Clone(sch.Fields)
	i := slices.IndexFunc(sch.Fields, isOriginalField)
	if i < 0 {
		i = len(sch.Fields)
		sch.Fields = append(sch.Fields, schema.Field{Path: schema.OriginalPath})
	}
	f := &sch.Fields[i]
	f.Type, f.Inferred = schema.TString, schema.TString
	f.Visualizer = schema.DefaultVisualizer("message", schema.TString)
	return sch
}

var allTypes = []schema.Type{schema.TInt, schema.TFloat, schema.TBool, schema.TString, schema.TDuration, schema.TTimestamp, schema.TJSON}

// sourceParam parses the optional ?source= (default log). On an unknown
// source it writes a 400 and returns false.
func sourceParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	v := r.URL.Query().Get("source")
	src, ok := record.ParseSource(v)
	if !ok {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown source %q", v))
	}
	return src, ok
}

// getSchema answers the effective schema of ?source= within ?app=, with the
// operators of each type.
func (s *server) getSchema(w http.ResponseWriter, r *http.Request) {
	src, ok := sourceParam(w, r)
	if !ok {
		return
	}
	sch, err := s.effective(appParam(r), src)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ops := map[schema.Type][]string{}
	for _, t := range allTypes {
		ops[t] = query.OpsFor(t)
	}
	writeJSON(w, http.StatusOK, struct {
		Schema schema.Schema            `json:"schema"`
		Ops    map[schema.Type][]string `json:"ops"`
	}{sch, ops})
}

// putSchema merges the body's fields, by path, into the app's saved
// field settings for the source; other saved fields are kept. Field
// settings apply to every kind of the source.
func (s *server) putSchema(w http.ResponseWriter, r *http.Request) {
	src, ok := sourceParam(w, r)
	if !ok {
		return
	}
	app, ok := saveApp(w, r)
	if !ok {
		return
	}
	var body struct {
		Fields []schema.Field `json:"fields"`
	}
	if err := decode(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad fields: "+err.Error())
		return
	}
	s.writeMu.Lock()
	path, err := schema.MergeFields(s.appDir(app), src, body.Fields)
	s.writeMu.Unlock()
	if err != nil {
		writeError(w, saveStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"path": path})
}

// saveStatus maps a MergeFields error to 500 for file-system failures and 400
// for everything else (unsavable source, invalid field).
func saveStatus(err error) int {
	var pe *fs.PathError
	var le *os.LinkError
	var se *os.SyscallError
	if errors.As(err, &pe) || errors.As(err, &le) || errors.As(err, &se) {
		return http.StatusInternalServerError
	}
	return http.StatusBadRequest
}

// focusError is the 400 text for a focus that doesn't parse or validate.
func focusError(err error) string {
	return "bad focus: " + strings.TrimPrefix(err.Error(), "focus: ")
}

// focusParam reads ?focus=<focus JSON> (nil when absent). A focus that
// doesn't parse or validate writes a 400 and returns false. Its App is app;
// the store applies it only when app is a single app.
func focusParam(w http.ResponseWriter, r *http.Request, app string) (*query.Focus, bool) {
	v := r.URL.Query().Get("focus")
	if v == "" {
		return nil, true
	}
	var f query.Focus
	err := json.Unmarshal([]byte(v), &f)
	if err == nil {
		err = f.Validate()
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, focusError(err))
		return nil, false
	}
	f.App = app
	return &f, true
}

// query answers POST /api/query. Every error it answers, 400 or 500, also
// carries the request exactly as sent in "query", so a failure can be
// replayed; a 500 is logged with it too (a 500 is the engine's, such as
// DuckDB running out of memory, and the page may not be the one asking).
func (s *server) query(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeQueryError(w, http.StatusBadRequest, map[string]any{"error": "bad query: " + err.Error()}, body)
		return
	}
	ew := &errorHolder{ResponseWriter: w}
	s.runQuery(ew, r, body)
	if ew.code < 400 {
		return
	}
	m := map[string]any{}
	if json.Unmarshal(ew.buf.Bytes(), &m) != nil {
		m = map[string]any{"error": strings.TrimSpace(ew.buf.String())}
	}
	writeQueryError(w, ew.code, m, body)
	if ew.code >= 500 && s.o.Logf != nil {
		s.o.Logf("POST /api/query: %d %v; query: %s", ew.code, m["error"], body)
	}
}

// writeQueryError writes m, an /api/query error, with the request body as
// "query": as JSON when it is JSON, else as text.
func writeQueryError(w http.ResponseWriter, code int, m map[string]any, body []byte) {
	if json.Valid(body) {
		m["query"] = json.RawMessage(body)
	} else {
		m["query"] = string(body)
	}
	writeJSON(w, code, m)
}

// errorHolder passes a success through and holds back an error response
// (status 400 or more) for its caller to rewrite.
type errorHolder struct {
	http.ResponseWriter
	code int
	buf  bytes.Buffer
}

func (h *errorHolder) WriteHeader(code int) {
	if code >= 400 {
		h.code = code
		return
	}
	h.ResponseWriter.WriteHeader(code)
}

func (h *errorHolder) Write(b []byte) (int, error) {
	if h.code >= 400 {
		return h.buf.Write(b)
	}
	return h.ResponseWriter.Write(b)
}

// parseQuery decodes and validates the page's query JSON for runQuery and
// aggregate: decode, focus, pre (which may refuse or adjust the query before
// it is validated), the effective schema, Validate (a refused filter names
// its place) and the focus. It answers the error itself and reports false.
func (s *server) parseQuery(w http.ResponseWriter, r *http.Request, body []byte, pre func(*query.Query) error) (query.Query, schema.Schema, bool) {
	var q query.Query
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&q); err != nil {
		msg := "bad query: " + err.Error()
		if strings.HasPrefix(err.Error(), "focus: ") {
			msg = focusError(err)
		}
		writeError(w, http.StatusBadRequest, msg)
		return q, schema.Schema{}, false
	}
	if q.Focus != nil {
		if err := q.Focus.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, focusError(err))
			return q, schema.Schema{}, false
		}
	}
	if pre != nil {
		if err := pre(&q); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return q, schema.Schema{}, false
		}
	}
	src, ok := record.ParseSource(q.Source)
	if !ok {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown source %q", q.Source))
		return q, schema.Schema{}, false
	}
	q.App = orDefault(q.App)
	sch, err := s.effective(q.App, src)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return q, schema.Schema{}, false
	}
	if err := q.Validate(sch); err != nil {
		// A refused filter says which one, so the page can mark its row
		// (it no longer validates a filter with a query of its own).
		var fe *query.FilterError
		if errors.As(err, &fe) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "filter": fe.Index, "alt": fe.Alt})
			return q, schema.Schema{}, false
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return q, schema.Schema{}, false
	}
	if q.Focus, err = s.focusFor(r.Context(), q.App, q.Focus); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return q, schema.Schema{}, false
	}
	return q, sch, true
}

func (s *server) runQuery(w http.ResponseWriter, r *http.Request, body []byte) {
	q, sch, ok := s.parseQuery(w, r, body, nil)
	if !ok {
		return
	}
	var format export.Format
	if q.Format != "" {
		f, err := export.ParseFormat(q.Format)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		format = f
	}
	run := s.o.Store.Query
	if format == export.SQL {
		// The SQL freezes only the range and the bucket and band edges.
		run = s.o.Store.Edges
	}
	res, err := run(r.Context(), sch, q, s.o.Now())
	if errors.Is(err, query.ErrTooManyBuckets) {
		// The one request error that depends on the records found.
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		// Validate has refused what the request got wrong; what fails
		// here is the engine.
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// A query that matched nothing says when its mode is empty and the other
	// is not.
	hint := ""
	if format != export.SQL && res.Matched == 0 {
		hint = s.modeHint(r.Context(), q.Focus.Mode(), "use an /app/ link", "use a /tests/ link")
	}
	switch format {
	case "":
		if hint != "" {
			w.Header().Set("X-Loghorn-Note", hint)
		}
		writeJSON(w, http.StatusOK, res)
	case export.SQL:
		writeSQL(w, q, sch, &res)
	default:
		writeExport(w, format, &res, sch, q, hint)
	}
}

// writeSQL answers a query with its DuckDB SQL, built from the query and its
// run (which resolves what the SQL freezes). A query the SQL cannot express
// exactly is a 400.
func writeSQL(w http.ResponseWriter, q query.Query, sch schema.Schema, res *query.Result) {
	text, err := query.ToSQL(q, sch, res)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", export.SQL.ContentType())
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, text)
}

// writeExport answers a query in an export format: the text with the format's
// Content-Type, and what the result left out in X-Loghorn-Note, followed by
// hint (modeHint) when it is not "".
func writeExport(w http.ResponseWriter, f export.Format, res *query.Result, sch schema.Schema, q query.Query, hint string) {
	var b bytes.Buffer
	if err := export.Write(&b, f, res, sch); err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, export.ErrUnsupported) {
			code = http.StatusBadRequest
		}
		writeError(w, code, err.Error())
		return
	}
	w.Header().Set("Content-Type", f.ContentType())
	w.Header().Set("Cache-Control", "no-store")
	var notes []string
	if note := export.Note(res, q); note != "" {
		notes = append(notes, note)
	}
	if hint != "" {
		notes = append(notes, hint)
	}
	if len(notes) > 0 {
		w.Header().Set("X-Loghorn-Note", strings.Join(notes, "; "))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b.Bytes())
}

// trace answers GET /api/trace?trace=<id>&span=<id>: the tree of one trace
// over every app's records. trace wins; with only span, the trace of that
// span is found first.
func (s *server) trace(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	traceID, spanID := q.Get("trace"), q.Get("span")
	if len(traceID) > 256 || len(spanID) > 256 {
		writeError(w, http.StatusBadRequest, "id too long")
		return
	}
	if traceID == "" && spanID == "" {
		writeError(w, http.StatusBadRequest, "trace or span is required")
		return
	}
	if traceID == "" {
		recs, err := s.o.Store.SpanRecords(spanID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if traceID = trace.Find(recs, spanID); traceID == "" {
			writeError(w, http.StatusNotFound, "no record with that span id")
			return
		}
	}
	recs, err := s.o.Store.TraceRecords(traceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	t, ok := trace.Build(recs, traceID, trace.Limit)
	if !ok {
		writeError(w, http.StatusNotFound, "no spans or logs with that trace id")
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// aggregate answers POST /api/aggregate: the merge of the traces holding a
// span the page's query selects (the body is /api/query's: source otel,
// range, focus and filters; what shapes a table, such as the view, columns,
// sort and grouping, is ignored). The set is the most recent trace.AggCap
// traces, whole, of every app in the focus's mode (see
// Store.AggregateRecords); none is a 404.
func (s *server) aggregate(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad query: "+err.Error())
		return
	}
	q, sch, ok := s.parseQuery(w, r, body, aggregatePre)
	if !ok {
		return
	}
	op, ok, err := s.aggregateOp(r.Context(), sch, q, false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "no traces match")
		return
	}
	writeJSON(w, http.StatusOK, op)
}

// aggregatePre is parseQuery's pre for an aggregate's query: spans only, and
// only what matches records (MatchOnly).
func aggregatePre(q *query.Query) error {
	if src, ok := record.ParseSource(q.Source); !ok || src != record.SourceOtel {
		return errors.New("aggregate needs spans")
	}
	// The view's own parts are the page's table, not the trace set's.
	*q = q.MatchOnly()
	return nil
}

// aggregateOp is the merge of the traces holding a span q (parsed with
// aggregatePre) selects, as /api/aggregate and an Aggregate URL's export
// answer it: the most recent trace.AggCap traces, merged most recent first,
// or, with sorted, in trace ID order (the order of an export by ID). ok is
// false when no trace matches.
func (s *server) aggregateOp(ctx context.Context, sch schema.Schema, q query.Query, sorted bool) (trace.Operation, bool, error) {
	set, err := s.o.Store.AggregateRecords(ctx, sch, q, s.o.Now(), trace.AggCap)
	if err != nil {
		return trace.Operation{}, false, err
	}
	ids := set.TraceIDs
	if sorted {
		ids = slices.Sorted(slices.Values(ids))
	}
	op, ok := trace.Aggregate(set.Records, trace.AggOptions{TraceIDs: ids, Capped: set.Capped, From: set.From, To: set.To})
	return op, ok, nil
}

// resolveTraces answers GET /api/traces/resolve?id=<entry>&id=…: each entry
// (a trace ID or a unique prefix of one, at least trace.MinPrefix digits;
// commas and spaces split an entry) names one stored trace, of any mode and
// app. 200 {"ids":[…]} (sorted); 400 with "usage":true for a short or
// ambiguous prefix, an empty set or one over trace.AggCap; 404 for a prefix
// that starts no trace.
func (s *server) resolveTraces(w http.ResponseWriter, r *http.Request) {
	ids, err := s.resolveIDs(r.Context(), r.URL.Query()["id"])
	if err != nil {
		writeResolveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"ids": ids})
}

// resolveIDs is the resolution behind resolveTraces: the sorted trace IDs the
// entries name, or a *trace.PrefixError / *usageError.
func (s *server) resolveIDs(ctx context.Context, entries []string) ([]string, error) {
	prefixes, err := trace.ParsePrefixes(entries)
	if err != nil {
		return nil, err
	}
	if len(prefixes) == 0 {
		return nil, &usageError{"give at least one trace ID"}
	}
	return s.resolvePrefixes(ctx, prefixes)
}

// resolvePrefixes is resolveIDs after parsing: the sorted trace IDs the
// prefixes (from trace.ParsePrefixes) name, at most trace.AggCap.
func (s *server) resolvePrefixes(ctx context.Context, prefixes []string) ([]string, error) {
	if len(prefixes) > trace.AggCap {
		return nil, tooManyTraces(len(prefixes))
	}
	matches, err := s.o.Store.MatchTracePrefixes(ctx, prefixes)
	if err != nil {
		return nil, err
	}
	ids, err := trace.Resolve(prefixes, matches)
	if err != nil {
		return nil, err
	}
	if len(ids) > trace.AggCap {
		return nil, tooManyTraces(len(ids))
	}
	return ids, nil
}

// usageError is a refusal that is the caller's mistake (a 400 with
// "usage":true).
type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func tooManyTraces(n int) error {
	return &usageError{fmt.Sprintf("%d traces; at most %d can be exported at once: narrow the set", n, trace.AggCap)}
}

// writeResolveError maps a resolution error to its status: 400 with
// "usage":true, 404 for no match, 500 otherwise.
func writeResolveError(w http.ResponseWriter, err error) {
	var pe *trace.PrefixError
	var ue *usageError
	switch {
	case errors.As(err, &pe):
		code := http.StatusNotFound
		body := map[string]any{"error": pe.Error(), "prefix": pe.Prefix}
		if pe.Usage() {
			code = http.StatusBadRequest
			body["usage"] = true
		}
		writeJSON(w, code, body)
	case errors.As(err, &ue):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": ue.Error(), "usage": true})
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

// record answers one record by ?seq=: the raw record pretty-printed and
// coloured, each sql field formatted and coloured, and each multiline field
// that holds more than one line (text) as it is, for the page's row detail;
// also the paths of its fields, and the trace and span it belongs to.
func (s *server) record(w http.ResponseWriter, r *http.Request) {
	seq, err := strconv.Atoi(r.URL.Query().Get("seq"))
	if err != nil || seq < 1 {
		writeError(w, http.StatusBadRequest, "seq must be a positive integer")
		return
	}
	found, ok, err := s.o.Store.Record(seq)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "no record with that seq")
		return
	}
	rec := &found
	raw := string(rec.Raw)
	var buf bytes.Buffer
	if json.Indent(&buf, rec.Raw, "", "  ") == nil {
		raw = buf.String()
	}
	src, _ := record.ParseSource(rec.Source) // a stored record's source is valid
	sch, err := s.effective(orDefault(rec.AppKey), src)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	sql := map[string]string{}
	tokens := map[string][]sqlcolor.Token{}
	text := map[string]string{} // multiline fields of several lines, as they are
	system := sqlfmt.SystemOf(rec.Fields)
	for _, f := range sch.Fields {
		v, ok := rec.Fields[f.Path].(string)
		if !ok {
			continue
		}
		if f.Visualizer == schema.VMultiline {
			// One line reads well enough in the raw record below.
			if schema.Multiline(v) {
				text[f.Path] = v
			}
			continue
		}
		if f.Visualizer != schema.VSQL {
			continue
		}
		if out, err := sqlfmt.Format(v, system); err == nil {
			sql[f.Path] = out
		} else {
			sql[f.Path] = v
		}
		tokens[f.Path] = sqlcolor.Tokens(sql[f.Path], system)
	}
	if src == record.SourceOtel {
		eventText(text, rec.Raw)
	}
	traceID, spanID := record.TraceRef(rec.Fields)
	writeJSON(w, http.StatusOK, struct {
		Raw       string                      `json:"raw"`
		RawTokens []sqlcolor.Token            `json:"rawTokens,omitempty"`
		SQL       map[string]string           `json:"sql"`
		SQLTokens map[string][]sqlcolor.Token `json:"sqlTokens"`
		Text      map[string]string           `json:"text"`
		Fields    []string                    `json:"fields"`
		TraceID   string                      `json:"traceId,omitempty"`
		SpanID    string                      `json:"spanId,omitempty"`
	}{raw, jsoncolor.Tokens(raw), sql, tokens, text, slices.Sorted(maps.Keys(rec.Fields)), traceID, spanID})
}

// eventText adds to text each multi-line stack trace on the span events of
// raw (exception.stacktrace on an "exception" event, the OTel convention),
// keyed events[i].<attribute>, so the span's detail shows it as a block as it
// does a stack trace that is a span attribute.
func eventText(text map[string]string, raw []byte) {
	var span struct {
		Events []struct {
			Attributes map[string]any `json:"attributes"`
		} `json:"events"`
	}
	if json.Unmarshal(raw, &span) != nil {
		return
	}
	for i, ev := range span.Events {
		for k, v := range ev.Attributes {
			s, ok := v.(string)
			if ok && schema.Multiline(s) && schema.DefaultVisualizer(k, schema.TString) == schema.VMultiline {
				text["events["+strconv.Itoa(i)+"]."+k] = s
			}
		}
	}
}

// contextItem is one record of /api/context.
type contextItem struct {
	Seq      int    `json:"seq"`
	Time     string `json:"time"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

func contextItems(recs []record.Record) []contextItem {
	out := make([]contextItem, 0, len(recs))
	for _, r := range recs {
		it := contextItem{Seq: r.Seq}
		if !r.Time.IsZero() {
			it.Time = r.Time.UTC().Format(time.RFC3339Nano)
		}
		it.Severity, _ = r.Fields["severity"].(string)
		if m, ok := r.Fields["message"].(string); ok {
			it.Message = m
		} else {
			it.Message, _, _ = strings.Cut(string(r.Raw), "\n")
		}
		out = append(out, it)
	}
	return out
}

// context answers the log records around ?seq= (?before= and ?after=, each
// 10 by default and at most 200): those of the record's run, or of its
// service when it has no run id.
func (s *server) context(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	seq, err := strconv.Atoi(q.Get("seq"))
	if err != nil || seq < 1 {
		writeError(w, http.StatusBadRequest, "seq must be a positive integer")
		return
	}
	count := func(name string) (int, bool) {
		v := q.Get(name)
		if v == "" {
			return 10, true
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, name+" must be a non-negative integer")
			return 0, false
		}
		return min(n, 200), true
	}
	before, ok := count("before")
	if !ok {
		return
	}
	after, ok := count("after")
	if !ok {
		return
	}
	c, found, isSpan, err := s.o.Store.Context(seq, before, after)
	switch {
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	case !found:
		writeError(w, http.StatusNotFound, "no record with that seq")
	case isSpan:
		writeError(w, http.StatusBadRequest, "context is for log records")
	default:
		writeJSON(w, http.StatusOK, struct {
			Scope      string        `json:"scope"`
			Anchor     contextItem   `json:"anchor"`
			Before     []contextItem `json:"before"`
			After      []contextItem `json:"after"`
			MoreBefore bool          `json:"moreBefore"`
			MoreAfter  bool          `json:"moreAfter"`
		}{c.Scope, contextItems([]record.Record{c.Anchor})[0], contextItems(c.Before), contextItems(c.After), c.MoreBefore, c.MoreAfter})
	}
}

// listedJSON is a favorite as /api/favorites lists it: Count is null when
// it was not counted (a hidden built-in, or CountError says why).
type listedJSON struct {
	favorites.Listed
	Count      *int   `json:"count"`
	CountError string `json:"countError,omitempty"`
}

// listFavorites lists the favorites of ?source= for ?app= (every app's for
// allApps) in the mode ?tests=1 or the focus names, each counted within
// ?from=&to= by one Store.Counts call over the app's effective schema,
// narrowed by ?focus=<focus JSON> for a single app (with none, the app's
// default focus: see focusFor), the page's focus. Hidden built-ins are
// listed and not counted, and ?counts=0 counts none: the page opens a
// favorite from that fast list, then fetches the counts without waiting.
func (s *server) listFavorites(w http.ResponseWriter, r *http.Request) {
	src, ok := sourceParam(w, r)
	if !ok {
		return
	}
	from, to, ok := s.rangeParam(w, r)
	if !ok {
		return
	}
	app := appParam(r)
	focus, ok := focusParam(w, r, app)
	if !ok {
		return
	}
	tests := r.URL.Query().Get("tests") == "1" || focus.Mode()
	page, err := s.modeFocus(r.Context(), app, focus, tests)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ls, err := s.book.List(app, favorites.ModeOf(tests))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	sch, err := s.effective(app, src)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]listedJSON, 0, len(ls))
	var specs []query.CountSpec
	var at []int // out index of each spec
	for _, l := range ls {
		// A favorite of another source, or of none the store holds (the
		// retired runs source), is not listed; it stays saved.
		if fs, ok := record.ParseSource(l.Query.Source); !ok || fs != src {
			continue
		}
		out = append(out, listedJSON{Listed: l})
		if l.Hidden {
			continue
		}
		sp := query.CountSpec{App: app, Filters: l.Query.Filters, Search: l.Query.Search}
		if app == allApps {
			sp.App = l.App // "" (every app) for a global favorite
		}
		specs = append(specs, sp)
		at = append(at, len(out)-1)
	}
	if len(specs) > 0 && r.URL.Query().Get("counts") != "0" {
		counts, err := s.o.Store.Counts(r.Context(), sch, src, specs, from, to, page)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		for i, c := range counts {
			l := &out[at[i]]
			if c.Err != "" {
				l.CountError = c.Err
				continue
			}
			n := c.N
			l.Count = &n
		}
	}
	writeJSON(w, http.StatusOK, map[string][]listedJSON{"favorites": out})
}

// favoriteBody is the body of POST and PUT /api/favorites: Scope is where
// the favorite goes.
type favoriteBody struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Scope       favorites.Scope `json:"scope"`
	Modes       []string        `json:"modes"` // none: as saved before, else app mode
	Query       query.Query     `json:"query"`
}

// favorite is the favorite the body saves.
func (b favoriteBody) favorite() favorites.Favorite {
	return favorites.Favorite{Name: b.Name, Description: b.Description, Modes: b.Modes, Query: b.Query}
}

// validScope reports whether v names a scope.
func validScope(v favorites.Scope) bool {
	return v == favorites.ScopeApp || v == favorites.ScopeGlobal
}

// readFavorite decodes and checks the body of a save under app: a known
// scope (an app scope needs an app) and a query valid against the effective
// schema of app. On failure it writes a 400 and returns false. def is the
// scope an empty body scope means ("" requires one).
func (s *server) readFavorite(w http.ResponseWriter, r *http.Request, app string, def favorites.Scope) (favoriteBody, bool) {
	var body favoriteBody
	if err := decode(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad favorite: "+err.Error())
		return body, false
	}
	if body.Scope == "" {
		body.Scope = def
	}
	if !validScope(body.Scope) {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown scope %q: want app or global", body.Scope))
		return body, false
	}
	if body.Scope == favorites.ScopeApp && app == allApps {
		writeError(w, http.StatusBadRequest, favorites.ErrNeedApp.Error())
		return body, false
	}
	for _, m := range body.Modes {
		if m != favorites.ModeApp && m != favorites.ModeTest {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown mode %q: want app or test", m))
			return body, false
		}
	}
	src, ok := record.ParseSource(body.Query.Source)
	if !ok {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown source %q", body.Query.Source))
		return body, false
	}
	sch, err := s.effective(app, src)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return body, false
	}
	if err := body.Query.Validate(sch); err != nil {
		writeError(w, http.StatusBadRequest, "bad query: "+err.Error())
		return body, false
	}
	body.Query.App = "" // a favorite belongs to its scope, not the query's app
	return body, true
}

// pathScope reads the {scope} path value; on an unknown one it writes a 404
// and returns false.
func pathScope(w http.ResponseWriter, r *http.Request) (favorites.Scope, bool) {
	sc := favorites.Scope(r.PathValue("scope"))
	if !validScope(sc) {
		writeError(w, http.StatusNotFound, fmt.Sprintf("unknown scope %q: want app or global", sc))
		return sc, false
	}
	return sc, true
}

// favoriteError writes err from a Book method with its status.
func favoriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, favorites.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, favorites.ErrExists):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, favorites.ErrBadName), errors.Is(err, favorites.ErrBuiltin), errors.Is(err, favorites.ErrNeedApp):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

// createFavorite saves the body as a new favorite of its scope under ?app=.
func (s *server) createFavorite(w http.ResponseWriter, r *http.Request) {
	app := appParam(r)
	body, ok := s.readFavorite(w, r, app, "")
	if !ok {
		return
	}
	l, err := s.book.Create(app, body.Scope, body.favorite())
	if err != nil {
		favoriteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, listedJSON{Listed: l})
}

// updateFavorite replaces the favorite {scope}/{id} under ?app= with the
// body, moving it when the body's scope differs.
func (s *server) updateFavorite(w http.ResponseWriter, r *http.Request) {
	sc, ok := pathScope(w, r)
	if !ok {
		return
	}
	app := appParam(r)
	if sc == favorites.ScopeApp && app == allApps {
		writeError(w, http.StatusBadRequest, favorites.ErrNeedApp.Error())
		return
	}
	body, ok := s.readFavorite(w, r, app, sc)
	if !ok {
		return
	}
	l, err := s.book.Update(app, sc, r.PathValue("id"), body.Scope, body.favorite())
	if err != nil {
		favoriteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, listedJSON{Listed: l})
}

// markFavorite pins or unpins, hides or shows the favorite {scope}/{id}
// under ?app=; an absent flag is left alone. Each request changes one
// favorite under the Book's lock, so quick repeated clicks all land.
func (s *server) markFavorite(w http.ResponseWriter, r *http.Request) {
	sc, ok := pathScope(w, r)
	if !ok {
		return
	}
	var body struct {
		Pinned *bool `json:"pinned"`
		Hidden *bool `json:"hidden"`
	}
	if err := decode(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad marks: "+err.Error())
		return
	}
	l, err := s.book.Mark(appParam(r), sc, r.PathValue("id"), body.Pinned, body.Hidden)
	if err != nil {
		favoriteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, listedJSON{Listed: l})
}

// deleteFavorite deletes the favorite {scope}/{id} under ?app=; for a
// built-in's override it is Reset.
func (s *server) deleteFavorite(w http.ResponseWriter, r *http.Request) {
	sc, ok := pathScope(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.book.Delete(appParam(r), sc, id); err != nil {
		favoriteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}
