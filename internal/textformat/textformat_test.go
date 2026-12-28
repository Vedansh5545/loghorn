package textformat

import "testing"

// TestParseRejectAllocs: most lines are ordinary text, so telling that they
// are must cost no allocation.
func TestParseRejectAllocs(t *testing.T) {
	for _, s := range []string{"Compiling foo v1.2", "error: something failed", "12:30:00 lunch"} {
		line := []byte(s)
		if n := testing.AllocsPerRun(100, func() {
			if _, ok := Parse(line); ok {
				t.Errorf("%q was taken for a format", s)
			}
		}); n != 0 {
			t.Errorf("%q: %v allocations, want 0", s, n)
		}
	}
}

// TestSpringBootRejectAllocs: the joiner asks this of every line of an
// Actions log.
func TestSpringBootRejectAllocs(t *testing.T) {
	const prefix = "2026-12-27T15:59:01.1234567Z "
	for _, s := range []string{"", "ordinary text", "\tat com.example.App.run(App.java:5)",
		"    at run (/srv/app/server.js:1:2)", " WARN 1234 files changed",
		"2026-12-27T15:59:01.123Z  WARN 1234 --- [main] com.example.App : msg"} {
		line := []byte(prefix + s)
		if n := testing.AllocsPerRun(100, func() {
			if SpringBoot(line) {
				t.Errorf("%q was taken for a Spring Boot line", line)
			}
		}); n != 0 {
			t.Errorf("%q: %v allocations, want 0", line, n)
		}
	}
}
