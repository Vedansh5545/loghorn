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
		"a\tb":                         "a b",
		"\x1b[1;31mred\x1b[0m":         "red",
		"x\x1b]0;title\x07y":           "xy",
		"x\x1b]8;;http://e\x1b\\y":     "xy",
		"bell\x07 and C1\u009b done":   "bell and C1 done",
		"keeps [brackets] and ünïcode": "keeps [brackets] and ünïcode",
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
	if len(got) != len(want) {
		t.Fatalf("got %d entries", len(got))
	}
	for i, w := range want {
		if got[i]["severity"] != w[0] || got[i]["message"] != w[1] {
			t.Errorf("entry %d = %v, want %v", i, got[i], w)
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
