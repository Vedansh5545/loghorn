// Package capture reads telemetry from a source: a zip file, a folder or one
// file of OTLP/JSON, one export request per line, as 'loghorn collect' and the
// OTel Collector's file exporter write it.
//
// What a source holds is untrusted. Telemetry is found by what a file starts
// with, never by its name, and no file is ever written under a name from a
// zip: entries are read in place, as streams.
package capture

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	sniffBytes = 4 << 10 // how much of a file says what it is

	maxDirectory = 32 << 20  // of a zip
	maxSniffRead = 256 << 10 // of a zip, to get one entry's first sniffBytes

	summarySuffix = ".collect.json"
	maxSummary    = 1 << 20
	maxSummaries  = 1000 // read from one source
	maxRunID      = 128
	maxTime       = 64 // bytes of a summary's started and ended
)

// maxSniffTotal is how much of a zip is read to learn what its entries are,
// or the zip's own size if that is more: entries that don't share their bytes
// never need more than that.
var maxSniffTotal int64 = 256 << 20

// Source is telemetry found in one place. Close releases the zip.
type Source struct {
	files     []file // the telemetry files
	summaries map[string]Summary
	read      int       // summaries read
	zip       io.Closer // nil unless the source is a zip
}

// file is one telemetry file. open reads it from its start.
type file struct {
	name string // for messages; untrusted
	size int64  // as stated: a zip entry gives an error when it holds more
	open func() (io.ReadCloser, error)
}

// Summary is what 'loghorn collect' says of one of its captures. Its strings
// are the file's own.
type Summary struct {
	Version            int    `json:"version"`
	RunID              string `json:"run_id"`
	Started            string `json:"started"`
	Ended              string `json:"ended"`
	RefusedRequests    int    `json:"refused_requests"`
	CutOffRequests     int    `json:"cut_off_requests"`
	SpansMissingParent int    `json:"spans_missing_parent"`
	FailedWrites       int    `json:"failed_writes"`
}

// Incomplete is "" when the capture is whole, else why it is not.
func (m Summary) Incomplete() string {
	var why []string
	if m.Ended == "" {
		why = append(why, "the command was cut off")
	}
	add := func(n int, one, many string) {
		switch {
		case n == 1:
			why = append(why, "1 "+one)
		case n != 0:
			why = append(why, fmt.Sprintf("%d %s", n, many))
		}
	}
	add(m.RefusedRequests, "request refused", "requests refused")
	add(m.CutOffRequests, "request cut off", "requests cut off")
	add(m.SpansMissingParent, "span missing its parent", "spans missing their parent")
	add(m.FailedWrites, "write failed", "writes failed")
	return strings.Join(why, ", ")
}

// OpenZip finds the telemetry in the zip at path.
func OpenZip(path string) (*Source, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	s := &Source{zip: f}
	if err := s.addZip(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return s, nil
}

func (s *Source) addZip(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	z, limit, err := readZip(f, info.Size())
	if err != nil {
		return err
	}
	total := max(maxSniffTotal, info.Size())
	for _, e := range z.File {
		if !e.Mode().IsRegular() {
			continue
		}
		budget, msg := int64(maxSniffRead), "a zip entry takes too much reading"
		if strings.HasSuffix(e.Name, summarySuffix) {
			budget += maxSummary
		}
		if total < budget {
			budget, msg = total, "the zip's entries take too much reading"
		}
		limit.set(budget, msg)
		size := int64(min(e.UncompressedSize64, math.MaxInt64))
		if err := s.add(e.Name, size, e.Open); err != nil {
			return fmt.Errorf("zip entry %q: %w", e.Name, err)
		}
		total -= budget - limit.left
	}
	limit.lift() // the telemetry is read whole
	return nil
}

// OpenDir finds the telemetry in the folder at path and its subfolders. It
// reads regular files only and follows no links inside the folder.
func OpenDir(path string) (*Source, error) {
	root, err := filepath.EvalSymlinks(path) // the folder itself may be a link
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s: not a folder", path)
	}
	s := &Source{}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		return s.add(filepath.ToSlash(rel), info.Size(), openPath(p))
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(s.files, func(a, b file) int { return cmp.Compare(a.name, b.name) })
	return s, nil
}

// OpenFile reads one file. The source is Empty when it isn't telemetry, and
// when it isn't a regular file, which is left unread.
func OpenFile(path string) (*Source, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	s := &Source{}
	if !info.Mode().IsRegular() {
		return s, nil
	}
	if err := s.add(filepath.Base(path), info.Size(), openPath(path)); err != nil {
		return nil, err
	}
	return s, nil
}

func openPath(path string) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return os.Open(path) }
}

// add takes one file of a source: as a summary, as telemetry, or not at all.
func (s *Source) add(name string, size int64, open func() (io.ReadCloser, error)) error {
	if strings.HasSuffix(name, summarySuffix) {
		return s.addSummary(size, open)
	}
	found, err := sniff(open)
	if found {
		s.files = append(s.files, file{name: name, size: size, open: open})
	}
	return err
}

// addSummary reads a summary. One that is too large, doesn't decode or has
// another version counts as missing.
func (s *Source) addSummary(size int64, open func() (io.ReadCloser, error)) error {
	if size > maxSummary || s.read >= maxSummaries {
		return nil
	}
	s.read++
	b, err := readStart(open, maxSummary+1)
	if err != nil {
		return err
	}
	var m Summary
	if len(b) > maxSummary || json.Unmarshal(b, &m) != nil || m.Version != 1 || m.RunID == "" || len(m.RunID) > maxRunID ||
		len(m.Started) > maxTime || len(m.Ended) > maxTime { // kept: bound them
		return nil
	}
	// Of two summaries of one run, one that is not whole stays.
	if old, ok := s.summaries[m.RunID]; ok && old.Incomplete() != "" {
		return nil
	}
	if s.summaries == nil {
		s.summaries = map[string]Summary{}
	}
	s.summaries[m.RunID] = m
	return nil
}

// readStart reads at most n bytes from the start of a file.
func readStart(open func() (io.ReadCloser, error), n int64) ([]byte, error) {
	r, err := open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, n))
}

// sniff says whether a file is telemetry.
func sniff(open func() (io.ReadCloser, error)) (bool, error) {
	b, err := readStart(open, sniffBytes)
	if err != nil {
		return false, err
	}
	return isTelemetry(b), nil
}

// isTelemetry says whether b begins an OTLP export request.
func isTelemetry(b []byte) bool { return requestKey(b) != "" }

// requestKey is the first key of the JSON object b begins, when it is one of
// an OTLP export request, else "".
func requestKey(b []byte) string {
	const space = " \t\r\n"
	b, ok := bytes.CutPrefix(bytes.TrimLeft(b, space), []byte("{"))
	if !ok {
		return ""
	}
	b = bytes.TrimLeft(b, space)
	for _, key := range []string{"resourceLogs", "resourceSpans", "resourceMetrics"} {
		if rest, ok := bytes.CutPrefix(b, []byte(`"`+key+`"`)); ok && bytes.HasPrefix(bytes.TrimLeft(rest, space), []byte(":")) {
			return key
		}
	}
	return ""
}

// Empty says whether the source has no telemetry file.
func (s *Source) Empty() bool { return len(s.files) == 0 }

// Bytes is the stated unzipped size of the telemetry files.
func (s *Source) Bytes() int64 {
	var n int64
	for _, f := range s.files {
		if f.size > math.MaxInt64-n {
			return math.MaxInt64
		}
		n += f.size
	}
	return n
}

// Summaries are the source's summaries, by run ID.
func (s *Source) Summaries() map[string]Summary { return s.summaries }

// Close releases the zip.
func (s *Source) Close() error {
	if s.zip == nil {
		return nil
	}
	return s.zip.Close()
}

// Probe looks for telemetry in a zip without reading it whole. sure is false
// when more than maxEntries entries would have to be read.
func Probe(r io.ReaderAt, size int64, maxEntries int) (found, sure bool, err error) {
	z, limit, err := readZip(r, size)
	if err != nil {
		return false, false, err
	}
	var likely, others []*zip.File
	for _, e := range z.File {
		switch {
		case !e.Mode().IsRegular() || e.UncompressedSize64 == 0:
		case strings.HasSuffix(e.Name, ".jsonl") || strings.HasSuffix(e.Name, ".json"):
			likely = append(likely, e)
		default:
			others = append(others, e)
		}
	}
	entries := append(likely, others...)
	for i, e := range entries {
		if i >= maxEntries {
			return false, false, nil
		}
		limit.set(maxSniffRead, "a zip entry takes too much reading")
		found, err := sniff(e.Open)
		if err != nil {
			return false, false, fmt.Errorf("zip entry %q: %w", e.Name, err)
		}
		if found {
			return true, true, nil
		}
	}
	return false, true, nil
}

// readZip reads a zip's directory, failing on one larger than maxDirectory.
// The limit it returns governs later reads of the zip.
func readZip(r io.ReaderAt, size int64) (*zip.Reader, *limitedReaderAt, error) {
	limit := &limitedReaderAt{r: r}
	limit.set(maxDirectory, "the zip directory is larger than 32 MiB")
	z, err := zip.NewReader(limit, size)
	// A name such as ../x is safe here: nothing is written under it.
	if err != nil && (!errors.Is(err, zip.ErrInsecurePath) || z == nil) {
		return nil, nil, err
	}
	return z, limit, nil
}

// limitedReaderAt fails once more than the set number of bytes is asked for.
// set and lift must not run while a read does.
type limitedReaderAt struct {
	r    io.ReaderAt
	left int64
	err  error // nil when there is no limit
}

func (l *limitedReaderAt) set(n int64, msg string) { l.left, l.err = n, errors.New(msg) }

func (l *limitedReaderAt) lift() { l.err = nil }

func (l *limitedReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if l.err != nil {
		if int64(len(p)) > l.left {
			return 0, l.err
		}
		l.left -= int64(len(p))
	}
	return l.r.ReadAt(p, off)
}
