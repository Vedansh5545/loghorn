package severity

import "testing"

func TestNumber(t *testing.T) {
	for text, want := range map[string]int{
		"TRACE": 1, "DEBUG": 5, "INFO": 9, "NOTICE": 10, "WARN": 13, "WARNING": 13,
		"ERR": 17, "ERROR": Error, "CRITICAL": 18, "ALERT": 19,
		"FATAL": 21, "PANIC": 21, "DPANIC": 21, "EMERGENCY": 21,

		"warn": 13, " Error ": 17, "Emergency\r\n": 21,

		"INFO+2": 11, "info+2": 11, "DEBUG-4": 1, "ERROR+99": 24, "TRACE-9": 1,
		"INFO+0": 9, "WARN-02": 11, "INFO+99999999999999999999999": 24, "INFO-99999999999999999999999": 1,

		"DEFAULT": 0, "BOGUS": 0, "": 0, " ": 0, "INFO+x": 0, "INFO+": 0, "INFO++2": 0, "INFO +2": 0,
		"+2": 0, "BOGUS+2": 0, "INFORMATION": 0, "\u0131nfo": 0, "17": 0,
	} {
		if got := Number(text); got != want {
			t.Errorf("Number(%q) = %d, want %d", text, got, want)
		}
	}
	if n := testing.AllocsPerRun(10, func() { Number("emergency+2") }); n != 0 {
		t.Errorf("Number allocates %v times", n)
	}
}

func TestShortName(t *testing.T) {
	for n, want := range map[int]string{
		1: "TRACE", 2: "TRACE2", 4: "TRACE4", 5: "DEBUG", 9: "INFO", 13: "WARN", 14: "WARN2",
		17: "ERROR", 18: "ERROR2", 21: "FATAL", 24: "FATAL4", 0: "", 25: "", -1: "",
	} {
		if got := ShortName(n); got != want {
			t.Errorf("ShortName(%d) = %q, want %q", n, got, want)
		}
	}
}
