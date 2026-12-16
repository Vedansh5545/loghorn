package ghjob

import "testing"

func TestFailureLines(t *testing.T) {
	log := []byte("2026-11-16T20:00:16.0000000Z --- FAIL: TestX (0.00s)\r\n" +
		"2026-11-16T20:00:16.1000000Z     --- FAIL: TestX/sub (0.00s)\n" +
		"2026-11-16T20:00:16.2000000Z FAIL\tgithub.com/o/r\t1.2s\n" +
		"2026-11-16T20:00:16.3000000Z FAIL src/app.test.js\n" +
		"2026-11-16T20:00:16.4000000Z panic: boom \x1b[31mred\x1b[0m\n" +
		"##[error]no timestamp\n" +
		"2026-11-16T20:00:17.0000000Z ##[warning]not a failure\n" +
		"2026-11-16T20:00:18.0000000Z ok\n")
	failed := FailureLines(log, true)
	for line, want := range map[string]bool{
		"2026-11-16T20:00:16.0000000Z --- FAIL: TestX (0.00s)":         true,
		"2026-11-16T20:00:16.1000000Z     --- FAIL: TestX/sub (0.00s)": false,
		"2026-11-16T20:00:16.2000000Z FAIL github.com/o/r 1.2s":        true, // as CleanLog writes it
		"2026-11-16T20:00:16.3000000Z FAIL src/app.test.js":            false,
		"2026-11-16T20:00:16.4000000Z panic: boom red":                 true,
		"##[error]no timestamp":                                        true,
		"2026-11-16T20:00:17.0000000Z ##[warning]not a failure":        false,
		"2026-11-16T20:00:18.0000000Z ok":                              false,
	} {
		if got := failed.Has([]byte(line)); got != want {
			t.Errorf("failed job: Has(%q) = %v, want %v", line, got, want)
		}
	}
	if got := len(failed); got != 4 {
		t.Errorf("failed job: %d marks, want 4: %v", got, failed)
	}

	passed := FailureLines(log, false)
	if len(passed) != 1 || !passed.Has([]byte("##[error]no timestamp")) {
		t.Errorf("passed job: marks %v, want only the ##[error] line", passed)
	}
}

// A record joins several lines (a stack trace); it is marked when any of
// them is.
func TestMarksHasJoinedRecord(t *testing.T) {
	m := FailureLines([]byte("panic: boom\n"), true)
	if !m.Has([]byte("panic: boom\n\ngoroutine 1 [running]:\nmain.main()")) {
		t.Error("a joined record with a marked line isn't marked")
	}
	if m.Has([]byte("goroutine 1 [running]:\nmain.main()")) {
		t.Error("a record without a marked line is marked")
	}
	if (Marks(nil)).Has([]byte("panic: boom")) {
		t.Error("nil marks mark a record")
	}
}
