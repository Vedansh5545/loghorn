// Command loghorn-migrate-v6 converts one data folder from schema 5 to
// schema 6, once, and compares the result with a copy made before.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/logfile"
	"github.com/jimbeveridge/loghorn/internal/svcconf"
)

const usage = `usage: loghorn-migrate-v6 -dir DIR
       loghorn-migrate-v6 -check -before DIR -after DIR

The first form converts the records in a data folder to schema 6. Stop
loghorn serve and copy the folder first. The second compares that copy with
the converted folder and changes neither.

`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("loghorn-migrate-v6", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage); fs.PrintDefaults() }
	dir := fs.String("dir", "", "the data `folder` to convert")
	check := fs.Bool("check", false, "compare two folders instead")
	before := fs.String("before", "", "the `folder` as it was (with -check)")
	after := fs.String("after", "", "the converted `folder` (with -check)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *check != (*before != "") || *check != (*after != "") || *check == (*dir != "") || fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	if *check {
		ok, err := duckstore.CheckV6(*before, *after, stdout)
		if err != nil {
			fmt.Fprintln(stderr, "loghorn-migrate-v6:", err)
		}
		if err != nil || !ok {
			return 1
		}
		return 0
	}
	if err := migrate(*dir, stdout, stderr); err != nil {
		fmt.Fprintln(stderr, "loghorn-migrate-v6:", err)
		return 1
	}
	return 0
}

// migrate converts dir under its lock, then opens it as serve does and
// rebuilds the run index.
func migrate(dir string, stdout, stderr io.Writer) (err error) {
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, duckstore.FileName)); err != nil {
		return err
	}
	cfg, path, err := config.LoadUser()
	if err != nil {
		return err
	}
	if path == "" {
		path = "no config file"
	}
	fmt.Fprintf(stdout, "loghorn: [input] of %s: format %q, field-naming %q, severity %q\n",
		path, cfg.Input.Format, cfg.Input.FieldNaming, cfg.Input.Severity)
	unlock, err := logfile.LockDir(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	warn := func(m string) { fmt.Fprintln(stderr, m) }
	if err := duckstore.Migrate(cfg.Input, warn, duckstore.MigrateOptions{Dir: dir, Progress: stdout}); err != nil {
		return err
	}
	base, err := svcconf.BaseFromEnv()
	if err != nil {
		return err
	}
	runAttrs, errs := svcconf.RunAttributes(base)
	for _, err := range errs {
		warn(err.Error())
	}
	e, err := duckstore.OpenFiles(cfg.Input, warn, duckstore.FileOptions{Dir: dir, NoMerge: true, RunAttrs: runAttrs})
	if err != nil {
		return err
	}
	if err := errors.Join(e.EnsureInstances(stdout), e.Close()); err != nil {
		return fmt.Errorf("the records are converted, but rebuilding the run index failed (loghorn serve tries again): %w", err)
	}
	return nil
}
