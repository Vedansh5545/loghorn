package main

import (
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/crash"
	"github.com/jimbeveridge/loghorn/internal/datadir"
	"github.com/jimbeveridge/loghorn/internal/sock"
)

const bugUsage = `Usage: loghorn bug [-print] [-data dir]

Open a new loghorn issue on GitHub in your browser, filled in with loghorn's
version, your OS and, when serve has crashed, the newest crash's stack.
Nothing is sent: you review the issue and submit it yourself. The stack is
function names and file:line only; a panic's own message, which can hold your
data, is left out (the full output stays in the data folder's crash/).
`

// issuesURL is where 'loghorn bug' opens a new issue.
const issuesURL = "https://github.com/jimbeveridge/loghorn/issues/new"

// maxIssueURL keeps the prefilled URL under what GitHub and browsers accept
// (GitHub refuses one past about 8 KB).
const maxIssueURL = 7000

func cmdBug(args []string, env cliEnv) int {
	fs := newFlagSet("bug", bugUsage, env)
	printOnly := fs.Bool("print", false, "print the issue's text and its URL; open nothing")
	data := fs.String("data", "", "data folder whose crashes to read (default: running serve's, else $"+datadir.EnvVar+", else the per-user folder)")
	pos, code, ok := parseCmd(fs, args, true)
	if !ok {
		return code
	}
	if len(pos) > 0 {
		return usageError(env, "bug takes no arguments")
	}
	dir := *data
	if dir == "" {
		// serve's own folder when it runs (a service may have been
		// installed with another -data), as 'loghorn status' reports it.
		if sess, err := sock.Probe(sock.DefaultPath()); err == nil && !sess.Temp && sess.DataDir != "" {
			dir = sess.DataDir
		}
	}
	if dir == "" {
		var err error
		if dir, err = datadir.Dir(); err != nil {
			fmt.Fprintln(env.stderr, "loghorn:", err)
			return 1
		}
	}

	var crashed *crashInfo
	r, found, err := crash.Latest(dir)
	if err != nil {
		fmt.Fprintln(env.stderr, "loghorn: reading crashes:", err)
	}
	if found {
		raw, err := os.ReadFile(r.Path)
		if err != nil {
			fmt.Fprintln(env.stderr, "loghorn: reading crash:", err)
		} else {
			crashed = &crashInfo{at: r.Time, path: r.Path, summary: crash.Summarize(raw)}
		}
	}

	title, body, u := bugIssue(version(), crashed)
	if *printOnly {
		fmt.Fprintf(env.stdout, "%s\n\n%s\n%s\n", title, body, u)
		return 0
	}
	if crashed != nil {
		fmt.Fprintf(env.stdout, "Including serve's crash of %s. Its full output, which stays on this machine, is %s\n",
			crashed.at.Local().Format("2006-01-02 15:04"), crashed.path)
	}
	fmt.Fprintln(env.stdout, "Opening a new issue in your browser: nothing is sent until you submit it.")
	if err := openBrowser(u); err != nil {
		fmt.Fprintf(env.stderr, "loghorn: can't open a browser (%v); open this yourself:\n%s\n", err, u)
		return 1
	}
	return 0
}

// crashInfo is the crash a bug report carries.
type crashInfo struct {
	at      time.Time
	path    string
	summary crash.Summary
}

// bugIssue returns a new issue's title, Markdown body and prefilled URL.
// A stack too long for a URL loses frames from the bottom.
func bugIssue(ver string, c *crashInfo) (title, body, u string) {
	if c != nil {
		title = "serve crashed"
		if c.summary.Headline != "" {
			title += ": " + c.summary.Headline
		}
	}
	n := 0
	if c != nil {
		n = len(c.summary.Frames)
	}
	for {
		body = bugBody(ver, c, n)
		u = issueURL(title, body)
		if len(u) <= maxIssueURL || n == 0 {
			return title, body, u
		}
		n--
	}
}

// bugBody is the issue's body with the crash's first n frames.
func bugBody(ver string, c *crashInfo, n int) string {
	var b strings.Builder
	b.WriteString("### What happened?\n\n<!-- What were you doing, and what went wrong? -->\n\n")
	fmt.Fprintf(&b, "### Environment\n\n- loghorn: %s\n- OS: %s/%s\n- Go: %s\n",
		ver, runtime.GOOS, runtime.GOARCH, runtime.Version())
	if c == nil {
		return b.String()
	}
	s := c.summary
	if n < len(s.Frames) {
		s.More += len(s.Frames) - n
		s.Frames = s.Frames[:n]
	}
	fmt.Fprintf(&b, "\n### Crash (%s)\n\n", c.at.UTC().Format("2006-01-02 15:04 UTC"))
	if s.Withheld {
		b.WriteString("The panic's message was left out, as it can hold your data. Add it if it's safe to share.\n\n")
	}
	b.WriteString("```\n" + s.String() + "```\n")
	return b.String()
}

// issueURL is the new-issue URL prefilled with title and body.
func issueURL(title, body string) string {
	q := url.Values{}
	if title != "" {
		q.Set("title", title)
	}
	q.Set("body", body)
	return issuesURL + "?" + q.Encode()
}
