package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/browser"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/store"
)

const uiUsage = `Usage: loghorn ui [-print] [-tests]

Open the running serve's web explorer in your default browser. -print only
prints its URL. Exits 1 when serve isn't running; it never starts serve.

Inside a git repo it opens the page on that checkout: its app, its environment
and its branch. With nothing from the checkout yet, it opens on all branches of
the app that its records will most likely reach; one that sends under a new
name (a new worktree's first run) needs ui again once its records arrive. An app
that sends no branch opens on all branches too.

-tests opens the page in test mode: the test processes' records (see
'loghorn help tests').
`

// openBrowser is browser.Open, replaceable in tests.
var openBrowser = browser.Open

func cmdUI(args []string, env cliEnv) int {
	fs := newFlagSet("ui", uiUsage, env)
	printOnly := fs.Bool("print", false, "print the URL instead of opening it")
	tests := fs.Bool("tests", false, "open the page in test mode (see 'loghorn help tests')")
	pos, code, ok := parseCmd(fs, args, true)
	if !ok {
		return code
	}
	if len(pos) > 0 {
		return usageError(env, "ui takes no arguments")
	}
	cwd, _ := os.Getwd()
	return runUI(*printOnly, *tests, env, cwd)
}

// runUI opens (or prints) the page for serve's socket, in test mode when
// tests is set. cwd is where the command ran; "" skips the repo lookup.
func runUI(printOnly, tests bool, env cliEnv, cwd string) int {
	path := sock.DefaultPath()
	sess, err := sock.Probe(path)
	if err != nil {
		if errors.Is(err, sock.ErrNotRunning) {
			fmt.Fprintln(env.stderr, "loghorn: "+downMessage(path))
		} else {
			fmt.Fprintf(env.stderr, "loghorn: serve on %s: %v\n", path, err)
		}
		return 1
	}
	u := sess.WebURL()
	located := false
	if cwd != "" {
		l, _, inGit, err := repoFocus(sock.Client(path), "http://loghorn", sess, cwd, tests)
		switch {
		case err != nil:
			fmt.Fprintf(env.stderr, "loghorn: can't place %s on its checkout (%v); opening the page without a focus\n", cwd, err)
		case inGit:
			u += strings.TrimPrefix(l.URL, "/")
			located = true
			if l.Step == store.StepNone {
				if sess.Temp {
					fmt.Fprintf(env.stderr, "loghorn: this checkout isn't in the import; opening %s\n", l.App)
				} else {
					fmt.Fprintf(env.stderr, "loghorn: nothing from this checkout yet; opening %s on all branches (run ui again if its records arrive under another app)\n", l.App)
				}
			}
		}
	}
	// The located URL carries the mode; without one, only the mode.
	if tests && !located {
		u += "?mode=tests"
	}
	if printOnly {
		fmt.Fprintln(env.stdout, u)
		return 0
	}
	fmt.Fprintln(env.stderr, "loghorn: opening", u)
	if err := openBrowser(u); err != nil {
		fmt.Fprintf(env.stderr, "loghorn: can't open a browser (%v); open %s yourself\n", err, u)
		return 1
	}
	return 0
}
