package textformat

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func losAngeles(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestResolve(t *testing.T) {
	loc := losAngeles(t)
	at := func(y, mo, d, h, mi, s int) time.Time {
		return time.Date(y, time.Month(mo), d, h, mi, s, 0, loc)
	}
	clock := func(y, mo, d, h, mi, s int) Clock {
		return Clock{Year: y, Month: mo, Day: d, Hour: h, Min: mi, Sec: s, Set: true}
	}
	pst := time.FixedZone("", -8*3600)
	zoned := clock(2026, 12, 27, 8, 0, 0)
	zoned.Zone = pst
	near := func(t time.Time) Reference { return Reference{Time: t} }

	for _, tc := range []struct {
		name  string
		clock Clock
		ref   Reference
		want  time.Time
	}{
		{"last year", clock(0, 11, 20, 8, 0, 0), near(at(2027, 1, 5, 9, 0, 0)), at(2026, 11, 20, 8, 0, 0)},
		{"new year behind", clock(0, 12, 31, 23, 59, 59), near(at(2027, 1, 1, 0, 0, 1)), at(2026, 12, 31, 23, 59, 59)},
		{"new year ahead", clock(0, 1, 1, 0, 0, 30), near(at(2026, 12, 31, 23, 59, 50)), at(2027, 1, 1, 0, 0, 30)},
		{"no year, printed in UTC", clock(0, 12, 27, 23, 0, 0), near(at(2026, 12, 27, 15, 0, 0)), at(2026, 12, 27, 23, 0, 0)},
		{"no year, New Year in UTC", clock(0, 1, 1, 7, 0, 0), near(at(2026, 12, 31, 23, 0, 0)), at(2027, 1, 1, 7, 0, 0)},
		{"no year, 14 h ahead", clock(0, 12, 28, 5, 0, 0), near(at(2026, 12, 27, 15, 0, 0)), at(2026, 12, 28, 5, 0, 0)},
		{"no year, over 14 h ahead", clock(0, 12, 28, 5, 0, 1), near(at(2026, 12, 27, 15, 0, 0)), at(2025, 12, 28, 5, 0, 1)},
		{"no date, a minute ahead", clock(0, 0, 0, 15, 1, 0), near(at(2026, 12, 27, 15, 0, 0)), at(2026, 12, 27, 15, 1, 0)},
		{"no date, over a minute ahead", clock(0, 0, 0, 15, 1, 1), near(at(2026, 12, 27, 15, 0, 0)), at(2026, 12, 26, 15, 1, 1)},
		{"leap day", clock(0, 2, 29, 10, 0, 0), near(at(2027, 3, 1, 12, 0, 0)), at(2024, 2, 29, 10, 0, 0)},
		{"yesterday", clock(0, 0, 0, 23, 59, 59), near(at(2026, 12, 27, 0, 0, 1)), at(2026, 12, 26, 23, 59, 59)},
		{"tomorrow", clock(0, 0, 0, 0, 0, 30), near(at(2026, 12, 31, 23, 59, 50)), at(2027, 1, 1, 0, 0, 30)},
		{"today", clock(0, 0, 0, 8, 0, 0), near(at(2026, 12, 27, 22, 0, 0)), at(2026, 12, 27, 8, 0, 0)},
		{"reference in UTC", clock(0, 0, 0, 8, 0, 0), near(at(2026, 12, 27, 22, 0, 0).UTC()), at(2026, 12, 27, 8, 0, 0)},
		{"no reference", clock(0, 0, 0, 8, 0, 0), Reference{}, time.Time{}},
		{"no year, no reference", clock(0, 12, 27, 8, 0, 0), Reference{}, time.Time{}},
		{"no zone", clock(2026, 12, 27, 8, 0, 0), Reference{}, at(2026, 12, 27, 8, 0, 0)},
		{"exact", clock(0, 0, 0, 8, 0, 0), Reference{Time: at(2026, 3, 3, 3, 3, 0), Exact: true}, at(2026, 3, 3, 3, 3, 0)},
		{"exact, no zone", clock(2026, 12, 27, 8, 0, 0), Reference{Time: at(2026, 3, 3, 3, 3, 0), Exact: true}, at(2026, 3, 3, 3, 3, 0)},
		{"own time", zoned, Reference{Time: at(2026, 3, 3, 3, 3, 0), Exact: true}, time.Date(2026, 12, 27, 8, 0, 0, 0, pst)},
		{"no time", Clock{}, Reference{Time: at(2026, 3, 3, 3, 3, 0), Exact: true}, time.Time{}},
	} {
		got := tc.clock.Resolve(tc.ref, loc)
		if !got.Equal(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A time of day that a clock change skips or repeats still resolves, and
// the same way every time.
func TestResolveClockChange(t *testing.T) {
	loc := losAngeles(t)
	for _, c := range []Clock{
		{Month: 3, Day: 8, Hour: 2, Min: 30, Set: true},  // skipped in 2026
		{Month: 11, Day: 1, Hour: 1, Min: 30, Set: true}, // repeated in 2026
		{Hour: 2, Min: 30, Set: true},
	} {
		ref := Reference{Time: time.Date(2026, 11, 1, 12, 0, 0, 0, loc)}
		if c.Month == 0 {
			ref.Time = time.Date(2026, 3, 8, 12, 0, 0, 0, loc)
		}
		got := c.Resolve(ref, loc)
		if got.IsZero() || got.After(ref.Time) || got.Year() != 2026 || got != c.Resolve(ref, loc) {
			t.Errorf("%+v: got %v", c, got)
		}
	}
}

// In the hour a clock change repeats, a line takes the latest of the two
// instants that its reference allows, never the year or day before.
func TestResolveRepeatedTime(t *testing.T) {
	for _, tc := range []struct {
		zone       string
		month, day int
		hour       int
		first      time.Time // the first 30 minutes past the repeated hour
	}{
		{"Europe/Berlin", 10, 25, 2, time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC)},
		{"Australia/Sydney", 4, 5, 2, time.Date(2026, 4, 4, 15, 30, 0, 0, time.UTC)},
		{"America/Los_Angeles", 11, 1, 1, time.Date(2026, 11, 1, 8, 30, 0, 0, time.UTC)},
	} {
		loc, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		timeOnly := Clock{Hour: tc.hour, Min: 30, Set: true}
		yearless := timeOnly
		yearless.Month, yearless.Day = tc.month, tc.day
		for _, want := range []time.Time{tc.first, tc.first.Add(time.Hour)} {
			for _, c := range []Clock{timeOnly, yearless} {
				if got := c.Resolve(Reference{Time: want}, loc); !got.Equal(want) {
					t.Errorf("%s, %+v at %v: got %v", tc.zone, c, want.In(loc), got)
				}
			}
		}
	}
}
