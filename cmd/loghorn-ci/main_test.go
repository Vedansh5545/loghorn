package main

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

func TestLoghornCIUsage(t *testing.T) {
	const flags, top = "-output-dir DIR", "Usage: loghorn-ci collect"
	for _, c := range []struct {
		args           []string
		code           int
		stdout, stderr string // each contained; "" means that stream is empty
	}{
		{args: nil, code: 2, stderr: top},
		{args: []string{"help"}, stdout: top},
		{args: []string{"help"}, stdout: "/loghorn-ci/README.md\n"},
		{args: []string{"-h"}, stdout: top},
		{args: []string{"--help"}, stdout: top},
		{args: []string{"serve"}, code: 2, stderr: `unknown command "serve"`},
		{args: []string{"collect", "-h"}, stdout: flags},
		{args: []string{"collect", "-h"}, stdout: "-grpc"},
		{args: []string{"collect", "--", "true"}, code: 2, stderr: "loghorn: -output-dir is required: the directory to write the files to\n"},
		{args: []string{"collect", "-output-dir", "out"}, code: 2, stderr: "loghorn: collect needs a command: loghorn-ci collect -output-dir DIR -- <command>\n"},
		{args: []string{"collect", "-nope"}, code: 2, stderr: "flag provided but not defined: -nope\nrun 'loghorn-ci collect -h' for its flags\n"},
	} {
		var out, errb bytes.Buffer
		code := run(c.args, &out, &errb)
		has := func(got, want string) bool { return (want == "") == (got == "") && strings.Contains(got, want) }
		if code != c.code || !has(out.String(), c.stdout) || !has(errb.String(), c.stderr) {
			t.Errorf("%q: code %d stdout %q stderr %q", c.args, code, out.String(), errb.String())
		}
	}
}

// The build for CI must stay free of DuckDB, and so of cgo.
func TestNoDuckDB(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if strings.Contains(dep, "duckdb") || strings.HasSuffix(dep, "/internal/wrap") || strings.HasSuffix(dep, "/internal/recorder") {
			t.Errorf("loghorn-ci depends on %s", dep)
		}
	}
}
