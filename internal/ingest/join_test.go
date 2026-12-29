package ingest

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func nl(ss ...string) string { return strings.Join(ss, "\n") }

// joinAll runs lines through a replay joiner (quiet 0) and returns what it
// emitted.
func joinAll(in []string) []string {
	var got []string
	j := NewJoiner(func(rec []byte) { got = append(got, string(rec)) }, 0)
	for _, l := range in {
		j.Add([]byte(l))
	}
	j.Close()
	return got
}

func cat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func prefixed(p string, in []string) []string {
	out := make([]string, len(in))
	for i, l := range in {
		out[i] = p + l
	}
	return out
}

func suffixed(s string, in []string) []string {
	out := make([]string, len(in))
	for i, l := range in {
		out[i] = l + s
	}
	return out
}

func TestJoiner(t *testing.T) {
	pyChained := cat(
		[]string{
			"Traceback (most recent call last):",
			`  File "/srv/app/parse.py", line 3, in <module>`,
			`    n = int(raw)`,
			`ValueError: invalid literal for int() with base 10: 'x'`,
			"",
			"During handling of the above exception, another exception occurred:",
			"",
			"Traceback (most recent call last):",
			`  File "/srv/app/parse.py", line 5, in <module>`,
			`    raise RuntimeError("bad input")`,
			"RuntimeError: bad input",
			"",
			"The above exception was the direct cause of the following exception:",
			"",
		},
		pyTrace,
	)
	nodeTrace := []string{
		"Error: boom",
		"    at handler (/srv/app/server.js:12:11)",
		"    at async route (/srv/app/router.js:40:5)",
		"    at process.processTicksAndRejections (node:internal/process/task_queues:95:5)",
	}
	limitIn := []string{"panic: oops", ""}
	for i := 0; i < 2100; i++ {
		limitIn = append(limitIn, "\t/app/x.go:1 +0x1")
	}
	limitWant := []string{nl(limitIn[:2000]...)}
	for i := 0; i < 102; i++ {
		limitWant = append(limitWant, "\t/app/x.go:1 +0x1")
	}

	const actions = "2026-12-03T14:02:11.1234567Z "

	tests := []struct {
		name  string
		lines []string
		want  []string
	}{
		{
			name: "python traceback with lead line",
			lines: []string{
				"ERROR:root:failed to save order",
				"Traceback (most recent call last):",
				`  File "a.py", line 3, in <module>`,
				"    f()",
				"ValueError: boom",
				"INFO:root:next",
			},
			want: []string{
				nl("ERROR:root:failed to save order", "Traceback (most recent call last):",
					`  File "a.py", line 3, in <module>`, "    f()", "ValueError: boom"),
				"INFO:root:next",
			},
		},
		{
			name:  "python chained exceptions",
			lines: cat(pyChained, []string{"INFO:root:next"}),
			want:  []string{nl(pyChained...), "INFO:root:next"},
		},
		{
			name:  "python traceback then unrelated indented line after a blank",
			lines: cat(pyTrace, []string{"", "  indented detail", "next"}),
			want:  []string{nl(pyTrace...), "", "  indented detail", "next"},
		},
		{
			name:  "python traceback then unrelated line after a blank",
			lines: cat(pyTrace, []string{"", "INFO:root:next"}),
			want:  []string{nl(pyTrace...), "", "INFO:root:next"},
		},
		{
			name:  "python lead line not taken when older held lines exist",
			lines: cat([]string{"a", "b"}, pyTrace),
			want:  []string{"a", nl(cat([]string{"b"}, pyTrace)...)},
		},
		{
			name:  "java logback",
			lines: cat(javaTrace, []string{"2026-12-03 14:02:12.000 INFO [main] c.e.App - next"}),
			want:  []string{nl(javaTrace...), "2026-12-03 14:02:12.000 INFO [main] c.e.App - next"},
		},
		{
			name: "java exception in thread",
			lines: []string{
				`Exception in thread "main" java.lang.IllegalStateException: boom`,
				"\tat com.example.App.run(App.java:12)",
				"\tat com.example.App.main(App.java:5)",
				"done",
			},
			want: []string{
				nl(`Exception in thread "main" java.lang.IllegalStateException: boom`,
					"\tat com.example.App.run(App.java:12)",
					"\tat com.example.App.main(App.java:5)"),
				"done",
			},
		},
		{
			name:  "java header with older held lines",
			lines: cat([]string{"one", "two"}, javaTrace),
			want:  []string{"one", "two", nl(javaTrace...)},
		},
		{
			name:  "node error",
			lines: cat(nodeTrace, []string{"server listening on 3000"}),
			want:  []string{nl(nodeTrace...), "server listening on 3000"},
		},
		{
			name:  "node error with lead line",
			lines: cat([]string{"request failed"}, nodeTrace, []string{"next"}),
			want:  []string{nl(cat([]string{"request failed"}, nodeTrace)...), "next"},
		},
		{
			name:  "java header after an indented line takes no lead",
			lines: cat([]string{"  indented", "Error: boom", "    at f (/a.js:1:1)"}),
			want:  []string{"  indented", nl("Error: boom", "    at f (/a.js:1:1)")},
		},
		{
			name:  "go panic, two goroutines",
			lines: cat(goPanic, []string{"next line"}),
			want:  []string{nl(goPanic...), "next line"},
		},
		{
			name:  "go panic with lead line",
			lines: cat([]string{"starting worker"}, goPanic, []string{"next line"}),
			want:  []string{nl(cat([]string{"starting worker"}, goPanic)...), "next line"},
		},
		{
			name:  "go trailing blanks are not part of the trace",
			lines: cat(goPanic, []string{"", "", "next line"}),
			want:  []string{nl(goPanic...), "", "", "next line"},
		},
		{
			name: "go fatal error then new panic",
			lines: []string{
				"fatal error: all goroutines are asleep - deadlock!",
				"",
				"goroutine 1 [chan receive]:",
				"main.main()",
				"\t/app/main.go:5 +0x1d",
				"panic: second",
				"",
				"goroutine 1 [running]:",
				"main.main()",
				"\t/app/main.go:6 +0x1d",
			},
			want: []string{
				nl("fatal error: all goroutines are asleep - deadlock!", "",
					"goroutine 1 [chan receive]:", "main.main()", "\t/app/main.go:5 +0x1d"),
				nl("panic: second", "", "goroutine 1 [running]:", "main.main()", "\t/app/main.go:6 +0x1d"),
			},
		},
		{
			name:  "headless frames after a json line",
			lines: []string{`{"a":1}`, "\tat x.Y(Z.java:1)", "\tat x.Y(Z.java:2)"},
			want:  []string{`{"a":1}`, nl("\tat x.Y(Z.java:1)", "\tat x.Y(Z.java:2)")},
		},
		{
			name:  "headless frames at stream start",
			lines: []string{"\tat x.Y(Z.java:1)", "\tat x.Y(Z.java:2)", "after"},
			want:  []string{nl("\tat x.Y(Z.java:1)", "\tat x.Y(Z.java:2)"), "after"},
		},
		{
			name:  "frames after a blank line are headless",
			lines: []string{"x", "", "\tat x.Y(Z.java:1)"},
			want:  []string{"x", "", "\tat x.Y(Z.java:1)"},
		},
		{
			name: "json and multi-line records pass through",
			lines: cat(pyTrace, []string{`{"level":"info","msg":"between"}`, "x"},
				[]string{"multi\nline", "y", `  {"indented":"json"}`}),
			want: []string{nl(pyTrace...), `{"level":"info","msg":"between"}`, "x",
				"multi\nline", "y", `  {"indented":"json"}`},
		},
		{
			name:  "json flushes a trace in progress",
			lines: cat(javaTrace[:3], []string{`{"a":1}`}, javaTrace[2:3]),
			want:  []string{nl(javaTrace[:3]...), `{"a":1}`, javaTrace[2]},
		},
		{
			name:  "plain lines are not joined",
			lines: []string{"a", "  indented b", "c"},
			want:  []string{"a", "  indented b", "c"},
		},
		{
			name:  "blank or json line is no lead line",
			lines: cat([]string{""}, pyTrace, []string{`{"a":1}`}, pyTrace),
			want:  []string{"", nl(pyTrace...), `{"a":1}`, nl(pyTrace...)},
		},
		{
			name:  "indented line is no lead line",
			lines: cat([]string{"  detail"}, goPanic),
			want:  []string{"  detail", nl(goPanic...)},
		},
		{
			name:  "crlf lines",
			lines: suffixed("\r", cat([]string{"ERROR:root:failed"}, pyTrace, []string{"INFO:root:next"}, javaTrace, []string{"done"})),
			want: []string{
				nl(suffixed("\r", cat([]string{"ERROR:root:failed"}, pyTrace))...),
				"INFO:root:next\r",
				nl(suffixed("\r", javaTrace)...),
				"done\r",
			},
		},
		{
			name:  "actions prefix",
			lines: prefixed(actions, cat([]string{"ERROR:root:failed"}, pyTrace, []string{"INFO:root:next"}, goPanic, []string{"done"})),
			want: []string{
				nl(prefixed(actions, cat([]string{"ERROR:root:failed"}, pyTrace))...),
				// A held line before a Go panic is its lead line.
				nl(prefixed(actions, cat([]string{"INFO:root:next"}, goPanic))...),
				actions + "done",
			},
		},
		{
			name:  "actions prefix json passes through",
			lines: []string{"x", actions + `{"a":1}`, "y"},
			want:  []string{"x", actions + `{"a":1}`, "y"},
		},
		{
			name:  "limit",
			lines: limitIn,
			want:  limitWant,
		},
		{
			name:  "held lines flushed at close",
			lines: []string{"a", "b"},
			want:  []string{"a", "b"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := joinAll(tt.lines)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d records, want %d:\n%q", len(got), len(tt.want), got)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("record %d:\n got %q\nwant %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestJoinGlogFatal(t *testing.T) {
	const (
		fatal = "F1227 15:59:01.123456    1234 main.go:9] boom"
		info  = "I1227 15:59:01.123456    1234 main.go:8] starting"
	)
	stack := []string{
		"goroutine 1 [running]:",
		"main.main()",
		"\t/srv/app/main.go:9 +0x1d",
		"",
		"goroutine 18 [chan receive]:",
		"main.worker()",
		"\t/srv/app/worker.go:4 +0x2a",
	}
	trace := nl(cat([]string{fatal}, stack)...)
	for _, p := range []string{"", "2026-12-27T15:59:01.1234567Z "} {
		got := joinAll(prefixed(p, cat([]string{info, fatal}, stack, []string{"next line"})))
		want := []string{p + info, nl(prefixed(p, cat([]string{fatal}, stack))...), p + "next line"}
		if !slices.Equal(got, want) {
			t.Errorf("prefix %q: fatal stack:\n got %q\nwant %q", p, got, want)
		}
		// Only a fatal line, as the line just before, leads a stack.
		for _, lead := range [][]string{{info}, {fatal, "an ordinary line"}, {fatal, ""}} {
			in := prefixed(p, cat(lead, stack[:3]))
			if got := joinAll(in); !slices.Equal(got, in) {
				t.Errorf("prefix %q, lead %q: got %q, want the lines alone", p, lead, got)
			}
		}
	}
	got := joinAll(suffixed("\r", cat([]string{fatal}, stack)))
	if want := []string{nl(suffixed("\r", strings.Split(trace, "\n"))...)}; !slices.Equal(got, want) {
		t.Errorf("crlf:\n got %q\nwant %q", got, want)
	}
}

// Spring Boot's time in UTC looks like an Actions prefix, and the padding of
// its level like an indent.
func TestJoinSpringBootUTC(t *testing.T) {
	const (
		warn  = "2026-12-27T15:59:01.123Z  WARN 1234 --- [main] com.example.App : failed"
		info  = "2026-12-27T15:59:01.123Z  INFO 1234 --- [main] com.example.App : retrying"
		empty = "2026-12-27T15:59:01.123Z  WARN 1234 --- [main] com.example.App :"
	)
	stack := []string{
		"java.lang.IllegalStateException: no",
		"\tat com.example.App.run(App.java:5)",
		"    at com.example.App.main(App.java:3)",
		"Caused by: java.io.IOException: closed",
		"\tat com.example.App.read(App.java:9)",
		"\t... 1 more",
	}
	for _, p := range []string{"", "2026-12-27T15:59:01.1234567Z "} {
		for _, eol := range []string{"", "\r"} {
			for _, line := range []string{warn, info, empty} {
				for _, tc := range []struct {
					name  string
					parts [][]string // each one record
				}{
					{"leads a java trace", [][]string{cat([]string{line}, stack), {"next"}}},
					{"after a java trace", [][]string{cat([]string{"failed"}, stack), cat([]string{line}, stack)}},
					{"after a python trace", [][]string{pyTrace, {line}, {"next"}}},
					{"after a go trace", [][]string{goPanic, {line}, {"next"}}},
				} {
					var want []string
					for _, part := range tc.parts {
						want = append(want, nl(suffixed(eol, prefixed(p, part))...))
					}
					in := suffixed(eol, prefixed(p, cat(tc.parts...)))
					if got := joinAll(in); !slices.Equal(got, want) {
						t.Errorf("%s, prefix %q, eol %q, line %q:\n got %q\nwant %q", tc.name, p, eol, line, got, want)
					}
				}
			}
		}
	}
}

// glog's C++ stacks: a failed check's follows its fatal line; a signal's
// follows whatever was logged last, which is not its line.
func TestJoinNativeStack(t *testing.T) {
	const (
		info  = "I0214 19:24:08.128751 113304 add_cinn_pass.cc:285] FusionOp count : *****[ 1 ]*****"
		fatal = "F0214 19:24:08.144646 113304 codegen_llvm.cc:1640] Check failed: fn"
		check = "*** Check failure stack trace: ***"
		next  = "test begin: paddle.Tensor.pow()"
	)
	frames := []string{
		"    @     0x7f9196f4866d  google::LogMessage::Fail()",
		"    @              (nil)  (unknown)",
		"    @     0x7f919a0c19d0 (unknown)",
	}
	signal := cat([]string{
		`*** Aborted at 1431857979 (unix time) try "date -d @1431857979" if you are using GNU date ***`,
		"PC: @     0x7fff4b9b7a32 (unknown)",
		"*** SIGTERM (@0x3e90000647b) received by PID 24403 (TID 0x7f47208b3a40) from PID 25723; stack trace: ***",
	}, frames)
	for _, tc := range []struct {
		name  string
		parts [][]string // each one record
	}{
		{"check", [][]string{{info}, cat([]string{fatal, check}, frames), {next}, {info}, cat([]string{fatal, check}, frames)}},
		{"check, message of two lines", [][]string{{info}, cat([]string{fatal, "more", check}, frames), {next}}},
		{"check, then its abort", [][]string{cat([]string{fatal, check}, frames, signal), {"Aborted (core dumped)"}}},
		{"two threads", [][]string{{fatal, check}, cat([]string{fatal, check}, frames)}},
		{"signal", [][]string{{next}, {info}, signal, {next}}},
		{"two crashes", [][]string{signal, signal, {next}}},
		{"check, then two aborts", [][]string{cat([]string{fatal, check}, frames, signal), signal}},
		{"check with no fatal line", [][]string{{fatal}, {"x"}, {info}, cat([]string{check}, frames)}},
		{"more frames than shown", [][]string{cat([]string{fatal, check}, frames, []string{"    @ ... and at least 3 more frames"}), {next}}},
		{"frames after a line", [][]string{{next}, cat([]string{info}, frames), {next}}},
		{"after a go trace", [][]string{goPanic, signal}},
		{"not a stack", [][]string{{"*** Aborted ***"}, {"*** SIGNAL ***"}, {"*** SIGNUP TESTS ***"}, {"    @ home"}, {"    @param x"}}},
	} {
		for _, p := range []string{"", "2026-12-27T15:59:01.1234567Z "} {
			for _, eol := range []string{"", "\r"} {
				var in, want []string
				for _, part := range tc.parts {
					lines := suffixed(eol, prefixed(p, part))
					in, want = append(in, lines...), append(want, nl(lines...))
				}
				if got := joinAll(in); !slices.Equal(got, want) {
					t.Errorf("%s, prefix %q, eol %q:\n got %q\nwant %q", tc.name, p, eol, got, want)
				}
				for _, rec := range want {
					if strings.Contains(rec, "\n") && !Rejoins([]byte(rec)) {
						t.Errorf("%s: a replay breaks %q", tc.name, rec)
					}
				}
			}
		}
	}
}

// Another thread's line between a fatal line and its stack stays a record.
func TestJoinNativeStackInterleaved(t *testing.T) {
	const (
		fatal = "F0214 19:24:08.144646 7 a.cc:3] Check failed: fn"
		rest  = "0214 19:24:08.144650 8 b.cc:9] worker ok"
		stack = "*** Check failure stack trace: ***\n    @     0x7f9196f4866d  f()"
	)
	for _, letter := range []string{"D", "I", "C"} {
		other := letter + rest
		got := joinAll(strings.Split(nl(fatal, other, stack), "\n"))
		if want := []string{other, nl(fatal, stack)}; !slices.Equal(got, want) {
			t.Errorf("got %q\nwant %q", got, want)
		}
	}
}

// A glog line of any level leads a trace that says what was thrown.
func TestJoinGlogLead(t *testing.T) {
	for _, letter := range []string{"D", "E", "C"} {
		in := []string{letter + "0214 19:24:08.144646 7 a.py:3] failed", "Traceback (most recent call last):", `  File "a.py", line 3, in <module>`, "ValueError: x"}
		if got := joinAll(in); !slices.Equal(got, []string{nl(in...)}) {
			t.Errorf("got %q, want one record", got)
		}
	}
}

func TestJoinerLimitBytes(t *testing.T) {
	big := "\t" + strings.Repeat("x", 300*1024)
	got := joinAll([]string{"panic: oops", big, big, big, big, big})
	// 1 + 4 lines reach 1 MiB; the fifth big line starts fresh.
	if len(got) != 2 {
		t.Fatalf("got %d records, want 2", len(got))
	}
	if n := strings.Count(got[0], "\n") + 1; n != 5 {
		t.Errorf("first record has %d lines, want 5", n)
	}
	if got[1] != big {
		t.Errorf("second record is not the last line")
	}
}

func TestJoinerQuietFlush(t *testing.T) {
	ch := make(chan string, 16)
	j := NewJoiner(func(rec []byte) { ch <- string(rec) }, 20*time.Millisecond)
	defer j.Close()
	for _, l := range pyTrace {
		j.Add([]byte(l))
	}
	select {
	case got := <-ch:
		if want := nl(pyTrace...); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("quiet timer did not flush the trace")
	}
	// A held line is flushed on its own too.
	j.Add([]byte("x"))
	select {
	case got := <-ch:
		if got != "x" {
			t.Fatalf("got %q, want x", got)
		}
	case <-time.After(time.Second):
		t.Fatal("quiet timer did not flush the held line")
	}
}

func TestJoinerAddCopies(t *testing.T) {
	var got []string
	j := NewJoiner(func(rec []byte) { got = append(got, string(rec)) }, 0)
	buf := []byte("hello")
	j.Add(buf)
	copy(buf, "XXXXX")
	j.Close()
	if len(got) != 1 || got[0] != "hello" {
		t.Fatalf("got %q, want [hello]", got)
	}
}
