package otlp

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// MaxBody caps both the request body on the wire and its decompressed size.
const MaxBody = 16 << 20

const (
	ctProto = "application/x-protobuf"
	ctJSON  = "application/json"
)

// Listen binds the loopback address the receiver serves on.
func Listen() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }

// Receiver is an OTLP/HTTP endpoint. Logs and traces are kept, each mapped to
// lines for its own callback; metrics are validated and discarded.
type Receiver struct {
	logs     func(line []byte)
	spans    func(line []byte) // nil: traces are decoded and discarded
	runLines func(RunLine)     // nil: loghorn.run records are mapped like any other
	now      func() time.Time
	host     string // "": no host.name fill

	// A capturing receiver (NewCaptureReceiver) uses capture in place of the
	// line callbacks. refused and cutOff may be nil.
	capture Capture
	refused func()
	cutOff  func()

	// dmu orders delivery against Drain: handlers hold the read side while
	// they deliver, Drain takes the write side to close, so no delivery can
	// start after Drain returns or overlap its close.
	dmu    sync.RWMutex
	closed bool

	// mu guards every field below but wrongTransport. It is taken after dmu.
	mu       sync.Mutex
	inflight int
	last     time.Time
	pushes   map[*push]struct{} // the pushes in flight
	counted  bool               // Drain is done: refused and cutOff run no more

	srv  *http.Server
	gsrv *grpc.Server // from ServeGRPC
	// hgsrv is ServeBoth's gRPC server, served through srv.
	hgsrv *grpc.Server

	wrongTransport func()    // nil: no hint
	lastHint       time.Time // when wrongTransport last ran
}

// NewReceiver returns a receiver that passes every mapped log line to logs and
// every mapped span line to spans before it answers the request. spans == nil
// means traces are decoded and discarded. now == nil means time.Now.
func NewReceiver(logs, spans func(line []byte), now func() time.Time) *Receiver {
	if now == nil {
		now = time.Now
	}
	return &Receiver{logs: logs, spans: spans, now: now}
}

// SetRunLines diverts log records in the RunScope scope to f, one RunLine per
// record with a string body, before the remaining records are mapped for the
// logs callback. Call it before Serve.
func (r *Receiver) SetRunLines(f func(RunLine)) { r.runLines = f }

// SetHost makes every logs and traces request, over HTTP and gRPC, carry
// host.name = host on each Resource that has none, before run lines are split
// off and records mapped. "" turns the fill off. Call it before Serve.
func (r *Receiver) SetHost(host string) { r.host = host }

// SetWrongTransport sets f to run when an HTTP listener sees a gRPC client
// (an HTTP/2 prior-knowledge preface), at most once a minute by the receiver's
// clock. Call it before Serve.
func (r *Receiver) SetWrongTransport(f func()) { r.wrongTransport = f }

// hintWrongTransport runs the wrong-transport callback unless it ran within
// the last minute.
func (r *Receiver) hintWrongTransport() {
	if r.wrongTransport == nil {
		return
	}
	now := r.now()
	r.mu.Lock()
	if !r.lastHint.IsZero() && now.Sub(r.lastHint) < time.Minute {
		r.mu.Unlock()
		return
	}
	r.lastHint = now
	r.mu.Unlock()
	r.wrongTransport()
}

// Serve starts serving on each of lns, from one http.Server, in goroutines.
// Drain shuts the server down, which closes every listener.
func (r *Receiver) Serve(lns ...net.Listener) {
	srv := &http.Server{Handler: r, ReadHeaderTimeout: 10 * time.Second}
	r.mu.Lock()
	r.srv = srv
	r.mu.Unlock()
	for _, ln := range lns {
		go func() { _ = srv.Serve(ln) }()
	}
}

// Drain blocks until no request has been in flight or started for idle
// (measured from the call or the last request's end, whichever is later), or
// max has passed since the call. It then closes the receiver, shuts the server
// down and counts every push still arriving as cut off. Neither the logs, spans
// and capture callbacks nor the counting ones are running or called again once
// Drain returns.
//
// Call Drain before closing whatever the callbacks write to (the log writer,
// whose Close also closes the span writer): a batch the SDK flushes as the
// child exits would otherwise arrive after the writers are closed and be lost.
func (r *Receiver) Drain(idle, max time.Duration) {
	defer r.finishCounting()
	start := time.Now()
	r.mu.Lock()
	if r.last.Before(start) {
		r.last = start
	}
	r.mu.Unlock()
	for {
		now := time.Now()
		r.mu.Lock()
		quiet := r.inflight == 0 && now.Sub(r.last) >= idle
		r.mu.Unlock()
		if quiet || now.Sub(start) >= max {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	r.dmu.Lock()
	r.closed = true
	r.dmu.Unlock()

	r.mu.Lock()
	srv, gsrv, hgsrv := r.srv, r.gsrv, r.hgsrv
	r.mu.Unlock()
	remaining := max - time.Since(start)
	if remaining < 50*time.Millisecond {
		remaining = 50 * time.Millisecond
	}
	if gsrv != nil {
		stopped := make(chan struct{})
		go func() { gsrv.GracefulStop(); close(stopped) }()
		t := time.NewTimer(remaining)
		select {
		case <-stopped:
			t.Stop()
		case <-t.C:
			gsrv.Stop()
			<-stopped
		}
	}
	if srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), remaining)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
	}
	if hgsrv != nil {
		hgsrv.Stop()
	}
}

// deliver passes the mapped lines to their callbacks. It reports false, having
// delivered nothing, once Drain has closed the receiver.
func (r *Receiver) deliver(runLines []RunLine, lines, spanLines [][]byte) bool {
	r.dmu.RLock()
	defer r.dmu.RUnlock()
	if r.closed {
		return false
	}
	for _, l := range runLines {
		r.runLines(l)
	}
	for _, l := range lines {
		r.logs(l)
	}
	for _, l := range spanLines {
		r.spans(l)
	}
	return true
}

func (r *Receiver) begin() {
	r.mu.Lock()
	r.inflight++
	r.last = time.Now()
	r.mu.Unlock()
}

func (r *Receiver) end() {
	r.mu.Lock()
	r.inflight--
	r.last = time.Now()
	r.mu.Unlock()
}

func listenerPort(req *http.Request) string {
	a, ok := req.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || a == nil {
		return ""
	}
	_, port, err := net.SplitHostPort(a.String())
	if err != nil {
		return ""
	}
	return port
}

func (r *Receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	// A gRPC client that reached the HTTP port opens with the HTTP/2
	// prior-knowledge preface, which net/http hands over as method PRI. Say
	// so once a minute so the user sees why their SDK keeps failing.
	if req.Method == "PRI" {
		r.hintWrongTransport()
		w.Header().Set("Connection", "close")
		http.Error(w, "OTLP/gRPC is not served on this port", http.StatusHTTPVersionNotSupported)
		return
	}
	port := listenerPort(req)
	if port == "" || (req.Host != "127.0.0.1:"+port && req.Host != "localhost:"+port && req.Host != "[::1]:"+port) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	if _, has := req.Header["Origin"]; has {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	switch req.URL.Path {
	case "/v1/logs", "/v1/traces", "/v1/metrics":
	default:
		http.NotFound(w, req)
		return
	}
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ct, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil || (ct != ctProto && ct != ctJSON) {
		http.Error(w, "unsupported content type", http.StatusUnsupportedMediaType)
		return
	}
	enc := req.Header.Get("Content-Encoding")
	if enc != "" && enc != "gzip" {
		http.Error(w, "unsupported content encoding", http.StatusUnsupportedMediaType)
		return
	}

	p := newPush(req.Body)
	r.beginPush(p)
	defer r.endPush(p)

	var src io.Reader = http.MaxBytesReader(w, p.body, MaxBody)
	if enc == "gzip" {
		gr, err := gzip.NewReader(src)
		if err != nil {
			r.readFailed(w, p, err)
			return
		}
		src = gr
	}
	body, err := io.ReadAll(io.LimitReader(src, MaxBody+1))
	if err != nil {
		r.readFailed(w, p, err)
		return
	}
	if len(body) > MaxBody {
		r.settle(p, pushRefused)
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}

	if r.capture != nil {
		r.serveCapture(w, p, req.URL.Path, ct, body)
		return
	}

	isJSON := ct == ctJSON
	var resp proto.Message
	var lines, spanLines [][]byte
	var runLines []RunLine
	switch req.URL.Path {
	case "/v1/logs":
		var lr collogspb.ExportLogsServiceRequest
		if err := unmarshal(body, isJSON, &lr, fixHexIDs); err != nil {
			http.Error(w, "malformed request", http.StatusBadRequest)
			return
		}
		r.fillHostLogs(&lr)
		if r.runLines != nil {
			runLines = SplitRunLines(&lr)
		}
		lines = MapLogs(&lr, r.now())
		resp = &collogspb.ExportLogsServiceResponse{}
	case "/v1/traces":
		var tr coltracepb.ExportTraceServiceRequest
		if err := unmarshal(body, isJSON, &tr, fixSpanHexIDs); err != nil {
			http.Error(w, "malformed request", http.StatusBadRequest)
			return
		}
		r.fillHostSpans(&tr)
		if r.spans != nil {
			spanLines = MapSpans(&tr)
		}
		resp = &coltracepb.ExportTraceServiceResponse{}
	default:
		if err := validate(body, isJSON, &colmetricspb.ExportMetricsServiceRequest{}); err != nil {
			http.Error(w, "malformed request", http.StatusBadRequest)
			return
		}
		resp = &colmetricspb.ExportMetricsServiceResponse{}
	}

	if !r.deliver(runLines, lines, spanLines) {
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}

	writeResponse(w, ct, resp)
}

// writeResponse answers an export request with resp, encoded as ct.
func writeResponse(w http.ResponseWriter, ct string, resp proto.Message) {
	var out []byte
	var err error
	if ct == ctJSON {
		out, err = protojson.Marshal(resp)
	} else {
		out, err = proto.Marshal(resp)
	}
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

// readFailed answers a push whose body could not be read: cut off when the body
// itself failed, else too large or malformed.
func (r *Receiver) readFailed(w http.ResponseWriter, p *push, err error) {
	if p.body.failed() {
		r.settle(p, pushCutOff)
	} else {
		r.settle(p, pushRefused)
	}
	var mb *http.MaxBytesError
	if errors.As(err, &mb) {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, "unreadable body", http.StatusBadRequest)
}

// validate checks a body that will be discarded: protobuf must parse, JSON
// need only be well-formed.
func validate(body []byte, isJSON bool, m proto.Message) error {
	if isJSON {
		if !json.Valid(body) {
			return errors.New("invalid json")
		}
		return nil
	}
	return proto.Unmarshal(body, m)
}

// fillHostLogs and fillHostSpans give each Resource of req host.name = r.host
// when it has none (see SetHost).
func (r *Receiver) fillHostLogs(req *collogspb.ExportLogsServiceRequest) {
	if r.host == "" {
		return
	}
	for _, rl := range req.GetResourceLogs() {
		if rl.Resource == nil {
			rl.Resource = &resourcepb.Resource{}
		}
		fillHost(rl.Resource, r.host)
	}
}

func (r *Receiver) fillHostSpans(req *coltracepb.ExportTraceServiceRequest) {
	if r.host == "" {
		return
	}
	for _, rs := range req.GetResourceSpans() {
		if rs.Resource == nil {
			rs.Resource = &resourcepb.Resource{}
		}
		fillHost(rs.Resource, r.host)
	}
}

// fillHost adds host.name = host to res unless it has a host.name already.
func fillHost(res *resourcepb.Resource, host string) {
	for _, kv := range res.GetAttributes() {
		if kv.GetKey() == record.AttrHost {
			return
		}
	}
	res.Attributes = append(res.Attributes, &commonpb.KeyValue{
		Key:   record.AttrHost,
		Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: host}},
	})
}
