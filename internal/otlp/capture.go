package otlp

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// Signal is the kind of telemetry an export request carries.
type Signal int

const (
	Logs Signal = iota
	Traces
	Metrics
)

func (s Signal) String() string {
	switch s {
	case Logs:
		return "logs"
	case Traces:
		return "traces"
	case Metrics:
		return "metrics"
	}
	return "unknown"
}

// Capture takes one whole export request: an ExportLogsServiceRequest,
// ExportTraceServiceRequest or ExportMetricsServiceRequest, as sig says. It is
// called concurrently, before the request is answered. An error answers HTTP
// 500 or gRPC Internal, neither of which an exporter retries.
type Capture func(sig Signal, req proto.Message) error

// NewCaptureReceiver returns a receiver that passes every export request,
// metrics included, to capture as it arrived. refused runs once for each request
// turned away as too large or malformed, and cutOff once for each that didn't
// arrive whole or came after Drain closed the receiver; no request runs both,
// and one passed to capture runs neither. Either may be nil. They run with the
// receiver locked, so they must be quick and not call it.
func NewCaptureReceiver(capture Capture, refused, cutOff func()) *Receiver {
	return &Receiver{capture: capture, refused: refused, cutOff: cutOff, now: time.Now}
}

// ServeBoth serves OTLP/HTTP and OTLP/gRPC on each of lns, in goroutines.
// Drain stops them and closes lns.
func (r *Receiver) ServeBoth(lns ...net.Listener) {
	gsrv := r.newGRPC()
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Protocols:         protocols,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.ProtoMajor != 2 || !strings.HasPrefix(req.Header.Get("Content-Type"), "application/grpc") {
				r.ServeHTTP(w, req)
				return
			}
			// In flight from the start, as over HTTP: the interceptor only
			// runs once the message has arrived.
			if !isExport(req.URL.Path) {
				r.begin()
				defer r.end()
				gsrv.ServeHTTP(w, req)
				return
			}
			p := newPush(req.Body)
			r.beginPush(p)
			defer r.endPush(p)
			req = req.WithContext(context.WithValue(req.Context(), pushKey{}, p))
			req.Body = p.body
			gsrv.ServeHTTP(w, req)
			if p.served {
				// gRPC reports the call's end from another goroutine, maybe
				// after ServeHTTP returns; the push is in flight until then.
				<-p.ended
			}
		}),
	}
	// gsrv is not r.gsrv: GracefulStop panics on connections served through
	// ServeHTTP, so Drain stops it after shutting srv down.
	r.mu.Lock()
	r.srv, r.hgsrv = srv, gsrv
	r.mu.Unlock()
	for _, ln := range lns {
		go func() { _ = srv.Serve(ln) }()
	}
}

// deliverCapture passes p's message to the capture callback. open is false, with
// nothing captured and p counted as cut off, once Drain has closed the receiver.
func (r *Receiver) deliverCapture(p *push, sig Signal, req proto.Message) (open bool, err error) {
	r.dmu.RLock()
	defer r.dmu.RUnlock()
	if r.closed {
		r.settle(p, pushCutOff)
		return false, nil
	}
	r.settle(p, pushDelivered)
	return true, r.capture(sig, req)
}

// grpcCapture is deliverCapture with a gRPC status for the error.
func (r *Receiver) grpcCapture(ctx context.Context, sig Signal, req proto.Message) error {
	open, err := r.deliverCapture(pushFrom(ctx), sig, req)
	if !open {
		return errShuttingDown
	}
	if err != nil {
		return status.Error(codes.Internal, "capture failed")
	}
	return nil
}

// serveCapture decodes the body of p, an HTTP export request, captures it and
// answers.
func (r *Receiver) serveCapture(w http.ResponseWriter, p *push, path, ct string, body []byte) {
	var sig Signal
	var m, resp proto.Message
	switch path {
	case "/v1/logs":
		sig, m, resp = Logs, &collogspb.ExportLogsServiceRequest{}, &collogspb.ExportLogsServiceResponse{}
	case "/v1/traces":
		sig, m, resp = Traces, &coltracepb.ExportTraceServiceRequest{}, &coltracepb.ExportTraceServiceResponse{}
	default:
		sig, m, resp = Metrics, &colmetricspb.ExportMetricsServiceRequest{}, &colmetricspb.ExportMetricsServiceResponse{}
	}
	var err error
	if ct == ctJSON {
		err = UnmarshalJSON(body, m)
	} else {
		err = proto.Unmarshal(body, m)
	}
	if err != nil {
		r.settle(p, pushRefused)
		http.Error(w, "malformed request", http.StatusBadRequest)
		return
	}
	open, err := r.deliverCapture(p, sig, m)
	if !open {
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		http.Error(w, "capture failed", http.StatusInternalServerError)
		return
	}
	writeResponse(w, ct, resp)
}

// callStats is a gRPC stats handler that counts the calls that end before any
// handler runs. gRPC refuses an oversized message as ResourceExhausted and one it
// cannot decompress or unmarshal as Internal; a call whose client went away ends
// in one of several codes, Internal among them, so its body is asked too.
type callStats struct{ r *Receiver }

// TagRPC gives a call that did not come through ServeBoth a push of its own.
func (callStats) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	if pushFrom(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, pushKey{}, newPush(nil))
}

func (h callStats) HandleRPC(ctx context.Context, s stats.RPCStats) {
	end, ok := s.(*stats.End)
	if !ok {
		return
	}
	p := pushFrom(ctx)
	defer close(p.ended)
	if end.Error == nil {
		return
	}
	// A push that reached a handler is settled, whatever its status.
	code := status.Code(end.Error)
	switch {
	case code == codes.ResourceExhausted:
		h.r.settle(p, pushRefused)
	case p.body.failed(), code == codes.Canceled, code == codes.DeadlineExceeded, code == codes.Unavailable:
		h.r.settle(p, pushCutOff)
	case code == codes.Internal:
		h.r.settle(p, pushRefused)
	}
}

func (callStats) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }

// HandleConn marks a push of ServeBoth as served: gRPC's ServeHTTP, for which
// each request is a connection, has accepted it and will report its end.
func (callStats) HandleConn(ctx context.Context, s stats.ConnStats) {
	if _, ok := s.(*stats.ConnBegin); !ok {
		return
	}
	if p := pushFrom(ctx); p != nil {
		p.served = true
	}
}

// FillResource adds each of attrs, as a string value, to every resource of an
// export request that lacks its key, creating a missing resource. A key that is
// present is kept, even with an empty value, except the SDK's placeholder
// service.name (unknown_service, or unknown_service:<process>), which attrs'
// service.name replaces.
func FillResource(req proto.Message, attrs []ResourceAttr) {
	if len(attrs) == 0 {
		return
	}
	switch q := req.(type) {
	case *collogspb.ExportLogsServiceRequest:
		for _, rl := range q.GetResourceLogs() {
			rl.Resource = fillAttrs(rl.Resource, attrs)
		}
	case *coltracepb.ExportTraceServiceRequest:
		for _, rs := range q.GetResourceSpans() {
			rs.Resource = fillAttrs(rs.Resource, attrs)
		}
	case *colmetricspb.ExportMetricsServiceRequest:
		for _, rm := range q.GetResourceMetrics() {
			rm.Resource = fillAttrs(rm.Resource, attrs)
		}
	}
}

const serviceName = "service.name"

func fillAttrs(res *resourcepb.Resource, attrs []ResourceAttr) *resourcepb.Resource {
	if res == nil {
		res = &resourcepb.Resource{}
	}
	for _, a := range attrs {
		value := &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: a.Value}}
		found := false
		for _, kv := range res.Attributes {
			if kv.GetKey() != a.Key {
				continue
			}
			found = true
			if a.Key == serviceName && placeholderService(kv.GetValue()) {
				kv.Value = value
			}
		}
		if !found {
			res.Attributes = append(res.Attributes, &commonpb.KeyValue{Key: a.Key, Value: value})
		}
	}
	return res
}

func placeholderService(v *commonpb.AnyValue) bool {
	s := v.GetStringValue()
	return s == "unknown_service" || strings.HasPrefix(s, "unknown_service:")
}
