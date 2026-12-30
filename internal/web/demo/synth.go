package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/store"
)

var (
	synthModules    = []string{"api", "auth", "billing", "scheduler", "worker"}
	synthSeverities = []string{"INFO", "INFO", "DEBUG", "INFO", "WARNING", "INFO", "DEBUG", "INFO", "INFO", "ERROR"}
)

// synth makes log lines for the Live view: a tenth of them have several lines,
// and one in 200 a message over 2 KB. Line n is always the same but its time.
type synth struct {
	st    *store.Store
	parse *adapter.Parser
	in    config.Input
	n     int
}

func newSynth(st *store.Store, in config.Input) *synth {
	return &synth{st: st, parse: adapter.New(in), in: in}
}

func synthMessage(n int) string {
	switch {
	case n%200 == 7:
		return fmt.Sprintf("payload %d: ", n) + strings.Repeat(fmt.Sprintf("item-%d=ok ", n), 200)
	case n%10 == 3:
		return fmt.Sprintf("job %d failed: timeout\n\tat run (job.js:%d:7)\n\tat next (queue.js:41:12)", n, n%900)
	case n%20 == 5:
		return fmt.Sprintf("retry %d of 5: upstream timeout after %d ms", n%5+1, n%3000)
	default:
		return fmt.Sprintf("GET /items/%d 200 in %d ms", n, n%480)
	}
}

// add stores the next line, waiting for room in the writer's queue.
func (s *synth) add(at time.Time) error {
	n := s.n
	s.n++
	obj := map[string]any{
		"time":         at.UTC().Format(time.RFC3339Nano),
		"message":      synthMessage(n),
		"module":       synthModules[n%len(synthModules)],
		"service.name": "synthetic",
		"request_id":   fmt.Sprintf("req-%08x", uint32(n)*2654435761),
	}
	switch n % 50 { // some levels are only a number, and some lines have none
	case 11:
		obj["severity_number"] = 1 + n/50%24
	case 12:
	default:
		obj["severity_text"] = synthSeverities[(n/7)%len(synthSeverities)]
	}
	line, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	r, ok := record.Normalize(s.parse.ParseLine(line), s.in)
	if !ok {
		return fmt.Errorf("synthetic line %d is no record", n)
	}
	s.st.AddWait(r, time.Time{})
	return nil
}

// seed stores count lines, a millisecond apart, up to now.
func (s *synth) seed(count int) error {
	now := time.Now()
	for i := range count {
		if err := s.add(now.Add(time.Duration(i-count) * time.Millisecond)); err != nil {
			return err
		}
	}
	s.st.Flush()
	return nil
}

// run stores rate lines a second, in steps of 20 ms, and does not return
// unless a line fails.
func (s *synth) run(rate int) error {
	start := time.Now()
	sent := 0
	for now := range time.Tick(20 * time.Millisecond) {
		for due := int(now.Sub(start).Seconds() * float64(rate)); sent < due; sent++ {
			if err := s.add(now); err != nil {
				return err
			}
		}
	}
	return nil
}
