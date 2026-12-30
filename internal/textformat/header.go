package textformat

import (
	"bytes"
	"time"
)

// HeaderLen is how many bytes of a file's start FileReference needs.
const HeaderLen = 64

// FileReference is the reference time of the lines of a file that starts
// with head and was last modified at mod. That is mod, unless the file starts
// with glog's "Log file created at:" line and mod can't be the time of a line
// less than a year later. An edit or a copy has then most likely reset mod, and
// the reference is one that dates the file's lines within the year after its
// creation. A file written to for over a year looks the same: its lines of the
// later years are dated too early.
func FileReference(head []byte, mod time.Time, loc *time.Location) time.Time {
	first, _, _ := bytes.Cut(head, []byte{'\n'})
	s, ok := bytes.CutPrefix(bytes.TrimSuffix(first, []byte{'\r'}), []byte("Log file created at: "))
	if !ok {
		return mod
	}
	created, err := time.ParseInLocation("2006/01/02 15:04:05", string(s), loc)
	if err != nil || created.Year() == 9999 { // JSON can't hold a time in year 10000
		return mod
	}
	// The first line is a little older than the file. Resolve looks up to
	// zoneSlack past the reference, so this one ends the year of its dates
	// zoneSlack early, and starts it as much before created. The day less keeps
	// a date from fitting twice when a leap day is near.
	last := created.AddDate(1, 0, -1).Add(-2 * zoneSlack)
	if mod.Before(created.Add(-zoneSlack)) || mod.After(last) {
		return last
	}
	return mod
}
