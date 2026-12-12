package crash

import (
	"fmt"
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
	Signal   string  // e.g. "SIGSEGV", for a crash on a signal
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
func Summarize(raw []byte) Summary {
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	var s Summary
	i := 0
	// The headline: the first line that says what happened.
	for ; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		s.Headline, s.Withheld = headline(l)
		if s.Headline != "" {
			i++
			break
		}
	}
	// A signal line, and the start of the first goroutine.
	for ; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		if strings.HasPrefix(l, "[signal ") && s.Signal == "" {
			if f := strings.Fields(strings.TrimPrefix(l, "[signal ")); len(f) > 0 {
				s.Signal = strings.TrimSuffix(strings.TrimSuffix(f[0], ":"), "]")
			}
		}
		if strings.HasPrefix(l, "goroutine ") && strings.HasSuffix(l, ":") {
			i++
			break
		}
	}
	// Its frames: a function line, then a tab-indented file:line.
	for ; i+1 < len(lines); i += 2 {
		fn := strings.TrimRight(lines[i], " ")
		loc := lines[i+1]
		if fn == "" || strings.HasPrefix(fn, "goroutine ") || !strings.HasPrefix(loc, "\t") {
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

// headline returns what a crash output's first line may say, and whether a
// message was withheld; "" when the line isn't a headline.
func headline(l string) (string, bool) {
	switch {
	case strings.HasPrefix(l, "panic: "):
		msg := strings.TrimPrefix(l, "panic: ")
		if i := strings.Index(msg, " [recovered"); i >= 0 {
			msg = msg[:i]
		}
		if strings.HasPrefix(msg, "runtime error: ") {
			return "panic: " + msg, false
		}
		return "panic", true
	case strings.HasPrefix(l, "fatal error: "):
		// The runtime's own text ("concurrent map writes", "out of memory").
		return l, false
	case strings.HasPrefix(l, "SIG") && strings.Contains(l, ": "):
		// A signal outside Go code, e.g. "SIGSEGV: segmentation violation".
		return l, false
	}
	return "", false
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
