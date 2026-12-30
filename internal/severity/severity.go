// Package severity turns the level names that logs use into OpenTelemetry's
// severity numbers, and the numbers into their short names.
package severity

import (
	"strconv"
	"strings"
)

// Error is the lowest number of an error.
const Error = 17

// The numbers OpenTelemetry defines; 0 is none.
const (
	Min = 1
	Max = 24
)

// Number is the severity number of a level's name in any case, with white
// space around it or not, and 0 for a name it doesn't know. The offset that
// Go's slog may add to a name ("INFO+2") adds to the number, kept within Min
// to Max. It allocates nothing: the text parsers try it on ordinary lines.
func Number(text string) int {
	name, offset, sign := strings.TrimSpace(text), "", 0
	if i := strings.IndexAny(name, "+-"); i >= 0 {
		sign = 1
		if name[i] == '-' {
			sign = -1
		}
		name, offset = name[:i], name[i+1:]
		if offset == "" {
			return 0
		}
	}
	n := base(name)
	if n == 0 {
		return 0
	}
	off := 0
	for i := 0; i < len(offset); i++ {
		c := offset[i]
		if c < '0' || c > '9' {
			return 0
		}
		off = min(off*10+int(c-'0'), Max) // a longer offset can't move it further
	}
	return max(Min, min(Max, n+sign*off))
}

// base is the number of a name without an offset, 0 for an unknown one.
func base(name string) int {
	var buf [len("EMERGENCY")]byte // the longest name
	if len(name) > len(buf) {
		return 0
	}
	for i := range len(name) {
		c := name[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		buf[i] = c
	}
	switch string(buf[:len(name)]) {
	case "TRACE":
		return 1
	case "DEBUG":
		return 5
	case "INFO":
		return 9
	case "NOTICE":
		return 10
	case "WARN", "WARNING":
		return 13
	case "ERR", "ERROR":
		return Error
	case "CRITICAL":
		return 18
	case "ALERT":
		return 19
	case "FATAL", "PANIC", "DPANIC", "EMERGENCY":
		return 21
	}
	return 0
}

// shortNames are the names of the ranges of four numbers, from Min.
var shortNames = [...]string{"TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"}

// ShortName is OpenTelemetry's short name of a severity number, TRACE, TRACE2
// … FATAL4, and "" for a number outside Min to Max.
func ShortName(n int) string {
	if n < Min || n > Max {
		return ""
	}
	name, step := shortNames[(n-1)/4], (n-1)%4
	if step == 0 {
		return name
	}
	return name + strconv.Itoa(step+1)
}
