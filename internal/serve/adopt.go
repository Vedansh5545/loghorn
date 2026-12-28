package serve

import (
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/incoming"
	"github.com/jimbeveridge/loghorn/internal/ingest"
	"github.com/jimbeveridge/loghorn/internal/recorder"
)

// adopt moves every ended run recorded while serve was down into the store,
// through a recorder with that run's input settings and app,
// then deletes its folder. A run still writing is left for a later call.
// Each record waits for room in the writer's queue rather than be skipped,
// since the folder is its only other copy; and a store kept in memory
// adopts nothing, leaving the folder for the next serve.
func (s *Server) adopt() {
	if s.memory {
		return
	}
	list, err := incoming.List(s.o.DataDir)
	if err != nil {
		s.logf("listing incoming runs: %v", err)
		return
	}
	for _, p := range list {
		if p.Locked {
			continue
		}
		in := p.Meta.Input
		if in == (config.Input{}) {
			in = s.o.Config.Input
		}
		rec := recorder.New(recorder.Options{
			Store: s.st, Input: in, App: p.Meta.App,
			RunID: p.Meta.RunID, Attrs: p.Meta.Attrs, Wait: true,
		})
		n := 0
		err := incoming.Adopt(p, func(line []byte, mod time.Time) {
			rec.LineAt(ingest.TagRecord(line, p.Meta.App, p.Meta.RunID, p.Meta.Attrs), mod)
			n++
		}, s.adoptSpan)
		if err != nil {
			s.logf("adopting run %s: %v", p.Meta.RunID, err)
			continue
		}
		s.logf("adopted run %s (%s, %d records) recorded while serve was down", p.Meta.RunID, p.Meta.App, n)
	}
}
