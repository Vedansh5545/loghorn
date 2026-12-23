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
// metrics included, to capture as it arrived. refused, when non-nil, runs once
// for each request turned away as too large or malformed.
func NewCaptureReceiver(capture Capture, refused func()) *Receiver {
	return &Receiver{capture: capture, refused: refused, now: time.Now}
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
			r.begin()
			defer r.end()
			gsrv.ServeHTTP(w, req)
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

// deliverCapture passes req to the capture callback. open is false, with
// nothing captured, once Drain has closed the receiver.
func (r *Receiver) deliverCapture(sig Signal, req proto.Message) (open bool, err error) {
	r.dmu.RLock()
	defer r.dmu.RUnlock()
	if r.closed {
		return false, nil
	}
	return true, r.capture(sig, req)
}

// grpcCapture is deliverCapture with a gRPC status for the error.
func (r *Receiver) grpcCapture(sig Signal, req proto.Message) error {
	open, err := r.deliverCapture(sig, req)
	if !open {
		return errShuttingDown
	}
	if err != nil {
		return status.Error(codes.Internal, "capture failed")
	}
	return nil
}

// serveCapture decodes the body of an HTTP export request, captures it and
// answers.
func (r *Receiver) serveCapture(w http.ResponseWriter, path, ct string, body []byte) {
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
		r.refuse()
		http.Error(w, "malformed request", http.StatusBadRequest)
		return
	}
	open, err := r.deliverCapture(sig, m)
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

// refuse counts a request turned away as too large or malformed.
func (r *Receiver) refuse() {
	if r.refused != nil {
		r.refused()
	}
}

// refusals is a gRPC stats handler that counts the messages gRPC turns away
// before any handler runs: it refuses an oversized one as ResourceExhausted and
// one it cannot decompress or unmarshal as Internal.
type refusals struct{ r *Receiver }

// handledKey marks, in an RPC's context, the flag the interceptor sets when a
// handler runs.
type handledKey struct{}

func (refusals) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return context.WithValue(ctx, handledKey{}, new(bool))
}

func (h refusals) HandleRPC(ctx context.Context, s stats.RPCStats) {
	end, ok := s.(*stats.End)
	if !ok || end.Error == nil {
		return
	}
	if handled, ok := ctx.Value(handledKey{}).(*bool); !ok || *handled {
		return
	}
	switch status.Code(end.Error) {
	case codes.ResourceExhausted, codes.Internal:
		h.r.refuse()
	}
}

func (refusals) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }

func (refusals) HandleConn(context.Context, stats.ConnStats) {}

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
