// Package collect runs a command and writes the telemetry it exports to files,
// one export request per line, without a store or a serve.
package collect

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jimbeveridge/loghorn/internal/otlp"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

// newID names one collect: the UTC start time and eight random hex characters,
// e.g. 20261221T194500Z-4821a9f3.
func newID(now time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return now.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:])
}

// stem is the start of a collect's file names: the ID, then the CI job, if
// there is one, with every character that is not safe in a name made "-".
func stem(id, job string) string {
	if job == "" {
		return id
	}
	return id + "." + strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			return r
		}
		return '-'
	}, job)
}

// sink is what a signal's file needs of an *os.File.
type sink interface {
	io.WriteSeeker
	io.Closer
	Truncate(size int64) error
}

// signalFile is the file of one signal. mu guards everything in it.
type signalFile struct {
	mu      sync.Mutex
	f       sink  // nil until the first record
	size    int64 // the length of the whole lines in f
	dead    error // why no more lines are taken, once set
	records int
	failed  int
}

// files writes export requests to <dir>/<stem>.<signal>.jsonl.
type files struct {
	dir, stem string
	open      func(path string) (sink, error)
	signals   [3]signalFile // indexed by otlp.Signal
	parents   parents       // of the stored spans; under the traces file's mu
}

func newFiles(dir, stem string) *files {
	return &files{dir: dir, stem: stem, open: func(path string) (sink, error) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err // not a sink holding a nil *os.File
		}
		return f, nil
	}}
}

// capture is an otlp.Capture: it appends req to its signal's file as one line,
// written whole or not at all. A request with no records writes nothing.
func (f *files) capture(sig otlp.Signal, req proto.Message) error {
	n := otlp.CountRecords(req)
	if n == 0 {
		return nil
	}
	line, err := otlp.MarshalJSON(req) // outside the lock
	s := &f.signals[sig]
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		err = s.write(f, sig, append(line, '\n'))
	}
	if err != nil {
		s.failed++
		return err
	}
	s.records += n
	if t, ok := req.(*coltracepb.ExportTraceServiceRequest); ok {
		f.parents.add(t) // only what is written has arrived
	}
	return nil
}

// write appends line, opening the file first if need be. Called with s.mu held.
func (s *signalFile) write(f *files, sig otlp.Signal, line []byte) error {
	if s.dead != nil {
		return s.dead
	}
	if s.f == nil {
		file, err := f.open(filepath.Join(f.dir, f.stem+"."+sig.String()+".jsonl"))
		if err != nil {
			return err
		}
		s.f = file
	}
	n, err := s.f.Write(line)
	if err == nil && n < len(line) {
		err = io.ErrShortWrite
	}
	if err == nil {
		s.size += int64(n)
		return nil
	}
	// Cut back to the last whole line, so the next one is not joined to a torn
	// one.
	cut := s.f.Truncate(s.size)
	if cut == nil {
		_, cut = s.f.Seek(s.size, io.SeekStart)
	}
	if cut != nil {
		_ = s.f.Close()
		s.f = nil
		s.dead = fmt.Errorf("no more %s are written: a failed write could not be undone: %w", sig, cut)
	}
	return err
}

// counts is what files has stored, in records, the requests it failed to
// store, and the stored spans whose parent is not stored.
type counts struct {
	Logs, Spans, Metrics, FailedWrites, MissingParent int
}

func (f *files) counts() counts {
	var c counts
	for sig, into := range map[otlp.Signal]*int{otlp.Logs: &c.Logs, otlp.Traces: &c.Spans, otlp.Metrics: &c.Metrics} {
		s := &f.signals[sig]
		s.mu.Lock()
		*into = s.records
		c.FailedWrites += s.failed
		if sig == otlp.Traces {
			c.MissingParent = f.parents.missing()
		}
		s.mu.Unlock()
	}
	return c
}

var errClosed = errors.New("capture files are closed")

// close closes the files. A later capture fails.
func (f *files) close() error {
	var errs []error
	for i := range f.signals {
		s := &f.signals[i]
		s.mu.Lock()
		if s.f != nil {
			errs = append(errs, s.f.Close())
			s.f = nil
		}
		s.dead = errClosed
		s.mu.Unlock()
	}
	return errors.Join(errs...)
}
