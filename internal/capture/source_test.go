package capture

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const (
	logLine  = `{"resourceLogs":[]}` + "\n"
	spanLine = `{"resourceSpans":[]}` + "\n"
)

type entry struct{ name, body string }

// writeZip makes a zip of entries, in order, and returns its path.
func writeZip(t *testing.T, entries ...entry) string {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, e := range entries {
		f, err := w.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "a.zip")
	writeFile(t, path, b.String())
	return path
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// names lists the telemetry files of s, checking that each opens.
func names(t *testing.T, s *Source) []string {
	t.Helper()
	var out []string
	for _, f := range s.files {
		rc, err := f.open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(b)) != f.size {
			t.Errorf("%s: read %d bytes, size %d", f.name, len(b), f.size)
		}
		_ = rc.Close()
		out = append(out, f.name)
	}
	return out
}

func closeAtEnd(t *testing.T, s *Source, err error) *Source {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestOpenZipFindsByContent(t *testing.T) {
	var inner bytes.Buffer
	w := zip.NewWriter(&inner)
	f, _ := w.Create("in.logs.jsonl")
	_, _ = io.WriteString(f, logLine)
	_ = w.Close()

	path := writeZip(t,
		entry{"x.txt", logLine},
		entry{"logs.jsonl", `{"message":"hi","resourceLogs":[]}` + "\n"},
		entry{"nested.zip", inner.String()},
		entry{"sub/s", " \r\n\t{ \"resourceSpans\" : []}\n"},
		entry{"m", `{"resourceMetrics":[]}`},
		entry{"prefix", `{"resourceLogsX":[]}`},
		entry{"empty", ""},
		entry{"../x", logLine},
		entry{"dir/", ""},
	)
	dir := filepath.Dir(path)
	src, err := OpenZip(path)
	src = closeAtEnd(t, src, err)
	got := names(t, src)
	want := []string{"x.txt", "sub/s", "m", "../x"}
	if !slices.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}
	if src.Empty() {
		t.Error("Empty")
	}
	var size int64
	for _, f := range src.files {
		size += f.size
	}
	if src.Bytes() != size || size == 0 {
		t.Errorf("Bytes = %d, want %d", src.Bytes(), size)
	}
	if _, err := os.Stat(filepath.Join(dir, "..", "x")); !os.IsNotExist(err) {
		t.Errorf("../x was written: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Errorf("files beside the zip: %v", left)
	}

	none, err := OpenZip(writeZip(t, entry{"a", "hello"}))
	none = closeAtEnd(t, none, err)
	if !none.Empty() || none.Bytes() != 0 {
		t.Errorf("Empty = %v, Bytes = %d", none.Empty(), none.Bytes())
	}
}

func TestOpenZipCorrupt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.zip")
	writeFile(t, path, "this is not a zip")
	if s, err := OpenZip(path); err == nil {
		s.Close()
		t.Error("no error for a file that is no zip")
	}

	// A good directory over an entry whose local header is gone.
	b, err := os.ReadFile(writeZip(t, entry{"a.jsonl", logLine}))
	if err != nil {
		t.Fatal(err)
	}
	copy(b, "XXXX")
	writeFile(t, path, string(b))
	if s, err := OpenZip(path); err == nil {
		s.Close()
		t.Error("no error for a corrupt entry")
	}
}

func TestOpenZipHugeDirectory(t *testing.T) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	comment := strings.Repeat("c", 60_000)
	for i := range 600 {
		if _, err := w.CreateHeader(&zip.FileHeader{Name: fmt.Sprint(i), Comment: comment}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "huge.zip")
	writeFile(t, path, b.String())
	s, err := OpenZip(path)
	if err == nil {
		s.Close()
		t.Fatal("no error")
	}
	if !strings.Contains(err.Error(), "32 MiB") {
		t.Errorf("err = %v", err)
	}
	if _, _, err := Probe(bytes.NewReader(b.Bytes()), int64(b.Len()), 32); err == nil {
		t.Error("Probe: no error")
	}
}

// Many entries that share one body can't make a small zip take long to look
// inside; entries of their own can be as many as they like.
func TestOpenZipSharedBody(t *testing.T) {
	old := maxSniffTotal
	maxSniffTotal = 1 << 20
	t.Cleanup(func() { maxSniffTotal = old })
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	body := append(bytes.Repeat([]byte{0, 0, 0, 0xff, 0xff}, 20_000), 1, 0, 0, 0xff, 0xff) // 100 KB, unpacks to nothing
	f, err := w.CreateRaw(&zip.FileHeader{Name: "a", Method: zip.Deflate, CompressedSize64: uint64(len(body))})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(body)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	const endLen = 22
	raw := b.Bytes()
	end := raw[len(raw)-endLen:]
	dir := raw[binary.LittleEndian.Uint32(end[16:]) : len(raw)-endLen]
	for _, tc := range []struct {
		entries int
		ok      bool
	}{{1, true}, {10, true}, {11, false}, {1000, false}} {
		e := bytes.Clone(end)
		binary.LittleEndian.PutUint16(e[8:], uint16(tc.entries))
		binary.LittleEndian.PutUint16(e[10:], uint16(tc.entries))
		binary.LittleEndian.PutUint32(e[12:], uint32(tc.entries*len(dir)))
		path := filepath.Join(t.TempDir(), "a.zip")
		writeFile(t, path, string(slices.Concat(raw[:len(raw)-endLen-len(dir)], bytes.Repeat(dir, tc.entries), e)))
		s, err := OpenZip(path)
		if err == nil {
			s.Close()
		}
		if (err == nil) != tc.ok || err != nil && !strings.Contains(err.Error(), "the zip's entries take too much reading") {
			t.Errorf("%d entries: %v; want ok %v", tc.entries, err, tc.ok)
		}
	}

	noise := make([]byte, 6000)
	r := rand.NewChaCha8([32]byte{1})
	var own []entry
	for i := range 400 { // 2.4 MB
		_, _ = r.Read(noise)
		own = append(own, entry{fmt.Sprintf("f%d", i), string(noise)})
	}
	own = append(own, entry{"t.jsonl", logLine})
	s, err := OpenZip(writeZip(t, own...))
	if got := names(t, closeAtEnd(t, s, err)); !slices.Equal(got, []string{"t.jsonl"}) {
		t.Errorf("a zip over the limit whose entries share nothing: %q", got)
	}
}

func TestOpenDir(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.jsonl")
	writeFile(t, outside, logLine)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "b", "c", "deep.jsonl"), spanLine)
	writeFile(t, filepath.Join(dir, "a.jsonl"), logLine)
	writeFile(t, filepath.Join(dir, "other.jsonl"), `{"a":1}`)
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outside, filepath.Join(dir, "link.jsonl")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Dir(outside), filepath.Join(dir, "linkdir")); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("mkfifo", filepath.Join(dir, "pipe.jsonl")).CombinedOutput(); err != nil {
			t.Fatalf("mkfifo: %v: %s", err, out)
		}
	}
	s, err := OpenDir(dir)
	s = closeAtEnd(t, s, err)
	got := names(t, s)
	want := []string{"a.jsonl", "b/c/deep.jsonl"}
	if !slices.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}

	// A folder named through a link is the folder.
	if runtime.GOOS != "windows" {
		link := filepath.Join(t.TempDir(), "to")
		if err := os.Symlink(dir, link); err != nil {
			t.Fatal(err)
		}
		s, err := OpenDir(link)
		s = closeAtEnd(t, s, err)
		if got := names(t, s); !slices.Equal(got, want) {
			t.Errorf("through a link: %q", got)
		}
	}
	if _, err := OpenDir(filepath.Join(dir, "a.jsonl")); err == nil {
		t.Error("no error for a file")
	}
	if _, err := OpenDir(filepath.Join(dir, "missing")); err == nil {
		t.Error("no error for a missing folder")
	}
}

func TestOpenFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "t.txt")
	writeFile(t, path, logLine)
	s, err := OpenFile(path)
	s = closeAtEnd(t, s, err)
	if got := names(t, s); !slices.Equal(got, []string{"t.txt"}) || s.Bytes() != int64(len(logLine)) {
		t.Errorf("files = %q, Bytes = %d", got, s.Bytes())
	}
	writeFile(t, path, "2026 plain log\n")
	plain, err := OpenFile(path)
	plain = closeAtEnd(t, plain, err)
	if !plain.Empty() {
		t.Error("plain text is not Empty")
	}
	if _, err := OpenFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("no error for a missing file")
	}
	if runtime.GOOS != "windows" {
		pipe := filepath.Join(dir, "pipe")
		if out, err := exec.Command("mkfifo", pipe).CombinedOutput(); err != nil {
			t.Fatalf("mkfifo: %v: %s", err, out)
		}
		s, err := OpenFile(pipe) // must not block
		s = closeAtEnd(t, s, err)
		if !s.Empty() {
			t.Error("a pipe is not Empty")
		}
	}
}

func TestSummaries(t *testing.T) {
	whole := `{"version":1,"run_id":"whole","started":"2026-12-26T10:00:00Z","ended":"2026-12-26T10:01:00Z"}`
	path := writeZip(t,
		entry{"a.collect.json", whole},
		entry{"b.collect.json", `{"version":2,"run_id":"v2"}`},
		entry{"c.collect.json", `{"version":1,"run_id":"trunc"`},
		entry{"d.collect.json", `{"version":1,"run_id":"killed","started":"2026-12-26T10:00:00Z"}`},
		entry{"e.collect.json", `{"version":1,"run_id":"big","x":"` + strings.Repeat("x", 1<<20) + `"}`},
		entry{"f.json", `{"version":1,"run_id":"misnamed"}`},
		// What is kept of a summary is short.
		entry{"h.collect.json", `{"version":1,"run_id":"long","started":"` + strings.Repeat("s", 65) + `"}`},
		entry{"i.collect.json", `{"version":1,"run_id":"long2","ended":"` + strings.Repeat("e", 65) + `"}`},
		// A second summary of a run does not hide that the first is not whole.
		entry{"g.collect.json", `{"version":1,"run_id":"killed","ended":"2026-12-26T10:01:00Z"}`},
	)
	s, err := OpenZip(path)
	s = closeAtEnd(t, s, err)
	got := s.Summaries()
	want := map[string]Summary{
		"whole":  {Version: 1, RunID: "whole", Started: "2026-12-26T10:00:00Z", Ended: "2026-12-26T10:01:00Z"},
		"killed": {Version: 1, RunID: "killed", Started: "2026-12-26T10:00:00Z"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Summaries = %+v", got)
	}
	if why := got["whole"].Incomplete(); why != "" {
		t.Errorf("whole: %q", why)
	}
	if why := got["killed"].Incomplete(); why != "the command was cut off" {
		t.Errorf("killed: %q", why)
	}

	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "sub", "a.collect.json"), whole)
	d, err := OpenDir(dir)
	d = closeAtEnd(t, d, err)
	if _, ok := d.Summaries()["whole"]; !ok || !d.Empty() {
		t.Errorf("folder: %+v, Empty = %v", d.Summaries(), d.Empty())
	}
}

func TestSummaryIncomplete(t *testing.T) {
	m := Summary{Ended: "x", RefusedRequests: 2, CutOffRequests: 1, SpansMissingParent: 3, FailedWrites: 1}
	want := "2 requests refused, 1 request cut off, 3 spans missing their parent, 1 write failed"
	if got := m.Incomplete(); got != want {
		t.Errorf("Incomplete = %q, want %q", got, want)
	}
}

// countingReaderAt counts the bytes read.
type countingReaderAt struct {
	r io.ReaderAt
	n int
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += n
	return n, err
}

func probeFile(t *testing.T, path string, max int) (bool, bool, int) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c := &countingReaderAt{r: bytes.NewReader(b)}
	found, sure, err := Probe(c, int64(len(b)), max)
	if err != nil {
		t.Fatal(err)
	}
	return found, sure, c.n
}

func TestProbe(t *testing.T) {
	var entries []entry
	for i := range 40 {
		entries = append(entries, entry{fmt.Sprintf("f%02d", i), "nothing"})
	}
	entries[32].body = logLine
	if found, sure, _ := probeFile(t, writeZip(t, entries...), 32); found || sure {
		t.Errorf("entry 33 of 40: %v, %v", found, sure)
	}
	// Likely names go first.
	entries[32].name = "t.jsonl"
	if found, sure, _ := probeFile(t, writeZip(t, entries...), 32); !found || !sure {
		t.Errorf("a .jsonl entry: %v, %v", found, sure)
	}
	if found, sure, _ := probeFile(t, writeZip(t, entries[:5]...), 32); found || !sure {
		t.Errorf("5 entries without: %v, %v", found, sure)
	}
	// Directories and empty entries don't count against the limit.
	if found, sure, _ := probeFile(t, writeZip(t, entry{"d/", ""}, entry{"e", ""}, entry{"a", "no"}), 1); found || !sure {
		t.Errorf("one readable entry: %v, %v", found, sure)
	}

	noise := make([]byte, 20<<20)
	r := rand.NewChaCha8([32]byte{1})
	_, _ = r.Read(noise)
	found, sure, read := probeFile(t, writeZip(t, entry{"bin", string(noise)}, entry{"t.jsonl", logLine}), 32)
	if !found || !sure || read >= 200<<10 {
		t.Errorf("20 MB zip: %v, %v, read %d bytes", found, sure, read)
	}
	found, sure, read = probeFile(t, writeZip(t, entry{"bin", string(noise)}), 32)
	if found || !sure || read >= 200<<10 {
		t.Errorf("20 MB zip without: %v, %v, read %d bytes", found, sure, read)
	}
}

// An entry of endless empty deflate blocks must not be read to its end to
// learn what it starts with.
func TestProbeEntryBudget(t *testing.T) {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	blocks := bytes.Repeat([]byte{0, 0, 0, 0xff, 0xff}, 200_000) // 1 MB, unpacks to nothing
	f, err := w.CreateRaw(&zip.FileHeader{Name: "a", Method: zip.Deflate, CompressedSize64: uint64(len(blocks)), UncompressedSize64: 10})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(blocks)
	_ = w.Close()
	c := &countingReaderAt{r: bytes.NewReader(b.Bytes())}
	if _, _, err := Probe(c, int64(b.Len()), 32); err == nil {
		t.Error("no error")
	}
	if c.n > 400<<10 {
		t.Errorf("read %d bytes", c.n)
	}
}
