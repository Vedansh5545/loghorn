package textformat

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestJava(t *testing.T) {
	west := time.FixedZone("", -8*3600)
	at := Clock{Hour: 15, Min: 59, Sec: 1, Nsec: 123000000, Set: true}
	local := at
	local.Year, local.Month, local.Day = 2026, 12, 27
	zoned, utc := local, local
	zoned.Zone, utc.Zone = west, time.UTC

	spring := func(thread string) map[string]any {
		return map[string]any{"pid": json.Number("1234"), "thread.name": thread, "logger": "c.e.App"}
	}
	java := func(thread string) map[string]any {
		return map[string]any{"thread.name": thread, "logger": "com.example.App"}
	}
	const head = "2026-12-27T15:59:01.123-08:00  INFO 1234 --- "

	for _, tc := range []struct {
		line string
		want Record
	}{
		{head + "[main] c.e.App : msg", Record{"INFO", 9, "msg", spring("main"), zoned}},
		{head + "[shop] [main] c.e.App : msg", Record{"INFO", 9, "msg", spring("main"), zoned}},
		{head + "[           main] c.e.App                                  : a : b",
			Record{"INFO", 9, "a : b", spring("main"), zoned}},
		{head + "[shop] [pool-1 [a]] c.e.App : msg", Record{"INFO", 9, "msg", spring("pool-1 [a]"), zoned}},
		{head + "[shop] [main] [0123456789abcdef0123456789ABCDEF-0123456789abcdef] c.e.App : msg",
			Record{"INFO", 9, "msg", spring("main"), zoned}},
		{head + "[main] [                                                 ] c.e.App : msg",
			Record{"INFO", 9, "msg", spring("main"), zoned}},
		{head + "[main] o.a.c.C.[Tomcat].[/]       : x] y : z",
			Record{"INFO", 9, "x] y : z", map[string]any{"pid": json.Number("1234"), "thread.name": "main", "logger": "o.a.c.C.[Tomcat].[/]"}, zoned}},
		{head + "[main] c.e.App :", Record{"INFO", 9, "", spring("main"), zoned}},
		{"2026-12-27T15:59:01.123Z  INFO 1234 --- [main] c.e.App : msg", Record{"INFO", 9, "msg", spring("main"), utc}},
		{"2026-12-27 15:59:01.123  WARN 1234 --- [main] c.e.App : msg", Record{"WARN", 13, "msg", spring("main"), local}},
		{"15:59:01.123 [main] INFO  com.example.App -- msg", Record{"INFO", 9, "msg", java("main"), at}},
		{"15:59:01.123 [main] ERROR com.example.App - msg", Record{"ERROR", 17, "msg", java("main"), at}},
		{"15:59:01,123 [main] TRACE com.example.App - msg", Record{"TRACE", 1, "msg", java("main"), at}},
		{"15:59:01.123 [main] Info com.example.App - msg", Record{"Info", 9, "msg", java("main"), at}},
		{"15:59:01.123 [pool-1 [a]] FATAL com.example.App - msg", Record{"FATAL", 21, "msg", java("pool-1 [a]"), at}},
		{"15:59:01.123 [a [b] c] INFO com.example.App - x [y] ERROR z - w",
			Record{"INFO", 9, "x [y] ERROR z - w", java("a [b] c"), at}},
		{"15:59:01.123 [main] INFO com.example.App -- ", Record{"INFO", 9, "", java("main"), at}},
		{"15:59:01.123 [main] INFO com.example.App -", Record{"INFO", 9, "", java("main"), at}},
		{"15:59:01.123 [main] ERROR com.example.App - failed\njava.lang.IllegalStateException: no\n\tat com.example.App.run(App.java:5)",
			Record{"ERROR", 17, "failed", func() map[string]any {
				f := java("main")
				f["exception.type"], f["exception.message"] = "java.lang.IllegalStateException", "no"
				f["exception.stacktrace"] = "java.lang.IllegalStateException: no\n\tat com.example.App.run(App.java:5)"
				return f
			}(), at}},
	} {
		got, ok := Parse([]byte(tc.line))
		if !ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Parse(%q) = %+v, %v\nwant %+v", tc.line, got, ok, tc.want)
		}
	}
}

func TestJavaRejected(t *testing.T) {
	for _, line := range []string{
		"12:30:00 lunch",
		"15:59:01.123 [main] hello",
		"15:59:01.123 [main] INFO x",
		"15:59:01.123 [main] DEFAULT x - y",
		"15:59:01.123 [main] INFO x -y",
		"15:59:01.123 [] INFO x - y",
		"15:59:01 [main] INFO x - y",
		"25:59:01.123 [main] INFO x - y",
		"2026-12-27T15:59:01Z INFO started",
		"2026-12-27T15:59:01-08:00 INFO started",
		"2026-12-27T15:59:01.123-08:00  INFO 1234 --- [main] c.e.App msg",
		"2026-12-27T15:59:01.123-08:00  INFO x --- [main] c.e.App : msg",
		"2026-02-30T15:59:01.123Z  INFO 1234 --- [main] c.e.App : msg",
		"2026-12-27T25:59:01.123Z  INFO 1234 --- [main] c.e.App : msg",
		"2026-12-27 is a date",
		"1234",
	} {
		b := []byte(line)
		if r, ok := Parse(b); ok {
			t.Errorf("Parse(%q) = %+v, want no format", line, r)
		}
		if n := testing.AllocsPerRun(10, func() { Parse(b) }); n != 0 {
			t.Errorf("Parse(%q): %v allocations", line, n)
		}
	}
}
