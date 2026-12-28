package duckstore

import (
	"context"
	"reflect"
	"testing"
	"time"
	_ "time/tzdata" // America/Los_Angeles without relying on the host's zoneinfo

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/textformat"
)

// TestRebuildTextFormats: a stored line gives back the record it was stored
// as, also once the machine's time zone has changed.
func TestRebuildTextFormats(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	evening := time.Date(2026, 12, 27, 16, 0, 0, 0, la)
	// Clocks went from 2:00 PDT back to 1:00 PST on 2026-11-01, at 09:00 UTC:
	// 1:30 was 08:30 UTC and again 09:30 UTC.
	firstHalf, secondHalf := time.Date(2026, 11, 1, 8, 30, 5, 0, time.UTC), time.Date(2026, 11, 1, 9, 30, 5, 0, time.UTC)
	for _, c := range []struct {
		name, line string
		arrival    time.Time
		at         time.Time // zero: the arrival time, inherited
	}{
		{"glog", "I1227 15:59:01.000250 42 server.go:10] ok", evening, time.Date(2026, 12, 27, 15, 59, 1, 250e3, la)},
		{"glog, last year", "I1228 15:59:01.000250 42 server.go:10] ok", evening, time.Date(2025, 12, 28, 15, 59, 1, 250e3, la)},
		{"glog, first 1:30", "E1101 01:30:00.000001 42 server.go:10] bad", firstHalf, time.Date(2026, 11, 1, 8, 30, 0, 1e3, time.UTC)},
		{"glog, second 1:30", "E1101 01:30:00.000001 42 server.go:10] bad", secondHalf, time.Date(2026, 11, 1, 9, 30, 0, 1e3, time.UTC)},
		{"klog", `I1227 15:59:01.000250 42 server.go:10] "Pod ready" pod="a/b" n=3`, evening, time.Date(2026, 12, 27, 15, 59, 1, 250e3, la)},
		{"logfmt, zone", "time=2026-12-27T15:59:01.123456789-08:00 level=info msg=hi n=3", evening, time.Date(2026, 12, 27, 15, 59, 1, 123456789, la)},
		{"logfmt, no zone", "time=2026-12-27T15:59:01 level=info msg=hi ok=true", evening, time.Date(2026, 12, 27, 15, 59, 1, 0, la)},
		{"logfmt, no time", "level=info msg=hi", evening, time.Time{}},
		{"Logback", "15:59:01.123 [main] WARN com.example.App -- hi", evening, time.Date(2026, 12, 27, 15, 59, 1, 123e6, la)},
		{"Logback, second 1:30", "01:30:00.123 [main] WARN com.example.App -- hi", secondHalf, time.Date(2026, 11, 1, 9, 30, 0, 123e6, time.UTC)},
		{"Log4j 2", "15:59:01.123 [main] ERROR com.example.App - hi\n\tat com.example.App.main(App.java:3)", evening, time.Date(2026, 12, 27, 15, 59, 1, 123e6, la)},
		{"Spring Boot, UTC", "2026-12-27T15:59:01.123Z  INFO 1234 --- [main] c.e.App : msg", evening, time.Date(2026, 12, 27, 15, 59, 1, 123e6, time.UTC)},
		{"Spring Boot, no zone", "2026-12-27 15:59:01.123  INFO 1234 --- [main] c.e.App : msg", evening, time.Date(2026, 12, 27, 15, 59, 1, 123e6, la)},
		{"indented", "  I1227 15:59:01.000250 42 server.go:10] ok\r\n", evening, time.Date(2026, 12, 27, 15, 59, 1, 250e3, la)},
		{"glog behind a prefix", "2026-12-28T00:00:00.5Z I1227 15:59:01.000250 42 server.go:10] ok", evening, time.Date(2026, 12, 28, 0, 0, 0, 5e8, time.UTC)},
		{"Spring Boot behind a prefix", "2026-12-28T00:00:00.5Z 2026-12-27T15:59:01.123Z  INFO 1234 --- [main] c.e.App : msg", evening, time.Date(2026, 12, 27, 15, 59, 1, 123e6, time.UTC)},
		{"glog stack", "F1227 15:59:01.000250 42 a.cc:10] bad\n*** Check failure stack trace: ***\n    @     0x7f9196f4866d  f()", evening, time.Date(2026, 12, 27, 15, 59, 1, 250e3, la)},
		{"glog stack behind prefixes", "2026-12-28T00:00:00.5Z F1227 15:59:01.000250 42 a.cc:10] bad\n2026-12-28T00:00:00.5Z *** Check failure stack trace: ***\n2026-12-28T00:00:00.5Z     @     0x7f9196f4866d  f()", evening, time.Date(2026, 12, 28, 0, 0, 0, 5e8, time.UTC)},
		{"plain stack behind prefixes", "2026-12-28T00:00:00.5Z panic: x\n2026-12-28T00:00:01Z \n2026-12-28T00:00:01Z goroutine 1 [running]:\n2026-12-28T00:00:01Z main.main()", evening, time.Date(2026, 12, 28, 0, 0, 0, 5e8, time.UTC)},
		{"plain stack", "Error: x\n    at f (/a.js:1:2)", evening, time.Time{}},
		{"plain behind a prefix", "2026-12-28T00:00:00.5Z plain", evening, time.Date(2026, 12, 28, 0, 0, 0, 5e8, time.UTC)},
		{"plain behind two prefixes", "2026-12-28T00:00:00.5Z 2026-12-27T23:59:59Z plain", evening, time.Date(2026, 12, 28, 0, 0, 0, 5e8, time.UTC)},
		{"plain", "plain", evening, time.Time{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRig(t)
			in := config.Input{}
			first, ok := record.Normalize(adapter.New(in).In(la).ParseLineAt([]byte(c.line), textformat.Reference{Time: c.arrival}), in)
			if !ok {
				t.Fatal("no record")
			}
			if !first.Time.Equal(c.at) {
				t.Errorf("time %v, want %v", first.Time, c.at)
			}
			if first.Time.IsZero() { // as Store.Add does
				first.Time, first.TimeInherited = c.arrival, true
			}
			first = g.add(first)[0]
			g.e.parser = g.e.parser.In(time.UTC)
			recs, err := g.e.Records(context.Background(), "true")
			if err != nil || len(recs) != 1 {
				t.Fatalf("%d records, %v", len(recs), err)
			}
			got := recs[0]
			if !reflect.DeepEqual(got.Fields, first.Fields) || !got.Time.Equal(first.Time) || string(got.Raw) != string(first.Raw) {
				t.Errorf("read back %v, %v, %q\n    stored %v, %v, %q", got.Fields, got.Time, got.Raw, first.Fields, first.Time, first.Raw)
			}
		})
	}
}
