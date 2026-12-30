// Package duckstore keeps loghorn's records in DuckDB: one fixed table,
// records, for logs and spans alike, with the common fields as columns,
// every normalized field in a JSON attributes column, and the record as
// captured in _raw.
// The views all_records (with all_app_records and all_test_records, its two
// modes) and all_fields in the session's own in-memory
// catalog cover every table and archive; the web view reads only those.
package duckstore

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	duckdb "github.com/duckdb/duckdb-go/v2"
	"golang.org/x/sync/semaphore"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

const (
	// MaxQueue bounds the records waiting to be written; past it, live
	// records are skipped, and lost.
	MaxQueue = 200_000
	// maxBatch caps the records written in one batch.
	maxBatch = 20_000
	// MaxBatch is maxBatch, for callers that batch their own writes (an
	// import request's ImportSink.Write).
	MaxBatch = maxBatch
)

// memoryLimit caps DuckDB's buffer pool in bytes (its default is 80% of
// RAM); past it DuckDB spills to temporary files. It comes from the RAM
// (memoryFor), and the thread count from it (threadsFor). exportParquet
// sizes its work from it. A variable so tests can lower it.
var memoryLimit = memoryFor(physicalMemory())

// item is one queued write: a record, or a time to give records already
// queued or written.
type item struct {
	r    record.Record
	fill *fill
}

type fill struct {
	recs []record.Record
	t    time.Time
}

// Engine is one session's DuckDB instance and its writer.
type Engine struct {
	connector *duckdb.Connector
	db        *sql.DB
	wc        *sql.Conn // the writer's connection
	in        config.Input
	parser    *adapter.Parser // for in; stateless, so shared by rebuilds
	warn      func(string)

	mu        sync.Mutex
	cond      *sync.Cond
	queue     []item
	reserved  int    // queue slots held by Reserve, not yet filled
	added     uint64 // records accepted by Add (queued or skipped)
	committed uint64 // records written or given up on
	closing   bool
	wdone     chan struct{}
	maxQueue  int  // MaxQueue, unless SetMaxQueue changed it
	overflow  bool // the queue overflowed (warned once)
	skipped   int  // records skipped for DuckDB this run, and lost

	// Writer state: touched with wmu held (the writer goroutine, Archive,
	// Failed), or before the writer starts and after it stops.
	wmu    sync.Mutex
	parts  []*part      // every records table: memory, then the file's
	dest   *part        // the table new records go to
	mem    *part        // the in-memory table
	files  *FileOptions // nil: memory only
	failed bool         // a file write failed: the rest goes to memory
	// failWrites and failArchive make file writes and archive checks fail
	// (tests).
	failWrites, failArchive bool
	rejectRow               func(record.Record) bool // tests: rows to refuse as bad data
	tmpDir                  string                   // an in-memory engine's spill folder: made when DuckDB spills, removed at Close
	failHotDays             bool                     // tests: the hot days can't be read
	noHotFilter             bool                     // tests: archives are read without leaving out the hot ids (archiveSelects)
	stopCommitAfter         int                      // tests: stop a commit after step 1 (first rename), 2 (renames) or 3 (view swap); see commit
	failReplaceSync         bool                     // tests: the folder sync after commit removes the replaced files fails
	failImport              bool                     // tests: writes and probes on an import part fail
	stopImportAfter         int                      // tests: stop a publish at its step k (1-6); see publishImport
	afterImportExport       func() error             // tests: runs after a publish's export; an error stops it there
	importIdle              time.Duration            // how long the sink waits with no request before publishing (defaultImportIdle)
	warned                  map[string]bool          // warnings already given
	ix                      *indexer                 // assigns records to _instances rows

	// impMu guards imp and impNext. It comes after the sink's mutex and
	// before wmu in the lock order.
	impMu   sync.Mutex
	imp     *ImportSink // made by the first Import
	impNext int         // the least scratch number not yet given out (nextImportN)

	// modelSem guards the table model's views and model, the DDL last
	// applied: WithModel replaces them holding all of it (modelShares), and
	// a query over them holds one share. A semaphore, since a wait for it
	// ends with the caller's context.
	modelSem *semaphore.Weighted
	model    string
	arch     archiveState

	// schemaMu keeps queries off the views while the writer changes what
	// they read (archiving a day).
	schemaMu sync.RWMutex
	version  atomic.Uint64

	written atomic.Int64 // see Written; stored only by the live writer
	baseID  int64        // written as it was at open
}

// OpenMemory opens an engine holding everything in memory, for replays and
// tests. warn reports problems (once each) to the user.
func OpenMemory(in config.Input, warn func(string)) (*Engine, error) {
	e, err := open(in, warn)
	if err != nil {
		return nil, err
	}
	if err := e.rebuildViews(); err != nil {
		e.closeDB()
		return nil, err
	}
	if err := e.harden(); err != nil {
		e.closeDB()
		return nil, err
	}
	e.start()
	return e, nil
}

// harden shuts the database off from everything outside its own files once
// they are open: no file or network access outside the data folder (where
// the archives are written and read, and DuckDB spills), and no extension
// installed or loaded on demand. SQL from the command line then cannot reach
// the machine even through a query the guard did not foresee.
func (e *Engine) harden() error {
	stmts := []string{"SET autoinstall_known_extensions = false", "SET autoload_known_extensions = false"}
	var dir, tmp string
	if e.files != nil {
		dir = filepath.Clean(e.files.Dir) + string(filepath.Separator)
		tmp = filepath.Join(dir, ".duckdb-tmp")
	} else {
		// In memory there is no data folder: spill to a folder of this
		// engine's own, not to .tmp in the working directory. Making it
		// here finds a unique name and shows the place is writable; it is
		// removed at once, or every engine never closed would leave an
		// empty one (#54). DuckDB makes it again when it first spills, and
		// removes it when it closes. When the system temp folder can't take it
		// (TMPDIR missing or unwritable), the engine doesn't spill, and says so:
		// past memory_limit large queries fail, and so do writes, whose records
		// are lost, since the in-memory tables spill there too.
		if t, err := os.MkdirTemp("", "loghorn-duckdb-"); err == nil {
			os.Remove(t)
			e.tmpDir = t
			dir, tmp = t+string(filepath.Separator), t
		} else {
			e.warn(fmt.Sprintf("loghorn: no temp folder (%v): DuckDB can't spill to disk, so once it uses %d MiB of memory, new records are lost and large queries fail; set TMPDIR (TMP on Windows) to a writable folder", err, memoryLimit>>20))
		}
	}
	if dir == "" {
		stmts = append(stmts, "SET temp_directory = ''")
	} else {
		stmts = append(stmts,
			"SET allowed_directories = ["+lit(dir)+"]",
			"SET temp_directory = "+lit(tmp))
	}
	// Last: once the configuration is locked, no SQL can undo the above.
	// Nothing may SET anything after this (open's memory_limit and threads run first).
	stmts = append(stmts, "SET enable_external_access = false", "SET lock_configuration = true")
	for _, st := range stmts {
		if err := e.exec(st); err != nil {
			return fmt.Errorf("duckdb: %s: %w", st, err)
		}
	}
	return nil
}

// open starts DuckDB with the in-memory tables, which also take a file
// write that failed.
func open(in config.Input, warn func(string)) (*Engine, error) {
	c, err := duckdb.NewConnector("", nil)
	if err != nil {
		return nil, fmt.Errorf("duckdb: %w", err)
	}
	db := sql.OpenDB(c)
	wc, err := db.Conn(context.Background())
	if err != nil {
		db.Close()
		c.Close()
		return nil, fmt.Errorf("duckdb: %w", err)
	}
	if warn == nil {
		warn = func(string) {}
	}
	e := &Engine{modelSem: semaphore.NewWeighted(modelShares), connector: c, db: db, wc: wc, in: in, parser: adapter.New(in), warn: warn,
		warned: map[string]bool{}, importIdle: defaultImportIdle}
	e.cond = sync.NewCond(&e.mu)
	e.ix = newIndexer(
		func(k pidKey) (pidSession, bool) { return e.loadSessionOn(e.wc, e.warnOnce, k) },
		func(k procKey) bool { return e.loadTestOn(e.wc, e.warnOnce, k) })
	e.maxQueue = MaxQueue
	for _, st := range []string{
		"SET memory_limit = " + lit(strconv.FormatInt(memoryLimit>>20, 10)+"MiB"),
		"SET threads = " + strconv.Itoa(threadsFor(memoryLimit, runtime.NumCPU())),
	} {
		if err := e.exec(st); err != nil {
			e.closeDB()
			return nil, err
		}
	}
	p := &part{alias: "memory", writable: true}
	for _, ddl := range []string{tableDDL(p.ref()), fieldsDDL(p.fieldsRef()), instancesDDL(p.instancesRef())} {
		if err := e.exec(ddl); err != nil {
			e.closeDB()
			return nil, err
		}
	}
	e.mem, e.dest, e.parts = p, p, []*part{p}
	return e, nil
}

func (e *Engine) start() {
	e.wdone = make(chan struct{})
	go e.writer()
	e.armPending()
}

// ReadLock keeps the views' tables in place while a query runs; call the
// returned func when done.
func (e *Engine) ReadLock() (unlock func()) {
	e.schemaMu.RLock()
	return e.schemaMu.RUnlock
}

// TryReadLock is ReadLock without waiting: ok is false while the writer
// holds the lock or waits to take it.
func (e *Engine) TryReadLock() (unlock func(), ok bool) {
	if !e.schemaMu.TryRLock() {
		return nil, false
	}
	return e.schemaMu.RUnlock, true
}

// DB is the session's database, for read queries.
func (e *Engine) DB() *sql.DB { return e.db }

// QueryContext runs a read query.
func (e *Engine) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return e.db.QueryContext(ctx, q, args...)
}

// Version changes whenever written data changes.
func (e *Engine) Version() uint64 { return e.version.Load() }

// Written is the highest _id the live writer has finished with: committed,
// or refused. At open it is the highest stored _id (see loadWritten). It
// never falls, and imports don't move it.
func (e *Engine) Written() int64 { return e.written.Load() }

// BaseID is Written as it was at open.
func (e *Engine) BaseID() int64 { return e.baseID }

// Skipped is the number of records skipped, and so lost, this run.
func (e *Engine) Skipped() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.skipped
}

// Add queues r for writing; r.Seq is its _id. It never blocks on DuckDB:
// past the queue bound the record is skipped, and so lost, and counted (see
// closeFiles). Input that must not be lost reserves its slot first
// (Reserve, then AddReserved); Store.AddWait does that before taking s.mu,
// so its wait never holds up a live Add.
func (e *Engine) Add(r record.Record) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.added++
	if e.closing {
		e.committed++
		return
	}
	if len(e.queue) >= e.maxQueue {
		e.committed++
		e.skipped++
		if !e.overflow {
			e.overflow = true
			e.warn("loghorn: DuckDB writer is behind; records past its queue are skipped and lost")
		}
		return
	}
	e.queue = append(e.queue, item{r: r})
	e.cond.Broadcast()
}

// Reserve waits for room in the writer's queue and holds one slot for a
// later AddReserved (or Unreserve). Reservations stop at half the queue, so
// a waiting producer always leaves the other half to Add (D-058). It
// returns at once once the engine is closing.
func (e *Engine) Reserve() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for len(e.queue)+e.reserved >= max(1, e.maxQueue/2) && !e.closing {
		e.cond.Wait()
	}
	e.reserved++
}

// AddReserved queues r in a slot Reserve held. It never skips: the slot
// was counted against the queue bound when it was reserved.
func (e *Engine) AddReserved(r record.Record) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.reserved--
	e.added++
	if e.closing {
		e.committed++
		return
	}
	e.queue = append(e.queue, item{r: r})
	e.cond.Broadcast()
}

// Unreserve gives back a slot Reserve held without queueing anything.
func (e *Engine) Unreserve() {
	e.mu.Lock()
	e.reserved--
	e.cond.Broadcast()
	e.mu.Unlock()
}

// PauseWriter holds the writer before its next batch until resume is
// called (for tests, like SetMaxQueue). To park the writer: PauseWriter,
// Add one record, wait for Queued() == 0; it then holds that batch on wmu
// and takes nothing else.
// A store's first import makes the import sink under wmu, so a test that
// imports while the writer is paused must import once before pausing it, or
// it deadlocks.
func (e *Engine) PauseWriter() (resume func()) {
	e.wmu.Lock()
	return e.wmu.Unlock
}

// Queued is the number of items in the writer's queue (for tests).
func (e *Engine) Queued() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.queue)
}

// SetMaxQueue changes the queue bound (for tests and tuning).
func (e *Engine) SetMaxQueue(n int) {
	e.mu.Lock()
	e.maxQueue = n
	e.mu.Unlock()
}

// SetImportIdle changes how long the import sink waits, once no request is
// under way, before it publishes (for tests, like SetMaxQueue). Set it before
// imports begin.
func (e *Engine) SetImportIdle(d time.Duration) {
	e.impMu.Lock()
	e.importIdle = d
	e.impMu.Unlock()
}

// SetRejectRow makes the writers (live and import) refuse every row reject
// matches as bad data; nil refuses none (for tests, like SetMaxQueue). Set
// it before the rows it is meant for are added, and before imports begin.
func (e *Engine) SetRejectRow(reject func(record.Record) bool) {
	e.wmu.Lock()
	e.rejectRow = reject
	e.wmu.Unlock()
}

// SetTime gives recs, added earlier with no time, the time t. It is applied
// in order with the records queued around it. Its fill item is appended
// without a bound check, so a fill can push the queue past maxQueue.
func (e *Engine) SetTime(recs []record.Record, t time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.added++
	if e.closing {
		e.committed++
		return
	}
	e.queue = append(e.queue, item{fill: &fill{recs: append([]record.Record(nil), recs...), t: t}})
	e.cond.Broadcast()
}

// Sync waits until every record added before the call is written, or the
// timeout passes; it reports whether they were.
func (e *Engine) Sync(timeout time.Duration) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	target := e.added
	if e.committed >= target {
		return true
	}
	expired := false
	t := time.AfterFunc(timeout, func() {
		e.mu.Lock()
		expired = true
		e.cond.Broadcast()
		e.mu.Unlock()
	})
	defer t.Stop()
	for e.committed < target && !expired {
		e.cond.Wait()
	}
	return e.committed >= target
}

func (e *Engine) writer() {
	defer close(e.wdone)
	for {
		e.mu.Lock()
		for len(e.queue) == 0 && !e.closing {
			e.cond.Wait()
		}
		if len(e.queue) == 0 && e.closing {
			e.mu.Unlock()
			return
		}
		n := min(len(e.queue), maxBatch)
		batch := e.queue[:n:n]
		e.queue = e.queue[n:]
		if len(e.queue) == 0 {
			e.queue = nil
		}
		e.cond.Broadcast() // room for Reserve
		e.mu.Unlock()

		e.wmu.Lock()
		var recs []record.Record
		for _, it := range batch {
			if it.fill == nil {
				recs = append(recs, it.r)
				continue
			}
			if len(recs) > 0 {
				e.write(recs)
				recs = nil
			}
			e.applyFill(it.fill)
		}
		if len(recs) > 0 {
			e.write(recs)
		}
		e.wmu.Unlock()

		e.mu.Lock()
		e.committed += uint64(n)
		e.cond.Broadcast()
		e.mu.Unlock()
	}
}

// Close publishes the import parts (closeImports), writes what is queued,
// stops the writer and closes DuckDB, after checkpointing the database file.
func (e *Engine) Close() error {
	e.closeImports()
	return e.close(e.closeFiles)
}

func (e *Engine) close(before func() error) error {
	e.mu.Lock()
	if e.closing {
		e.mu.Unlock()
		return nil
	}
	e.closing = true
	e.cond.Broadcast()
	e.mu.Unlock()
	if e.wdone != nil {
		<-e.wdone
	}
	var err error
	if before != nil {
		err = before()
	}
	if cerr := e.closeDB(); err == nil {
		err = cerr
	}
	return err
}

func (e *Engine) closeDB() error {
	e.impMu.Lock()
	k := e.imp
	e.impMu.Unlock()
	if k != nil {
		k.closeConn()
	}
	e.wc.Close()
	err := e.db.Close()
	if cerr := e.connector.Close(); err == nil {
		err = cerr
	}
	if e.tmpDir != "" {
		os.RemoveAll(e.tmpDir)
	}
	return err
}
