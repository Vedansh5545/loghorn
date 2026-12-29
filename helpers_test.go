package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/alert"
	"github.com/jimbeveridge/loghorn/internal/entry"
)

type fakeNotifier struct {
	err   error
	calls int
}

func (f *fakeNotifier) Notify(string, string) error {
	f.calls++
	return f.err
}

// A notification that can't be shown is reported once, and later ones are
// still tried.
func TestAlertWarnsOnceWhenNotifyFails(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want int
	}{
		{"fails", errors.New("no notification daemon"), 1},
		{"works", nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := &fakeNotifier{err: c.err}
			var stderr bytes.Buffer
			// A zero reset makes every error its own burst.
			observe := alertTo(alert.NewCoalescer(0, 0, nil), n, &stderr)
			observe(entry.Entry{SeverityText: "ERROR", SeverityNumber: 17, Message: "one"})
			observe(entry.Entry{SeverityText: "ERROR", SeverityNumber: 17, Message: "two"})
			if n.calls != 2 {
				t.Errorf("Notify called %d times, want 2", n.calls)
			}
			if got := strings.Count(stderr.String(), "\n"); got != c.want {
				t.Errorf("%d warnings, want %d: %q", got, c.want, stderr.String())
			}
			if c.err != nil && !strings.Contains(stderr.String(), c.err.Error()) {
				t.Errorf("warning %q doesn't give the reason", stderr.String())
			}
		})
	}
}

func TestNotifierOffWithoutFlag(t *testing.T) {
	if notifier(opts{}, &bytes.Buffer{}) != nil {
		t.Error("notifier without -notify should be nil")
	}
}
