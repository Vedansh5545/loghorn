package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// cliEnv is what a command reads and writes, injectable for tests.
type cliEnv struct {
	stdin          *os.File
	stdout, stderr io.Writer
}

func stdEnv() cliEnv { return cliEnv{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr} }

// topHelp is bare loghorn's and `loghorn help`'s text. README.md carries a
// copy between <!-- loghorn help --> markers; a test keeps them equal.
const topHelp = `loghorn — capture, store and query the logs and traces of local apps

Usage: loghorn <command> [flags] [args]

Store
  serve            run the store: receive OTLP, serve the web explorer
  service install  run serve in the background from login; uninstall removes it

Capture
  run -- <cmd>     run a command, passing its output through, and record it
  collect -- <cmd> run a command and save its OpenTelemetry data to files, for CI
  import <log>     store a finished log: a file, or GitHub Actions runs or jobs

Read
  ui               open the web explorer in your browser
  mcp              let an AI client (Claude Code, Codex) show views in it
  here             show the focus ui and query use in this directory
  query <url>      print a web view's data as TSV, CSV, Markdown, JSON, ...
  status           show serve's state, its data folder and the OTEL env
  config           show the config file in effect
  docs             print all of the help as Markdown

Report
  bug              open a GitHub issue with your version and serve's last crash

Shortcuts: 'loghorn -- <cmd>' is 'loghorn run'; 'loghorn <url>' is 'loghorn query'.
Run 'loghorn help <command>' for its flags. query's help also lists its
topics (sql, views, favorites, incident: 'loghorn help query sql'). Topics several
commands share: 'loghorn help focus', 'loghorn help tests'. 'loghorn help all'
prints everything; 'loghorn help <command> all', one command and its topics.
`

// pipeHint follows the help when bare loghorn has input waiting on stdin,
// which earlier versions recorded.
const pipeHint = "to record piped input use 'loghorn run'; to store a file use 'loghorn import'\n"

// commands maps each command to its entry point. Each parses its own flags
// and returns the process's exit status.
func commands() map[string]func(args []string, env cliEnv) int {
	return map[string]func([]string, cliEnv) int{
		"serve":   cmdServe,
		"run":     cmdRun,
		"collect": cmdCollect,
		"import":  cmdImport,
		"query":   cmdQuery,
		"status":  cmdStatus,
		"ui":      cmdUI,
		"here":    cmdHere,
		"mcp":     cmdMCP,
		"config":  cmdConfig,
		"bug":     cmdBug,
		"service": cmdService,
		"docs":    cmdDocs,
		"help":    cmdHelp,
	}
}

// dispatch routes the arguments after the program name to a command.
func dispatch(args []string, env cliEnv) int {
	if len(args) == 0 {
		fmt.Fprint(env.stderr, topHelp)
		if stdinHasInput(env.stdin) {
			fmt.Fprint(env.stderr, "\n"+pipeHint)
		}
		return 2
	}
	first := args[0]
	switch {
	case first == "--":
		return cmdRun(args, env)
	case isQueryURL(first):
		return cmdQuery(args, env)
	case first == "all":
		if len(args) > 1 {
			return usageError(env, "all takes no arguments; for a command's part run 'loghorn help <command> all'")
		}
		return printHelp(nil, false, env)
	case first == "-h" || first == "-help" || first == "--help":
		fmt.Fprint(env.stdout, topHelp)
		return 0
	}
	if run, ok := commands()[first]; ok {
		return run(args[1:], env)
	}
	if strings.HasPrefix(first, "-") {
		name := strings.TrimLeft(first, "-")
		name, _, _ = strings.Cut(name, "=")
		if msg, ok := migrationMessage(name); ok {
			fmt.Fprintln(env.stderr, "loghorn: "+msg)
			return 2
		}
		fmt.Fprintf(env.stderr, "loghorn: unknown flag %s; run 'loghorn help' for the commands\n", first)
		return 2
	}
	fmt.Fprintf(env.stderr, "loghorn: unknown command %q; to run a command use 'loghorn run -- %s …'\n", first, first)
	return 2
}

// stdinHasInput reports whether stdin is a pipe, socket or regular file:
// input someone might have expected bare loghorn to record.
func stdinHasInput(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice == 0 && (fi.Mode().IsRegular() || fi.Mode()&(os.ModeNamedPipe|os.ModeSocket) != 0)
}

// cmdHelp prints the top help, a command's help or a topic (helpTopics:
// 'help query sql', 'help focus'), all on stdout; a last argument "all"
// prints the part of the tree it names as text (printHelp).
func cmdHelp(args []string, env cliEnv) int {
	if len(args) == 0 {
		fmt.Fprint(env.stdout, topHelp)
		return 0
	}
	if args[len(args)-1] == "all" {
		return printHelp(args[:len(args)-1], false, env)
	}
	n, ok := findHelp(args)
	if !ok {
		return noHelp(args, env)
	}
	fmt.Fprint(env.stdout, n.text())
	return 0
}

func commandNames() string {
	var names []string
	for n := range commands() {
		if n != "help" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// migrations names where each removed top-level flag went.
var migrations = map[string]string{
	"web":            "-web was removed: run 'loghorn serve' for the web view; 'loghorn run' sends to it, and 'loghorn import -temp -serve <log>' shows a finished log without storing it",
	"web-port":       "-web-port is now a flag of 'loghorn serve' and 'loghorn import -temp'",
	"otel":           "-otel was removed: 'loghorn run' always points the command's OpenTelemetry SDK at 'loghorn serve'",
	"filter":         "-filter is now a flag of 'loghorn run'",
	"notify":         "-notify is now a flag of 'loghorn run'",
	"notify-max-age": "-notify-max-age is now a flag of 'loghorn run'",
	"notify-reset":   "-notify-reset is now a flag of 'loghorn run'",
	"notify-sound":   "-notify-sound is now a flag of 'loghorn run'",
	"shutdown-grace": "-shutdown-grace is now a flag of 'loghorn run'",
	"exclusive":      "-exclusive was removed: 'loghorn run' no longer writes a log file in the current directory",
	"historical":     "-historical was removed: 'loghorn serve' shows the stored days; 'loghorn import <file>' stores one",
	"gh-job":         "-gh-job is now a flag of 'loghorn import'",
	"gh-run":         "-gh-run is now a flag of 'loghorn import'",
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

func migrationMessage(name string) (string, bool) {
	m, ok := migrations[name]
	return m, ok
}

// newFlagSet returns a command's flag set. usage is the synopsis line(s) and
// a sentence on what the command does; the flags follow it in -h.
//
// Help that was asked for (-h, -help, --help) goes to stdout, so it pages
// and pipes. A bad flag is an error: the flag package's message goes to
// stderr with a one-line pointer to the help, not the whole help.
func newFlagSet(name, usage string, env cliEnv) *flag.FlagSet {
	fs := flag.NewFlagSet("loghorn "+name, flag.ContinueOnError)
	errOut := &flagErrors{w: env.stderr}
	fs.SetOutput(errOut)
	fs.Usage = func() {
		if errOut.wrote {
			// The flag package wrote why the flags failed just before.
			errOut.wrote = false
			fmt.Fprintf(env.stderr, "run 'loghorn help %s' for its flags\n", name)
			return
		}
		fs.SetOutput(env.stdout)
		defer fs.SetOutput(errOut)
		fmt.Fprint(env.stdout, usage)
		if !strings.HasSuffix(usage, "\n") {
			fmt.Fprintln(env.stdout)
		}
		hasFlags := false
		fs.VisitAll(func(*flag.Flag) { hasFlags = true })
		if hasFlags { // a command with none (config, docs) ends at its text
			fmt.Fprintln(env.stdout, "\nFlags:")
			fs.PrintDefaults()
		}
	}
	return fs
}

// flagErrors is a flag set's output between helps: it passes the flag
// package's error messages on and notes that one was written, which is how
// Usage tells a bad flag from -h.
type flagErrors struct {
	w     io.Writer
	wrote bool
}

func (f *flagErrors) Write(p []byte) (int, error) {
	f.wrote = true
	return f.w.Write(p)
}

// parseCmd parses a command's flags: interspersed with its arguments, or (for
// run, whose arguments are a command line) only before the first argument.
// ok is false when the command must return code: 0 after -h, 2 after a bad
// flag (the flag package has already printed why).
func parseCmd(fs *flag.FlagSet, args []string, interspersed bool) (pos []string, code int, ok bool) {
	var err error
	if interspersed {
		pos, err = parseInterspersed(fs, args)
	} else {
		err = fs.Parse(args)
		pos = fs.Args()
	}
	switch {
	case errors.Is(err, flag.ErrHelp):
		return nil, 0, false
	case err != nil:
		return nil, 2, false
	}
	return pos, 0, true
}

// parseInterspersed parses flags wherever they appear among the arguments
// and returns the arguments that aren't flags, in order. A "--" ends the
// flags: everything after it is an argument.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		consumed := len(args) - len(rest)
		if consumed > 0 && args[consumed-1] == "--" {
			return append(pos, rest...), nil
		}
		if len(rest) == 0 {
			return pos, nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

// usageError prints a command's usage error and returns 2.
func usageError(env cliEnv, format string, a ...any) int {
	fmt.Fprintf(env.stderr, "loghorn: "+format+"\n", a...)
	return 2
}
