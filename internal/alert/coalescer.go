// Package alert coalesces important events into throttled desktop notifications.
package alert

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jimbeveridge/loghorn/internal/entry"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/severity"
)

// Notifier delivers a desktop notification. Implementations live elsewhere so
// the coalescer stays pure and testable.
type Notifier interface {
	Notify(title, body string) error
}

// Coalescer decides when an important event should raise a desktop
// notification. Two rules keep alerts useful during real tailing:
//
//   - Freshness gate: an event whose own log timestamp is older than maxAge is
//     ignored — we're probably replaying an old log file, not seeing it live.
//     Events with no timestamp are treated as live (we can't prove otherwise),
//     and so are text lines: the time one prints may be in whole seconds or in
//     another zone.
//   - One-per-burst: the first error of a burst fires; further errors are
//     suppressed until a resetIdle-long gap with no errors ends the burst, so
//     the next error fires again.
//
// It is event-driven (no timers) and takes an injected clock for testing.
type Coalescer struct {
	maxAge    time.Duration
	resetIdle time.Duration
	now       func() time.Time
	lastFresh time.Time // wall-clock of the last non-gated error observed
	hasFresh  bool
}

// NewCoalescer builds a coalescer. maxAge gates stale events by their log
// timestamp; resetIdle is the quiet gap that ends an error burst. A nil clock
// uses time.Now.
func NewCoalescer(maxAge, resetIdle time.Duration, now func() time.Time) *Coalescer {
	if now == nil {
		now = time.Now
	}
	return &Coalescer{maxAge: maxAge, resetIdle: resetIdle, now: now}
}

// Observe is called once per important entry. It returns whether to fire a
// notification now, plus the title and body to show.
func (c *Coalescer) Observe(e entry.Entry) (bool, string, string) {
	now := c.now()

	// Freshness gate: skip errors already stale by their own clock.
	if e.Format != entry.FormatRawText && !e.Timestamp.IsZero() && now.Sub(e.Timestamp) > c.maxAge {
		return false, "", ""
	}

	// One-per-burst: fire only when starting a new burst (the first fresh error,
	// or the first after a resetIdle-long quiet gap). Every fresh error extends
	// the burst, so a steady stream stays a single notification.
	fire := !c.hasFresh || now.Sub(c.lastFresh) >= c.resetIdle
	c.lastFresh = now
	c.hasFresh = true
	if !fire {
		return false, "", ""
	}
	return true, "loghorn — error", single(e)
}

// maxBody is how many characters of a message a notification shows.
const maxBody = 120

func single(e entry.Entry) string {
	return fmt.Sprintf("[%s] %s", level(e), cut(clean(e.Message), maxBody))
}

// maxLevel is how many characters of a level a notification shows.
const maxLevel = 20

// level is the level as the source wrote it, else its number's short name. A
// JSON line can write anything there.
func level(e entry.Entry) string {
	if t := strings.Join(strings.Fields(clean(e.SeverityText)), " "); t != "" {
		return cut(t, maxLevel)
	}
	if name := severity.ShortName(e.SeverityNumber); name != "" {
		return name
	}
	return "DEFAULT"
}

// cut is the first n characters of s, marked when there are more.
func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// clean leaves only line breaks and printable characters of a message, with
// terminal escape sequences removed whole. A command's output has its escapes
// stripped before it is parsed, but a JSON string holds them as \u001b, so
// they first appear in the decoded message. On macOS beeep quotes the text
// with %q, and AppleScript refuses a script with an escape such as \x1b or
// \u200b, which loses the notification.
func clean(m string) string {
	m = strings.ToValidUTF8(m, "")
	m = string(ghjob.CleanLog([]byte(m))) // line by line: CleanText drops \n
	m = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || strconv.IsPrint(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		}
		return -1
	}, m)
	return strings.TrimSpace(m)
}
