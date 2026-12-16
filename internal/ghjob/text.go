package ghjob

import (
	"bytes"
	"regexp"
	"strings"
)

// Terminal escape sequences, as CI tools print them, in their 7-bit (ESC)
// and one-byte C1 forms:
//   - control strings: OSC (window titles, links), DCS, SOS, PM and APC, up
//     to BEL or ST, or up to the next ESC or the end when unterminated;
//   - CSI (colours, cursor moves);
//   - any other ESC sequence: intermediates then a final byte, such as a
//     charset choice (ESC ( B) or a cursor save (ESC 7).
var (
	ansiString = regexp.MustCompile("(?:\x1b[\\]PX^_]|[\u0090\u0098\u009d\u009e\u009f])[^\x07\x1b\u009c]*(?:\x07|\x1b\\\\|\u009c)?")
	ansiCSI    = regexp.MustCompile("(?:\x1b\\[|\u009b)[0-?]*[ -/]*[@-~]")
	ansiEsc    = regexp.MustCompile("\x1b[ -/]*[0-~]")
)

// CleanText makes text written by a workflow safe and readable: whole escape
// sequences are removed (not just their ESC byte, which would leave "[31m"
// behind), tabs become spaces so the words they separate stay apart, and any
// other control character is dropped. On a public repository anyone opening a
// pull request writes job names and log lines, and an escape sequence in one
// could otherwise drive the terminal it is printed to.
func CleanText(s string) string {
	s = ansiString.ReplaceAllString(s, "")
	s = ansiCSI.ReplaceAllString(s, "")
	s = ansiEsc.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\t", " ")
	return stripControl(s)
}

// CleanLog runs CleanText over every line of a log, for printing it to a
// terminal. Line breaks become \n; nothing else about a line's shape changes,
// so GitHub's timestamp prefix and JSON records still parse.
func CleanLog(log []byte) []byte {
	out := make([]byte, 0, len(log))
	EachLine(log, func(line []byte) {
		out = append(out, CleanText(string(line))...)
		out = append(out, '\n')
	})
	return out
}

// EachLine calls fn with each line of b, without its line ending. Unlike a
// bufio.Scanner it has no line-length limit, so one huge line can't end the
// read early.
func EachLine(b []byte, fn func(line []byte)) {
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		var line []byte
		if i < 0 {
			line, b = b, nil
		} else {
			line, b = b[:i], b[i+1:]
		}
		fn(bytes.TrimSuffix(line, []byte("\r")))
	}
}
