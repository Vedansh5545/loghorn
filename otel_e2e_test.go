package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/jimbeveridge/loghorn/internal/sock"
)

// runHelper is the body of a child the run tests start: the test binary itself
// with LOGHORN_TEST_HELPER set. It returns the exit status.
func runHelper(name string) int {
	switch name {
	case "json-only":
		fmt.Println(`{"severity":"INFO","message":"lonely","labels":{"schema":"app"}}`)
		return 0
	case "otel-child":
		return otelChild()
	case "otel-grpc-child":
		return otelGRPCChild()
	case "collect-child":
		return collectChild()
	}
	fmt.Fprintln(os.Stderr, "unknown helper", name)
	return 99
}

func otelChild() int {
	fmt.Println(`{"severity":"INFO","message":"before","labels":{"schema":"app"}}`)
	fmt.Println("plain before")
	waitStdoutStored()
	ctx := context.Background()
	exp, err := otlploghttp.New(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "exporter:", err)
		return 98
	}
	provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)))
	// In otel/log v1.47 a Record takes attribute.Value/attribute.KeyValue
	// (attribute.StringValue, attribute.String/Int), not log.StringValue.
	var r otellog.Record
	r.SetTimestamp(time.Now())
	r.SetBody(attribute.StringValue("hello otel"))
	r.SetSeverity(otellog.SeverityError)
	r.SetEventName("test.event")
	r.AddAttributes(attribute.String("event.name", "test.event"), attribute.Int("http.response.status_code", 200))
	provider.Logger("e2e").Emit(ctx, r)
	_ = provider.ForceFlush(ctx)
	_ = provider.Shutdown(ctx)
	if err := postSpan(); err != nil {
		fmt.Fprintln(os.Stderr, "traces:", err)
		return 97
	}
	fmt.Println(`{"severity":"INFO","message":"after","labels":{"schema":"app"}}`)
	fmt.Println("plain after")
	return 3
}

// childRunID is the run id loghorn run gave this child, read from the
// loghorn.run.id entry it adds to OTEL_RESOURCE_ATTRIBUTES.
func childRunID() string {
	for _, kv := range strings.Split(os.Getenv("OTEL_RESOURCE_ATTRIBUTES"), ",") {
		if k, v, ok := strings.Cut(kv, "="); ok && k == "loghorn.run.id" {
			return v
		}
	}
	return ""
}

// waitStdoutStored waits until the child's stdout lines are stored (by serve,
// or in this run's incoming folder when serve is down), so its OTLP record
// cannot overtake them.
func waitStdoutStored() {
	spooled := filepath.Join(os.Getenv("LOGHORN_DATA_DIR"), "incoming", childRunID(), "loghorn.log")
	served := func() bool {
		body := strings.NewReader(`{"sql":"SELECT raw FROM logs"}`)
		resp, err := sock.Client(os.Getenv("LOGHORN_SOCKET")).Post("http://loghorn/api/sql", "application/json", body)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return strings.Contains(string(b), "plain before")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(spooled); err == nil && strings.Contains(string(b), "plain before") {
			return
		}
		if served() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// otelGRPCChild is otelChild over gRPC: its exporters are configured only from
// the environment run -grpc set.
func otelGRPCChild() int {
	fmt.Println(`{"severity":"INFO","message":"before","labels":{"schema":"app"}}`)
	fmt.Println("plain before")
	waitStdoutStored()
	// No retries and a bounded context: without -grpc the port never
	// answers gRPC, and one attempt is all loghorn needs to see.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lexp, err := otlploggrpc.New(ctx, otlploggrpc.WithRetry(otlploggrpc.RetryConfig{Enabled: false}))
	if err != nil {
		fmt.Fprintln(os.Stderr, "log exporter:", err)
		return 98
	}
	provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(lexp)))
	var r otellog.Record
	r.SetTimestamp(time.Now())
	r.SetBody(attribute.StringValue("hello otel"))
	r.SetSeverity(otellog.SeverityError)
	r.SetEventName("test.event")
	r.AddAttributes(attribute.String("event.name", "test.event"), attribute.Int("http.response.status_code", 200))
	provider.Logger("e2e").Emit(ctx, r)
	_ = provider.ForceFlush(ctx)
	_ = provider.Shutdown(ctx)

	texp, err := otlptracegrpc.New(ctx, otlptracegrpc.WithRetry(otlptracegrpc.RetryConfig{Enabled: false}))
	if err != nil {
		fmt.Fprintln(os.Stderr, "trace exporter:", err)
		return 97
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(texp))
	_, span := tp.Tracer("e2e").Start(ctx, "e2e.span")
	span.End()
	_ = tp.ForceFlush(ctx)
	_ = tp.Shutdown(ctx)
	fmt.Println(`{"severity":"INFO","message":"after","labels":{"schema":"app"}}`)
	fmt.Println("plain after")
	return 3
}

// postSpan sends one span to the traces endpoint loghorn set, as protobuf.
// The repo has no OTEL trace SDK exporter, so the request is built by hand.
func postSpan() error {
	str := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	start := time.Now()
	req := &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
			str("service.name", "e2e"), str("loghorn.run.id", childRunID()),
		}},
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
			TraceId:           []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
			SpanId:            []byte{1, 2, 3, 4, 5, 6, 7, 8},
			Name:              "e2e.span",
			Kind:              tracepb.Span_SPAN_KIND_SERVER,
			StartTimeUnixNano: uint64(start.UnixNano()),
			EndTimeUnixNano:   uint64(start.Add(time.Millisecond).UnixNano()),
		}}}},
	}}}
	b, err := proto.Marshal(req)
	if err != nil {
		return err
	}
	resp, err := http.Post(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"), "application/x-protobuf", bytes.NewReader(b))
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

// helperEnv makes the loghorn binary run name as its child (the environment
// passes through to the child).
func helperEnv(t *testing.T, name string) {
	t.Helper()
	t.Setenv("LOGHORN_TEST_HELPER", name)
	t.Setenv("OTEL_SERVICE_NAME", "e2e")
}

var runIDRe = regexp.MustCompile(`[0-9]{8}T[0-9]{6}Z-[0-9a-f]{4}`)
