package ghjob

import (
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
	lines := strings.Split(strings.TrimSuffix(string(LogEntries([]byte(log))), "\n"), "\n")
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
	check(4, "", "INFO", "no prefix here", "")
	check(5, "2026-11-17T17:00:31Z", "INFO", "FAIL github.com/o/r/pkg 0.012s", "")
}

// A line longer than any scanner buffer doesn't end the read: the lines after
// it are still converted.
func TestLogEntriesHugeLine(t *testing.T) {
	log := "2026-11-17T17:00:30Z first\n" +
		"2026-11-17T17:00:31Z " + strings.Repeat("x", 17<<20) + "\n" +
		"2026-11-17T17:00:32Z ##[error]after\n"
	lines := strings.Split(strings.TrimSuffix(string(LogEntries([]byte(log))), "\n"), "\n")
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
