// Command loghorn-ci is 'loghorn collect' alone, built without cgo or DuckDB
// so that CI can build and download it for any runner.
//
// Its guide, with a checklist for adding it to a GitHub workflow, is
// loghorn-ci/README.md, in the GitHub action's folder:
// https://github.com/jimbeveridge/loghorn/blob/main/loghorn-ci/README.md
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/jimbeveridge/loghorn/internal/collect"
)

const usage = `loghorn-ci — run a command and save its OpenTelemetry data to files, for CI

Usage: loghorn-ci collect -output-dir DIR [flags] [--] <command> [args...]
       loghorn-ci help

Run 'loghorn-ci collect -h' for what it writes and its flags.

Guide, and a checklist for adding it to a GitHub workflow:
https://github.com/jimbeveridge/loghorn/blob/main/loghorn-ci/README.md
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// run is main with its streams given; it returns the exit status. The
// command that collect runs has the process's own streams.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	case "collect":
		return runCollect(args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "loghorn: unknown command %q; run 'loghorn-ci help'\n", args[0])
	return 2
}

// runCollect parses and reports as 'loghorn collect' does.
func runCollect(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("loghorn-ci collect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {} // help and the pointer to it are printed below
	o := collect.Options{Prog: "loghorn-ci", Stderr: stderr}
	collect.Flags(fs, &o)
	switch err := fs.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stdout, collect.Usage(o.Prog), "\nFlags:\n")
		fs.SetOutput(stdout)
		fs.PrintDefaults()
		return 0
	case err != nil: // the flag package has said why
		fmt.Fprintln(stderr, "run 'loghorn-ci collect -h' for its flags")
		return 2
	}
	o.Args = fs.Args()
	if err := o.Check(); err != nil {
		fmt.Fprintf(stderr, "loghorn: %v\n", err)
		return 2
	}
	return collect.Run(o)
}
