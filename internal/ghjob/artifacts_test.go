package ghjob

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// stubStream stands in for streamGH and records each call's arguments.
func stubStream(t *testing.T, fn func(w io.Writer, args ...string) error) *[][]string {
	t.Helper()
	var calls [][]string
	old := streamGH
	streamGH = func(w io.Writer, args ...string) error {
		calls = append(calls, args)
		return fn(w, args...)
	}
	t.Cleanup(func() { streamGH = old })
	return &calls
}

// stubBytes answers a download or a range request from data.
func stubBytes(t *testing.T, data []byte) *[][]string {
	t.Helper()
	return stubStream(t, func(w io.Writer, args ...string) error {
		from, to := 0, len(data)-1
		for _, a := range args {
			if strings.HasPrefix(a, "Range: ") {
				if _, err := fmt.Sscanf(a, "Range: bytes=%d-%d", &from, &to); err != nil {
					return err
				}
			}
		}
		_, err := w.Write(data[from : to+1])
		return err
	})
}

func testBytes(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i % 251)
	}
	return b
}

func TestArtifactsPaged(t *testing.T) {
	var first []string
	first = append(first, `{"id":1,"name":"a\u001b[31mred","size_in_bytes":5,"expired":true,"created_at":"2026-12-01T00:00:00Z"}`)
	for i := 2; i <= 100; i++ {
		first = append(first, fmt.Sprintf(`{"id":%d,"name":"a%d"}`, i, i))
	}
	calls := stubGH(t, func(args ...string) ([]byte, error) {
		if strings.HasSuffix(args[len(args)-1], "&page=1") {
			return []byte(`{"total_count":101,"artifacts":[` + strings.Join(first, ",") + `]}`), nil
		}
		return []byte(`{"total_count":101,"artifacts":[{"id":100,"name":"a100"},{"id":101,"name":"a101"}]}`), nil
	})
	got, err := Artifacts(RunRef{Repo: "o/r", Run: "9"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 101 {
		t.Fatalf("got %d artifacts, want 101", len(got))
	}
	want := Artifact{ID: 1, Name: "ared", Size: 5, Expired: true, CreatedAt: "2026-12-01T00:00:00Z"}
	if got[0] != want {
		t.Errorf("first = %+v, want %+v", got[0], want)
	}
	wantCalls := [][]string{
		{"api", "repos/o/r/actions/runs/9/artifacts?per_page=100&page=1"},
		{"api", "repos/o/r/actions/runs/9/artifacts?per_page=100&page=2"},
	}
	if !reflect.DeepEqual(*calls, wantCalls) {
		t.Errorf("calls = %q", *calls)
	}
}

func TestArtifactsNone(t *testing.T) {
	stubGH(t, func(...string) ([]byte, error) {
		return []byte(`{"total_count":0,"artifacts":[]}`), nil
	})
	got, err := Artifacts(RunRef{Run: "9"})
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v; want none and no error", got, err)
	}
}

func TestArtifactsListCut(t *testing.T) {
	page := 0
	stubGH(t, func(...string) ([]byte, error) {
		page++
		return []byte(fmt.Sprintf(`{"total_count":5000,"artifacts":[{"id":%d}]}`, page)), nil
	})
	got, err := Artifacts(RunRef{Run: "9"})
	if !errors.Is(err, ErrArtifactListCut) || len(got) != 10 {
		t.Fatalf("got %d, %v; want 10 and ErrArtifactListCut", len(got), err)
	}
}

func TestDownloadArtifact(t *testing.T) {
	data := testBytes(100_000)
	dir := t.TempDir()
	a := Artifact{ID: 4, Size: int64(len(data))}

	calls := stubBytes(t, data)
	path := filepath.Join(dir, "ok.zip")
	if err := DownloadArtifact(RunRef{Host: "h", Repo: "o/r"}, a, path); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("file differs (%d bytes, %v)", len(got), err)
	}
	if st, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v; want 0600", st.Mode(), err)
	}
	want := [][]string{{"api", "--hostname", "h", "repos/o/r/actions/artifacts/4/zip"}}
	if !reflect.DeepEqual(*calls, want) {
		t.Errorf("calls = %q", *calls)
	}
	// A file that is there already is left alone.
	if err := DownloadArtifact(RunRef{}, a, path); err == nil {
		t.Error("downloading over a file: no error")
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, data) {
		t.Error("the existing file changed")
	}

	fails := []struct {
		name    string
		size    int64
		stub    func(w io.Writer, args ...string) error
		limited bool
	}{
		{name: "one too many", size: a.Size - 1},
		{name: "one too few", size: a.Size + 1},
		{name: "gh fails", size: a.Size, stub: func(w io.Writer, _ ...string) error {
			w.Write(data[:10])
			return errors.New("gh api: HTTP 500")
		}},
		{name: "rate limit", size: a.Size, limited: true, stub: func(io.Writer, ...string) error {
			return errors.New("gh api: HTTP 403: API rate limit exceeded")
		}},
	}
	for _, f := range fails {
		t.Run(f.name, func(t *testing.T) {
			if f.stub == nil {
				stubBytes(t, data)
			} else {
				stubStream(t, f.stub)
			}
			path := filepath.Join(dir, "bad.zip")
			err := DownloadArtifact(RunRef{}, Artifact{ID: 4, Size: f.size}, path)
			if err == nil {
				t.Fatal("no error")
			}
			if errors.Is(err, ErrRateLimited) != f.limited {
				t.Errorf("ErrRateLimited = %v for %v", !f.limited, err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("the file is left: %v", err)
			}
		})
	}
}

func TestArtifactReaderRanges(t *testing.T) {
	data := testBytes(200_000)
	calls := stubBytes(t, data)
	r := ArtifactReader(RunRef{Repo: "o/r"}, Artifact{ID: 4, Size: int64(len(data))})
	read := func(off int64, n int) {
		t.Helper()
		p := make([]byte, n)
		got, err := r.ReadAt(p, off)
		end := min(int(off)+n, len(data))
		if got != end-int(off) || !bytes.Equal(p[:got], data[off:end]) {
			t.Fatalf("ReadAt(%d, %d) = %d bytes, wrong", off, n, got)
		}
		if got < n && err != io.EOF || got == n && err != nil {
			t.Fatalf("ReadAt(%d, %d): err %v", off, n, err)
		}
	}
	read(199_978, 22) // a zip's end record
	read(199_978, 100)
	read(150_000, 1000)
	want := [][]string{{"api", "-H", "Range: bytes=134464-199999", "repos/o/r/actions/artifacts/4/zip"}}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatalf("calls = %q", *calls)
	}
	// Three adjoining chunks missing: one request, down to the start.
	read(100, 140_000)
	if len(*calls) != 2 || (*calls)[1][2] != "Range: bytes=0-134463" {
		t.Fatalf("calls = %q", *calls)
	}
	read(0, len(data))
	if len(*calls) != 2 {
		t.Fatalf("a kept chunk was fetched again: %q", *calls)
	}
	if r.Fetched() != int64(len(data)) {
		t.Errorf("fetched %d bytes of %d", r.Fetched(), len(data))
	}
	if n, err := r.ReadAt(make([]byte, 1), int64(len(data))); n != 0 || err != io.EOF {
		t.Errorf("past the end: %d, %v", n, err)
	}
	if _, err := r.ReadAt(make([]byte, 1), -1); err == nil {
		t.Error("negative offset: no error")
	}
}

func TestArtifactReaderWholeFile(t *testing.T) {
	accepted := 0
	stubStream(t, func(w io.Writer, _ ...string) error {
		block := make([]byte, 32<<10)
		for range 320 { // 10 MB
			n, err := w.Write(block)
			accepted += n
			if err != nil {
				return err
			}
		}
		return nil
	})
	r := ArtifactReader(RunRef{}, Artifact{ID: 4, Size: 10 << 20})
	_, err := r.ReadAt(make([]byte, 10), 10<<20-10)
	if !errors.Is(err, ErrRange) {
		t.Fatalf("err = %v, want ErrRange", err)
	}
	if accepted > 65_537 {
		t.Errorf("accepted %d bytes", accepted)
	}
	if r.Fetched() != int64(accepted) {
		t.Errorf("fetched %d bytes, want the %d of the wrong answer", r.Fetched(), accepted)
	}
}

func TestArtifactReaderShortAndFailed(t *testing.T) {
	a := Artifact{ID: 4, Size: 100}
	stubStream(t, func(w io.Writer, _ ...string) error {
		_, err := w.Write(make([]byte, 99))
		return err
	})
	if _, err := ArtifactReader(RunRef{}, a).ReadAt(make([]byte, 1), 0); !errors.Is(err, ErrRange) {
		t.Errorf("short answer: %v, want ErrRange", err)
	}
	stubStream(t, func(io.Writer, ...string) error {
		return errors.New("gh api: HTTP 429: rate limit")
	})
	_, err := ArtifactReader(RunRef{}, a).ReadAt(make([]byte, 1), 0)
	if !errors.Is(err, ErrRateLimited) || errors.Is(err, ErrRange) {
		t.Errorf("rate limit: %v", err)
	}
}

// The real streamGH, over a shell script named gh.
func TestStreamGH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	script(`printf %s "$*"`)
	var out bytes.Buffer
	if err := streamGH(&out, "api", "x"); err != nil || out.String() != "api x" {
		t.Errorf("got %q, %v", out.String(), err)
	}
	script(`echo 'HTTP 404: Not Found' >&2; exit 1`)
	err := streamGH(io.Discard, "api", "x")
	if err == nil || err.Error() != "gh api x: HTTP 404: Not Found" {
		t.Errorf("err = %v", err)
	}
	// An endless answer: the writer's error stops the program.
	script(`exec yes`)
	if err := streamGH(failWriter{}, "api", "x"); !errors.Is(err, errFull) {
		t.Errorf("err = %v, want the writer's", err)
	}
	// A gh that is a wrapper: the program writing is its child, which Kill
	// leaves running.
	script("yes\n:")
	done := make(chan error, 1)
	go func() { done <- streamGH(failWriter{}, "api", "x") }()
	select {
	case err := <-done:
		if !errors.Is(err, errFull) {
			t.Errorf("err = %v, want the writer's", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("streamGH did not return")
	}
}

var errFull = errors.New("full")

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errFull }
