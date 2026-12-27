package main

import (
	"regexp"
	"strings"
)

// helpMarkdown turns a help page's text into Markdown for 'loghorn docs'.
// What is typed or printed goes in fenced blocks: usage lines, flag lists,
// a line that starts with a flag, and every indented run (command lines,
// SQL, the aligned tables). Prose stays prose, its command lines, flags,
// quoted values and environment variables as inline code. A line "N. …"
// starts a numbered item; the prose and blocks that follow it stay in the
// item until a blank line and other prose end the list. A line "- …" starts
// a bullet, which holds text only: its wrapped lines are indented by two
// spaces.
func helpMarkdown(text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	var out []string
	emit := func(indent string, ls ...string) {
		for _, l := range ls {
			if l == "" {
				out = append(out, "")
			} else {
				out = append(out, indent+l)
			}
		}
	}
	gap := func() {
		if len(out) > 0 && out[len(out)-1] != "" {
			out = append(out, "")
		}
	}
	inItem := false    // inside a numbered item
	afterText := false // the last thing emitted was the item's own prose
	for i := 0; i < len(lines); {
		l := lines[i]
		indent := ""
		if inItem {
			indent = "   "
		}
		switch {
		case strings.TrimSpace(l) == "":
			afterText = false
			i++
		case isBullet(l):
			gap()
			for i < len(lines) && isBullet(lines[i]) {
				j := i + 1
				for j < len(lines) && bulletWrap.MatchString(lines[j]) {
					j++
				}
				item := append([]string{strings.TrimPrefix(lines[i], "- ")}, lines[i+1:j]...)
				out = append(out, "- "+mdInline(joinLines(item)))
				i = j
			}
			gap()
			inItem, afterText = false, false
		case isHelpCode(l) || isFlagLine(l) && (i == 0 || strings.TrimSpace(lines[i-1]) == ""):
			// A line that starts with a flag is code only when it starts a
			// paragraph: wrapped prose can start with one too ("With\n-gh-trace …").
			j := i
			for j < len(lines) && (isHelpCode(lines[j]) || isFlagLine(lines[j])) {
				j++
			}
			gap()
			emit(indent, fence(lines[i:j])...)
			afterText = false
			i = j
		default:
			j := i + 1
			for j < len(lines) && strings.TrimSpace(lines[j]) != "" && !isHelpCode(lines[j]) && !numbered.MatchString(lines[j]) && !isBullet(lines[j]) {
				j++
			}
			para := lines[i:j]
			switch {
			case numbered.MatchString(l):
				gap()
				inItem, indent = true, "   "
				m := numbered.FindStringSubmatch(l)
				out = append(out, m[1]+". "+mdInline(joinLines(append([]string{m[2]}, para[1:]...))))
				afterText = true
			case inItem && afterText:
				// The item's own text, wrapped onto more lines.
				out = append(out, indent+mdInline(joinLines(para)))
			default:
				inItem = false
				gap()
				if len(para) == 1 && isLabel(l) && j < len(lines) && isHelpCode(lines[j]) {
					out = append(out, "**"+mdInline(l)+"**")
				} else {
					out = append(out, mdInline(joinLines(para)))
				}
				afterText = false
			}
			i = j
		}
	}
	return strings.Join(out, "\n") + "\n"
}

var numbered = regexp.MustCompile(`^(\d+)\. (.*)$`)

// isBullet reports whether a line starts a bullet. A flag has no space after
// its dash.
func isBullet(l string) bool {
	return strings.HasPrefix(l, "- ")
}

// bulletWrap matches a bullet's wrapped line.
var bulletWrap = regexp.MustCompile(`^  \S`)

// isHelpCode reports whether a help line is typed or printed rather than
// read: indented or a usage line.
func isHelpCode(l string) bool {
	if strings.TrimSpace(l) == "" {
		return false
	}
	return l[0] == ' ' || l[0] == '\t' || strings.HasPrefix(l, "Usage:")
}

// isFlagLine reports whether a line is a flag table's ("-tests  test data
// …": the flag, then two spaces or nothing), which is code where it starts
// a paragraph. Prose that starts with a flag has one space after it.
func isFlagLine(l string) bool {
	return flagLine.MatchString(l)
}

var flagLine = regexp.MustCompile(`^-[a-z][a-z0-9-]*(  |$)`)

// isLabel reports whether a line on its own heads the block under it, like
// "Store" over the top help's commands or "Flags:".
func isLabel(l string) bool {
	return len(strings.Fields(l)) <= 3 && !strings.ContainsAny(strings.TrimSuffix(l, ":"), ".,;:()'")
}

// fence puts lines in a fenced block, their common indent removed: sh when
// it starts with a loghorn command line, text otherwise.
func fence(ls []string) []string {
	min := -1
	for _, l := range ls {
		n := len(l) - len(strings.TrimLeft(l, " "))
		if min < 0 || n < min {
			min = n
		}
	}
	lang := "text"
	body := make([]string, len(ls))
	for k, l := range ls {
		body[k] = strings.ReplaceAll(l[min:], "\t", "  ") // flag.PrintDefaults indents with a tab
		if k == 0 && strings.HasPrefix(strings.TrimSpace(l), "loghorn ") {
			lang = "sh"
		}
	}
	return append(append([]string{"```" + lang}, body...), "```")
}

// inlineCode finds what prose quotes as code: a quoted command or value
// ('loghorn help focus', 'error'), a quoted SQL name ("span.kind") or shell
// expression ("$(loghorn status -env)"), a flag
// (-sql), an environment variable, with its value if set (A_B=1), a
// column that starts with an underscore (_raw), and a
// word holding <, * or = (env=*, <provider>/<name>, favorites."<id>").
var inlineCode = regexp.MustCompile(`(^|[\s(\[,/])('[^'\n]+'|"[^"\s]+"|"\$\([^"\n]+\)"|-[a-z][a-z0-9-]*|[A-Z][A-Z0-9]*_[A-Z0-9_]+(?:=[A-Za-z0-9]+)?|_[a-z][a-z0-9_]*)|\S*[<*=]\S*`)

// sqlKeyword is an upper-case word just before a lone *, as in SELECT *.
var sqlKeyword = regexp.MustCompile(`\b[A-Z]+ $`)

// mdInline is a prose line as Markdown: code as inline code, without the
// quotes that marked it in the text, and the rest escaped where Markdown
// would read it as markup.
func mdInline(s string) string {
	var b strings.Builder
	last := 0
	for _, m := range inlineCode.FindAllStringSubmatchIndex(s, -1) {
		start, end := m[0], m[1]
		if m[4] >= 0 {
			start, end = m[4], m[5]
		} else {
			// A word with <, * or =: its brackets and punctuation stay prose.
			for start < end && s[start] == '(' {
				start++
			}
			for end > start && strings.IndexByte(".,;:)", s[end-1]) >= 0 {
				end--
			}
			switch {
			case s[start:end] == "*":
				// SELECT *: code with its keyword, not an escaped \*.
				if kw := sqlKeyword.FindString(s[last:start]); kw != "" {
					start -= len(kw)
				}
			case end-start < 2:
				continue // a lone = in a sentence
			}
		}
		b.WriteString(mdEscape(s[last:start]))
		code := s[start:end]
		if strings.HasPrefix(code, "'loghorn ") {
			// A quoted command: the quotes only marked it. A quoted value
			// ('error') keeps them: in SQL they make it a string.
			code = code[1 : len(code)-1]
		}
		b.WriteString("`" + code + "`")
		last = end
	}
	b.WriteString(mdEscape(s[last:]))
	out := b.String()
	// A wrapped line that starts like a heading, quote or bullet stays prose.
	for _, p := range []string{"#", ">", "- ", "+ ", "= "} {
		if strings.HasPrefix(out, p) {
			return "\\" + out
		}
	}
	return out
}

// mdEscape escapes what Markdown would read as markup in prose: emphasis,
// HTML and a backslash. An underscore inside a word (app_key) is left.
func mdEscape(s string) string {
	var b strings.Builder
	for k := 0; k < len(s); k++ {
		c := s[k]
		switch {
		case c == '\\' || c == '*' || c == '<' || c == '`':
			b.WriteByte('\\')
		case c == '_' && (k == 0 || !isWordByte(s[k-1])):
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	return b.String()
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// joinLines makes one line of a paragraph the help text wraps, so a
// Markdown viewer that keeps line breaks (macOS Preview does) reflows it.
func joinLines(ls []string) string {
	t := make([]string, len(ls))
	for i, l := range ls {
		t[i] = strings.TrimSpace(l)
	}
	return strings.Join(t, " ")
}
