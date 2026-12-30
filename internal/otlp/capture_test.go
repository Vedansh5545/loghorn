package otlp

import (
	"bytes"
	"context"
	"io"
	"net"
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

// recorder is a Capture and the two counting callbacks, which remember what they saw.
type recorder struct {
	mu       sync.Mutex
	got      []captured
	refusals atomic.Int32
	cutOffs  atomic.Int32
	err      error
}

func (c *recorder) capture(sig Signal, req proto.Message) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, captured{sig, proto.Clone(req)})
	return c.err
}

func (c *recorder) refused() { c.refusals.Add(1) }
func (c *recorder) cutOff()  { c.cutOffs.Add(1) }

// reaches fails unless n gets to want and stays there. A gRPC count may land
// just after the client has its status.
func reaches(t *testing.T, name string, n *atomic.Int32, want int32) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); n.Load() < want && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := n.Load(); got != want {
		t.Fatalf("%s: %d, want %d", name, got, want)
	}
}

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
	addr := startBoth(t, NewCaptureReceiver(rec.capture, rec.refused, rec.cutOff))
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
	addr := startBoth(t, NewCaptureReceiver(rec.capture, rec.refused, rec.cutOff))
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
	addr := startBoth(t, NewCaptureReceiver(rec.capture, rec.refused, rec.cutOff))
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
	addr := startBoth(t, NewCaptureReceiver(rec.capture, rec.refused, rec.cutOff))
	cc := dial(t, addr)
	want := int32(0)
	check := func(name string) {
		t.Helper()
		want++
		reaches(t, "refused after "+name, &rec.refusals, want)
		if n := rec.cutOffs.Load(); n != 0 {
			t.Fatalf("after %s: cut off %d times, want 0", name, n)
		}
	}
	big := req(nil, nil, &logspb.LogRecord{Body: sv(strings.Repeat("x", MaxBody))})
	url := "http://" + addr + "/v1/logs"
	zipped := gz(t, mustProto(t, twoRecords()))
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
		{"truncated gzip", ctProto, zipped[:len(zipped)-10], "gzip", 400},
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
	}, nil, nil)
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

const logsMethod = "/opentelemetry.proto.collector.logs.v1.LogsService/Export"

// partMessage is a gRPC message header for n bytes, then part, some or all of them.
func partMessage(n byte, part ...byte) []byte { return append([]byte{0, 0, 0, 0, n}, part...) }

// stallGRPC opens a gRPC logs call that sends first and then nothing more. The
// call ends with the test, or when cancel is called.
func stallGRPC(t *testing.T, addr string, first []byte) (cancel func()) {
	t.Helper()
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	client := &http.Client{Transport: &http.Transport{Protocols: p}}
	ctx, cancel := context.WithCancel(ctx5(t))
	t.Cleanup(cancel)
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+logsMethod, pr)
	if err != nil {
		t.Fatal(err)
	}
	hr.Header.Set("Content-Type", "application/grpc")
	go func() {
		if resp, err := client.Do(hr); err == nil {
			resp.Body.Close()
		}
	}()
	if _, err := pw.Write(first); err != nil {
		t.Fatal(err)
	}
	return cancel
}

// stallHTTP opens an HTTP/1 logs push that sends 10 of its 100 bytes, with the
// given extra header lines. The connection closes with the test, or when cancel
// is called.
func stallHTTP(t *testing.T, addr, header string) (cancel func()) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if _, err := io.WriteString(c, "POST /v1/logs HTTP/1.1\r\nHost: "+addr+"\r\nContent-Type: "+ctProto+
		"\r\n"+header+"Content-Length: 100\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	// The start of a real gzip stream, so only the missing rest is wrong.
	if _, err := c.Write(gz(t, []byte("0123456789"))[:10]); err != nil {
		t.Fatal(err)
	}
	return func() { c.Close() }
}

// waitInflight waits until some request is in flight, or with none until none is.
func waitInflight(t *testing.T, rcv *Receiver, some bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		rcv.mu.Lock()
		n := rcv.inflight
		rcv.mu.Unlock()
		if n > 0 == some {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("inflight = %d, want some = %t", n, some)
		}
	}
}

// A client that opens a push and never finishes it must not keep Drain past
// max, nor an idle connection that stays open. The push counts as cut off.
func TestCaptureDrainStalledClients(t *testing.T) {
	for _, c := range []struct {
		name  string
		stall func(t *testing.T, addr string)
	}{
		{"gRPC", func(t *testing.T, addr string) { stallGRPC(t, addr, []byte{0, 0}) }},
		{"HTTP", func(t *testing.T, addr string) { stallHTTP(t, addr, "") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := &recorder{}
			rcv := NewCaptureReceiver(rec.capture, rec.refused, rec.cutOff)
			addr := startBoth(t, rcv)
			if err := exportGRPC(ctx5(t), dial(t, addr), twoRecords()); err != nil {
				t.Fatal(err)
			}
			waitInflight(t, rcv, false)
			c.stall(t, addr)
			waitInflight(t, rcv, true)
			start := time.Now()
			drained := make(chan int32, 1)
			go func() { rcv.Drain(0, 500*time.Millisecond); drained <- rec.cutOffs.Load() }()
			select {
			case n := <-drained:
				if n != 1 {
					t.Errorf("cut off %d when Drain returned, want 1", n)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("Drain did not return with a stalled client")
			}
			if d := time.Since(start); d < 500*time.Millisecond {
				t.Errorf("Drain returned after %s, before max, with a call in flight", d)
			}
			time.Sleep(200 * time.Millisecond)
			if cut, refused := rec.cutOffs.Load(), rec.refusals.Load(); cut != 1 || refused != 0 {
				t.Errorf("after Drain: cut off %d, refused %d, want 1 and 0", cut, refused)
			}
			if n := len(rec.all()); n != 1 {
				t.Errorf("captured %d, want the one whole request", n)
			}
		})
	}
}

func TestCaptureCutOff(t *testing.T) {
	http1 := func(header string) func(*testing.T, string) func() {
		return func(t *testing.T, addr string) func() { return stallHTTP(t, addr, header) }
	}
	grpcCall := func(first ...byte) func(*testing.T, string) func() {
		return func(t *testing.T, addr string) func() { return stallGRPC(t, addr, first) }
	}
	for _, c := range []struct {
		name  string
		stall func(t *testing.T, addr string) (cancel func())
	}{
		{"HTTP", http1("")},
		{"HTTP gzip", http1("Content-Encoding: gzip\r\n")},
		{"gRPC in a message header", grpcCall(0, 0)},
		{"gRPC in a message", grpcCall(partMessage(100, 1, 2, 3)...)},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := &recorder{}
			rcv := NewCaptureReceiver(rec.capture, rec.refused, rec.cutOff)
			cancel := c.stall(t, startBoth(t, rcv))
			waitInflight(t, rcv, true)
			cancel()
			reaches(t, "cut off", &rec.cutOffs, 1)
			if n := rec.refusals.Load(); n != 0 {
				t.Errorf("refused %d times", n)
			}
			if n := len(rec.all()); n != 0 {
				t.Errorf("captured %d requests", n)
			}
		})
	}
}

// A malformed message is refused at once, while its stream is still open: the
// server closing the body is not the client cutting it off.
func TestCaptureRefusedOpenStream(t *testing.T) {
	rec := &recorder{}
	rcv := NewCaptureReceiver(rec.capture, rec.refused, rec.cutOff)
	stallGRPC(t, startBoth(t, rcv), partMessage(3, 0xff, 0xff, 0xff))
	reaches(t, "refused", &rec.refusals, 1)
	waitInflight(t, rcv, false)
	rcv.Drain(0, 100*time.Millisecond)
	reaches(t, "cut off", &rec.cutOffs, 0)
}

// A push that reached capture is stored, even if its client has left.
func TestCaptureCutOffNotStored(t *testing.T) {
	for _, c := range []struct {
		name string
		send func(ctx context.Context, t *testing.T, addr string)
	}{
		{"HTTP", func(ctx context.Context, t *testing.T, addr string) {
			hr, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/v1/logs",
				bytes.NewReader(mustProto(t, twoRecords())))
			if err != nil {
				t.Error(err)
				return
			}
			hr.Header.Set("Content-Type", ctProto)
			if resp, err := http.DefaultClient.Do(hr); err == nil {
				resp.Body.Close()
				t.Error("the push was answered")
			}
		}},
		{"gRPC", func(ctx context.Context, t *testing.T, addr string) {
			if err := exportGRPC(ctx, dial(t, addr), twoRecords()); err == nil {
				t.Error("the push was answered")
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := &recorder{}
			entered, release := make(chan struct{}), make(chan struct{})
			rcv := NewCaptureReceiver(func(sig Signal, req proto.Message) error {
				close(entered)
				<-release
				return rec.capture(sig, req)
			}, rec.refused, rec.cutOff)
			addr := startBoth(t, rcv)
			ctx, cancel := context.WithCancel(ctx5(t))
			sent := make(chan struct{})
			go func() { defer close(sent); c.send(ctx, t, addr) }()
			<-entered
			cancel()
			<-sent
			time.Sleep(50 * time.Millisecond) // the server sees the client go
			close(release)
			waitInflight(t, rcv, false)
			rcv.Drain(0, 100*time.Millisecond)
			if n := len(rec.all()); n != 1 {
				t.Errorf("captured %d, want 1", n)
			}
			if cut, refused := rec.cutOffs.Load(), rec.refusals.Load(); cut != 0 || refused != 0 {
				t.Errorf("cut off %d, refused %d, want none", cut, refused)
			}
		})
	}
}

func TestCaptureTooLate(t *testing.T) {
	rec := &recorder{}
	rcv := NewCaptureReceiver(rec.capture, rec.refused, rec.cutOff)
	addr := startBoth(t, rcv)
	// As Drain does, before it shuts the server down.
	rcv.dmu.Lock()
	rcv.closed = true
	rcv.dmu.Unlock()
	resp, _ := post(t, "http://"+addr+"/v1/logs", ctProto, mustProto(t, twoRecords()), nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("HTTP: %d, want 503", resp.StatusCode)
	}
	reaches(t, "cut off", &rec.cutOffs, 1)
	if err := exportGRPC(ctx5(t), dial(t, addr), twoRecords()); status.Code(err) != codes.Unavailable {
		t.Errorf("gRPC: %v, want Unavailable", err)
	}
	reaches(t, "cut off", &rec.cutOffs, 2)
	if n := rec.refusals.Load(); n != 0 {
		t.Errorf("refused %d times", n)
	}
	if n := len(rec.all()); n != 0 {
		t.Errorf("captured %d requests", n)
	}
}

func TestCaptureHostGuard(t *testing.T) {
	rec := &recorder{}
	addr := startBoth(t, NewCaptureReceiver(rec.capture, rec.refused, rec.cutOff))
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
