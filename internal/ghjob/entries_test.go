package ghjob

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestLogEntries(t *testing.T) {
	log := "2026-11-17T17:00:30.1000000Z Current runner version: '2.329.0'\r\n" +
		"2026-11-17T17:00:30.2000000Z ##[group]Run npm test\n" +
		"2026-11-17T17:00:30.3000000Z > app@1.0.0 \x1b[31mtest\x1b[0m\n" +
		`2026-11-17T17:00:30.4000000Z {"severity":"INFO","message":"json","labels":{"schema":"app"}}` + "\n" +
		"2026-11-17T17:00:30.5000000Z ##[error]Process completed with exit code 1.\n" +
		"2026-11-17T17:00:30.6000000Z ##[endgroup]\n" +
		"2026-11-17T17:00:30.7000000Z ##[warning]disk almost full\n" +
		"2026-11-17T17:00:30.8000000Z    \n" +
		"2026-11-17T17:00:30.9000000Z\n" +
		"no prefix here\n" +
		"2026-11-17T17:00:31.0000000Z FAIL\tgithub.com/o/r/pkg\t0.012s\n"
	lines := strings.Split(strings.TrimSuffix(string(LogEntries([]byte(log), EntryOptions{Failed: true})), "\n"), "\n")
	if len(lines) != 7 {
		t.Fatalf("lines = %d:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	var got []map[string]any
	for i, l := range lines {
		if i == 2 {
			continue // the JSON line, checked below
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("line %d %q: %v", i, l, err)
		}
		got = append(got, m)
	}
	if lines[2] != `2026-11-17T17:00:30.4000000Z {"severity":"INFO","message":"json","labels":{"schema":"app"}}` {
		t.Errorf("a JSON line was changed: %q", lines[2])
	}
	check := func(i int, ts, sev, msg, group string) {
		t.Helper()
		m := got[i]
		labels, _ := m["labels"].(map[string]any)
		g, _ := m["gh.group"].(string)
		mts, _ := m["timestamp"].(string)
		if mts != ts || m["severity"] != sev || m["message"] != msg || g != group || labels["schema"] != EntriesStream {
			t.Errorf("entry %d = %v, want %s %s %q group %q", i, m, ts, sev, msg, group)
		}
	}
	// A marker writes its word and number, a Go failure line the number alone,
	// and any other line neither. got has no entry for the JSON line.
	for i, w := range [][2]any{{nil, nil}, {nil, nil}, {"ERROR", 17.0}, {"WARNING", 13.0}, {nil, nil}, {nil, 17.0}} {
		if l := [2]any{got[i]["severity_text"], got[i]["severity_number"]}; l != w {
			t.Errorf("entry %d level = %v, want %v", i, l, w)
		}
	}
	check(0, "2026-11-17T17:00:30.1Z", "INFO", "Current runner version: '2.329.0'", "")
	check(1, "2026-11-17T17:00:30.3Z", "INFO", "> app@1.0.0 test", "Run npm test")
	check(2, "2026-11-17T17:00:30.5Z", "ERROR", "Process completed with exit code 1.", "Run npm test")
	check(3, "2026-11-17T17:00:30.7Z", "WARNING", "disk almost full", "")
	check(4, "2026-11-17T17:00:30.8Z", "INFO", "no prefix here", "")
	check(5, "2026-11-17T17:00:31Z", "ERROR", "FAIL github.com/o/r/pkg 0.012s", "")
}

// In a failed job Go's failure lines are ERROR; lines that only look like
// them stay INFO. In a job that passed, every one of them stays INFO.
func TestLogEntriesGoFailures(t *testing.T) {
	log := "2026-11-17T17:00:30Z --- FAIL: TestX (0.01s)\n" +
		"2026-11-17T17:00:31Z panic: test timed out after 10m0s\n" +
		"2026-11-17T17:00:31Z FAIL\tgithub.com/o/r/pkg\t0.012s\n" +
		"2026-11-17T17:00:32Z     --- FAIL: TestX/sub (0.00s)\n" +
		"2026-11-17T17:00:33Z   FAILED: expected failure\n" +
		"2026-11-17T17:00:34Z parser panic: index out of range\n" +
		"2026-11-17T17:00:35Z FAIL src/app.test.js\n"
	severities := func(failed bool) string {
		var sev []string
		for _, l := range strings.Split(strings.TrimSpace(string(LogEntries([]byte(log), EntryOptions{Failed: failed}))), "\n") {
			var m map[string]any
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Fatal(err)
			}
			sev = append(sev, m["severity"].(string))
		}
		return strings.Join(sev, " ")
	}
	if got := severities(true); got != "ERROR ERROR ERROR INFO INFO INFO INFO" {
		t.Errorf("failed job: severities = %s", got)
	}
	if got := severities(false); got != "INFO INFO INFO INFO INFO INFO INFO" {
		t.Errorf("passed job: severities = %s", got)
	}
}

func TestGoFailure(t *testing.T) {
	for line, want := range map[string]bool{
		"FAIL":                             true,
		"FAIL\tgithub.com/o/r/pkg\t0.012s": true,
		"FAIL\tgithub.com/o/r/pkg [build failed]": true,
		"FAIL src/app.test.js":                    false, // Jest: a space, not Go's tab
		"FAIL github.com/o/r/pkg 0.012s":          false, // tabs already made spaces: read the raw line
		"--- FAIL: TestX (0.01s)":                 true,
		"panic: test timed out after 10m0s":       true,
		"panic: runtime error: nil map":           true,
		"fatal error: concurrent map writes":      true,
		"    --- FAIL: TestX/sub (0.00s)":         false, // a subtest; its parent has a line
		"FAILED":                                  false,
		"  FAILED: expected":                      false,
		"FAILURE: x":                              false,
		"parser panic: x":                         false,
		"--- PASS: TestMatcher/panic_on_invalid":  false,
		"ok   github.com/o/r/pkg 0.01s":           false,
		"":                                        false,
	} {
		if got := GoFailure(line); got != want {
			t.Errorf("GoFailure(%q) = %v, want %v", line, got, want)
		}
	}
}

// A line longer than any scanner buffer doesn't end the read: the lines after
// it are still converted.
func TestLogEntriesHugeLine(t *testing.T) {
	log := "2026-11-17T17:00:30Z first\n" +
		"2026-11-17T17:00:31Z " + strings.Repeat("x", 17<<20) + "\n" +
		"2026-11-17T17:00:32Z ##[error]after\n"
	lines := strings.Split(strings.TrimSuffix(string(LogEntries([]byte(log), EntryOptions{Failed: true})), "\n"), "\n")
	if len(lines) != 3 || !strings.Contains(lines[2], `"message":"after"`) {
		t.Fatalf("lines = %d, last %.80q", len(lines), lines[len(lines)-1])
	}
}

func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"a\tb":                          "a b",
		"\x1b[1;31mred\x1b[0m":          "red",
		"x\x1b]0;title\x07y":            "xy",
		"x\x1b]8;;http://e\x1b\\y":      "xy",
		"bell\x07 and C1\u009b31m done": "bell and C1 done",
		"keeps [brackets] and ünïcode":  "keeps [brackets] and ünïcode",
		// Control strings lose their payload, terminated or not.
		"a\x1bPq#0;2;0;0;0\x1b\\b":   "ab", // DCS (sixel)
		"a\x1b_Gf=24;payload\x1b\\b": "ab", // APC (kitty graphics)
		"a\x1b^private\x1b\\b":       "ab", // PM
		"a\x1bXstring\x1b\\b":        "ab", // SOS
		"a\u0090dcs\u009cb":          "ab", // C1 DCS ... ST
		"a\u009dtitle\x07b":          "ab", // C1 OSC
		"a\x1b]0;unterminated":       "a",
		"a\x1b]0;cut\x1b[31mred":     "ared",
		// Other ESC sequences: charset choice, cursor save and restore.
		"\x1b(Bplain\x1b)0":      "plain",
		"\x1b7saved\x1b8":        "saved",
		"\u009b1;31mred\u009b0m": "red",
		// Bidi marks would reorder what is shown.
		"main\u202e\u2066txt.exe\u2069": "maintxt.exe",
	} {
		if got := CleanText(in); got != want {
			t.Errorf("CleanText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLogEntriesMarkers(t *testing.T) {
	log := "2026-11-17T17:00:30Z ##[notice]heads up\n" +
		"2026-11-17T17:00:31Z ##[debug]details\n" +
		"2026-11-17T17:00:32Z ##[command]/usr/bin/git version\n"
	var got []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(string(LogEntries([]byte(log), EntryOptions{Failed: true}))), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		got = append(got, m)
	}
	want := [][2]string{{"NOTICE", "heads up"}, {"DEBUG", "details"}, {"INFO", "/usr/bin/git version"}}
	levels := [][2]any{{"NOTICE", 10.0}, {"DEBUG", 5.0}, {nil, nil}}
	if len(got) != len(want) {
		t.Fatalf("got %d entries", len(got))
	}
	for i, w := range want {
		if got[i]["severity"] != w[0] || got[i]["message"] != w[1] {
			t.Errorf("entry %d = %v, want %v", i, got[i], w)
		}
		if l := [2]any{got[i]["severity_text"], got[i]["severity_number"]}; l != levels[i] {
			t.Errorf("entry %d level = %v, want %v", i, l, levels[i])
		}
	}
}

func TestCleanLog(t *testing.T) {
	in := "2026-11-17T17:00:30Z \x1b]52;c;aGk=\x07error \x1b[31mred\x1b[0m\tdone\r\n" +
		`{"message":"json","labels":{"schema":"app"}}` + "\n" +
		"rtl \u202egnp.exe\n"
	want := "2026-11-17T17:00:30Z error red done\n" +
		`{"message":"json","labels":{"schema":"app"}}` + "\n" +
		"rtl gnp.exe\n"
	if got := string(CleanLog([]byte(in))); got != want {
		t.Errorf("CleanLog =\n%q\nwant\n%q", got, want)
	}
}

// The job named in the options is on every line.
func TestLogEntriesJob(t *testing.T) {
	out := LogEntries([]byte("2026-11-17T17:00:30Z hello\n"), EntryOptions{Job: "test", JobID: "12"})
	var m map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out), &m); err != nil {
		t.Fatal(err)
	}
	if m["gh.job"] != "test" || m["gh.job_id"] != "12" {
		t.Fatalf("entry = %v", m)
	}
}

// A line that is already JSON is cleaned too: escapes and bidi marks in its
// keys and string values, decoded from \u escapes or not, are dropped, and
// its numbers stay as written. (A clean JSON line is kept as written:
// TestLogEntries.)
func TestLogEntriesCleansJSON(t *testing.T) {
	log := "2026-11-17T17:00:30Z {\"msg\":\"a\\u202eb\\u001b[31mc\",\"n\":12345678901234567890,\"k\\u001b]0;x\\u0007\":[\"\u202ed\",1.50]}\n"
	out := strings.TrimSpace(string(LogEntries([]byte(log), EntryOptions{})))
	want := `2026-11-17T17:00:30Z {"k":["d",1.50],"msg":"abc","n":12345678901234567890}`
	if out != want {
		t.Errorf("LogEntries =\n%s\nwant\n%s", out, want)
	}
	if got := string(LogEntries([]byte(`{"html":"<a&b>\u202e"}`), EntryOptions{})); got != "{\"html\":\"<a&b>\"}\n" {
		t.Errorf("JSON line with HTML characters = %q", got)
	}
}

// A log whose first lines have no timestamp: they have none in their record
// until a stamped line, and the line after a stamped one takes its stamp.
func TestLogEntriesWithoutTimestamps(t *testing.T) {
	log := "first\nsecond\n2026-11-17T17:00:30Z third\nfourth\n"
	var got []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(string(LogEntries([]byte(log), EntryOptions{}))), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		got = append(got, m)
	}
	if len(got) != 4 {
		t.Fatalf("got %d records", len(got))
	}
	for i, want := range []string{"", "", "2026-11-17T17:00:30Z", "2026-11-17T17:00:30Z"} {
		ts, _ := got[i]["timestamp"].(string)
		if ts != want {
			t.Errorf("record %d timestamp %q, want %q", i, ts, want)
		}
	}
	none := LogEntries([]byte("a\nb\n"), EntryOptions{})
	if strings.Contains(string(none), "timestamp") || strings.Count(string(none), "\n") != 2 {
		t.Errorf("a log with no timestamps = %s", none)
	}
}

// Bidi marks are dropped from a log's lines, as records and as text.
func TestLogLinesLoseBidiMarks(t *testing.T) {
	log := "2026-11-17T17:00:30Z ##[group]Run ‮gol.exe\n2026-11-17T17:00:31Z ok‏ done\n"
	if out := string(LogEntries([]byte(log), EntryOptions{})); strings.ContainsAny(out, "‮‏") {
		t.Errorf("LogEntries kept a bidi mark: %q", out)
	}
	if out := string(CleanLog([]byte(log))); strings.ContainsAny(out, "‮‏") {
		t.Errorf("CleanLog kept a bidi mark: %q", out)
	}
}

func TestLogEntriesAttrs(t *testing.T) {
	const ts = "2026-11-17T17:00:30.0000000Z "
	attrs := map[string]string{"cicd.pipeline.run.id": "900", "gh.job_id": "12", "vcs.ref.head.name": "main"}
	log := ts + "plain line\n" +
		ts + `{"msg":"m","gh.job_id":"own"}` + "\n" +
		ts + `{"otel.resource":{"vcs.ref.head.name":"dev"},"msg":"r"}` + "\n"
	lines := strings.Split(strings.TrimSpace(string(LogEntries([]byte(log), EntryOptions{Attrs: attrs}))), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %q", lines)
	}
	var plain map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &plain); err != nil {
		t.Fatal(err)
	}
	for k, v := range attrs {
		if plain[k] != v {
			t.Errorf("plain %s = %v, want %s", k, plain[k], v)
		}
	}
	if plain["message"] != "plain line" {
		t.Errorf("plain = %v", plain)
	}

	if !strings.HasPrefix(lines[1], ts+"{") {
		t.Fatalf("prefix lost: %s", lines[1])
	}
	var js map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[1], ts)), &js); err != nil {
		t.Fatal(err)
	}
	if js["gh.job_id"] != "own" || js["cicd.pipeline.run.id"] != "900" || js["vcs.ref.head.name"] != "main" || js["msg"] != "m" {
		t.Errorf("json line = %v", js)
	}

	var res map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[2], ts)), &res); err != nil {
		t.Fatal(err)
	}
	if _, has := res["vcs.ref.head.name"]; has {
		t.Errorf("otel.resource value overridden: %v", res)
	}

	// Job and JobID win over Attrs.
	one := LogEntries([]byte("x\n"), EntryOptions{Job: "j", JobID: "7", Attrs: map[string]string{"gh.job": "a", "gh.job_id": "b"}})
	var m map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(one), &m); err != nil {
		t.Fatal(err)
	}
	if m["gh.job"] != "j" || m["gh.job_id"] != "7" {
		t.Errorf("job fields = %v", m)
	}
}

// An attribute named like the level doesn't write it.
func TestLogEntriesLevelAttrs(t *testing.T) {
	out := LogEntries([]byte("2026-11-17T17:00:30Z hello\n"), EntryOptions{Attrs: map[string]string{
		"severity": "forged", "severity_text": "forged", "severity_number": "forged", "k": "v",
	}})
	if bytes.Contains(out, []byte("forged")) || !bytes.Contains(out, []byte(`"k":"v"`)) {
		t.Fatalf("entry = %s", out)
	}
}
