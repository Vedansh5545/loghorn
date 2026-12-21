package otlp

import (
	"context"
	"net"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	_ "google.golang.org/grpc/encoding/gzip" // registers the gzip compressor so gzip requests decode
	"google.golang.org/grpc/status"
)

// ServeGRPC starts one OTLP/gRPC server on each of lns, in goroutines. It may
// be called with or without Serve; Drain stops both and closes every listener.
//
// There is no :authority or Origin check as on the HTTP side: the listener is
// loopback-only, and a browser cannot speak gRPC to it (it cannot send the
// HTTP/2 prior-knowledge preface or the required trailers), so the DNS
// rebinding and cross-origin attacks the HTTP guard stops do not apply.
func (r *Receiver) ServeGRPC(lns ...net.Listener) {
	srv := r.newGRPC()
	r.mu.Lock()
	r.gsrv = srv
	r.mu.Unlock()
	for _, ln := range lns {
		go func() { _ = srv.Serve(ln) }()
	}
}

// newGRPC returns a gRPC server with the three OTLP services.
func (r *Receiver) newGRPC() *grpc.Server {
	opts := []grpc.ServerOption{
		grpc.MaxRecvMsgSize(MaxBody),
		grpc.UnaryInterceptor(r.interceptor),
	}
	if r.refused != nil {
		opts = append(opts, grpc.StatsHandler(refusals{r}))
	}
	srv := grpc.NewServer(opts...)
	collogspb.RegisterLogsServiceServer(srv, grpcLogs{r: r})
	coltracepb.RegisterTraceServiceServer(srv, grpcTraces{r: r})
	colmetricspb.RegisterMetricsServiceServer(srv, grpcMetrics{r: r})
	return srv
}

// interceptor counts every call as in flight, so Drain waits for it.
func (r *Receiver) interceptor(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
	if handled, ok := ctx.Value(handledKey{}).(*bool); ok {
		*handled = true
	}
	r.begin()
	defer r.end()
	return h(ctx, req)
}

var errShuttingDown = status.Error(codes.Unavailable, "shutting down")

type grpcLogs struct {
	r *Receiver
	collogspb.UnimplementedLogsServiceServer
}

func (s grpcLogs) Export(_ context.Context, req *collogspb.ExportLogsServiceRequest) (*collogspb.ExportLogsServiceResponse, error) {
	if s.r.capture != nil {
		if err := s.r.grpcCapture(Logs, req); err != nil {
			return nil, err
		}
		return &collogspb.ExportLogsServiceResponse{}, nil
	}
	s.r.fillHostLogs(req)
	var runLines []RunLine
	if s.r.runLines != nil {
		runLines = SplitRunLines(req)
	}
	lines := MapLogs(req, s.r.now())
	if !s.r.deliver(runLines, lines, nil) {
		return nil, errShuttingDown
	}
	return &collogspb.ExportLogsServiceResponse{}, nil
}

type grpcTraces struct {
	r *Receiver
	coltracepb.UnimplementedTraceServiceServer
}

func (s grpcTraces) Export(_ context.Context, req *coltracepb.ExportTraceServiceRequest) (*coltracepb.ExportTraceServiceResponse, error) {
	if s.r.capture != nil {
		if err := s.r.grpcCapture(Traces, req); err != nil {
			return nil, err
		}
		return &coltracepb.ExportTraceServiceResponse{}, nil
	}
	s.r.fillHostSpans(req)
	var spanLines [][]byte
	if s.r.spans != nil {
		spanLines = MapSpans(req)
	}
	if !s.r.deliver(nil, nil, spanLines) {
		return nil, errShuttingDown
	}
	return &coltracepb.ExportTraceServiceResponse{}, nil
}

type grpcMetrics struct {
	r *Receiver
	colmetricspb.UnimplementedMetricsServiceServer
}

func (s grpcMetrics) Export(_ context.Context, req *colmetricspb.ExportMetricsServiceRequest) (*colmetricspb.ExportMetricsServiceResponse, error) {
	if s.r.capture != nil {
		if err := s.r.grpcCapture(Metrics, req); err != nil {
			return nil, err
		}
	}
	return &colmetricspb.ExportMetricsServiceResponse{}, nil
}
