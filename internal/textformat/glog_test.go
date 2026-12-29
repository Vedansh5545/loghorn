package textformat

import (
	"encoding/json"
	"reflect"
	"testing"
)

// header is the fields of a line at server.go:42 of thread 1234, plus more.
func header(more map[string]any) map[string]any {
	f := map[string]any{
		"thread.id":        json.Number("1234"),
		"code.file.path":   "server.go",
		"code.line.number": json.Number("42"),
	}
	for k, v := range more {
		f[k] = v
	}
	return f
}

func TestGlog(t *testing.T) {
	const head = "1227 15:59:01.123456 1234 server.go:42] "
	clock := Clock{Month: 12, Day: 27, Hour: 15, Min: 59, Sec: 1, Nsec: 123456000, Set: true}
	dated := clock
	dated.Year = 2026
	leap := clock
	leap.Month, leap.Day = 2, 29
	noThread := header(nil) // some builds leave the thread out
	delete(noThread, "thread.id")

	for _, tc := range []struct {
		line string
		want Record
	}{
		{"I" + head + "msg", Record{"INFO", 9, "msg", header(nil), clock}},
		{"I2026" + head + "msg", Record{"INFO", 9, "msg", header(nil), dated}},
		{"W" + head + "msg", Record{"WARNING", 13, "msg", header(nil), clock}},
		{"E" + head + "msg", Record{"ERROR", 17, "msg", header(nil), clock}},
		{"D" + head + "msg", Record{"DEBUG", 5, "msg", header(nil), clock}},
		{"C" + head + "msg", Record{"CRITICAL", 18, "msg", header(nil), clock}},
		{"F" + head + "msg", Record{"FATAL", 21, "msg", header(nil), clock}},
		{"I0229 15:59:01.123456 1234 server.go:42] msg", Record{"INFO", 9, "msg", header(nil), leap}},
		{"I1227 15:59:01.123456    1234 server.go:42] msg", Record{"INFO", 9, "msg", header(nil), clock}},
		{"I1227 15:59:01.123456 001234 server.go:042] msg", Record{"INFO", 9, "msg", header(nil), clock}},
		{"I1227 15:59:01.123456 1234 server.go:42]", Record{"INFO", 9, "", header(nil), clock}},
		{"I" + head + `"Pod ready" pod="a/b" n=3`,
			Record{"INFO", 9, "Pod ready", header(map[string]any{"pod": "a/b", "n": json.Number("3")}), clock}},
		{"I" + head + `"Pod ready"`, Record{"INFO", 9, "Pod ready", header(nil), clock}},
		{"I" + head + `"a \"b\"" ok=true off=false id=0012 big=12345678901234567890 d=-1.5 e=1e3 none= q="7" n=1 n=2 thread.id=9 severity=low severity_text=ERROR severity_number=17 gh.run=1`,
			Record{"INFO", 9, `a "b"`, header(map[string]any{
				"ok": true, "off": false, "id": "0012", "big": "12345678901234567890",
				"d": json.Number("-1.5"), "e": "1e3", "none": "", "q": "7", "n": json.Number("1"),
				"logfmt.thread.id": json.Number("9"), "logfmt.severity": "low", "logfmt.severity_text": "ERROR",
				"logfmt.severity_number": json.Number("17"), "logfmt.gh.run": json.Number("1"),
			}), clock}},
		{"I" + head + `"quoted" then prose`, Record{"INFO", 9, `"quoted" then prose`, header(nil), clock}},
		{"I" + head + `"m" a="\q"`, Record{"INFO", 9, `"m" a="\q"`, header(nil), clock}},
		{"I" + head + `"m" a=1 data=<`, Record{"INFO", 9, `"m" a=1 data=<`, header(nil), clock}},
		{"I1227 15:59:01.123456      server.go:42] two words", Record{"INFO", 9, "two words", noThread, clock}},
		{"I1227 15:59:01.123456 server.go:42] msg", Record{"INFO", 9, "msg", noThread, clock}},
		{"I20261227 15:59:01.123456 server.go:42]", Record{"INFO", 9, "", noThread, dated}},
		{"I" + head + "msg\nsecond line", Record{"INFO", 9, "msg\nsecond line", header(nil), clock}},
		{"I" + head + "msg\r\nsecond", Record{"INFO", 9, "msg\nsecond", header(nil), clock}},
	} {
		got, ok := Parse([]byte(tc.line))
		if !ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Parse(%q) = %+v, %v\nwant %+v", tc.line, got, ok, tc.want)
		}
	}
}

func TestGlogRejected(t *testing.T) {
	for _, line := range []string{
		"", "\n", "I",
		"I1327 15:59:01.123456 1234 server.go:42] msg",
		"I0230 15:59:01.123456 1234 server.go:42] msg",
		"I20250229 15:59:01.123456 1234 server.go:42] msg",
		"I00001227 15:59:01.123456 1234 server.go:42] msg",
		"I122715 15:59:01.123456 1234 server.go:42] msg",
		"I1227 25:59:01.123456 1234 server.go:42] msg",
		"I1227 15:59:01 1234 server.go:42] msg",
		"I1227 text",
		"Info: x",
		"E1227",
		"D1227",
		"Caused by: x",
		"A1227 15:59:01.123456 1234 server.go:42] msg",
		"I1227 15:59:01.123456 1234 server.go:42 msg",
		"I1227 15:59:01.123456 main server.go:42] msg",
		"I1227 15:59:01.123456 1234 server.go] msg",
		"I1227 15:59:01.123456 server.go] msg",
		"I1227 15:59:01.123456server.go:42] msg",
		"I1227 15:59:01.123456 12345678901234567890 server.go:42] msg",
		"I1227 15:59:01.123456",
		"I1227 15:59:01.123456   ",
		"I1227 15:59:01.123456 1234 see server.go:42] msg",
		"I1227 15:59:01.123456 1234 server.go:42]msg",
		"error=5 while reading",
		"12:30:00 lunch",
	} {
		b := []byte(line)
		if r, ok := Parse(b); ok {
			t.Errorf("Parse(%q) = %+v, want no format", line, r)
		}
		if n := testing.AllocsPerRun(10, func() { Parse(b) }); n != 0 {
			t.Errorf("Parse(%q) allocates %v times", line, n)
		}
	}
}
