package crash

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// helperEnv makes the test binary a child that watches a data folder and
// then crashes the way its value says.
const helperEnv = "LOGHORN_CRASH_HELPER"

func TestMain(m *testing.M) {
	if how := os.Getenv(helperEnv); how != "" {
		crashNow(how, os.Getenv("LOGHORN_CRASH_DIR"))
		return
	}
	os.Exit(m.Run())
}

const secret = "/Users/someone/private/app.log SELECT * FROM customers"

func crashNow(how, dir string) {
	if _, _, err := Watch(dir); err != nil {
		os.Stderr.WriteString(err.Error())
		os.Exit(3)
	}
	switch how {
	case "panic":
		panicWithSecret()
	case "nil":
		var m map[string]*int
		println(*m["x"]) // nil pointer dereference: a runtime error
	case "printing":
		panic(panickyErr{})
	case "fatal":
		// Not a deadlock: the runtime doesn't detect one on every platform,
		// and the child would hang.
		var mu sync.Mutex
		mu.Unlock() // fatal error: sync: unlock of unlocked mutex
	case "clean":
		w, _, _ := Watch(dir) // a second Watch replaces the first's file
		w.Stop()
		os.Exit(0)
	}
}

//go:noinline
func panicWithSecret() { panic(secret) }

// panickyErr's Error panics while the runtime prints it, and the runtime
// then throws a fatal error that carries this second panic's value.
type panickyErr struct{}

func (panickyErr) Error() string { panic(secret) }

// crashChild runs the test binary as a child that crashes, and returns its
// data folder.
func crashChild(t *testing.T, how string) string {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), helperEnv+"="+how, "LOGHORN_CRASH_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("child %s still ran after a minute:\n%s", how, out)
	}
	if how == "clean" {
		if err != nil {
			t.Fatalf("clean child: %v\n%s", err, out)
		}
	} else if err == nil {
		t.Fatalf("child %s didn't crash:\n%s", how, out)
	}
	return dir
}

func TestWatchKeepsAPanicAndHidesItsMessage(t *testing.T) {
	dir := crashChild(t, "panic")

	r, ok, err := Latest(dir)
	if err != nil || !ok {
		t.Fatalf("Latest before restart: %v %v", ok, err)
	}
	if !strings.HasPrefix(filepath.Base(r.Path), runningPrefix) {
		t.Errorf("before a restart the crash is the running file; got %s", r.Path)
	}

	w, found, err := Watch(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	if len(found) != 1 || !strings.HasPrefix(filepath.Base(found[0].Path), reportPrefix) {
		t.Fatalf("found %+v, want one kept report", found)
	}
	raw, err := os.ReadFile(found[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), secret) {
		t.Fatalf("the kept file should hold the full output; got:\n%s", raw)
	}

	s := Summarize(raw)
	text := s.String()
	if s.Headline != "panic" || !s.Withheld {
		t.Errorf("headline %q withheld %v", s.Headline, s.Withheld)
	}
	for _, leak := range []string{"someone", "customers", "/Users", "0x", "goroutine 1"} {
		if strings.Contains(text, leak) {
			t.Errorf("summary leaks %q:\n%s", leak, text)
		}
	}
	if !strings.Contains(text, "crash.panicWithSecret\n\tcrash_test.go:") {
		t.Errorf("summary lacks the panicking frame:\n%s", text)
	}

	// The kept report is what Latest finds now.
	if r, ok, _ := Latest(dir); !ok || r.Path != found[0].Path {
		t.Errorf("Latest after restart = %+v %v, want %s", r, ok, found[0].Path)
	}
}

func TestSummaryKeepsARuntimeError(t *testing.T) {
	dir := crashChild(t, "nil")
	r, ok, err := Latest(dir)
	if err != nil || !ok {
		t.Fatalf("Latest: %v %v", ok, err)
	}
	raw, _ := os.ReadFile(r.Path)
	s := Summarize(raw)
	if s.Headline != "panic: runtime error: invalid memory address or nil pointer dereference" || s.Withheld {
		t.Errorf("headline %q withheld %v", s.Headline, s.Withheld)
	}
	signal := "SIGSEGV"
	if runtime.GOOS == "windows" {
		signal = "" // it prints an exception code: [signal 0xc0000005 …]
	}
	if s.Signal != signal {
		t.Errorf("signal %q, want %q", s.Signal, signal)
	}
	if len(s.Frames) == 0 || !strings.Contains(s.String(), "crash.crashNow") {
		t.Errorf("frames:\n%s", s)
	}
}

func TestCleanStopLeavesNothing(t *testing.T) {
	dir := crashChild(t, "clean")
	if _, ok, _ := Latest(dir); ok {
		t.Error("a clean stop left a crash")
	}
	// The first Watch's file was replaced, not removed: it is empty, and the
	// next Watch deletes it.
	w, found, err := Watch(dir)
	if err != nil {
		t.Fatal(err)
	}
	w.Stop()
	if len(found) != 0 {
		t.Errorf("found %+v", found)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, Dir))
	if len(entries) != 0 {
		t.Errorf("crash folder holds %d files after a clean stop", len(entries))
	}
}

func TestWatchKeepsTheNewestReports(t *testing.T) {
	data := t.TempDir()
	dir := filepath.Join(data, Dir)
	os.MkdirAll(dir, 0o700)
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := range keep + 2 {
		p := filepath.Join(dir, reportPrefix+string(rune('a'+i))+reportSuffix)
		os.WriteFile(p, []byte("panic: x\n"), 0o600)
		os.Chtimes(p, base.Add(time.Duration(i)*time.Hour), base.Add(time.Duration(i)*time.Hour))
	}
	w, _, err := Watch(data)
	if err != nil {
		t.Fatal(err)
	}
	w.Stop()
	left, _ := list(dir, false)
	if len(left) != keep {
		t.Fatalf("%d reports left, want %d", len(left), keep)
	}
	if filepath.Base(left[0].Path) != reportPrefix+string(rune('a'+keep+1))+reportSuffix {
		t.Errorf("newest left is %s", left[0].Path)
	}
}

func TestSummarizeShapes(t *testing.T) {
	cases := []struct {
		name, raw, headline, signal string
		withheld                    bool
		frames                      []Frame
	}{
		{
			name: "fatal error",
			raw: "fatal error: concurrent map writes\n\ngoroutine 9 [running]:\n" +
				"internal/runtime/maps.fatal({0x1, 0x2})\n\t/usr/local/go/src/runtime/panic.go:1058 +0x20\n" +
				"github.com/jimbeveridge/loghorn/internal/store.(*Store).add(0x14000, {0x5})\n\t/Users/jim/code/loghorn/internal/store/store.go:42 +0x1d\n" +
				"created by github.com/jimbeveridge/loghorn/internal/serve.Start in goroutine 1\n\tC:\\Users\\jim\\loghorn\\internal\\serve\\serve.go:210 +0x88\n" +
				"\ngoroutine 1 [chan receive]:\nmain.main()\n\t/x/main.go:1 +0x1\n",
			headline: "fatal error: concurrent map writes",
			frames: []Frame{
				{"internal/runtime/maps.fatal", "panic.go:1058"},
				{"github.com/jimbeveridge/loghorn/internal/store.(*Store).add", "store.go:42"},
				{"created by github.com/jimbeveridge/loghorn/internal/serve.Start", "serve.go:210"},
			},
		},
		{
			name: "cgo signal",
			raw: "SIGSEGV: segmentation violation\nPC=0x10 m=3 sigcode=1 addr=0x0\nsignal arrived during cgo execution\n\n" +
				"goroutine 33 gp=0x1 m=3 mp=0x2 [syscall]:\nruntime.cgocall(0x1, 0x2)\n\t/go/src/runtime/cgocall.go:167 +0x44 fp=0x1 sp=0x2 pc=0x3\n",
			headline: "SIGSEGV: segmentation violation",
			frames:   []Frame{{"runtime.cgocall", "cgocall.go:167"}},
		},
		{
			name:     "repanicked",
			raw:      "panic: secret [recovered, repanicked]\n\ngoroutine 1 [running]:\nmain.f[...](...)\n\t/a/b.go:3 +0x1\n",
			headline: "panic", withheld: true,
			frames: []Frame{{"main.f[...]", "b.go:3"}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Summarize([]byte(c.raw))
			if s.Headline != c.headline || s.Withheld != c.withheld || s.Signal != c.signal {
				t.Errorf("got %q withheld %v signal %q", s.Headline, s.Withheld, s.Signal)
			}
			if len(s.Frames) != len(c.frames) {
				t.Fatalf("frames %+v, want %+v", s.Frames, c.frames)
			}
			for i := range c.frames {
				if s.Frames[i] != c.frames[i] {
					t.Errorf("frame %d = %+v, want %+v", i, s.Frames[i], c.frames[i])
				}
			}
		})
	}
}

// A panic's message must never reach a summary, however it is shaped: the
// runtime indents its further lines, and only column-0 lines are read.
func TestSummaryResistsCraftedMessages(t *testing.T) {
	const real = "\ngoroutine 1 [running]:\nmain.real()\n\t/a/real.go:2 +0x1\n"
	cases := map[string]string{
		"empty first line":    "panic: \n\tfatal error: /Users/jim/secret\n" + real,
		"bare panic":          "panic:\n\tSIGTERM: user jim at /Users/jim/secret\n" + real,
		"fake stack":          "panic: x\n\tgoroutine 9 [running]:\n\tsecret.Func()\n\t\tsecret.go:1\n\t[signal SIGSECRET: jim]\n" + real,
		"runtime error text":  "panic: runtime error: bad record \"jim@secret.example\"\n" + real,
		"runtime error path":  "panic: runtime error: open /Users/jim/secret.db [recovered]\n\tpanic: again\n" + real,
		"fake type":           "panic: runtime error: hash of unhashable type /Users/jim/secret\n" + real,
		"unknown first line":  "jim secret\n" + real,
		"indented first line": "\tfatal error: /Users/jim/secret\n" + real,
		"sentence as type":    "panic: runtime error: hash of unhashable type jim secret, card 4111 1111\n" + real,
		"sentence as types":   "panic: interface conversion: jim secret is jim, not secret\n" + real,
		"word as type":        "panic: interface conversion: jim is secret, not main.T\n" + real,
		"printing panic":      "fatal error: panic while printing panic value: jim secret /Users/jim\n" + real,
		"no headline":         real,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			s := Summarize([]byte(raw))
			text := s.String()
			for _, leak := range []string{"jim", "secret", "SIGTERM", "SIGSECRET"} {
				if strings.Contains(text, leak) {
					t.Errorf("summary leaks %q:\n%s", leak, text)
				}
			}
			if len(s.Frames) != 1 || s.Frames[0].Func != "main.real" {
				t.Errorf("frames %+v, want the real stack", s.Frames)
			}
		})
	}
}

func TestSummaryKeepsTheRuntimesOwnTexts(t *testing.T) {
	for _, msg := range []string{
		"runtime error: index out of range [5] with length 3",
		"runtime error: slice bounds out of range [:5] with capacity 3",
		"runtime error: slice bounds out of range [3:2]",
		"runtime error: integer divide by zero",
		"runtime error: hash of unhashable type []int",
		"interface conversion: interface {} is string, not int",
		"interface conversion: interface {} is *main.T, not []main.U[int]",
		"runtime error: comparing uncomparable type map.T",
		"assignment to entry in nil map",
	} {
		s := Summarize([]byte("panic: " + msg + " [recovered]\n\ngoroutine 1 [running]:\nmain.f()\n\t/a.go:1 +0x1\n"))
		if s.Headline != "panic: "+msg || s.Withheld {
			t.Errorf("%q: headline %q withheld %v", msg, s.Headline, s.Withheld)
		}
	}
	overflow := "runtime: goroutine stack exceeds 1000000000-byte limit\nruntime: sp=0x14 stack=[0x1, 0x2]\n" +
		"fatal error: stack overflow\n\nruntime stack:\nruntime.throw()\n\t/go/panic.go:1 +0x1\n\ngoroutine 1 [running]:\nmain.f()\n\t/a.go:1 +0x1\n"
	if s := Summarize([]byte(overflow)); s.Headline != "fatal error: stack overflow" || len(s.Frames) != 1 {
		t.Errorf("stack overflow: %q %+v", s.Headline, s.Frames)
	}
	long := "fatal error: " + strings.Repeat("x", 1000) + "\n"
	if s := Summarize([]byte(long)); len(s.Headline) > maxHeadline+len("…") {
		t.Errorf("headline is %d bytes", len(s.Headline))
	}
}

func TestLatestReportsAnUnreadableFolder(t *testing.T) {
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, Dir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Latest(data); ok || err == nil {
		t.Errorf("Latest = %v, %v; want an error", ok, err)
	}
}

func TestStoppingAnOlderWatcherKeepsTheNewer(t *testing.T) {
	older, _, err := Watch(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	newer, _, err := Watch(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	older.Stop()
	if current != newer {
		t.Error("stopping the older watcher turned off the newer one's crash output")
	}
	newer.Stop()
	if current != nil {
		t.Error("crash output still on after the last Stop")
	}
}

func TestPanicWhilePrintingHidesTheValue(t *testing.T) {
	dir := crashChild(t, "printing")
	r, ok, err := Latest(dir)
	if err != nil || !ok {
		t.Fatalf("Latest: %v %v", ok, err)
	}
	raw, _ := os.ReadFile(r.Path)
	s := Summarize(raw)
	// Go 1.27 writes this throw's headline to stderr but not to the crash
	// output; a Go that writes it there must have it withheld.
	if strings.Contains(string(raw), "fatal error: "+printingPanic) &&
		(s.Headline != "fatal error: "+printingPanic || !s.Withheld) {
		t.Errorf("headline %q withheld %v", s.Headline, s.Withheld)
	}
	if len(s.Frames) == 0 || s.Frames[0].Func != "runtime.throw" {
		t.Errorf("frames %+v, want the throw's stack", s.Frames)
	}
	for _, leak := range []string{"someone", "customers"} {
		if strings.Contains(s.String(), leak) {
			t.Errorf("summary leaks %q:\n%s", leak, s)
		}
	}
}

func TestFatalErrorGetsAHeadline(t *testing.T) {
	dir := crashChild(t, "fatal")
	r, ok, err := Latest(dir)
	if err != nil || !ok {
		t.Fatalf("Latest: %v %v", ok, err)
	}
	raw, _ := os.ReadFile(r.Path)
	s := Summarize(raw)
	if !strings.HasPrefix(s.Headline, "fatal error") || len(s.Frames) == 0 {
		t.Errorf("headline %q frames %+v from:\n%s", s.Headline, s.Frames, raw)
	}
}
