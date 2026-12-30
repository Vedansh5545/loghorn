package textformat

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestLogfmt(t *testing.T) {
	west := time.FixedZone("", -8*3600)
	at := Clock{Year: 2026, Month: 12, Day: 27, Hour: 15, Min: 59, Sec: 1, Set: true}
	milli := at
	milli.Nsec = 123000000
	zoned := milli
	zoned.Zone = west
	utc := at
	utc.Zone = time.UTC
	num := func(s string) json.Number { return json.Number(s) }

	const whole = "(the whole line)"
	for _, tc := range []struct {
		line string
		want Record
	}{
		{`time=2026-12-27T15:59:01.123-08:00 level=INFO msg="listening on" port=8080 ok=true`,
			Record{"INFO", 9, "listening on", map[string]any{"port": num("8080"), "ok": true}, zoned}},
		{`ts=2026-12-27T15:59:01Z lvl=err message=boom`, Record{"err", 17, "boom", map[string]any{}, utc}},
		{`t="2026-12-27 15:59:01" severity=Dpanic msg=42`, Record{"Dpanic", 21, "42", map[string]any{}, at}},
		{`timestamp=2026-12-27T15:59:01,123 msg=true`, Record{"", 0, "true", map[string]any{}, milli}},
		{`level=WARN+2 msg=x`, Record{"WARN+2", 15, "x", map[string]any{}, Clock{}}},
		{`level=ERROR-1 msg=x`, Record{"ERROR-1", 16, "x", map[string]any{}, Clock{}}},
		{`level=weird msg=x`, Record{"weird", 0, "x", map[string]any{}, Clock{}}},
		{`level=INFO+x msg=x`, Record{"INFO+x", 0, "x", map[string]any{}, Clock{}}},
		{`ts=1735000000 a=1`, Record{"", 0, whole, map[string]any{"ts": num("1735000000"), "a": num("1")}, Clock{}}},
		{`time=now t=2026-12-27T15:59:01Z`, Record{"", 0, whole,
			map[string]any{"time": "now", "t": "2026-12-27T15:59:01Z"}, Clock{}}},
		{`timestamp=soon severity=odd`, Record{"odd", 0, whole,
			map[string]any{"logfmt.timestamp": "soon"}, Clock{}}},
		{`level=30 msg=x`, Record{"30", 0, "x", map[string]any{}, Clock{}}},
		{`level= msg=x lvl=WARN`, Record{"", 0, "x", map[string]any{"level": "", "lvl": "WARN"}, Clock{}}},
		{`level=info msg=x severity=ERROR severity_text=FATAL severity_number=21`, Record{"info", 9, "x",
			map[string]any{"logfmt.severity": "ERROR", "logfmt.severity_text": "FATAL", "logfmt.severity_number": num("21")}, Clock{}}},
		{`C=1 level=info D=2`, Record{"info", 9, whole, map[string]any{"C": num("1"), "D": num("2")}, Clock{}}},
		{`message=a msg=b`, Record{"", 0, "b", map[string]any{"logfmt.message": "a"}, Clock{}}},
		{`msg=x msg=y`, Record{"", 0, "x", map[string]any{}, Clock{}}},
		{`level=info port=1`, Record{"info", 9, whole, map[string]any{"port": num("1")}, Clock{}}},
		{`level=info msg="" `, Record{"info", 9, "", map[string]any{}, Clock{}}},
		{`level=info msg=x id=0012 big=12345678901234567890`,
			Record{"info", 9, "x", map[string]any{"id": "0012", "big": "12345678901234567890"}, Clock{}}},
		{`level=info msg=x loghorn.run.id=r a=1 a=2 otel.scope.name=s gh.artifact=3`,
			Record{"info", 9, "x", map[string]any{"logfmt.loghorn.run.id": "r", "a": num("1"),
				"logfmt.otel.scope.name": "s", "logfmt.gh.artifact": num("3")}, Clock{}}},
		{`level=info msg=x logfmt.gh.a=1 gh.a=2`,
			Record{"info", 9, "x", map[string]any{"logfmt.gh.a": num("1")}, Clock{}}},
		{`Info=1 level=info msg=x`, Record{"info", 9, "x", map[string]any{"Info": num("1")}, Clock{}}},
		{"level=error msg=x\nsecond", Record{"error", 17, "x\nsecond", map[string]any{}, Clock{}}},
	} {
		if tc.want.Message == whole {
			tc.want.Message = tc.line
		}
		got, ok := Parse([]byte(tc.line))
		if !ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Parse(%q) = %+v, %v\nwant %+v", tc.line, got, ok, tc.want)
		}
	}
}

func TestLogfmtRejected(t *testing.T) {
	for _, line := range []string{
		"level=info",
		"a=1 b=2",
		"Level=info Msg=x",
		"error=5 while reading",
		"error=5",
		"level=info msg=x trailing",
		`msg="unclosed level=info`,
		"level = info msg=x",
		"=x level=info",
		"Info: x",
	} {
		b := []byte(line)
		if r, ok := Parse(b); ok {
			t.Errorf("Parse(%q) = %+v, want no format", line, r)
		}
		if n := testing.AllocsPerRun(10, func() { Parse(b) }); n != 0 {
			t.Errorf("Parse(%q): %v allocations", line, n)
		}
	}
	// A quoted value that doesn't unquote.
	if r, ok := Parse([]byte(`level=info msg="\q"`)); ok {
		t.Errorf("bad escape: %+v, want no format", r)
	}
}
