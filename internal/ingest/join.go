package ingest

import (
	"bytes"
	"regexp"
	"sync"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/textformat"
)

// DefaultJoinQuiet is how long a live joiner waits with no new input
// before it emits a pending record.
const DefaultJoinQuiet = 200 * time.Millisecond

// Trace limits: a trace this long is emitted and the next line starts fresh.
const (
	joinMaxLines = 2000
	joinMaxBytes = 1 << 20
)

var (
	// Java/Node frame; also starts a trace after a held header line.
	reFrame = regexp.MustCompile(`^\s+at \S`)
	// Java continuation lines other than frames.
	reJavaMore = regexp.MustCompile(`^\s*\.\.\. \d+ (more|common frames omitted)`)
	reCausedBy = regexp.MustCompile(`^\s*(Caused by|Suppressed): `)
	// Go continuation lines.
	reGoroutine = regexp.MustCompile(`^goroutine \d+ \[`)
	reGoFunc    = regexp.MustCompile(`^[\w./*()\[\]{}\-]+\(.*\)$`)
	reGoExit    = regexp.MustCompile(`^exit status \d+$`)
)

var (
	pyTraceback = []byte("Traceback (most recent call last):")
	pyConnect1  = []byte("During handling of the above exception, another exception occurred:")
	pyConnect2  = []byte("The above exception was the direct cause of the following exception:")
	goStarts    = [][]byte{[]byte("panic: "), []byte("fatal error: "), []byte("runtime: ")}
)

type joinState int

const (
	idle        joinState = iota
	inJava                // Java/Node frames
	inPython              // Python frames, before the exception line
	pythonEnded           // after the exception line; blanks held in tail
	pythonChain           // after a chaining sentence, before the next Traceback
	inGo                  // Go panic; blanks held in tail
	inNative              // C++ stack printed by glog
)

// Joiner joins the lines of a plain-text stack trace (Python, Java/JVM,
// Node, Go, glog's fatal and C++ stacks) into one record. Other records pass
// through one by one, in order. See docs/superpowers/specs/2026-12-03-multiline-join-design.md.
type Joiner struct {
	mu     sync.Mutex
	emit   func(rec []byte)
	quiet  time.Duration
	timer  *time.Timer
	armed  bool
	last   time.Time // time of the latest Add
	closed bool

	state      joinState
	held       [][]byte              // idle: up to two unflushed lines
	trace      [][]byte              // the trace being built
	traceBytes int                   // len of trace joined with "\n"
	crash      textformat.NativeLine // inNative: the last NativeAbort or NativeSignal of trace
	tail       [][]byte              // blank lines held tentatively after a trace
}

// NewJoiner returns a joiner that passes records to emit. quiet > 0
// flushes pending lines after that long with no Add (live paths);
// quiet <= 0 holds them until the next Add or Close (replays).
// emit is called with the joiner's lock held, so records come out in
// order even when the timer flushes; emit must not call back into j.
func NewJoiner(emit func(rec []byte), quiet time.Duration) *Joiner {
	return &Joiner{emit: emit, quiet: quiet}
}

// Add takes one framed record; it copies rec.
func (j *Joiner) Add(rec []byte) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		panic("ingest: Joiner.Add after Close")
	}
	rec = bytes.Clone(rec)
	if rec == nil {
		rec = []byte{}
	}
	k := joinKey(rec)
	if bytes.IndexByte(rec, '\n') >= 0 || (len(k) > 0 && k[0] == '{') {
		j.flushAll()
		j.emit(rec)
	} else {
		j.line(rec, k)
	}
	if j.quiet > 0 {
		j.last = time.Now()
		if !j.armed && j.pending() {
			j.armed = true
			if j.timer == nil {
				j.timer = time.AfterFunc(j.quiet, j.onQuiet)
			} else {
				j.timer.Reset(j.quiet)
			}
		}
	}
}

// Close emits whatever is pending and stops the timer. Add after
// Close is a programming error (it may panic).
func (j *Joiner) Close() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return
	}
	j.flushAll()
	j.closed = true
	if j.timer != nil {
		j.timer.Stop()
	}
}

func (j *Joiner) onQuiet() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || !j.pending() {
		j.armed = false
		return
	}
	if d := j.quiet - time.Since(j.last); d > 0 {
		j.timer.Reset(d)
		return
	}
	j.armed = false
	j.flushAll()
}

func (j *Joiner) pending() bool {
	return len(j.held) > 0 || len(j.trace) > 0 || len(j.tail) > 0
}

// joinKey is the text the rules match: rec after an Actions prefix, with a
// trailing '\r' removed. A Spring Boot line's own time is no prefix: without
// it, a padded level would look like an indent.
func joinKey(rec []byte) []byte {
	rec = bytes.TrimSuffix(rec, []byte("\r"))
	k, _, cut := adapter.StripActionsPrefix(rec)
	if cut && textformat.SpringBoot(rec) {
		return rec
	}
	return k
}

func indented(k []byte) bool { return len(k) > 0 && (k[0] == ' ' || k[0] == '\t') }

func blank(k []byte) bool { return len(k) == 0 }

func isGoStart(k []byte) bool {
	for _, p := range goStarts {
		if bytes.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

func isJavaCont(k []byte) bool {
	return reFrame.Match(k) || reJavaMore.Match(k) || reCausedBy.Match(k)
}

func isGoCont(k []byte) bool {
	return blank(k) || indented(k) || reGoroutine.Match(k) ||
		bytes.HasPrefix(k, []byte("[signal ")) || bytes.HasPrefix(k, []byte("created by ")) ||
		reGoFunc.Match(k) || reGoExit.Match(k)
}

// leadOK reports whether a held line may join a trace as its first line.
func leadOK(k []byte) bool {
	return !blank(k) && k[0] != '{' && !indented(k) && !reFrame.Match(k)
}

// line handles one plain line (no '\n', not JSON).
func (j *Joiner) line(rec, k []byte) {
	switch j.state {
	case inJava:
		if isJavaCont(k) {
			j.extend(rec)
			return
		}
	case inPython:
		if indented(k) {
			j.extend(rec)
			return
		}
		if !blank(k) {
			j.extendThen(pythonEnded, rec)
			return
		}
	case pythonEnded:
		if blank(k) && len(j.tail) < 2 {
			j.tail = append(j.tail, rec)
			return
		}
		if bytes.Equal(k, pyConnect1) || bytes.Equal(k, pyConnect2) {
			j.extendThen(pythonChain, j.takeTail(rec)...)
			return
		}
	case pythonChain:
		if blank(k) {
			j.extend(rec)
			return
		}
		if bytes.Equal(k, pyTraceback) {
			j.extendThen(inPython, rec)
			return
		}
	case inGo:
		if blank(k) {
			j.tail = append(j.tail, rec)
			return
		}
		if isGoCont(k) {
			j.extend(j.takeTail(rec)...)
			return
		}
	case inNative:
		switch n := textformat.Native(k); n {
		case textformat.NativeFrame, textformat.NativePC:
			j.extend(rec)
			return
		case textformat.NativeAbort, textformat.NativeSignal:
			// One signal's stack too: a failed check aborts once it has
			// printed its own. A second signal is another crash.
			if n > j.crash {
				j.crash = n
				j.extend(rec)
				return
			}
		}
	}
	if j.state != idle {
		// Not a continuation: end the trace, then replay the held
		// blanks and this line from idle.
		tail := j.tail
		j.tail = nil
		j.flushTrace()
		for _, b := range tail {
			j.idleLine(b, joinKey(b))
		}
	}
	j.idleLine(rec, k)
}

// idleLine handles a line when no trace is being built.
func (j *Joiner) idleLine(rec, k []byte) {
	switch native := textformat.Native(k); {
	case native == textformat.NativeCheck:
		j.startCheck(rec)
	case native == textformat.NativeAbort, native == textformat.NativeSignal:
		// A signal comes at any time: the line before it says nothing of it.
		j.flushHeld()
		j.crash = native
		j.startTrace(inNative, rec)
	case native == textformat.NativeFrame:
		j.startTrace(inNative, rec)
	case bytes.Equal(k, pyTraceback):
		j.startTrace(inPython, rec)
	case isGoStart(k):
		j.startTrace(inGo, rec)
	case reGoroutine.Match(k) && j.afterGlogFatal():
		j.startTrace(inGo, rec)
	case reFrame.Match(k):
		var header []byte
		if n := len(j.held); n > 0 && !blank(joinKey(j.held[n-1])) {
			header = j.held[n-1]
			j.held = j.held[:n-1]
		}
		if header == nil {
			j.flushHeld()
			j.startTrace(inJava, rec)
			return
		}
		j.startTrace(inJava, header, rec)
	default:
		j.held = append(j.held, rec)
		if len(j.held) > 2 {
			j.emit(j.held[0])
			j.held = j.held[1:]
		}
	}
}

// afterGlogFatal reports whether the newest held line is a glog fatal line,
// whose stacks come with no "panic:" line before them.
func (j *Joiner) afterGlogFatal() bool {
	return j.fatalAt(len(j.held) - 1)
}

func (j *Joiner) fatalAt(i int) bool {
	return i >= 0 && textformat.GlogFatal(joinKey(j.held[i]))
}

// startCheck begins the stack of a failed check. Its fatal line is the newest
// held one, or the one before: the message may have a second line, or another
// thread may have logged in between, whose line goes out first, on its own.
func (j *Joiner) startCheck(rec []byte) {
	n := len(j.held)
	if n > 0 && !j.fatalAt(n-1) {
		_, other := textformat.Parse(joinKey(j.held[n-1]))
		switch {
		case n == 2 && j.fatalAt(0) && !other:
			lead := j.held
			j.held = nil
			j.state = inNative
			j.extend(lead[0], lead[1], rec)
			return
		case n == 2 && j.fatalAt(0):
			j.emit(j.held[1])
			j.held = j.held[:1]
		case other:
			j.flushHeld()
		}
	}
	j.startTrace(inNative, rec)
}

// startTrace begins a trace of state s from recs (the header, and for
// Java/Node its first frame), taking the newest held line as its lead line
// when eligible and flushing the other held lines.
func (j *Joiner) startTrace(s joinState, recs ...[]byte) {
	var lead []byte
	if n := len(j.held); n > 0 && leadOK(joinKey(j.held[n-1])) {
		lead = j.held[n-1]
		j.held = j.held[:n-1]
	}
	j.flushHeld()
	j.state = s
	if lead != nil {
		recs = append([][]byte{lead}, recs...)
	}
	j.extend(recs...)
}

// extend adds lines to the trace. When a limit ends the trace, the lines
// after the one that reached it start fresh. It reports whether every line
// went into the trace and the trace is still open.
func (j *Joiner) extend(recs ...[]byte) bool {
	for i, rec := range recs {
		if len(j.trace) > 0 {
			j.traceBytes++
		}
		j.trace = append(j.trace, rec)
		j.traceBytes += len(rec)
		if len(j.trace) >= joinMaxLines || j.traceBytes >= joinMaxBytes {
			j.flushTrace()
			for _, r := range recs[i+1:] {
				j.idleLine(r, joinKey(r))
			}
			return false
		}
	}
	return true
}

// extendThen extends the trace and moves to state s, unless a limit ended
// the trace.
func (j *Joiner) extendThen(s joinState, recs ...[]byte) {
	if j.extend(recs...) {
		j.state = s
	}
}

// takeTail returns the held blank lines followed by rec, and clears them.
func (j *Joiner) takeTail(rec []byte) [][]byte {
	out := append(j.tail, rec)
	j.tail = nil
	return out
}

func (j *Joiner) flushHeld() {
	for _, h := range j.held {
		j.emit(h)
	}
	j.held = j.held[:0]
}

func (j *Joiner) flushTrace() {
	if len(j.trace) > 0 {
		j.emit(bytes.Join(j.trace, []byte("\n")))
	}
	j.trace = nil
	j.traceBytes = 0
	j.crash = textformat.NotNative
	j.state = idle
}

// flushAll emits everything pending, in order.
func (j *Joiner) flushAll() {
	j.flushHeld()
	j.flushTrace()
	for _, b := range j.tail {
		j.emit(b)
	}
	j.tail = nil
}
