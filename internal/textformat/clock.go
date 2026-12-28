package textformat

import "time"

// slack is how far after its reference a resolved time may be: the clocks
// of the program and of the reference may differ.
const slack = time.Minute

// zoneSlack is the same for a date without a year, which a program may print
// in another zone, as containers print UTC. It is the largest difference
// from UTC: such a line is then some hours off, not a year.
const zoneSlack = 14 * time.Hour

// Clock is the time a line prints, as far as it says.
type Clock struct {
	Year, Month, Day     int // 0 = the line doesn't say
	Hour, Min, Sec, Nsec int
	Zone                 *time.Location // nil = the line doesn't say
	Set                  bool           // false: the line has no time
}

// Resolve completes c. A date with a zone is the line's own time. Anything
// less takes an exact reference as it is. Otherwise it is read in loc (or
// its own zone): without a year, as the latest such time no more than
// zoneSlack after the reference, and without a date, no more than slack
// after it. It is zero when that can't be known.
func (c Clock) Resolve(ref Reference, loc *time.Location) time.Time {
	if !c.Set {
		return time.Time{}
	}
	dated := c.Year != 0 && c.Month != 0 && c.Day != 0
	if dated && c.Zone != nil {
		return c.at(c.Year, c.Month, c.Day, c.Zone)
	}
	if ref.Exact && !ref.Time.IsZero() {
		return ref.Time
	}
	if c.Zone != nil {
		loc = c.Zone
	}
	if dated {
		return c.at(c.Year, c.Month, c.Day, loc)
	}
	if ref.Time.IsZero() {
		return time.Time{}
	}
	near := ref.Time.In(loc)
	limit := near.Add(slack)
	if c.Month != 0 {
		// Leap days can be eight years apart (2096, 2104).
		for year := near.Year() + 1; year >= near.Year()-8; year-- {
			if !dateExists(year, c.Month, c.Day) {
				continue
			}
			// Of a repeated time's two instants, the one that needs no
			// zoneSlack comes first.
			for _, limit := range []time.Time{limit, near.Add(zoneSlack)} {
				if t, ok := c.notAfter(year, c.Month, c.Day, loc, limit); ok {
					return t
				}
			}
		}
		return time.Time{}
	}
	for back := -1; back <= 2; back++ {
		y, m, d := near.Date()
		if t, ok := c.notAfter(y, int(m), d-back, loc, limit); ok {
			return t
		}
	}
	return time.Time{}
}

// at is c's time of day on a date. A time of day that a clock change skips
// or repeats gives the time time.Date picks.
func (c Clock) at(year, month, day int, loc *time.Location) time.Time {
	return time.Date(year, time.Month(month), day, c.Hour, c.Min, c.Sec, c.Nsec, loc)
}

// notAfter is the latest instant, no later than limit, at which loc's clocks
// show c's time of day on a date. A repeated time has two, and time.Date
// returns only one of them.
func (c Clock) notAfter(year, month, day int, loc *time.Location, limit time.Time) (time.Time, bool) {
	t := c.at(year, month, day, loc)
	var best time.Time
	if !t.After(limit) {
		best = t
	}
	_, offset := t.Zone()
	for _, probe := range []time.Duration{-12 * time.Hour, 12 * time.Hour} {
		_, other := t.Add(probe).Zone()
		u := t.Add(time.Duration(offset-other) * time.Second)
		if u.Day() == t.Day() && u.Hour() == t.Hour() && u.Minute() == t.Minute() &&
			!u.After(limit) && (best.IsZero() || u.After(best)) {
			best = u
		}
	}
	return best, !best.IsZero()
}

// dateExists reports whether the calendar has the date.
func dateExists(year, month, day int) bool {
	if month < 1 || month > 12 || day < 1 {
		return false
	}
	return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC).Day() == day
}

// dateTime reads "2006-01-02", "T" or a space and "15:04:05" at the start
// of s into c, then a fraction and a zone if there are any. It returns how
// many bytes they take, 0 when s starts with no date and time, and the zone
// as written, for zoneOf once the whole line is accepted.
func (c *Clock) dateTime(s []byte) (n int, zone []byte) {
	if len(s) < 19 || s[4] != '-' || s[7] != '-' || (s[10] != 'T' && s[10] != ' ') {
		return 0, nil
	}
	year, ok1 := digits(s[0:4])
	month, ok2 := digits(s[5:7])
	day, ok3 := digits(s[8:10])
	if !ok1 || !ok2 || !ok3 || year == 0 || !dateExists(year, month, day) || !c.timeOfDay(s[11:]) {
		return 0, nil
	}
	c.Year, c.Month, c.Day = year, month, day
	n = 19
	if n < len(s) && (s[n] == '.' || s[n] == ',') {
		f := c.fraction(s[n+1:])
		if f == 0 {
			return 0, nil
		}
		n += 1 + f
	}
	z := zoneLen(s[n:])
	return n + z, s[n : n+z]
}

// zoneLen is the length of the "Z", "+hh:mm" or "+hhmm" that starts s, or 0.
func zoneLen(s []byte) int {
	if len(s) > 0 && s[0] == 'Z' {
		return 1
	}
	if len(s) < 5 || (s[0] != '+' && s[0] != '-') {
		return 0
	}
	n, m := 5, s[3:]
	if s[3] == ':' {
		if len(s) < 6 {
			return 0
		}
		n, m = 6, s[4:]
	}
	h, ok1 := digits(s[1:3])
	mins, ok2 := digits(m[:2])
	if !ok1 || !ok2 || h > 23 || mins > 59 {
		return 0
	}
	return n
}

// zoneOf is the location a zone that zoneLen measured names; nil for none.
func zoneOf(z []byte) *time.Location {
	switch {
	case len(z) == 0:
		return nil
	case z[0] == 'Z':
		return time.UTC
	}
	h, _ := digits(z[1:3])
	m, _ := digits(z[len(z)-2:])
	offset := h*3600 + m*60
	if z[0] == '-' {
		offset = -offset
	}
	return time.FixedZone("", offset)
}

// timeOfDay reads "HH:MM:SS" at the start of s into c.
func (c *Clock) timeOfDay(s []byte) bool {
	if len(s) < 8 || s[2] != ':' || s[5] != ':' {
		return false
	}
	h, ok1 := digits(s[0:2])
	m, ok2 := digits(s[3:5])
	sec, ok3 := digits(s[6:8])
	if !ok1 || !ok2 || !ok3 || h > 23 || m > 59 || sec > 59 {
		return false
	}
	c.Hour, c.Min, c.Sec, c.Set = h, m, sec, true
	return true
}

// fraction reads the digits after a second's decimal mark as nanoseconds and
// returns how many bytes they take: 0 when there are none or over nine.
func (c *Clock) fraction(s []byte) int {
	n, ns := 0, 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		if n == 9 {
			return 0
		}
		ns = ns*10 + int(s[n]-'0')
		n++
	}
	for i := n; i < 9; i++ {
		ns *= 10
	}
	c.Nsec = ns
	return n
}
