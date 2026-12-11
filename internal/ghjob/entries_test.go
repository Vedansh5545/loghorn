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
		"no prefix here\n"
	lines := strings.Split(strings.TrimSuffix(string(LogEntries([]byte(log))), "\n"), "\n")
	if len(lines) != 6 {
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
	check(1, "2026-11-17T17:00:30.3Z", "INFO", "> app@1.0.0 [31mtest[0m", "Run npm test")
	check(2, "2026-11-17T17:00:30.5Z", "ERROR", "Process completed with exit code 1.", "Run npm test")
	check(3, "2026-11-17T17:00:30.7Z", "WARNING", "disk almost full", "")
	check(4, "", "INFO", "no prefix here", "")
}
