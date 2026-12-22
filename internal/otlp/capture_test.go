package otlp

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type captured struct {
	sig Signal
	req proto.Message
}

// recorder is a Capture and a refused callback that remember what they saw.
type recorder struct {
	mu       sync.Mutex
	got      []captured
	refusals atomic.Int32
	err      error
}

func (c *recorder) capture(sig Signal, req proto.Message) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, captured{sig, proto.Clone(req)})
	return c.err
}

func (c *recorder) refused() { c.refusals.Add(1) }

func (c *recorder) all() []captured {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]captured(nil), c.got...)
}

// startBoth serves rcv with ServeBoth on a loopback listener and returns its
// address. The receiver is drained at cleanup.
func startBoth(t *testing.T, rcv *Receiver) string {
	t.Helper()
	ln, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	rcv.ServeBoth(ln)
	t.Cleanup(func() { rcv.Drain(0, 100*time.Millisecond) })
	return ln.Addr().String()
}

func dial(t *testing.T, addr string) *grpc.ClientConn {
	t.Helper()
	cc, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	return cc
}

// exportGRPC sends req to its signal's service.
func exportGRPC(ctx context.Context, cc *grpc.ClientConn, req proto.Message, opts ...grpc.CallOption) error {
	var err error
	switch r := req.(type) {
	case *collogspb.ExportLogsServiceRequest:
		_, err = collogspb.NewLogsServiceClient(cc).Export(ctx, r, opts...)
	case *coltracepb.ExportTraceServiceRequest:
		_, err = coltracepb.NewTraceServiceClient(cc).Export(ctx, r, opts...)
	case *colmetricspb.ExportMetricsServiceRequest:
		_, err = colmetricspb.NewMetricsServiceClient(cc).Export(ctx, r, opts...)
	}
	return err
}

func metricsReq() *colmetricspb.ExportMetricsServiceRequest {
	return &colmetricspb.ExportMetricsServiceRequest{ResourceMetrics: []*metricspb.ResourceMetrics{{
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
			Name: "m",
			Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{{
				TimeUnixNano: 3,
				Value:        &metricspb.NumberDataPoint_AsInt{AsInt: 7},
			}}}},
		}}}},
	}}}
}

var signals = []struct {
	sig  Signal
	name string
	path string
	req  func() proto.Message
}{
	{Logs, "logs", "/v1/logs", func() proto.Message { return twoRecords() }},
	{Traces, "traces", "/v1/traces", func() proto.Message { return oneSpanReq("s") }},
	{Metrics, "metrics", "/v1/metrics", func() proto.Message { return metricsReq() }},
}

func TestCaptureSignalString(t *testing.T) {
	for _, s := range signals {
		if got := s.sig.String(); got != s.name {
			t.Errorf("String() = %q, want %q", got, s.name)
		}
	}
}

func TestCaptureBothProtocolsOnePort(t *testing.T) {
	rec := &recorder{}
	addr := startBoth(t, NewCaptureReceiver(rec.capture, rec.refused))
	for _, v := range []string{
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_HEADERS", "OTEL_EXPORTER_OTLP_COMPRESSION",
		"OTEL_EXPORTER_OTLP_INSECURE", "OTEL_EXPORTER_OTLP_CERTIFICATE",
	} {
		t.Setenv(v, "")
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+addr)
	ctx := ctx5(t)

	texp, err := otlptracegrpc.New(ctx,
		otlptracegrpc.WithRetry(otlptracegrpc.RetryConfig{Enabled: false}),
		otlptracegrpc.WithTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(texp))
	_, span := tp.Tracer("t").Start(ctx, "op")
	span.End()
	if err := tp.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	lexp, err := otlploghttp.New(ctx,
		otlploghttp.WithRetry(otlploghttp.RetryConfig{Enabled: false}),
		otlploghttp.WithTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(lexp)))
	emitLog(ctx, lp)
	if err := lp.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}

	got := rec.all()
	if len(got) != 2 || got[0].sig != Traces || got[1].sig != Logs {
		t.Fatalf("captured %v, want one Traces then one Logs", got)
	}
}

func TestCaptureWholeRequest(t *testing.T) {
	rec := &recorder{}
	addr := startBoth(t, NewCaptureReceiver(rec.capture, rec.refused))
	cc := dial(t, addr)
	want := 0
	check := func(t *testing.T, sig Signal, sent proto.Message) {
		t.Helper()
		want++
		got := rec.all()
		if len(got) != want {
			t.Fatalf("captured %d requests, want %d", len(got), want)
		}
		last := got[want-1]
		if last.sig != sig || !proto.Equal(last.req, sent) {
			t.Fatalf("captured %s %v, want %s %v", last.sig, last.req, sig, sent)
		}
	}
	for _, s := range signals {
		sent := s.req()
		url := "http://" + addr + s.path

		resp, body := post(t, url, ctProto, mustProto(t, sent), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s protobuf: %d %s", s.name, resp.StatusCode, body)
		}
		check(t, s.sig, sent)

		j, err := MarshalJSON(sent)
		if err != nil {
			t.Fatal(err)
		}
		resp, body = post(t, url, ctJSON, j, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s JSON: %d %s", s.name, resp.StatusCode, body)
		}
		check(t, s.sig, sent)

		if err := exportGRPC(ctx5(t), cc, sent); err != nil {
			t.Fatalf("%s gRPC: %v", s.name, err)
		}
		check(t, s.sig, sent)
	}
	if n := rec.refusals.Load(); n != 0 {
		t.Fatalf("refused %d times", n)
	}
}

func TestCaptureErrorIsNotRetryable(t *testing.T) {
	rec := &recorder{err: io.ErrShortWrite}
	addr := startBoth(t, NewCaptureReceiver(rec.capture, rec.refused))
	cc := dial(t, addr)
	for _, s := range signals {
		resp, _ := post(t, "http://"+addr+s.path, ctProto, mustProto(t, s.req()), nil)
		if resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("%s HTTP: %d, want 500", s.name, resp.StatusCode)
		}
		if err := exportGRPC(ctx5(t), cc, s.req()); status.Code(err) != codes.Internal {
			t.Errorf("%s gRPC: %v, want Internal", s.name, err)
		}
	}
	if n := rec.refusals.Load(); n != 0 {
		t.Fatalf("refused %d times", n)
	}
}

// rawCodec sends a []byte as the message, so a test can send one that is not
// valid protobuf.
type rawCodec struct{}

func (rawCodec) Marshal(v any) ([]byte, error) { return v.([]byte), nil }
func (rawCodec) Unmarshal([]byte, any) error   { return nil }
func (rawCodec) Name() string                  { return "proto" }

func TestCaptureRefused(t *testing.T) {
	rec := &recorder{}
	addr := startBoth(t, NewCaptureReceiver(rec.capture, rec.refused))
	cc := dial(t, addr)
	want := int32(0)
	// The gRPC count may land just after the client has its status.
	check := func(name string) {
		t.Helper()
		want++
		deadline := time.Now().Add(2 * time.Second)
		for rec.refusals.Load() < want && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		if got := rec.refusals.Load(); got != want {
			t.Fatalf("after %s: refused %d times, want %d", name, got, want)
		}
	}
	big := req(nil, nil, &logspb.LogRecord{Body: sv(strings.Repeat("x", MaxBody))})
	url := "http://" + addr + "/v1/logs"
	for _, c := range []struct {
		name, ct string
		body     []byte
		enc      string
		code     int
	}{
		{"oversized protobuf", ctProto, mustProto(t, big), "", 413},
		{"oversized JSON", ctJSON, []byte(`{"x":"` + strings.Repeat("x", MaxBody) + `"}`), "", 413},
		{"gzip bomb", ctProto, gz(t, make([]byte, MaxBody+1)), "gzip", 413},
		{"malformed protobuf", ctProto, []byte{0xff, 0xff, 0xff}, "", 400},
		{"malformed JSON", ctJSON, []byte(`{"resourceLogs":`), "", 400},
		{"not gzip", ctProto, []byte("plain"), "gzip", 400},
	} {
		hdr := map[string]string{}
		if c.enc != "" {
			hdr["Content-Encoding"] = c.enc
		}
		resp, _ := post(t, url, c.ct, c.body, hdr)
		if resp.StatusCode != c.code {
			t.Errorf("%s: %d, want %d", c.name, resp.StatusCode, c.code)
		}
		check(c.name)
	}

	if err := exportGRPC(ctx5(t), cc, big); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("oversized gRPC: %v", err)
	}
	check("oversized gRPC")
	var out []byte
	err := cc.Invoke(ctx5(t), "/opentelemetry.proto.collector.logs.v1.LogsService/Export",
		[]byte{0xff, 0xff, 0xff}, &out, grpc.ForceCodec(rawCodec{}))
	if status.Code(err) != codes.Internal {
		t.Fatalf("malformed gRPC: %v", err)
	}
	check("malformed gRPC")

	if got := rec.all(); len(got) != 0 {
		t.Fatalf("captured %d refused requests", len(got))
	}
}

func TestCaptureDrain(t *testing.T) {
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	rcv := NewCaptureReceiver(func(Signal, proto.Message) error {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return nil
	}, nil)
	addr := startBoth(t, rcv)
	cc := dial(t, addr)
	callDone := make(chan error, 1)
	go func() { callDone <- exportGRPC(ctx5(t), cc, twoRecords()) }()
	<-entered
	drained := make(chan struct{})
	go func() { rcv.Drain(0, 200*time.Millisecond); close(drained) }()
	select {
	case <-drained:
		t.Fatal("Drain returned while a Capture call was running")
	case <-time.After(400 * time.Millisecond):
	}
	close(release)
	select {
	case <-drained:
	case <-time.After(3 * time.Second):
		t.Fatal("Drain did not return after release")
	}
	select {
	case <-callDone:
	case <-time.After(5 * time.Second):
		t.Fatal("call did not end")
	}
	if err := exportGRPC(ctx5(t), cc, twoRecords()); err == nil {
		t.Fatal("export succeeded after Drain")
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("Capture called %d times, want 1", n)
	}
}

// A client that opens a gRPC call and never finishes its message must not
// keep Drain past max, nor an idle connection that stays open.
func TestCaptureDrainStalledClients(t *testing.T) {
	rec := &recorder{}
	rcv := NewCaptureReceiver(rec.capture, rec.refused)
	addr := startBoth(t, rcv)
	if err := exportGRPC(ctx5(t), dial(t, addr), twoRecords()); err != nil {
		t.Fatal(err)
	}

	pr, pw := io.Pipe()
	defer pw.Close()
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	client := &http.Client{Transport: &http.Transport{Protocols: p}}
	ctx := ctx5(t)
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://"+addr+"/opentelemetry.proto.collector.logs.v1.LogsService/Export", pr)
	if err != nil {
		t.Fatal(err)
	}
	hr.Header.Set("Content-Type", "application/grpc")
	go func() {
		if resp, err := client.Do(hr); err == nil {
			resp.Body.Close()
		}
	}()
	// Half a message header: the server is now waiting for the rest.
	if _, err := pw.Write([]byte{0, 0}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		rcv.mu.Lock()
		n := rcv.inflight
		rcv.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stalled call never counted as in flight")
		}
	}
	start := time.Now()
	drained := make(chan struct{})
	go func() { rcv.Drain(0, 500*time.Millisecond); close(drained) }()
	select {
	case <-drained:
	case <-time.After(3 * time.Second):
		t.Fatal("Drain did not return with a stalled client")
	}
	if d := time.Since(start); d < 500*time.Millisecond {
		t.Errorf("Drain returned after %s, before max, with a call in flight", d)
	}
}

func TestCaptureHostGuard(t *testing.T) {
	rec := &recorder{}
	addr := startBoth(t, NewCaptureReceiver(rec.capture, rec.refused))
	hr, err := http.NewRequestWithContext(ctx5(t), http.MethodPost, "http://"+addr+"/v1/logs",
		strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	hr.Host = "example.com"
	hr.Header.Set("Content-Type", ctProto)
	resp, err := http.DefaultClient.Do(hr)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", resp.StatusCode)
	}
	if len(rec.all()) != 0 || rec.refusals.Load() != 0 {
		t.Fatal("a foreign Host reached the callbacks")
	}
}

func strKV(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: sv(v)}
}

// resourced returns, per signal, a request with one resource for each of res
// and a way to read the resources back.
var resourced = []struct {
	name string
	make func(res ...*resourcepb.Resource) (proto.Message, func() []*resourcepb.Resource)
}{
	{"logs", func(res ...*resourcepb.Resource) (proto.Message, func() []*resourcepb.Resource) {
		m := &collogspb.ExportLogsServiceRequest{}
		for _, r := range res {
			m.ResourceLogs = append(m.ResourceLogs, &logspb.ResourceLogs{Resource: r})
		}
		return m, func() (out []*resourcepb.Resource) {
			for _, r := range m.ResourceLogs {
				out = append(out, r.Resource)
			}
			return out
		}
	}},
	{"traces", func(res ...*resourcepb.Resource) (proto.Message, func() []*resourcepb.Resource) {
		m := oneSpanReq("s")
		m.ResourceSpans = nil
		for _, r := range res {
			m.ResourceSpans = append(m.ResourceSpans, newResourceSpans(r))
		}
		return m, func() (out []*resourcepb.Resource) {
			for _, r := range m.ResourceSpans {
				out = append(out, r.Resource)
			}
			return out
		}
	}},
	{"metrics", func(res ...*resourcepb.Resource) (proto.Message, func() []*resourcepb.Resource) {
		m := &colmetricspb.ExportMetricsServiceRequest{}
		for _, r := range res {
			m.ResourceMetrics = append(m.ResourceMetrics, &metricspb.ResourceMetrics{Resource: r})
		}
		return m, func() (out []*resourcepb.Resource) {
			for _, r := range m.ResourceMetrics {
				out = append(out, r.Resource)
			}
			return out
		}
	}},
}

func attrsOf(res *resourcepb.Resource) []string {
	var out []string
	for _, a := range res.GetAttributes() {
		out = append(out, a.GetKey()+"="+a.GetValue().GetStringValue())
	}
	return out
}

func TestFillResource(t *testing.T) {
	attrs := []ResourceAttr{{"team", "a"}, {"env", "ci"}}
	for _, s := range resourced {
		t.Run(s.name, func(t *testing.T) {
			m, resources := s.make(
				&resourcepb.Resource{Attributes: []*commonpb.KeyValue{strKV("x", "1")}},
				&resourcepb.Resource{Attributes: []*commonpb.KeyValue{strKV("team", "b")}},
				nil,
				&resourcepb.Resource{Attributes: []*commonpb.KeyValue{strKV("team", "")}},
			)
			FillResource(m, attrs)
			want := [][]string{
				{"x=1", "team=a", "env=ci"},
				{"team=b", "env=ci"},
				{"team=a", "env=ci"},
				{"team=", "env=ci"},
			}
			for i, res := range resources() {
				if got := strings.Join(attrsOf(res), ","); got != strings.Join(want[i], ",") {
					t.Errorf("resource %d: %s, want %v", i, got, want[i])
				}
			}
		})
	}
}

func TestFillResourceServiceName(t *testing.T) {
	for _, s := range resourced {
		for _, c := range []struct {
			have  string
			attrs []ResourceAttr
			want  string
		}{
			{"unknown_service", []ResourceAttr{{"service.name", "api"}}, "service.name=api"},
			{"unknown_service:node", []ResourceAttr{{"service.name", "api"}}, "service.name=api"},
			{"unknown_service", nil, "service.name=unknown_service"},
			{"unknown_service:node", []ResourceAttr{{"team", "a"}}, "service.name=unknown_service:node,team=a"},
			{"web", []ResourceAttr{{"service.name", "api"}}, "service.name=web"},
			{"unknown_services", []ResourceAttr{{"service.name", "api"}}, "service.name=unknown_services"},
			{"", []ResourceAttr{{"service.name", "api"}}, "service.name="},
		} {
			m, resources := s.make(&resourcepb.Resource{Attributes: []*commonpb.KeyValue{strKV("service.name", c.have)}})
			FillResource(m, c.attrs)
			if got := strings.Join(attrsOf(resources()[0]), ","); got != c.want {
				t.Errorf("%s %q %v: %s, want %s", s.name, c.have, c.attrs, got, c.want)
			}
		}
		// A service.name that is not a string is a value of the app's own.
		m, resources := s.make(&resourcepb.Resource{Attributes: []*commonpb.KeyValue{{
			Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 4}},
		}}})
		FillResource(m, []ResourceAttr{{"service.name", "api"}})
		if a := resources()[0].Attributes; len(a) != 1 || a[0].Value.GetIntValue() != 4 {
			t.Errorf("%s int service.name: %v", s.name, a)
		}
	}
}

func newResourceSpans(r *resourcepb.Resource) *tracepb.ResourceSpans {
	return &tracepb.ResourceSpans{Resource: r}
}

func emitLog(ctx context.Context, lp *sdklog.LoggerProvider) {
	var r otellog.Record
	r.SetBody(attribute.StringValue("hello"))
	lp.Logger("t").Emit(ctx, r)
}
