package engine

import (
	"testing"

	"github.com/jimbeveridge/loghorn/internal/entry"
	"github.com/jimbeveridge/loghorn/internal/severity"
)

func TestIsImportant(t *testing.T) {
	cases := []struct {
		name string
		e    entry.Entry
		want bool
	}{
		{"error severity", entry.Entry{SeverityNumber: severity.Error}, true},
		{"critical severity", entry.Entry{SeverityNumber: 18}, true},
		{"warning is not important", entry.Entry{SeverityText: "ERROR-1", SeverityNumber: 16}, false},
		{"the text alone is not read", entry.Entry{SeverityText: "ERROR"}, false},
		{"5xx status", entry.Entry{HTTPStatus: 503}, true},
		{"4xx is not important", entry.Entry{HTTPStatus: 404}, false},
		{"panic text", entry.Entry{Message: "goroutine panic: nil deref"}, true},
		{"exception mixed case", entry.Entry{Message: "Unhandled Exception thrown"}, true},
		{"benign info", entry.Entry{SeverityText: "INFO", SeverityNumber: 9, Message: "served ok"}, false},
	}
	for _, c := range cases {
		if got := IsImportant(c.e); got != c.want {
			t.Errorf("%s: IsImportant = %v, want %v", c.name, got, c.want)
		}
	}
}
