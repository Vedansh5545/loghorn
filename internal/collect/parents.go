package collect

import (
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// spanKey is a span's trace ID and span ID.
type spanKey [24]byte

// parents counts the stored spans whose parent is not stored, as they are
// added: a child is usually sent before its parent, which ends later. The zero
// value is ready to use, and the caller locks.
type parents struct {
	seen    map[spanKey]struct{}
	waiting map[spanKey]int // the spans waiting for each absent parent
}

// add adds the spans of a stored request. A span already added, as in a request
// that was sent again, is skipped, and so is one whose IDs have the wrong
// length.
func (p *parents) add(req *coltracepb.ExportTraceServiceRequest) {
	if p.seen == nil {
		p.seen, p.waiting = map[spanKey]struct{}{}, map[spanKey]int{}
	}
	for _, rs := range req.GetResourceSpans() {
		for _, ss := range rs.GetScopeSpans() {
			for _, s := range ss.GetSpans() {
				p.addSpan(s)
			}
		}
	}
}

func (p *parents) addSpan(s *tracepb.Span) {
	const remoteKnown = uint32(tracepb.SpanFlags_SPAN_FLAGS_CONTEXT_HAS_IS_REMOTE_MASK)
	const remote = remoteKnown | uint32(tracepb.SpanFlags_SPAN_FLAGS_CONTEXT_IS_REMOTE_MASK)
	if len(s.GetTraceId()) != 16 || len(s.GetSpanId()) != 8 {
		return
	}
	var key spanKey
	copy(key[:16], s.GetTraceId())
	copy(key[16:], s.GetSpanId())
	if _, ok := p.seen[key]; ok {
		return
	}
	p.seen[key] = struct{}{}
	delete(p.waiting, key)

	// A parent in another process (a remote one) may never send it here.
	if len(s.GetParentSpanId()) != 8 || s.GetFlags()&remote == remote {
		return
	}
	copy(key[16:], s.GetParentSpanId())
	if [8]byte(key[16:]) == ([8]byte{}) {
		return // a root
	}
	if _, ok := p.seen[key]; !ok {
		p.waiting[key]++
	}
}

// missing is the number of spans whose parent has not been added.
func (p *parents) missing() int {
	n := 0
	for _, c := range p.waiting {
		n += c
	}
	return n
}
