package otlp

import (
	"context"
	"io"
	"sync"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
)

// push is one export request. Its fate is settled once, by whichever comes
// first of its delivery, its refusal and its being cut off, so it is counted at
// most once however many of its handler, gRPC's stats handler and Drain see it
// end.
type push struct {
	body    *pushBody
	settled bool // guarded by the receiver's mu

	// For a gRPC call. served, used only on ServeHTTP's goroutine, is whether
	// gRPC took the call; it then closes ended when the call is over.
	served bool
	ended  chan struct{}
}

// newPush returns the push that body, nil when it can't be watched, belongs to.
func newPush(body io.ReadCloser) *push {
	p := &push{ended: make(chan struct{})}
	if body != nil {
		p.body = &pushBody{ReadCloser: body}
	}
	return p
}

// pushKey marks the push in a gRPC call's context.
type pushKey struct{}

// pushFrom returns the push of a gRPC call, or nil.
func pushFrom(ctx context.Context) *push {
	p, _ := ctx.Value(pushKey{}).(*push)
	return p
}

// isExport reports whether path is a gRPC method that takes an export request.
func isExport(path string) bool {
	switch path {
	case collogspb.LogsService_Export_FullMethodName,
		coltracepb.TraceService_Export_FullMethodName,
		colmetricspb.MetricsService_Export_FullMethodName:
		return true
	}
	return false
}

// pushBody is a request's body that remembers whether reading it failed. An
// error that follows the server's own Close says nothing about the client.
type pushBody struct {
	io.ReadCloser
	mu     sync.Mutex // gRPC reads the body in a goroutine of its own
	err    error      // the first one other than io.EOF
	closed bool
}

func (b *pushBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.mu.Lock()
		if b.err == nil && !b.closed {
			b.err = err
		}
		b.mu.Unlock()
	}
	return n, err
}

func (b *pushBody) Close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	return b.ReadCloser.Close()
}

// failed reports whether the connection or the client ended the body early. A
// nil body has not failed.
func (b *pushBody) failed() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err != nil
}

func (r *Receiver) beginPush(p *push) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inflight++
	r.last = time.Now()
	if r.pushes == nil {
		r.pushes = map[*push]struct{}{}
	}
	r.pushes[p] = struct{}{}
}

func (r *Receiver) endPush(p *push) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inflight--
	r.last = time.Now()
	delete(r.pushes, p)
}

// fate is what became of a push.
type fate int

const (
	pushDelivered fate = iota // passed to capture, whether or not that worked
	pushRefused               // too large or malformed
	pushCutOff                // did not arrive whole, or came too late
)

// settle gives p its fate and counts it, unless it has one already. p is nil
// for a gRPC call when nothing is counted.
func (r *Receiver) settle(p *push, f fate) {
	if p == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settleLocked(p, f)
}

func (r *Receiver) settleLocked(p *push, f fate) {
	if p.settled {
		return
	}
	p.settled = true
	// Called under mu, so that none is still running when Drain returns.
	switch {
	case r.counted:
	case f == pushRefused && r.refused != nil:
		r.refused()
	case f == pushCutOff && r.cutOff != nil:
		r.cutOff()
	}
}

// finishCounting counts the pushes still arriving as cut off, and ends the
// counting. The receiver must be closed, so that none of them can be delivered.
func (r *Receiver) finishCounting() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for p := range r.pushes {
		r.settleLocked(p, pushCutOff)
	}
	r.counted = true
}
