package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/testenv"
)

// devNull opens /dev/null for a test's stdin.
func devNull(t *testing.T) *os.File {
	t.Helper()
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// dispatchIn runs dispatch with stdin and returns stdout, stderr and the code.
func dispatchIn(t *testing.T, stdin *os.File, args ...string) (string, string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	code := dispatch(args, cliEnv{stdin: stdin, stdout: &out, stderr: &errb})
	return out.String(), errb.String(), code
}

// isolate points HOME and the data folder at empty temp dirs and returns them.
func isolate(t *testing.T) (home, data string) {
	t.Helper()
	home, data = t.TempDir(), t.TempDir()
	testenv.SetHome(t, home)
	t.Setenv("LOGHORN_DATA_DIR", data)
	return home, data
}

func empty(t *testing.T, dir string) bool {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(ents) == 0
}

func TestNoArgsPrintsHelpExit2(t *testing.T) {
	const hint = "to record piped input use 'loghorn run'; to view a file use 'loghorn open'"
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	pw.WriteString("piped data\n")
	pw.Close()
	defer pr.Close()
	file := filepath.Join(t.TempDir(), "in.log")
	os.WriteFile(file, []byte("x\n"), 0o644)
	ff, _ := os.Open(file)
	defer ff.Close()

	for _, c := range []struct {
		name  string
		stdin *os.File
		hint  bool
	}{{"devnull", devNull(t), false}, {"pipe", pr, true}, {"file", ff, true}} {
		t.Run(c.name, func(t *testing.T) {
			home, data := isolate(t)
			_, stderr, code := dispatchIn(t, c.stdin)
			if code != 2 || !strings.HasPrefix(stderr, "loghorn — capture") {
				t.Fatalf("code %d stderr %q", code, stderr)
			}
			if got := strings.Contains(stderr, hint); got != c.hint {
				t.Fatalf("hint shown = %v; want %v\n%s", got, c.hint, stderr)
			}
			if !empty(t, home) || !empty(t, data) {
				t.Fatal("bare loghorn wrote files")
			}
		})
	}
}

func TestHelpExit0(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"-help"}, {"help"}} {
		out, _, code := dispatchIn(t, devNull(t), args...)
		if code != 0 || out != topHelp {
			t.Fatalf("%q: code %d stdout %q", args, code, out)
		}
	}
	out, _, code := dispatchIn(t, devNull(t), "help", "run")
	if code != 0 || !strings.Contains(out, "-shutdown-grace") || !strings.Contains(out, "loghorn run") {
		t.Fatalf("help run: code %d stdout %q", code, out)
	}
	for _, name := range []string{"nope", "runs"} {
		_, stderr, code := dispatchIn(t, devNull(t), "help", name)
		if code != 2 || !strings.Contains(stderr, `unknown command or topic "`+name+`"`) || !strings.Contains(stderr, "sql, focus, tests, favorites") {
			t.Fatalf("help %s: code %d stderr %q", name, code, stderr)
		}
	}
}

// TestHelpOnStdout: help that was asked for goes to stdout, whichever way it
// is asked for, and a bad flag gets a one-line pointer on stderr instead of
// the whole help.
func TestHelpOnStdout(t *testing.T) {
	for _, args := range [][]string{{"query", "--help"}, {"query", "-h"}, {"help", "query"}} {
		out, stderr, code := dispatchIn(t, devNull(t), args...)
		if code != 0 || stderr != "" || !strings.HasPrefix(out, "Usage: loghorn query") || !strings.Contains(out, "-max-cell") || !strings.Contains(out, "loghorn help <topic>") {
			t.Fatalf("%q: code %d stdout %q stderr %q", args, code, out, stderr)
		}
	}
	for _, name := range []string{"sql", "focus", "favorites", "incident"} {
		out, stderr, code := dispatchIn(t, devNull(t), "help", name)
		if code != 0 || stderr != "" || !strings.HasPrefix(out, "loghorn help "+name+":") {
			t.Fatalf("help %s: code %d stdout %q stderr %q", name, code, out, stderr)
		}
	}
	out, stderr, code := dispatchIn(t, devNull(t), "query", "-nope")
	want := "flag provided but not defined: -nope\nrun 'loghorn help query' for its flags\n"
	if code != 2 || out != "" || stderr != want {
		t.Fatalf("bad flag: code %d stdout %q stderr %q", code, out, stderr)
	}
	out, stderr, code = dispatchIn(t, devNull(t), "help", "all")
	rule := "\n" + strings.Repeat("─", 72) + "\n\n"
	if code != 0 || stderr != "" || !strings.HasPrefix(out, topHelp+rule) || strings.Contains(out, "```") {
		t.Fatalf("help all: code %d stderr %q", code, stderr)
	}
	for _, name := range helpOrder {
		if !strings.Contains(out, rule+"Usage: loghorn "+name) {
			t.Errorf("help all lacks command %q", name)
		}
	}
	seen := map[string]bool{"help": true}
	for _, name := range helpOrder {
		if _, ok := commands()[name]; !ok || seen[name] {
			t.Errorf("helpOrder: %q is unknown or repeated", name)
		}
		seen[name] = true
	}
	if len(seen) != len(commands()) {
		t.Errorf("helpOrder misses a command: has %d of %d", len(seen), len(commands()))
	}
	if _, stderr, code := dispatchIn(t, devNull(t), "all", "foo"); code != 2 || !strings.Contains(stderr, "all takes no arguments") {
		t.Errorf("all foo: code %d stderr %q", code, stderr)
	}
	for _, tp := range helpTopics {
		if !strings.Contains(out, rule+tp.text) {
			t.Errorf("help all lacks topic %q", tp.name)
		}
	}
	if top, _, _ := dispatchIn(t, devNull(t), "all"); top != out {
		t.Error("'loghorn all' differs from 'loghorn help all'")
	}
	docs, stderr, code := dispatchIn(t, devNull(t), "docs")
	if code != 0 || stderr != "" || !strings.HasPrefix(docs, "# loghorn\n\n```text\n"+topHelp) {
		t.Fatalf("docs: code %d stderr %q", code, stderr)
	}
	for _, name := range helpOrder {
		if !strings.Contains(docs, "\n## loghorn "+name+"\n\n```text\nUsage: loghorn "+name) {
			t.Errorf("docs lacks command %q", name)
		}
	}
	for _, tp := range helpTopics {
		if !strings.Contains(docs, "\n### loghorn help "+tp.name+"\n\n```text\n"+tp.text) {
			t.Errorf("docs lacks topic %q", tp.name)
		}
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"help", "service", "all"}, "Usage: loghorn service"},
		{[]string{"service", "all"}, "Usage: loghorn service"},
		{[]string{"help", "query", "all"}, "Usage: loghorn query"},
		{[]string{"help", "query", "sql", "all"}, "loghorn help sql:"},
		{[]string{"help", "sql", "all"}, "loghorn help sql:"},
		{[]string{"docs", "service"}, "# loghorn service\n\n```text\nUsage: loghorn service"},
		{[]string{"docs", "query"}, "# loghorn query\n\n```text\nUsage: loghorn query"},
		{[]string{"docs", "sql"}, "# loghorn help sql\n\n```text\nloghorn help sql:"},
		{[]string{"docs", "query", "sql"}, "# loghorn help sql\n"},
	} {
		got, stderr, code := dispatchIn(t, devNull(t), c.args...)
		if code != 0 || stderr != "" || !strings.HasPrefix(got, c.want) {
			t.Errorf("%v: code %d stderr %q stdout %.80q", c.args, code, stderr, got)
		}
	}
	if sub, _, _ := dispatchIn(t, devNull(t), "docs", "query"); strings.Count(sub, "\n## loghorn help ") != len(helpTopics) {
		t.Errorf("docs query: want %d topics at ##, got %q", len(helpTopics), sub)
	}
	if sub, _, _ := dispatchIn(t, devNull(t), "help", "query", "all"); !strings.Contains(sub, helpTopics[len(helpTopics)-1].text) {
		t.Error("help query all lacks the topics")
	}
	for _, args := range [][]string{{"help", "nope", "all"}, {"docs", "nope"}} {
		if _, stderr, code := dispatchIn(t, devNull(t), args...); code != 2 || !strings.Contains(stderr, `no help for "nope"`) {
			t.Errorf("%v: code %d stderr %q", args, code, stderr)
		}
	}
	_, stderr, code = dispatchIn(t, devNull(t), "query", "-timeout", "5s", "/?q={}")
	if code != 2 || !strings.Contains(stderr, "apply to -sql only") {
		t.Fatalf("-timeout without -sql: code %d stderr %q", code, stderr)
	}
	// topHelp (and README) name every topic.
	for _, tp := range helpTopics {
		if !strings.Contains(topHelp, tp.name) {
			t.Errorf("topHelp doesn't name topic %q", tp.name)
		}
	}
	// After a bad flag, -h on a new flag set prints the whole help again.
	out, _, code = dispatchIn(t, devNull(t), "status", "-h")
	if code != 0 || !strings.Contains(out, "Flags:") {
		t.Fatalf("status -h: code %d stdout %q", code, out)
	}
}

func TestUnknownCommand(t *testing.T) {
	_, stderr, code := dispatchIn(t, devNull(t), "npm", "test")
	want := `loghorn: unknown command "npm"; to run a command use 'loghorn run -- npm …'`
	if code != 2 || !strings.Contains(stderr, want) {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
}

func TestMigrationMessages(t *testing.T) {
	want := map[string]string{
		"web":            "-web was removed: run 'loghorn serve' for the web view; 'loghorn run' sends to it, and 'loghorn open <log>' shows a finished log",
		"web-port":       "-web-port is now a flag of 'loghorn serve' and 'loghorn open'",
		"otel":           "-otel was removed: 'loghorn run' always points the command's OpenTelemetry SDK at 'loghorn serve'",
		"filter":         "-filter is now a flag of 'loghorn run' and 'loghorn open'",
		"notify":         "-notify is now a flag of 'loghorn run'",
		"notify-max-age": "-notify-max-age is now a flag of 'loghorn run'",
		"notify-reset":   "-notify-reset is now a flag of 'loghorn run'",
		"notify-sound":   "-notify-sound is now a flag of 'loghorn run'",
		"shutdown-grace": "-shutdown-grace is now a flag of 'loghorn run'",
		"exclusive":      "-exclusive was removed: 'loghorn run' no longer writes a log file in the current directory",
		"historical":     "-historical was removed: 'loghorn serve' shows the stored days; 'loghorn open <file>' reads one",
		"gh-job":         "-gh-job is now a flag of 'loghorn open'",
		"gh-run":         "-gh-run is now a flag of 'loghorn open'",
		"config":         "-config is now a command: 'loghorn config'",
		"url":            "-url was removed: 'loghorn query <url>' takes the URL",
		"o":              "-o is now a flag of 'loghorn query'",
		"format":         "-format is now a flag of 'loghorn query'",
		"limit":          "-limit is now a flag of 'loghorn query'",
		"to-sql":         "-to-sql is now a flag of 'loghorn query'",
		"instances":      "-instances was removed: 'loghorn status' shows the running serve",
		"scrollback":     "-scrollback was removed along with the terminal UI",
		"theme":          "-theme was removed along with the terminal UI",
	}
	for name, msg := range want {
		for _, arg := range []string{"-" + name, "--" + name, "-" + name + "=x"} {
			_, stderr, code := dispatchIn(t, devNull(t), arg, "--", "true")
			if code != 2 || stderr != "loghorn: "+msg+"\n" {
				t.Fatalf("%s: code %d stderr %q; want %q", arg, code, stderr, msg)
			}
		}
	}
	_, stderr, code := dispatchIn(t, devNull(t), "-bogus")
	if code != 2 || !strings.Contains(stderr, "unknown flag -bogus") {
		t.Fatalf("-bogus: code %d stderr %q", code, stderr)
	}
}

func TestParseInterspersed(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	o := fs.String("o", "", "")
	pos, err := parseInterspersed(fs, []string{"URL", "-o", "f.csv"})
	if err != nil || len(pos) != 1 || pos[0] != "URL" || *o != "f.csv" {
		t.Fatalf("pos %q o %q err %v", pos, *o, err)
	}
	fs = flag.NewFlagSet("t", flag.ContinueOnError)
	o = fs.String("o", "", "")
	pos, err = parseInterspersed(fs, []string{"-o", "f", "--", "-x", "y"})
	if err != nil || strings.Join(pos, " ") != "-x y" || *o != "f" {
		t.Fatalf("pos %q o %q err %v", pos, *o, err)
	}
}

func TestReadmeUsageMatchesHelp(t *testing.T) {
	b, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")) // a Windows checkout has CRLF
	m := regexp.MustCompile("(?s)<!-- loghorn help -->\n```\n(.*?)```\n<!-- /loghorn help -->").FindSubmatch(b)
	if m == nil {
		t.Fatal("README has no <!-- loghorn help --> block")
	}
	if string(m[1]) != topHelp {
		t.Fatalf("README usage block differs from topHelp:\n%s\n---\n%s", m[1], topHelp)
	}
}
