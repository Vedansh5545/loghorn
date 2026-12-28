package textformat

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/entry"
)

func TestParseStack(t *testing.T) {
	const (
		check  = "*** Check failure stack trace: ***"
		frames = "    @     0x7f9196f4866d  google::LogMessage::Fail()\n    @              (nil)  (unknown)"
		python = "Traceback (most recent call last):\n  File \"a.py\", line 1, in <module>\n    f()\n"
		goBody = "goroutine 1 [running]:\nmain.main()\n\t/app/main.go:9 +0x1d"
	)
	glog := func(msg string, more map[string]any) map[string]any {
		f := map[string]any{"message": msg, "thread.id": json.Number("7"), "code.file.path": "a.cc", "code.line.number": json.Number("3")}
		for k, v := range more {
			f[k] = v
		}
		return f
	}
	for _, c := range []struct {
		name, line string
		sev        entry.Severity
		want       map[string]any // nil: not a stack nor a known format
	}{
		{"glog check failure", "F0214 19:24:08.144646 7 a.cc:3] Check failed: fn\n" + check + "\n" + frames, entry.SevCritical,
			glog("Check failed: fn", map[string]any{"exception.message": "Check failed: fn", "exception.stacktrace": check + "\n" + frames})},
		{"glog, message of two lines, crlf", "F0214 19:24:08.144646 7 a.cc:3] Check failed: fn\r\nmore\r\n" + check + "\r\n" + strings.ReplaceAll(frames, "\n", "\r\n"), entry.SevCritical,
			glog("Check failed: fn\nmore", map[string]any{"exception.message": "Check failed: fn\nmore", "exception.stacktrace": check + "\n" + frames})},
		{"glog, no frames", "F0214 19:24:08.144646 7 a.cc:3] Check failed: fn\n" + check, entry.SevCritical,
			glog("Check failed: fn", map[string]any{"exception.message": "Check failed: fn", "exception.stacktrace": check})},
		{"glog, go stack", "F0214 19:24:08.144646 7 a.cc:3] boom\n" + goBody, entry.SevCritical,
			glog("boom", map[string]any{"exception.message": "boom", "exception.stacktrace": goBody})},
		{"signal", "*** Aborted at 1 (unix time) ***\nPC: @     0x7fff4b9b7a32 (unknown)\n*** SIGTERM (@0x3e9) received by PID 1; stack trace: ***\n" + frames, entry.SevDefault,
			map[string]any{"message": "*** SIGTERM (@0x3e9) received by PID 1; stack trace: ***", "exception.type": "SIGTERM",
				"exception.stacktrace": "*** Aborted at 1 (unix time) ***\nPC: @     0x7fff4b9b7a32 (unknown)\n*** SIGTERM (@0x3e9) received by PID 1; stack trace: ***\n" + frames}},
		{"python", python + "app.errors.Bad: no: x", entry.SevDefault,
			map[string]any{"message": "app.errors.Bad: no: x", "exception.type": "app.errors.Bad", "exception.message": "no: x", "exception.stacktrace": python + "app.errors.Bad: no: x"}},
		{"python, led by a line", "ERROR:root:failed\n" + python + "KeyboardInterrupt", entry.SevDefault,
			map[string]any{"message": "ERROR:root:failed", "exception.type": "KeyboardInterrupt", "exception.stacktrace": python + "KeyboardInterrupt"}},
		{"python, cut off", strings.TrimSpace(python), entry.SevDefault,
			map[string]any{"message": "Traceback (most recent call last):", "exception.stacktrace": strings.TrimSpace(python)}},
		{"java, led by Logback", "15:59:01.123 [main] ERROR com.a.App -- failed\njava.io.IOException: closed\n\tat com.a.App.main(App.java:3)\nCaused by: java.lang.Error: x\n\t... 1 more", entry.SevError,
			map[string]any{"message": "failed", "thread.name": "main", "logger": "com.a.App", "exception.type": "java.io.IOException", "exception.message": "closed",
				"exception.stacktrace": "java.io.IOException: closed\n\tat com.a.App.main(App.java:3)\nCaused by: java.lang.Error: x\n\t... 1 more"}},
		{"java, uncaught", "Exception in thread \"main\" java.lang.IllegalStateException\n\tat A.main(A.java:3)", entry.SevDefault,
			map[string]any{"message": "Exception in thread \"main\" java.lang.IllegalStateException", "exception.type": "java.lang.IllegalStateException",
				"exception.stacktrace": "Exception in thread \"main\" java.lang.IllegalStateException\n\tat A.main(A.java:3)"}},
		{"java, frames after a message", "15:59:01.123 [main] ERROR com.a.App -- hi\n\tat com.a.App.main(App.java:3)", entry.SevError,
			map[string]any{"message": "hi", "thread.name": "main", "logger": "com.a.App", "exception.stacktrace": "\tat com.a.App.main(App.java:3)"}},
		{"node", "TypeError [ERR_X]: bad\n    at f (/a.js:1:2)", entry.SevDefault,
			map[string]any{"message": "TypeError [ERR_X]: bad", "exception.type": "TypeError", "exception.message": "bad", "exception.stacktrace": "TypeError [ERR_X]: bad\n    at f (/a.js:1:2)"}},
		{"go", "starting\npanic: oops\n\n" + goBody, entry.SevDefault,
			map[string]any{"message": "starting", "exception.message": "oops", "exception.stacktrace": "panic: oops\n\n" + goBody}},
		{"go, stack overflow", "runtime: goroutine stack exceeds 1000000000-byte limit\nfatal error: stack overflow\n\n" + goBody, entry.SevDefault,
			map[string]any{"message": "fatal error: stack overflow", "exception.message": "stack overflow",
				"exception.stacktrace": "runtime: goroutine stack exceeds 1000000000-byte limit\nfatal error: stack overflow\n\n" + goBody}},
		{"the line's own stack wins", "level=error msg=x exception.stacktrace=mine\n\tat A.main(A.java:3)", entry.SevError,
			map[string]any{"message": "x\n\tat A.main(A.java:3)", "exception.stacktrace": "mine"}},

		{"check after an ordinary line", "build ok\n" + check + "\n" + frames, entry.SevDefault,
			map[string]any{"message": "build ok", "exception.stacktrace": check + "\n" + frames}},
		{"java, one frame then its cause", "at a.b(C.java:1)\nCaused by: java.lang.Error: x\n\tat d.e(F.java:1)", entry.SevDefault,
			map[string]any{"message": "at a.b(C.java:1)", "exception.stacktrace": "at a.b(C.java:1)\nCaused by: java.lang.Error: x\n\tat d.e(F.java:1)"}},
		{"python, local class", python + "__main__.f.<locals>.MyErr: boom", entry.SevDefault,
			map[string]any{"message": "__main__.f.<locals>.MyErr: boom", "exception.type": "__main__.f.<locals>.MyErr", "exception.message": "boom", "exception.stacktrace": python + "__main__.f.<locals>.MyErr: boom"}},
		{"python, chain cut off", python + "ValueError: b\n\nDuring handling of the above exception, another exception occurred:", entry.SevDefault,
			map[string]any{"message": "ValueError: b", "exception.type": "ValueError", "exception.message": "b", "exception.stacktrace": python + "ValueError: b\n\nDuring handling of the above exception, another exception occurred:"}},

		{"one line", "panic: oops", 0, nil},
		{"no goroutine", "panic: oops\nexit status 2", 0, nil},
		{"json", "{\n\"a\":\n\tat x", 0, nil},
		{"a frame far down", "a\nb\nc\nd\n\tat x", 0, nil},
		{"plain lines", "a\nb", 0, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, ok := Parse([]byte(c.line))
			if !ok {
				r, ok = ParseStack([]byte(c.line))
			}
			if ok != (c.want != nil) {
				t.Fatalf("ok = %v: %+v", ok, r)
			}
			if !ok {
				return
			}
			got := map[string]any{"message": r.Message}
			for k, v := range r.Fields {
				got[k] = v
			}
			if r.Severity != c.sev || !reflect.DeepEqual(got, c.want) {
				t.Errorf("severity %v\n got %q\nwant %q", r.Severity, got, c.want)
			}
		})
	}
}
