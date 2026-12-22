package serve

import (
	"encoding/json"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/ingest"
	"github.com/jimbeveridge/loghorn/internal/otlp"
	"github.com/jimbeveridge/loghorn/internal/recorder"
	"github.com/jimbeveridge/loghorn/internal/store"
)

// idleRun is how long a run may send nothing before its recorder is dropped.
// A run that resumes later gets a fresh one with the same settings.
const idleRun = 10 * time.Minute

// router sends each arriving record through the right recorder: a run's lines
// through that run's own (its input settings, its app), OTLP logs through
// the general one. A run whose command also sends OTLP gets the dedupe today's
// wrapper had: once OTLP with its run id arrives, its JSON stdout lines are no
// longer stored.
type router struct {
	st      *store.Store
	input   config.Input
	now     func() time.Time
	general *recorder.Recorder

	mu     sync.Mutex
	runs   map[string]*runRec
	marked map[string]time.Time // OTLP seen for a run that hasn't sent a line yet
	// learned holds the identity a run's child announced over OTLP before
	// the run sent a line; evicted like marked.
	learned map[string]*learnedID
}

type runRec struct {
	rec     *recorder.Recorder
	last    time.Time
	id      atomic.Pointer[runIdent] // what its lines are tagged with now
	learned bool                     // the child's service has been taken
}

// runIdent is how a run's lines are named: the service and the identity
// attributes (the run's own, plus service.namespace once known). Immutable.
type runIdent struct {
	service string
	attrs   map[string]string
}

// learnedID is a child's service.name and service.namespace, as its first
// OTLP record named them.
type learnedID struct {
	service, namespace string
	at                 time.Time
}

func newRouter(st *store.Store, in config.Input, now func() time.Time) *router {
	return &router{
		st: st, input: in, now: now,
		general: recorder.New(recorder.Options{Store: st, Input: in, Live: true, Now: now}),
		runs:    map[string]*runRec{},
		marked:  map[string]time.Time{},
		learned: map[string]*learnedID{},
	}
}

// runLine records a run's line tagged with its service, run and identity.
func (r *router) runLine(l otlp.RunLine) {
	rr := r.recorderFor(l)
	id := rr.id.Load()
	rr.rec.Line(ingest.TagRecord(l.Line, id.service, l.RunID, id.attrs))
}

func (r *router) recorderFor(l otlp.RunLine) *runRec {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if rr, ok := r.runs[l.RunID]; ok {
		rr.last = now
		return rr
	}
	in := r.input
	if len(l.Input) > 0 {
		// Decode over serve's own settings, so a key the run left out keeps
		// serve's value; a broken document leaves them all.
		try := r.input
		if json.Unmarshal(l.Input, &try) == nil {
			in = try
		}
	}
	rr := &runRec{last: now}
	rr.id.Store(&runIdent{service: l.Service, attrs: l.Attrs})
	rr.rec = recorder.New(recorder.Options{
		Store: r.st, Input: in, Live: true, Now: r.now,
		DedupeAfterOTLP: true, App: l.Service, RunID: l.RunID, Attrs: l.Attrs,
	})
	if _, ok := r.marked[l.RunID]; ok {
		rr.rec.MarkOTLP()
		delete(r.marked, l.RunID)
	}
	if k, ok := r.learned[l.RunID]; ok {
		rr.take(k)
		delete(r.learned, l.RunID)
	}
	r.runs[l.RunID] = rr
	return rr
}

// take adopts a child's announced service for the run's later lines: the
// service.name, and service.namespace when there is one (which names the
// app), merged over the identity the run already carries.
func (rr *runRec) take(k *learnedID) {
	rr.learned = true
	cur := rr.id.Load()
	attrs := maps.Clone(cur.attrs)
	if attrs == nil {
		attrs = map[string]string{}
	}
	app := k.service
	if k.namespace != "" {
		attrs["service.namespace"] = k.namespace
		app = k.namespace
	}
	if app == "" {
		app = cur.service
	}
	service := cur.service
	if k.service != "" {
		service = k.service
	}
	rr.id.Store(&runIdent{service: service, attrs: attrs})
	// The recorder's fields are untagged plain text, which names its service
	// itself.
	rec := maps.Clone(attrs)
	if k.service != "" {
		rec["service.name"] = k.service
	}
	rr.rec.SetIdentity(app, rec)
}

func (r *router) otlpLog(line []byte) {
	r.general.OTLP(line)
	r.learn(line, true)
}

// otlpSpan lets a span count as the child's OTLP: it names the run's service
// but is stored by the span path, not here.
func (r *router) otlpSpan(line []byte) {
	r.learn(line, false)
}

// learn reads a mapped OTLP line (log or span) for its run id; the first one
// of a run names the child's service. A log also marks the run for dedupe.
func (r *router) learn(line []byte, isLog bool) {
	var x struct {
		RunID    string `json:"loghorn.run.id"`
		Service  string `json:"service.name"`
		Resource struct {
			Namespace string `json:"service.namespace"`
		} `json:"otel.resource"`
	}
	if json.Unmarshal(line, &x) != nil || x.RunID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k := &learnedID{service: x.Service, namespace: x.Resource.Namespace, at: r.now()}
	named := k.service != "" || k.namespace != ""
	if rr, ok := r.runs[x.RunID]; ok {
		rr.last = k.at
		if isLog {
			rr.rec.MarkOTLP()
		}
		if named && !rr.learned {
			rr.take(k)
		}
		return
	}
	if isLog {
		r.marked[x.RunID] = k.at
	}
	if _, ok := r.learned[x.RunID]; named && !ok {
		r.learned[x.RunID] = k
	}
}

// evict forgets runs and marks last touched before cutoff.
func (r *router) evict(cutoff time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, rr := range r.runs {
		if rr.last.Before(cutoff) {
			delete(r.runs, id)
		}
	}
	for id, t := range r.marked {
		if t.Before(cutoff) {
			delete(r.marked, id)
		}
	}
	for id, k := range r.learned {
		if k.at.Before(cutoff) {
			delete(r.learned, id)
		}
	}
}
