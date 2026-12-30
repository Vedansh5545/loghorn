package adapter

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/entry"
)

func TestLevelOf(t *testing.T) {
	str, num := config.SeverityString, config.SeverityNumeric
	for _, c := range []struct {
		obj    string
		mode   config.SeverityMode
		text   string
		number int
		keys   string
	}{
		{`{}`, "", "", 0, ""},
		{`{"severity":"WARN"}`, "", "WARN", 13, "severity"},
		{`{"severity":" error "}`, "", " error ", 17, "severity"},
		{`{"severity":"DEFAULT"}`, "", "DEFAULT", 0, "severity"},
		{`{"severity":"200"}`, "", "200", 0, "severity"},
		{`{"severity":""}`, "", "", 0, ""},
		{`{"severity":null}`, "", "", 0, ""},
		{`{"severity":true}`, "", "", 0, ""},
		{`{"severity":{"a":1}}`, "", "", 0, ""},
		{`{"severity":[1]}`, "", "", 0, ""},

		{`{"severity":0}`, "", "DEFAULT", 0, "severity"},
		{`{"severity":100}`, "", "DEBUG", 5, "severity"},
		{`{"severity":200}`, "", "INFO", 9, "severity"},
		{`{"severity":250}`, "", "INFO", 9, "severity"},
		{`{"severity":300}`, "", "NOTICE", 10, "severity"},
		{`{"severity":400}`, "", "WARNING", 13, "severity"},
		{`{"severity":500}`, "", "ERROR", 17, "severity"},
		{`{"severity":600}`, "", "CRITICAL", 18, "severity"},
		{`{"severity":700}`, "", "ALERT", 19, "severity"},
		{`{"severity":800}`, "", "EMERGENCY", 21, "severity"},
		{`{"severity":899}`, "", "EMERGENCY", 21, "severity"},
		// No gcloud code: as written.
		{`{"severity":30}`, "", "30", 0, "severity"},
		{`{"severity":99}`, "", "99", 0, "severity"},
		{`{"severity":900}`, "", "900", 0, "severity"},
		{`{"severity":-100}`, "", "-100", 0, "severity"},
		{`{"severity":200.5}`, "", "200.5", 0, "severity"},
		{`{"severity":1e19}`, "", "1e19", 0, "severity"},
		{`{"severity":1e-400}`, "", "1e-400", 0, "severity"},
		{`{"severity":1e400}`, "", "1e400", 0, "severity"},
		{`{"severity":200.00000000000000000001}`, "", "200.00000000000000000001", 0, "severity"},

		// An encoding that the setting refuses is text alone.
		{`{"severity":200}`, str, "200", 0, "severity"},
		{`{"severity":"WARN"}`, str, "WARN", 13, "severity"},
		{`{"severity":"WARN"}`, num, "WARN", 0, "severity"},
		{`{"severity":200}`, num, "INFO", 9, "severity"},
		{`{"severity":200,"severity_number":18}`, str, "200", 18, "severity_number severity"},

		{`{"severity_text":"warn"}`, "", "warn", 13, "severity_text"},
		{`{"severity_text":"warn"}`, num, "warn", 13, "severity_text"},
		{`{"severity_text":"x","severity_number":18}`, "", "x", 18, "severity_text severity_number"},
		{`{"severity_number":18}`, "", "", 18, "severity_number"},
		{`{"severity_number":18,"severity":"WARN"}`, "", "WARN", 18, "severity_number severity"},
		{`{"severity_text":"warn","severity":"ERROR"}`, "", "warn", 13, "severity_text"},
		{`{"severity_text":"","severity":"ERROR"}`, "", "ERROR", 17, "severity"},
		{`{"severity_text":7,"severity":"ERROR"}`, "", "ERROR", 17, "severity"},
		{`{"severity_text":"warn","severity_number":0}`, "", "warn", 13, "severity_text"},
		{`{"severity_text":"warn","severity_number":25}`, "", "warn", 13, "severity_text"},
		{`{"severity_text":"warn","severity_number":18.5}`, "", "warn", 13, "severity_text"},
		{`{"severity_text":"warn","severity_number":"18"}`, "", "warn", 13, "severity_text"},
		{`{"severity_number":{"a":1}}`, "", "", 0, ""},
		{`{"severity_number":1e19}`, "", "", 0, ""},
		{`{"severity_number":24}`, "", "", 24, "severity_number"},
	} {
		dec := json.NewDecoder(strings.NewReader(c.obj))
		dec.UseNumber()
		var obj map[string]any
		if err := dec.Decode(&obj); err != nil {
			t.Fatal(err)
		}
		l := LevelOf(obj, c.mode)
		if l.Text != c.text || l.Number != c.number || strings.Join(l.Keys, " ") != c.keys {
			t.Errorf("LevelOf(%s, %q) = %q, %d, %v; want %q, %d, %s", c.obj, c.mode, l.Text, l.Number, l.Keys, c.text, c.number, c.keys)
		}
	}
}

// TestEntryLevel: the entry, whose numbers are float64, holds the level too.
func TestEntryLevel(t *testing.T) {
	for line, want := range map[string]entry.Entry{
		`{"severity":"FATAL"}`:                          {SeverityText: "FATAL", SeverityNumber: 21},
		`{"severity":500}`:                              {SeverityText: "ERROR", SeverityNumber: 17},
		`{"severity":1e19}`:                             {SeverityText: "1e+19"},
		`{"severity_number":18}`:                        {SeverityNumber: 18},
		"---\nseverity: 500\nmessage: x":                {SeverityText: "ERROR", SeverityNumber: 17},
		"---\nseverity_text: warn\nseverity_number: 14": {SeverityText: "warn", SeverityNumber: 14},
	} {
		e := ParseLine([]byte(line))
		if e.JSON == nil || e.SeverityText != want.SeverityText || e.SeverityNumber != want.SeverityNumber {
			t.Errorf("%q: %q, %d; want %q, %d", line, e.SeverityText, e.SeverityNumber, want.SeverityText, want.SeverityNumber)
		}
	}
}
