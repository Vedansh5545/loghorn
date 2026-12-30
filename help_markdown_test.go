package main

import (
	"strings"
	"testing"
)

func TestHelpMarkdown(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"usage, prose and flags", "Usage: loghorn x [flags]\n\nRun 'loghorn serve' with -sql; see LOGHORN_ALLOW_AGENT=1.\n\nFlags:\n  -data string\n    \tthe folder\n",
			"```text\nUsage: loghorn x [flags]\n```\n\nRun `loghorn serve` with `-sql`; see `LOGHORN_ALLOW_AGENT=1`.\n\n**Flags:**\n\n```text\n-data string\n    the folder\n```\n"},
		{"numbered items keep their text and blocks", "Lead in:\n1. First step,\nwrapped:\n  loghorn query -sql 'SELECT 1'\n2. Second:\n  loghorn ui\n\nAfter the list.\n",
			"Lead in:\n\n1. First step, wrapped:\n\n   ```sh\n   loghorn query -sql 'SELECT 1'\n   ```\n\n2. Second:\n\n   ```sh\n   loghorn ui\n   ```\n\nAfter the list.\n"},
		{"bullets keep their wrapped lines", "Except:\n- One, see\n  'loghorn ui' and\n  more.\n- Two.\nAfter.\n\n- Three\n\n  loghorn ui\n",
			"Except:\n\n- One, see `loghorn ui` and more.\n- Two.\n\nAfter.\n\n- Three\n\n```sh\nloghorn ui\n```\n"},
		{"markup in prose", "SELECT * reads <x> and _raw; env=* and \"span.kind\" (branch=) are code.\n",
			"`SELECT *` reads `<x>` and `_raw`; `env=*` and `\"span.kind\"` (`branch=`) are code.\n"},
		{"a wrapped line that starts with a flag stays prose", "Read a log. With\n-gh-trace a run is a trace.\n\n-tests opens test mode\n(see this).\n\n-tests  test data\n",
			"Read a log. With `-gh-trace` a run is a trace.\n\n`-tests` opens test mode (see this).\n\n```text\n-tests  test data\n```\n"},
		{"quoted values keep their quotes", "status IS DISTINCT FROM 'error', not 'loghorn ui'; eval \"$(loghorn status -env)\".\n",
			"status IS DISTINCT FROM `'error'`, not `loghorn ui`; eval `\"$(loghorn status -env)\"`.\n"},
		{"markup at a line's start", "# not a heading\n\n> nor a quote\n",
			"\\# not a heading\n\n\\> nor a quote\n"},
		{"a wrapped paragraph is one line", "Run serve as you, with no\nadministrator rights:\n", "Run serve as you, with no administrator rights:\n"},
		{"a lone star", "a * b, and spool = true.\n", "a `*` b, and spool = true.\n"},
		{"label over a block", "Store\n  serve  run the store\n",
			"**Store**\n\n```text\nserve  run the store\n```\n"},
	} {
		if got := helpMarkdown(c.in); got != c.want {
			t.Errorf("%s:\ngot:\n%s\nwant:\n%s", c.name, got, c.want)
		}
	}
}

// TestDocsMarkdownClean: no page's prose leaves an unpaired backtick or
// fence, so every block and code span closes.
func TestDocsMarkdownClean(t *testing.T) {
	out, stderr, code := dispatchIn(t, devNull(t), "docs")
	if code != 0 || stderr != "" {
		t.Fatalf("docs: code %d stderr %q", code, stderr)
	}
	if n := strings.Count(out, "\n```") + strings.Count(out, "\n   ```"); n%2 != 0 {
		t.Errorf("docs has %d fence lines, an odd number", n)
	}
	inFence := false
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			inFence = !inFence
			continue
		}
		if !inFence && strings.Count(strings.ReplaceAll(l, "\\`", ""), "`")%2 != 0 {
			t.Errorf("unpaired backtick: %q", l)
		}
	}
}
