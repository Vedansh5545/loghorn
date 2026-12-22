package runner

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func sh(t *testing.T, script string, o Options) *Child {
	t.Helper()
	c, err := StartChild([]string{"sh", "-c", script}, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return string(b)
}

func wait(t *testing.T, c *Child) {
	t.Helper()
	select {
	case <-c.Exited():
	case <-time.After(10 * time.Second):
		t.Fatal("child did not exit")
	}
}

func TestPipesKeepStreamsSeparate(t *testing.T) {
	c := sh(t, "echo out; echo err >&2", Options{})
	if got := readAll(t, c.Stdout()); got != "out\n" {
		t.Errorf("stdout = %q", got)
	}
	if got := readAll(t, c.Stderr()); got != "err\n" {
		t.Errorf("stderr = %q", got)
	}
}

func TestPipesAreNotATerminal(t *testing.T) {
	c := sh(t, "test -t 1 || echo notty1; test -t 2 || echo notty2 >&2", Options{})
	if got := readAll(t, c.Stdout()); got != "notty1\n" {
		t.Errorf("stdout = %q", got)
	}
	if got := readAll(t, c.Stderr()); got != "notty2\n" {
		t.Errorf("stderr = %q", got)
	}
}

func TestStdinPassedDirectly(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	pw.WriteString("abc\n")
	pw.Close()
	c := sh(t, "read x; echo got-$x", Options{Stdin: pr})
	if got := readAll(t, c.Stdout()); got != "got-abc\n" {
		t.Errorf("stdout = %q", got)
	}
}

func TestEnvPassed(t *testing.T) {
	c := sh(t, "echo $LH_X", Options{Env: append(os.Environ(), "LH_X=1")})
	if got := readAll(t, c.Stdout()); got != "1\n" {
		t.Errorf("stdout = %q", got)
	}
}

func TestInheritPassesStreams(t *testing.T) {
	swap := func(std **os.File, name string) string {
		f, err := os.Create(filepath.Join(t.TempDir(), name))
		if err != nil {
			t.Fatal(err)
		}
		old := *std
		*std = f
		t.Cleanup(func() { *std = old; f.Close() })
		return f.Name()
	}
	out, errOut := swap(&os.Stdout, "out"), swap(&os.Stderr, "err")
	c := sh(t, "echo out; echo err >&2; exit 3", Options{Inherit: true})
	if c.Stdout() != nil || c.Stderr() != nil {
		t.Error("Stdout and Stderr should be nil")
	}
	wait(t, c)
	if c.ExitStatus() != 3 {
		t.Errorf("status = %d, want 3", c.ExitStatus())
	}
	for path, want := range map[string]string{out: "out\n", errOut: "err\n"} {
		if b, err := os.ReadFile(path); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", filepath.Base(path), b, err, want)
		}
	}
}

func TestExitStatus(t *testing.T) {
	for script, want := range map[string]int{"exit 3": 3, "kill -KILL $$": 137, "kill -TERM $$": 143, "exit 0": 0} {
		if runtime.GOOS == "windows" && want > 128 {
			continue // 128+signal is a Unix exit status
		}
		c := sh(t, script, Options{})
		wait(t, c)
		if got := c.ExitStatus(); got != want {
			t.Errorf("%q: status %d, want %d", script, got, want)
		}
	}
}

func TestStartChildMissingBinary(t *testing.T) {
	_, err := StartChild([]string{"no-such-binary-xyz"}, Options{})
	if !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	if _, err := StartChild(nil, Options{}); err == nil {
		t.Error("nil argv: want error")
	}
}
