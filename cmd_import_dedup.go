package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/maphash"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// dupKeys are the records a run's artifacts hold, to tell which job-log lines
// say the same thing: an app that prints its logs and also exports them gives
// both. A record's key is its time to the millisecond, its message and its
// span ID; without all three it has none, so plain text is never matched
// (GitHub's stamp says when a line was printed, and messages repeat). Matches
// are one for one. The zero value is empty and ready.
type dupKeys struct {
	n map[uint64]uint32
}

// dupSeed hashes every key, so that two sets of keys can be merged.
var dupSeed = maphash.MakeSeed()

// add takes a key from an artifact's log line, as otlp.MapLogs makes it.
func (d *dupKeys) add(line []byte) {
	var in config.Input
	if k, ok := dupKey(line, adapter.New(in), in); ok {
		d.put(k, 1)
	}
}

// merge adds the keys of o.
func (d *dupKeys) merge(o dupKeys) {
	for k, n := range o.n {
		d.put(k, n)
	}
}

func (d *dupKeys) put(k uint64, n uint32) {
	if d.n == nil {
		d.n = map[uint64]uint32{}
	}
	d.n[k] += n
}

// filter drops from entries (a job's log as ghLogData made it) each JSON line
// that matches a key not yet used up, and returns what is left and how many it
// dropped. A line is read as serve reads it, without GitHub's stamp, so only a
// time of its own counts.
func (d *dupKeys) filter(entries []byte, in config.Input) (kept []byte, dropped int) {
	if len(d.n) == 0 {
		return entries, 0
	}
	parser := adapter.New(in)
	kept = make([]byte, 0, len(entries))
	for rest := entries; len(rest) > 0; {
		line := rest
		if i := bytes.IndexByte(rest, '\n'); i >= 0 {
			line = rest[:i+1]
		}
		rest = rest[len(line):]
		obj := bytes.TrimSpace(line)
		if stamp, after, ok := bytes.Cut(obj, []byte(" ")); ok && len(stamp) > 0 && stamp[len(stamp)-1] == 'Z' {
			if _, err := time.Parse(time.RFC3339Nano, string(stamp)); err == nil {
				obj = bytes.TrimSpace(after)
			}
		}
		// Parsing costs, so only JSON that can name a span: in those letters,
		// or with letters as \u escapes.
		if len(obj) > 0 && obj[0] == '{' && (bytes.Contains(obj, []byte("span")) || bytes.Contains(obj, []byte(`\u`))) && json.Valid(obj) {
			if k, ok := dupKey(obj, parser, in); ok && d.n[k] > 0 {
				d.n[k]--
				dropped++
				continue
			}
		}
		kept = append(kept, line...)
	}
	return kept, dropped
}

// dupKey is the key of the log record serve would make of line; false when it
// has none. The time is timestamp or time, as RFC 3339 or as milliseconds
// since 1970, and the message is message or msg, as JavaScript loggers write
// them.
func dupKey(line []byte, parser *adapter.Parser, in config.Input) (uint64, bool) {
	r, ok := record.Normalize(parser.ParseLine(line), in)
	if !ok || r.Source != record.SourceLog {
		return 0, false
	}
	var ms int64
	switch v := r.Fields["timestamp"].(type) {
	case string:
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return 0, false
		}
		ms = t.UnixMilli()
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, false
		}
		ms = int64(f)
	default:
		return 0, false
	}
	msg, _ := r.Fields["message"].(string)
	if msg == "" {
		msg, _ = r.Fields["msg"].(string)
	}
	_, span := record.TraceRef(r.Fields)
	// Cleaned line by line and joined: an artifact's record keeps its line
	// breaks, and ghjob.LogEntries takes a job line's out.
	var clean strings.Builder
	for l := range strings.SplitSeq(msg, "\n") {
		clean.WriteString(ghjob.CleanText(l))
	}
	if clean.Len() == 0 || span == "" {
		return 0, false
	}
	var h maphash.Hash
	h.SetSeed(dupSeed)
	var head [16]byte
	binary.LittleEndian.PutUint64(head[:8], uint64(ms))
	binary.LittleEndian.PutUint64(head[8:], uint64(len(span)))
	h.Write(head[:])
	h.WriteString(span)
	h.WriteString(clean.String())
	return h.Sum64(), true
}
