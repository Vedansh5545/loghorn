package crash

import (
	"fmt"
	"regexp"
	"strings"
)

// Summary is the part of a crash's output that is safe to share: what kind
// of crash it was and the crashing goroutine's stack as function names and
// file:line. A panic's message is left out unless the runtime wrote it (a
// "runtime error: …" or a fatal error), because a panic(err) message can
// hold a path, a query or a record. So are argument values, goroutine
// numbers, addresses and every folder in a file's path.
type Summary struct {
	Headline string  // e.g. "panic: runtime error: index out of range [3] with length 2"
	Withheld bool    // the panic's own message was left out
	Signal   string  // e.g. "SIGSEGV", for a crash on a signal; "" on Windows, which has exception codes
	Frames   []Frame // the crashing goroutine, innermost first
	More     int     // frames left out past maxFrames
}

// Frame is one call in a stack.
type Frame struct {
	Func string // package-qualified, e.g. "github.com/x/y.(*T).M"; "created by …" for a goroutine's creator
	File string // base name and line, e.g. "serve.go:251"
}

const maxFrames = 60

// Summarize reads a Go crash output (as debug.SetCrashOutput writes it).
//
// Only lines the runtime writes at column 0 are read: the runtime indents
// every further line of a panic's message with a tab, so no message can pass
// for a headline, a signal or a goroutine's stack.
func Summarize(raw []byte) Summary {
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	var s Summary
	i := 0
	// The headline is the first line at column 0, past the runtime's own
	// "runtime: …" diagnostics (a stack overflow's sizes and addresses).
	for ; i < len(lines); i++ {
		l := lines[i]
		if l == "" || strings.HasPrefix(l, "runtime: ") {
			continue
		}
		if !indented(l) {
			if s.Headline, s.Withheld = headline(l); s.Headline != "" {
				i++
			} else if l == "runtime stack:" || strings.HasPrefix(l, "goroutine ") {
				// A throw (concurrent map writes, a deadlock, a stack
				// overflow) prints its "fatal error: …" before the runtime
				// copies output to the crash file, so the file starts here.
				s.Headline = fatalNoMessage
			}
		}
		// Otherwise l may be the goroutine header: the next loop reads it.
		break
	}
	// A signal line, and the start of the first goroutine.
	for ; i < len(lines); i++ {
		l := lines[i]
		if strings.HasPrefix(l, "[signal ") && s.Signal == "" {
			if f := strings.Fields(strings.TrimPrefix(l, "[signal ")); len(f) > 0 {
				s.Signal = signalName(f[0])
			}
		}
		if strings.HasPrefix(l, "goroutine ") && strings.HasSuffix(l, ":") {
			i++
			break
		}
	}
	// Its frames: a function line at column 0, then a tab-indented file:line.
	for ; i+1 < len(lines); i += 2 {
		fn := strings.TrimRight(lines[i], " ")
		loc := lines[i+1]
		if fn == "" || indented(fn) || strings.HasPrefix(fn, "goroutine ") || !strings.HasPrefix(loc, "\t") {
			break
		}
		if len(s.Frames) == maxFrames {
			s.More++
			continue
		}
		s.Frames = append(s.Frames, Frame{Func: funcName(fn), File: fileLine(loc)})
	}
	return s
}

func indented(l string) bool { return l != "" && (l[0] == ' ' || l[0] == '\t') }

// fatalNoMessage is the headline of a fatal error whose message the runtime
// wrote to serve's stderr alone.
const fatalNoMessage = "fatal error (its message is on serve's stderr, not in the crash file)"

// maxHeadline bounds a headline: it goes into an issue's title and URL.
const maxHeadline = 160

// typeName is a Go type as the runtime prints it, tight enough that no
// phrase passes for one: a builtin, a package-qualified name (main.T,
// pkg.T[int]) or an empty interface or struct, after any * and [] or [N].
const typeName = `(?:\*|\[\d*\])*(?:interface \{\}|struct \{\}|` +
	`(?:bool|string|u?int(?:8|16|32|64)?|uintptr|float(?:32|64)|complex(?:64|128)|byte|rune|error|any)|` +
	`[A-Za-z_]\w*\.[A-Za-z_]\w*(?:\[[\w.*\[\],]+\])?)`

// runtimeErrors are the runtime's own panic texts, the only ones a summary
// keeps whole: a "runtime error: " prefix alone proves nothing, as any
// error's text may start with it.
var runtimeErrors = regexp.MustCompile(`^(?:` + strings.Join([]string{
	`runtime error: index out of range \[-?\d+\] with length \d+`,
	`runtime error: slice bounds out of range \[[-\d:]*\](?: with (?:length|capacity) \d+)?`,
	`runtime error: invalid memory address or nil pointer dereference`,
	`runtime error: integer divide by zero`,
	`runtime error: integer overflow`,
	`runtime error: negative shift amount`,
	`runtime error: (?:makeslice|makechan|growslice): (?:len|cap|size) out of range`,
	`runtime error: (?:hash of unhashable|comparing uncomparable) type ` + typeName,
	`interface conversion: ` + typeName + ` is ` + typeName + `, not ` + typeName,
	`interface conversion: ` + typeName + ` is not ` + typeName + `: missing method \w+`,
	`assignment to entry in nil map`,
	`close of (?:nil|closed) channel`,
	`send on closed channel`,
}, "|") + `)$`)

// printingPanic starts the fatal error the runtime throws when printing a
// panic value panicked; the rest of its line is that second panic's value.
const printingPanic = "panic while printing panic value"

// headline returns what a crash output's first line may say, and whether a
// message was withheld; "" when the line isn't a headline it knows.
func headline(l string) (string, bool) {
	switch {
	case l == "panic:" || strings.HasPrefix(l, "panic: "):
		msg := strings.TrimPrefix(strings.TrimPrefix(l, "panic:"), " ")
		if i := strings.Index(msg, " [recovered"); i >= 0 {
			msg = msg[:i]
		}
		if len(msg) <= maxHeadline && runtimeErrors.MatchString(msg) {
			return "panic: " + msg, false
		}
		return "panic", true
	case strings.HasPrefix(l, "fatal error: "+printingPanic):
		// The runtime adds the panic that a panic value's Error or String
		// method raised: that text is the program's, not the runtime's.
		return "fatal error: " + printingPanic, true
	case strings.HasPrefix(l, "fatal error: "):
		// Only the runtime writes this at column 0 ("concurrent map writes",
		// "out of memory"); a panic's message can't, being on "panic: …".
		return clip(l), false
	case strings.HasPrefix(l, "SIG") && strings.Contains(l, ": "):
		// A signal outside Go code, e.g. "SIGSEGV: segmentation violation".
		return clip(l), false
	}
	return "", false
}

func clip(l string) string {
	if len(l) <= maxHeadline {
		return l
	}
	return strings.ToValidUTF8(l[:maxHeadline], "") + "…"
}

// signalName is "SIGSEGV" from "SIGSEGV:" or "SIGSEGV]"; "" for anything else.
func signalName(f string) string {
	f = strings.TrimSuffix(strings.TrimSuffix(f, ":"), "]")
	if !strings.HasPrefix(f, "SIG") || strings.TrimLeft(f[3:], "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" {
		return ""
	}
	return f
}

// funcName drops a frame's argument values: "pkg.F(0x1, {0x2})" is "pkg.F".
func funcName(l string) string {
	if c, ok := strings.CutPrefix(l, "created by "); ok {
		if before, _, found := strings.Cut(c, " in goroutine "); found {
			c = before
		}
		return "created by " + c
	}
	if strings.HasSuffix(l, ")") {
		if i := strings.LastIndex(l, "("); i > 0 {
			return l[:i]
		}
	}
	return l
}

// fileLine keeps a location's base name and line: "\t/home/u/x/serve.go:12
// +0x1d" is "serve.go:12".
func fileLine(l string) string {
	l = strings.TrimSpace(l)
	if i := strings.LastIndex(l, " +0x"); i > 0 {
		l = l[:i]
	}
	if i := strings.LastIndexAny(l, `/\`); i >= 0 {
		l = l[i+1:]
	}
	return l
}

// String renders the summary as a plain-text stack.
func (s Summary) String() string {
	var b strings.Builder
	if s.Headline != "" {
		b.WriteString(s.Headline)
		if s.Withheld {
			b.WriteString(" (message left out)")
		}
		b.WriteString("\n")
	}
	if s.Signal != "" {
		b.WriteString("signal " + s.Signal + "\n")
	}
	if len(s.Frames) > 0 {
		b.WriteString("\n")
	}
	for _, f := range s.Frames {
		b.WriteString(f.Func + "\n\t" + f.File + "\n")
	}
	if s.More > 0 {
		fmt.Fprintf(&b, "… %d more frames\n", s.More)
	}
	return b.String()
}
