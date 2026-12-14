package ghjob

import "strings"

// GoFailure reports whether a log line, cleaned by CleanText and without
// GitHub's timestamp, is one of the lines the Go toolchain prints when a test
// or program fails: "--- FAIL: TestX", "FAIL<tab>pkg<tab>1.2s" or a bare
// "FAIL", "panic: …" and the runtime's "fatal error: …". GitHub marks none of
// them ##[error], so its only error line on a failed `go test` step is its
// own "Process completed with exit code 1."
//
// Only Go's own spelling at the very start of the line counts: test output
// is full of words like FAILED and panic (a test that checks an expected
// failure, a subtest named panic_on_invalid_regex), and indented
// "    --- FAIL:" lines are subtests, whose parent fails on its own line.
func GoFailure(line string) bool {
	switch {
	case line == "FAIL",
		strings.HasPrefix(line, "FAIL "), // "FAIL\tpkg", its tab made a space
		strings.HasPrefix(line, "--- FAIL: "),
		strings.HasPrefix(line, "panic: "),
		strings.HasPrefix(line, "fatal error: "):
		return true
	}
	return false
}
