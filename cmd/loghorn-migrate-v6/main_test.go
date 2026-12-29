package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore/duckstoretest"
	"github.com/jimbeveridge/loghorn/internal/logfile"
)

func runCmd(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestMigrateAndCheck(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	conf := filepath.Join(home, ".config", "loghorn", "config.toml")
	if err := os.MkdirAll(filepath.Dir(conf), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte("[input]\nseverity = \"string\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "data")
	at := time.Date(2025, 11, 23, 10, 0, 0, 0, time.UTC)
	row := duckstoretest.V5Row{ID: 20415<<32 + 1, Time: at, Source: "log", App: "shop", Severity: "DEFAULT",
		Raw:        `{"timestamp":"2025-11-23T10:00:00Z","severity":"WARN","message":"slow"}`,
		Attributes: `{"message":"slow","severity":"DEFAULT","timestamp":"2025-11-23T10:00:00Z"}`}
	if err := duckstoretest.WriteV5(dir, []duckstoretest.V5Row{row}, nil); err != nil {
		t.Fatal(err)
	}
	before := filepath.Join(t.TempDir(), "before")
	if err := os.CopyFS(before, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}

	unlock, err := logfile.LockDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runCmd(t, "-dir", dir); code != 1 || stderr == "" {
		t.Errorf("with the folder locked: exit %d, %q", code, stderr)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := runCmd(t, "-check", "-before", before, "-after", dir); code != 1 || !strings.Contains(out, "not 6") {
		t.Errorf("check before the migration: exit %d, %s", code, out)
	}
	for range 2 { // the second finds nothing to do
		code, out, stderr := runCmd(t, "-dir", dir)
		if code != 0 || !strings.Contains(out, `severity "string"`) {
			t.Fatalf("exit %d\n%s%s", code, out, stderr)
		}
	}
	code, out, stderr := runCmd(t, "-check", "-before", before, "-after", dir)
	if code != 0 || !strings.Contains(out, "Every check passed.") {
		t.Errorf("check: exit %d\n%s%s", code, out, stderr)
	}
}

func TestUsage(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "none")
	for _, c := range []struct {
		args []string
		code int
	}{
		{nil, 2}, {[]string{"-check"}, 2}, {[]string{"-check", "-before", "a"}, 2}, {[]string{"-dir", "a", "-after", "b"}, 2},
		{[]string{"-check", "-dir", "a", "-before", "a", "-after", "b"}, 2}, {[]string{"-dir", missing}, 1},
	} {
		if code, _, stderr := runCmd(t, c.args...); code != c.code || stderr == "" {
			t.Errorf("%v: exit %d, want %d; %q", c.args, code, c.code, stderr)
		}
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("created the folder")
	}
}
