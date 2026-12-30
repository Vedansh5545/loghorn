package duckstore

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jimbeveridge/loghorn/internal/record"
)

// ImportDir is the folder, in the data folder, of the import sink's scratch
// files: import-<n>.duckdb, each attached as import_<n>.
const ImportDir = "duckdb-import"

// importBatchBytes is the _raw a scratch part takes before the sink starts
// another (256 MiB). A variable so tests can lower it.
var importBatchBytes int64 = 256 << 20

// importPart is one scratch file of the import sink and its records table.
// closed: the sink writes no more to it (rotate); it waits to be published.
type importPart struct {
	p        *part
	n        int
	path     string
	rawBytes int64
	closed   bool
	// published: its side tables are in the database file (publishImport
	// step 3), so it is never published again. Set by the publish.
	published bool
}

// ImportSink writes import requests into scratch DuckDB files attached
// beside the database file, on a connection of its own, so an import never
// waits for the live writer nor holds it up. Its rows are read through the
// views at once; they are not hot (hotIDs), so no archive is read with the
// hot filter for them.
//
// Lock order: mu, then Engine.impMu, then wmu, then schemaMu. Nothing takes
// mu while holding any of those. Everything below is guarded by mu.
type ImportSink struct {
	e       *Engine
	mu      sync.Mutex
	c       *sql.Conn
	ix      *indexer
	open    *importPart   // the part being written, or nil
	pending []*importPart // closed parts not yet published
	running int           // requests begun (Import) and not Done
	closed  bool          // closeImports ran: no more requests
	idle    *time.Timer   // publishes the open part once requests stop (idlePublish)
	warned  map[string]bool
	// publishing: a background publisher (publishPending) runs; pubWG
	// counts it, for closeImports to wait on.
	publishing bool
	pubWG      sync.WaitGroup
}

// errStopping is what a request gets once the sink is closed.
var errStopping = errors.New("serve is stopping")

// Import gives the engine's import sink, making it on first use, and counts
// a request begun: the caller calls Done when the request ends. It fails for
// an engine without the database file, and once the sink is closed.
func (e *Engine) Import() (*ImportSink, error) {
	if e.files == nil {
		return nil, errors.New("duckdb: an import needs the database file")
	}
	e.impMu.Lock()
	k, err := e.sinkLocked()
	e.impMu.Unlock()
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return nil, errStopping
	}
	k.running++
	if k.idle != nil {
		k.idle.Stop()
	}
	return k, nil
}

// sinkLocked gives the engine's import sink, making it if there is none.
// With impMu held.
func (e *Engine) sinkLocked() (*ImportSink, error) {
	if e.imp != nil {
		return e.imp, nil
	}
	c, err := e.db.Conn(bg)
	if err != nil {
		return nil, fmt.Errorf("duckdb: %w", err)
	}
	k := &ImportSink{e: e, c: c, warned: map[string]bool{}}
	k.ix = newIndexer(
		func(pk pidKey) (pidSession, bool) { return e.loadSessionOn(k.c, k.warnf, pk) },
		func(pk procKey) bool { return e.loadTestOn(k.c, k.warnf, pk) })
	e.wmu.Lock()
	k.ix.runAttrs = e.ix.runAttrs
	e.wmu.Unlock()
	e.imp = k
	return k, nil
}

// attachImports attaches, at open, the scratch files an earlier run left in
// ImportDir (import-<n>.duckdb, in n order) as imported parts, so their rows
// are read (and seed MaxSeq) at once, and gives out scratch numbers above
// theirs. A file a crash left half made gets its missing tables. A file that
// can't be attached fails the open: its rows' ids would otherwise be given
// out again.
func (e *Engine) attachImports() error {
	dir := filepath.Join(e.files.Dir, ImportDir)
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	var ns []int
	for _, de := range ents {
		if n, ok := importN(de.Name()); ok && de.Name() == scratchName(n) {
			ns = append(ns, n)
		}
	}
	slices.Sort(ns)
	for _, n := range ns {
		path := filepath.Join(dir, scratchName(n))
		p := &part{alias: "import_" + strconv.Itoa(n), imported: true}
		if err := e.exec("ATTACH " + lit(path) + " AS " + ident(p.alias)); err != nil {
			return fmt.Errorf("%s: %w", path, errors.New(firstLine(err)))
		}
		for _, ddl := range []string{tableDDL(p.ref()), fieldsDDL(p.fieldsRef()), instancesDDL(p.instancesRef())} {
			if err := e.exec(ddl); err != nil {
				return fmt.Errorf("%s: %w", path, errors.New(firstLine(err)))
			}
		}
		e.parts = append(e.parts, p)
		e.impMu.Lock()
		e.impNext = max(e.impNext, n+1)
		e.impMu.Unlock()
	}
	return nil
}

// pendImports makes the scratch parts still attached after recovery the
// sink's pending ones (making the sink), to be published once idle (start)
// or at Close.
func (e *Engine) pendImports() error {
	var pend []*importPart
	for _, p := range e.parts {
		if !p.imported {
			continue
		}
		n, err := strconv.Atoi(strings.TrimPrefix(p.alias, "import_"))
		if err != nil {
			return fmt.Errorf("duckdb: import part %s: %w", p.alias, err)
		}
		pend = append(pend, &importPart{p: p, n: n, path: filepath.Join(e.files.Dir, ImportDir, scratchName(n)), closed: true})
	}
	if len(pend) == 0 {
		return nil
	}
	e.impMu.Lock()
	k, err := e.sinkLocked()
	e.impMu.Unlock()
	if err != nil {
		return err
	}
	k.mu.Lock()
	k.pending = append(k.pending, pend...)
	k.mu.Unlock()
	return nil
}

// armPending starts the idle timer for parts pending at open (pendImports).
func (e *Engine) armPending() {
	e.impMu.Lock()
	k := e.imp
	e.impMu.Unlock()
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.pending) > 0 && !k.closed && k.running == 0 && k.idle == nil {
		k.idle = time.AfterFunc(e.importIdle, k.idlePublish)
	}
}

// scratchName is scratch file n's name.
func scratchName(n int) string { return "import-" + strconv.Itoa(n) + ".duckdb" }

// Done ends a request Import began. Once none is under way, the open part
// is published after Engine.importIdle (idlePublish), unless another
// request begins first.
func (k *ImportSink) Done() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.running--
	if k.running == 0 && !k.closed {
		if k.idle != nil {
			k.idle.Stop()
		}
		k.idle = time.AfterFunc(k.e.importIdle, k.idlePublish)
	}
}

// idlePublish closes the open part and publishes the pending ones, when no
// request is under way.
func (k *ImportSink) idlePublish() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed || k.running > 0 {
		return
	}
	k.rotate()
	k.kick()
}

// warnf warns msg through the engine's warn, once per first line. Sink
// side, with mu held: Engine.warned is the writer's.
func (k *ImportSink) warnf(msg string) {
	key := firstLine(errors.New(msg))
	if k.warned[key] {
		return
	}
	k.warned[key] = true
	k.e.warn(msg)
}

// Write stores recs in the open scratch part (opening one if none is), with
// their tallies and _instances rows; they are readable when it returns. A
// record refused for its own data is skipped and counted in refused. When
// the part itself fails (a probe after a refused record fails too), Write
// returns the error: the file is at fault. It never touches the database
// file or the in-memory tables, nor fails the live writer. from is the id of
// the request's first record: a test mark in recs relabels its process's rows
// from there on. An earlier import's rows keep their marks, whether they are
// still in the part or already published (D-068); those of one under way at the
// same time may not.
func (k *ImportSink) Write(recs []record.Record, from int64) (refused int, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return 0, errStopping
	}
	if len(recs) == 0 {
		return 0, nil
	}
	var raw int64
	for _, r := range recs {
		raw += int64(len(r.Raw))
	}
	// A part already holding rows that this write would take past the batch
	// bound is closed first, so a part holds at most about one batch.
	if k.open != nil && k.open.rawBytes > 0 && k.open.rawBytes+raw > importBatchBytes {
		k.rotate()
	}
	if k.open == nil {
		if err := k.openPart(); err != nil {
			return 0, err
		}
	}
	ip := k.open
	e := k.e
	err = k.writeLocked(ip, recs, from, &refused)
	k.ownerOnly(ip)
	ip.rawBytes += raw
	e.version.Add(1)
	if err != nil {
		return refused, err
	}
	if ip.rawBytes >= importBatchBytes {
		k.rotate()
	}
	return refused, nil
}

// writeLocked writes recs to ip in one transaction, or else one record at a
// time, holding schemaMu for reading so the views it reads (the indexer's
// loads) and the part stay in place.
func (k *ImportSink) writeLocked(ip *importPart, recs []record.Record, from int64, refused *int) error {
	e := k.e
	e.schemaMu.RLock()
	defer e.schemaMu.RUnlock()
	if e.writeTx(k.c, k.ix, ip.p, recs, from) == nil {
		return nil
	}
	var first error
	for i := range recs {
		err := e.writeTx(k.c, k.ix, ip.p, recs[i:i+1], from)
		if err == nil {
			continue
		}
		if perr := e.probe(k.c, ip.p); perr != nil {
			return fmt.Errorf("duckdb: import into %s: %s", ip.path, firstLine(perr))
		}
		*refused++
		if first == nil {
			first = err
		}
	}
	if first != nil {
		k.warnf(fmt.Sprintf("loghorn: DuckDB refused imported record(s) it could not store (%v); they are skipped, and later records refused this way are skipped without another warning", firstLine(first)))
	}
	return nil
}

// rotate closes the open part: it takes no more writes and is published in
// the background (kick). With mu held.
func (k *ImportSink) rotate() {
	if k.open == nil {
		return
	}
	k.open.closed = true
	k.pending = append(k.pending, k.open)
	k.open = nil
	k.kick()
}

// kick starts the background publisher, unless one runs, none is pending or
// the sink is closed (closeImports then publishes itself). With mu held.
func (k *ImportSink) kick() {
	if k.closed || k.publishing || len(k.pending) == 0 {
		return
	}
	k.publishing = true
	k.pubWG.Add(1)
	go func() {
		defer k.pubWG.Done()
		k.drain()
	}()
}

// drain publishes the pending parts one at a time, oldest first, taking mu
// only to pick the next one (never while the publish holds wmu). It stops
// at a part left pending: a failed publish (warned once) or one put off
// (publishImport step 0); the next trigger tries it again. It clears
// publishing in the same mu hold that decides to stop, so a part rotate
// pends after that hold is kicked into a new publisher, never missed.
func (k *ImportSink) drain() {
	for {
		k.mu.Lock()
		if len(k.pending) == 0 {
			k.publishing = false
			k.mu.Unlock()
			return
		}
		ip := k.pending[0]
		k.mu.Unlock()
		err := k.e.publishImport(ip)
		k.mu.Lock()
		// A part the stopImportAfter hook stopped is left as a crash leaves
		// it, for the next open.
		done := ip.published || errors.Is(err, errStopped)
		if done {
			k.pending = slices.DeleteFunc(k.pending, func(x *importPart) bool { return x == ip })
		}
		if err != nil && !errors.Is(err, errStopped) {
			k.warnf(fmt.Sprintf("loghorn: DuckDB: publishing import %s failed (%s); it stays in %s/ and is tried again later", filepath.Base(ip.path), firstLine(err), ImportDir))
		}
		if !done {
			k.publishing = false
		}
		k.mu.Unlock()
		if !done {
			return
		}
	}
}

// openPart makes and attaches the next scratch file, creates its tables on
// the sink's connection, and adds it to the engine's parts and views. With
// mu held.
func (k *ImportSink) openPart() error {
	e := k.e
	dir := filepath.Join(e.files.Dir, ImportDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("duckdb: import: %w", err)
	}
	n, err := e.nextImportN(dir)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, scratchName(n))
	p := &part{alias: "import_" + strconv.Itoa(n), imported: true}
	if err := execOn(k.c, "ATTACH "+lit(path)+" AS "+ident(p.alias)); err != nil {
		return fmt.Errorf("duckdb: import: %s: %s", path, firstLine(err))
	}
	os.Chmod(path, 0o600)
	for _, ddl := range []string{tableDDL(p.ref()), fieldsDDL(p.fieldsRef()), instancesDDL(p.instancesRef())} {
		if err := execOn(k.c, ddl); err != nil {
			execOn(k.c, "DETACH "+ident(p.alias))
			return fmt.Errorf("duckdb: import: %s: %s", path, firstLine(err))
		}
	}
	e.wmu.Lock()
	e.schemaMu.Lock()
	e.parts = append(e.parts, p)
	err = e.rebuildViews()
	if err != nil {
		e.parts = e.parts[:len(e.parts)-1]
		e.rebuildViews()
	}
	e.version.Add(1)
	e.schemaMu.Unlock()
	e.wmu.Unlock()
	if err != nil {
		execOn(k.c, "DETACH "+ident(p.alias))
		return fmt.Errorf("duckdb: import: %s", firstLine(err))
	}
	k.open = &importPart{p: p, n: n, path: path}
	return nil
}

// nextImportN gives out the next scratch number: one more than the largest
// in dir (a file or its write-ahead log) and every one given out this run.
func (e *Engine) nextImportN(dir string) (int, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0, fmt.Errorf("duckdb: import: %w", err)
	}
	e.impMu.Lock()
	defer e.impMu.Unlock()
	n := e.impNext
	for _, de := range ents {
		if m, ok := importN(de.Name()); ok {
			n = max(n, m+1)
		}
	}
	n = max(n, 1)
	e.impNext = n + 1
	return n, nil
}

// importN is the n of a scratch file's name, import-<n>.duckdb, or of a
// file DuckDB keeps beside it (import-<n>.duckdb.wal).
func importN(name string) (int, bool) {
	rest, ok := strings.CutPrefix(name, "import-")
	if !ok {
		return 0, false
	}
	i := strings.Index(rest, ".duckdb")
	if i <= 0 {
		return 0, false
	}
	n, err := strconv.Atoi(rest[:i])
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// ownerOnly makes ip's write-ahead log 0600 like the file (see
// Engine.ownerOnly).
func (k *ImportSink) ownerOnly(ip *importPart) {
	wal := ip.path + ".wal"
	if fi, err := os.Stat(wal); err == nil && fi.Mode().Perm() != 0o600 {
		os.Chmod(wal, 0o600)
	}
}

// closeConn closes the sink's connection, at the engine's close.
func (k *ImportSink) closeConn() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.closed = true
	if k.c != nil {
		k.c.Close()
		k.c = nil
	}
}
