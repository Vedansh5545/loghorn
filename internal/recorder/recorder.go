// Package recorder is the single write point for input records: it copies each
// to the log file, parses it, stores it in the live store and raises alerts.
package recorder

import (
	"bytes"
	"encoding/json"
	"sync"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/engine"
	"github.com/jimbeveridge/loghorn/internal/entry"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/textformat"
)

// Options configures a Recorder.
type Options struct {
	Sink            func(rec []byte) // copies a record to the log file; nil = none
	Store           *store.Store     // live web store; nil = none
	Input           config.Input
	Live            bool                // stamp store records with arrival time (false for replays)
	Alert           func(e entry.Entry) // called with each stored important entry; nil = none
	DedupeAfterOTLP bool                // once an OTLP record arrives, stop storing input lines that are JSON objects
	App             string              // app key of stored records that don't name their own; "" = the store's fallback
	// RunID is the run of stored plain-text records (lines that aren't a
	// JSON object), which can't name it themselves; "" = none. Only the
	// stored record gets it: Sink still gets the line unchanged.
	RunID string
	// Attrs are the run's identity fields (host.name, vcs.*), set on a
	// stored plain-text record that lacks them, as RunID is. A JSON line
	// gets them from serve's tagging instead; nil = none.
	Attrs map[string]string
	// Wait makes a stored record wait for room in the store's writer queue
	// rather than be skipped when it is full (Store.AddWait): for input that
	// is deleted once recorded, such as an adopted spool.
	Wait bool
	// Import, when set, takes the stored records instead of Store (an
	// import request: store.ImportRequest.Add); Wait does not apply.
	Import *store.ImportRequest
	// Ref is the time that completes one a line prints only in part, such as
	// glog's date without a year. Zero means the arrival time when Live, else
	// none: such a line then has no time of its own.
	Ref time.Time
	Now func() time.Time // nil = time.Now
}

// Recorder serialises records from concurrent sources.
type Recorder struct {
	o      Options
	mu     sync.Mutex
	parser *adapter.Parser
	seen   bool
}

// New returns a Recorder.
func New(o Options) *Recorder {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Recorder{o: o, parser: adapter.New(o.Input)}
}

// Line records one framed input record and returns its parsed entry, whether
// or not it was stored. rec is only valid during the call.
func (r *Recorder) Line(rec []byte) entry.Entry {
	return r.LineAt(rec, r.o.Ref)
}

// LineAt is Line with ref in place of Options.Ref, for input whose reference
// time changes from line to line.
func (r *Recorder) LineAt(rec []byte, ref time.Time) entry.Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.o.DedupeAfterOTLP && r.seen && isJSONObject(rec) {
		e := r.parser.ParseLine(rec)
		e.Received = r.o.Now()
		e.Important = engine.IsImportant(e)
		return e
	}
	return r.store(rec, ref)
}

// SetIdentity changes the app and identity attributes of records stored from
// now on; records already stored keep theirs.
func (r *Recorder) SetIdentity(app string, attrs map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.o.App, r.o.Attrs = app, attrs
}

// OTLP records one mapped OTLP line and marks OTLP as seen.
func (r *Recorder) OTLP(rec []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = true
	r.store(rec, r.o.Ref)
}

// MarkOTLP records that OTLP has arrived for this source without storing
// anything, so DedupeAfterOTLP takes effect when the OTLP records themselves
// are stored elsewhere.
func (r *Recorder) MarkOTLP() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = true
}

// SawOTLP reports whether an OTLP record has arrived.
func (r *Recorder) SawOTLP() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seen
}

// store runs the full path; the caller holds mu.
func (r *Recorder) store(rec []byte, ref time.Time) entry.Entry {
	if r.o.Sink != nil {
		r.o.Sink(rec)
	}
	now := r.o.Now()
	if ref.IsZero() && r.o.Live {
		ref = now
	}
	e := r.parser.ParseLineAt(rec, textformat.Reference{Time: ref})
	e.Received = now
	e.Important = engine.IsImportant(e)
	if r.o.Store != nil || r.o.Import != nil {
		received := time.Time{}
		if r.o.Live {
			received = now
		}
		if rc, ok := record.Normalize(e, r.o.Input); ok {
			if _, has := rc.Fields[record.RunIDField]; !has && e.JSON == nil && r.o.RunID != "" {
				rc.Fields[record.RunIDField] = r.o.RunID
			}
			if e.JSON == nil {
				for k, v := range r.o.Attrs {
					if _, has := rc.Fields[k]; !has {
						rc.Fields[k] = v
					}
				}
			}
			if rc.AppKey == "" {
				// An attr may name the app (service.namespace from the
				// child's environment), as it does for a JSON line tagged
				// with it.
				rc.AppKey = record.AppKey(rc.Fields)
			}
			if rc.AppKey == "" {
				rc.AppKey = r.o.App
			}
			switch {
			case r.o.Import != nil:
				r.o.Import.Add(rc, received)
			case r.o.Wait:
				r.o.Store.AddWait(rc, received)
			default:
				r.o.Store.Add(rc, received)
			}
		}
	}
	if e.Important && r.o.Alert != nil {
		r.o.Alert(e)
	}
	return e
}

func isJSONObject(rec []byte) bool {
	t := bytes.TrimSpace(rec)
	return len(t) > 0 && t[0] == '{' && json.Valid(t)
}
