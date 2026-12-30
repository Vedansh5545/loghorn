package alert

import (
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jimbeveridge/loghorn/internal/entry"
)

// The body a firing notification gets for a message. On macOS beeep writes it
// into AppleScript with Go's %q, and AppleScript refuses the whole script over
// an escape it doesn't know (\x1b, \u200b), so the notification is lost.
func TestNotificationBody(t *testing.T) {
	long := strings.Repeat("x", 119)
	for _, c := range []struct{ name, msg, want string }{
		{"plain", "boom", "[ERROR] boom"},
		{"colors", "\x1b[31mboom\x1b[0m now", "[ERROR] boom now"},
		{"link", "see \x1b]8;;http://x/\x1b\\docs\x1b]8;;\x1b\\", "[ERROR] see docs"},
		{"lines and quotes", "say \"hi\"\r\n\tat f()\n", "[ERROR] say \"hi\"\n at f()"},
		{"control and invisible characters", "a\x00b\u200bc\u00a0d", "[ERROR] abc d"},
		{"invalid UTF-8", "a\xffb", "[ERROR] ab"},
		{"other scripts", "échec 失敗 🔥", "[ERROR] échec 失敗 🔥"},
		{"120 characters fit", long + "é", "[ERROR] " + long + "é"},
		{"cut between characters", long + "é tail", "[ERROR] " + long + "é…"},
		{"colors don't count toward the cut", "\x1b[31m" + long + "\x1b[0m", "[ERROR] " + long},
	} {
		t.Run(c.name, func(t *testing.T) {
			co := NewCoalescer(time.Second, 15*time.Second, nil)
			_, _, got := co.Observe(entry.Entry{SeverityText: "ERROR", SeverityNumber: 17, Message: c.msg})
			if got != c.want {
				t.Errorf("body = %q, want %q", got, c.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("body %q is not valid UTF-8", got)
			}
			q := strings.NewReplacer(`\\`, "", `\"`, "", `\n`, "").Replace(strconv.Quote(got))
			if strings.Contains(q, `\`) {
				t.Errorf("body %q needs an escape AppleScript doesn't know", got)
			}
		})
	}
}

// TestNotificationLevel: the text as the source wrote it, else the number's
// short name, else DEFAULT.
func TestNotificationLevel(t *testing.T) {
	for _, c := range []struct {
		text   string
		number int
		want   string
	}{
		{"err", 17, "[err] m"},
		{"custom", 0, "[custom] m"},
		{"", 18, "[ERROR2] m"},
		{"", 0, "[DEFAULT] m"},
		{"\x1b[31m\n", 17, "[ERROR] m"},
		{"a\nb\u200b", 17, "[a b] m"},
		{strings.Repeat("é", 21), 17, "[" + strings.Repeat("é", 20) + "…] m"},
	} {
		co := NewCoalescer(time.Second, 15*time.Second, nil)
		_, _, got := co.Observe(entry.Entry{SeverityText: c.text, SeverityNumber: c.number, Message: "m"})
		if got != c.want {
			t.Errorf("level %q, %d: body %q, want %q", c.text, c.number, got, c.want)
		}
	}
}
