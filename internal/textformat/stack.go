package textformat

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
)

// The fields of a stack trace, OTel's.
const (
	excType    = "exception.type"
	excMessage = "exception.message"
	excStack   = "exception.stacktrace"
)

const nativeCheck = "*** Check failure stack trace: ***"

var (
	reNativeFrame  = regexp.MustCompile(`^\s+@\s+(?:(?:0x[0-9a-fA-F]+|\(nil\))(?:\s|$)|\.\.\. and at least \d+ more frames)`)
	reNativeAbort  = regexp.MustCompile(`^\*\*\* Aborted at \d+ .*\*\*\*$`)
	reNativeSignal = regexp.MustCompile(`^\*\*\* (SIG[A-Z0-9]+) (?:\(@|received ).*\*\*\*$`)
	reNativePC     = regexp.MustCompile(`^PC: @\s`)

	reCallFrame = regexp.MustCompile(`^\s+at \S`) // Java, Node
	reCallMore  = regexp.MustCompile(`^\s*(?:(?:Caused by|Suppressed): |\.\.\. \d+ )`)
	// The line above a Java or Node trace's frames: a class name that says it
	// is an exception, with a code (Node), then the message.
	reThrown    = regexp.MustCompile(`^(?:Exception in thread ".*" |Uncaught )?([\w$.]*(?:Error|Exception|Throwable))(?: \[\w+\])?(?:: (.*))?$`)
	rePyThrown  = regexp.MustCompile(`^([\pL_][\pL\pN_.<>]*)(?:: (.*))?$`)
	reGoroutine = regexp.MustCompile(`^goroutine \d+ \[`)
)

// NativeLine is what a line of the stacks glog and Abseil print for C++ is.
type NativeLine int

const (
	NotNative    NativeLine = iota
	NativeCheck             // heads a failed check's stack: follows its fatal line
	NativeAbort             // comes before NativeSignal in glog's: follows whatever was logged last
	NativeSignal            // names the signal; heads its stack in Abseil's
	NativeFrame             // a frame
	NativePC                // the program counter, within a signal's stack
)

// Native tells what line, without a trailing '\r', is of a C++ stack.
func Native(line []byte) NativeLine {
	if len(line) == 0 {
		return NotNative
	}
	switch line[0] {
	case '*':
		switch {
		case string(line) == nativeCheck:
			return NativeCheck
		case reNativeAbort.Match(line):
			return NativeAbort
		case reNativeSignal.Match(line):
			return NativeSignal
		}
	case ' ', '\t':
		if reNativeFrame.Match(line) {
			return NativeFrame
		}
	case 'P':
		if reNativePC.Match(line) {
			return NativePC
		}
	}
	return NotNative
}

// maxStackLead is how many lines may come before the line that shows a record
// to be a stack trace: what ingest.Joiner puts there (a log line and an
// exception's own, or a fatal line whose message has two).
const maxStackLead = 2

// stack is the stack trace that ends a record.
type stack struct {
	head    []byte // the lines before it; may be empty
	text    string // the trace, lines ending in "\n" alone
	summary string // the line of text that says what happened
	typ     string
	message string
	// headSays: the trace doesn't say what happened, the fatal line before
	// it does.
	headSays bool
}

// cutStack finds the stack trace in a record of several lines.
func cutStack(rec []byte) (stack, bool) {
	if len(rec) == 0 || rec[0] == '{' || rec[0] == '\n' || bytes.IndexByte(rec, '\n') < 0 {
		return stack{}, false
	}
	lines := strings.Split(string(rec), "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	for i := 0; i < len(lines) && i <= maxStackLead; i++ {
		var s stack
		start, ok := i, true
		switch l := lines[i]; {
		case isFrame(l), i == 0 && isFrame(" "+l) && (isFrame(lines[1]) || reCallMore.MatchString(lines[1])): // the record's own indent is trimmed
			if i > 0 && reCallFrame.MatchString(l) {
				if m := reThrown.FindStringSubmatch(lines[i-1]); m != nil {
					start = i - 1
					s.typ, s.message = m[1], m[2]
				}
			}
			s.summary = lines[start]
		case Native([]byte(l)) != NotNative && l[0] == '*':
			s.native(lines[i:])
		case l == "Traceback (most recent call last):":
			s.python(lines[i:])
		case goStart(l):
			ok = s.golang(lines[i:])
		default:
			ok = false
		}
		if !ok {
			continue
		}
		s.headSays = s.headSays && start > 0 && GlogFatal([]byte(lines[0]))
		s.head = []byte(strings.Join(lines[:start], "\n"))
		s.text = strings.Join(lines[start:], "\n")
		return s, true
	}
	return stack{}, false
}

func isFrame(l string) bool {
	return reCallFrame.MatchString(l) || Native([]byte(l)) == NativeFrame
}

func (s *stack) native(lines []string) {
	s.summary = lines[0]
	s.headSays = lines[0] == nativeCheck
	for _, l := range lines {
		if m := reNativeSignal.FindStringSubmatch(l); m != nil {
			s.typ = m[1]
			if !s.headSays {
				s.summary = l
			}
			return
		}
	}
}

// python reads the line that ends the trace: of chained exceptions, the last
// one that the trace holds.
func (s *stack) python(lines []string) {
	s.summary = lines[0]
	for _, l := range slices.Backward(lines[1:]) {
		if m := rePyThrown.FindStringSubmatch(l); m != nil {
			s.summary, s.typ, s.message = l, m[1], m[2]
			return
		}
	}
}

func goStart(l string) bool {
	return strings.HasPrefix(l, "panic: ") || strings.HasPrefix(l, "fatal error: ") ||
		strings.HasPrefix(l, "runtime: ") || reGoroutine.MatchString(l)
}

// golang reads a Go trace; without a goroutine it is none.
func (s *stack) golang(lines []string) bool {
	s.summary = lines[0]
	said := false
	for _, l := range lines {
		if reGoroutine.MatchString(l) {
			s.headSays = !said
			return true
		}
		for _, p := range []string{"panic: ", "fatal error: "} {
			if msg, ok := strings.CutPrefix(l, p); ok && !said {
				said = true
				s.summary, s.message = l, msg
			}
		}
	}
	return false
}

// addTo adds the trace's fields to r, the record of the lines before it.
func (s stack) addTo(r *Record) {
	if r.Fields == nil {
		r.Fields = map[string]any{}
	}
	if s.headSays {
		s.message = r.Message
	}
	if r.Message == "" {
		r.Message = s.summary
	}
	r.Fields[excStack] = s.text
	for k, v := range map[string]string{excType: s.typ, excMessage: s.message} {
		if _, has := r.Fields[k]; !has && v != "" {
			r.Fields[k] = v
		}
	}
}

// ParseStack reads a record of several lines that Parse doesn't: a stack
// trace, alone or after lines in no known format. The message is those lines,
// or the trace's line that says what happened.
func ParseStack(rec []byte) (Record, bool) {
	s, ok := cutStack(rec)
	if !ok {
		return Record{}, false
	}
	r := Record{Message: string(s.head)}
	s.addTo(&r)
	return r, true
}
