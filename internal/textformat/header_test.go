package textformat

import (
	"testing"
	"time"
)

func TestFileReference(t *testing.T) {
	loc := time.FixedZone("", -8*3600)
	at := func(y, m, d, hour int) time.Time { return time.Date(y, time.Month(m), d, hour, 0, 0, 0, loc) }
	const created = "Log file created at: 2014/10/17 15:15:11"
	const header = created + "\r\nRunning on machine: HOST\r\n"
	edited := at(2026, 12, 28, 16)

	for name, tc := range map[string]struct {
		head string
		mod  time.Time
		line string // the date and hour of a line in the file
		want time.Time
	}{
		"edited later":           {header, edited, "1017 15", at(2014, 10, 17, 15)},
		"into the next year":     {header, edited, "0105 09", at(2015, 1, 5, 9)},
		"just before the header": {header, edited, "1017 14", at(2014, 10, 17, 14)},
		"header alone":           {created, edited, "1017 15", at(2014, 10, 17, 15)},
		"unix line end":          {created + "\nRunning", edited, "1017 15", at(2014, 10, 17, 15)},
		"file time lost":         {header, at(1980, 1, 1, 0), "1017 15", at(2014, 10, 17, 15)},
		"file time zero":         {header, time.Time{}, "1017 15", at(2014, 10, 17, 15)},
		"after a leap day":       {"Log file created at: 2024/02/29 15:00:00\n", edited, "0301 00", at(2024, 3, 1, 0)},
		"before a leap year":     {"Log file created at: 2023/03/01 00:00:00\n", edited, "0228 23", at(2023, 2, 28, 23)},
		"year past JSON's":       {"Log file created at: 9999/06/01 00:00:00\n", edited, "1017 15", at(2026, 10, 17, 15)},
		"no header":              {"I1017 15:15:11.133865 a.cpp:1] msg\n", edited, "1017 15", at(2026, 10, 17, 15)},
		"no such date":           {"Log file created at: 2014/13/17 15:15:11\n", edited, "1017 15", at(2026, 10, 17, 15)},
		"text after the time":    {created + " or so\n", edited, "1017 15", at(2026, 10, 17, 15)},
		"empty":                  {"", edited, "1017 15", at(2026, 10, 17, 15)},
	} {
		r, ok := Parse([]byte("I" + tc.line + ":00:00.000000 a.cpp:1] msg"))
		if !ok {
			t.Fatalf("%s: the line has no format", name)
		}
		ref := Reference{Time: FileReference([]byte(tc.head), tc.mod, loc)}
		if got := r.Clock.Resolve(ref, loc); !got.Equal(tc.want) {
			t.Errorf("%s: line dated %v, want %v", name, got, tc.want)
		}
	}
}

// A modification time that fits the header is the better reference: it also
// dates lines that print only a time of day.
func TestFileReferenceKeepsFileTime(t *testing.T) {
	head := []byte("Log file created at: 2014/10/17 15:15:11\n")
	for _, mod := range []time.Time{
		time.Date(2014, 10, 17, 15, 52, 46, 0, time.UTC),
		time.Date(2015, 3, 1, 0, 0, 0, 0, time.UTC),
	} {
		if got := FileReference(head, mod, time.UTC); !got.Equal(mod) {
			t.Errorf("FileReference(mod %v) = %v, want mod", mod, got)
		}
	}
}
