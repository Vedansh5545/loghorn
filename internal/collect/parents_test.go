package collect

import (
	"testing"

	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// spanOf is a span of the trace and ID named by one byte each. parent 0 is a
// root.
func spanOf(trace, id, parent byte, flags uint32) *tracepb.Span {
	s := &tracepb.Span{TraceId: make([]byte, 16), SpanId: make([]byte, 8), Flags: flags}
	s.TraceId[0], s.SpanId[0] = trace, id
	if parent != 0 {
		s.ParentSpanId = make([]byte, 8)
		s.ParentSpanId[0] = parent
	}
	return s
}

func spansReq(spans ...*tracepb.Span) *coltracepb.ExportTraceServiceRequest {
	return &coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
	}}}
}

func TestParentsMissing(t *testing.T) {
	// with returns a child of an absent parent, changed by f.
	with := func(f func(*tracepb.Span)) *tracepb.Span {
		s := spanOf(1, 2, 1, 0)
		f(s)
		return s
	}
	for _, c := range []struct {
		name string
		reqs []*coltracepb.ExportTraceServiceRequest
		want int
	}{
		{"a root", []*coltracepb.ExportTraceServiceRequest{spansReq(spanOf(1, 1, 0, 0))}, 0},
		{"a child before its parent", []*coltracepb.ExportTraceServiceRequest{
			spansReq(spanOf(1, 2, 1, 0)), spansReq(spanOf(1, 1, 0, 0))}, 0},
		{"a child after its parent", []*coltracepb.ExportTraceServiceRequest{
			spansReq(spanOf(1, 1, 0, 0)), spansReq(spanOf(1, 2, 1, 0))}, 0},
		{"two children of one absent parent", []*coltracepb.ExportTraceServiceRequest{
			spansReq(spanOf(1, 2, 1, 0), spanOf(1, 3, 1, 0))}, 2},
		{"the same request twice", []*coltracepb.ExportTraceServiceRequest{
			spansReq(spanOf(1, 2, 1, 0)), spansReq(spanOf(1, 2, 1, 0))}, 1},
		{"the parent ID only in another trace", []*coltracepb.ExportTraceServiceRequest{
			spansReq(spanOf(2, 1, 0, 0), spanOf(1, 2, 1, 0))}, 1},
		{"a remote parent", []*coltracepb.ExportTraceServiceRequest{spansReq(spanOf(1, 2, 1, 0x300))}, 0},
		{"a local parent", []*coltracepb.ExportTraceServiceRequest{spansReq(spanOf(1, 2, 1, 0x100))}, 1},
		{"a parent not said to be remote", []*coltracepb.ExportTraceServiceRequest{spansReq(spanOf(1, 2, 1, 0))}, 1},
		{"a 4-byte parent ID", []*coltracepb.ExportTraceServiceRequest{
			spansReq(with(func(s *tracepb.Span) { s.ParentSpanId = []byte{1, 2, 3, 4} }))}, 0},
		{"a parent ID of zeros", []*coltracepb.ExportTraceServiceRequest{
			spansReq(with(func(s *tracepb.Span) { s.ParentSpanId = make([]byte, 8) }))}, 0},
		{"a short trace ID", []*coltracepb.ExportTraceServiceRequest{
			spansReq(with(func(s *tracepb.Span) { s.TraceId = []byte{1} }))}, 0},
		{"a short span ID", []*coltracepb.ExportTraceServiceRequest{
			spansReq(with(func(s *tracepb.Span) { s.SpanId = []byte{2} }))}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			var p parents
			for _, req := range c.reqs {
				p.add(req)
			}
			if got := p.missing(); got != c.want {
				t.Errorf("missing() = %d, want %d", got, c.want)
			}
		})
	}
}
