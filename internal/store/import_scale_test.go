package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// scaleBuild is a synthetic GitHub Actions build, made as a GitHub import
// makes one: per job a job span, its step spans and its log lines, all test
// data (gh.job_id) of app r. Its records are made as they are sent, never
// held all at once.
type scaleBuild struct {
	jobs     int
	perJob   int // log lines per job
	start    time.Time
	jobSpans []string // the jobs' span ids
}

const scaleSteps = 5

func newScaleBuild(rawBytes int, start time.Time) *scaleBuild {
	const jobs = 40
	b := &scaleBuild{jobs: jobs, start: start}
	// A log line's _raw is about 105 bytes; spans add well under 1%.
	b.perJob = max(rawBytes/jobs/105, 1)
	for j := range jobs {
		b.jobSpans = append(b.jobSpans, fmt.Sprintf("%016x", 0x5ca1e0000+j))
	}
	return b
}

// end is past the last span's start.
func (b *scaleBuild) end() time.Time {
	return b.start.Add(time.Duration(b.jobs+1) * time.Minute)
}

func (b *scaleBuild) span(trace, id, parent, name string, start, end time.Time, job int) record.Record {
	line := fmt.Sprintf(`{"trace_id":%q,"span_id":%q,"parent_span_id":%q,"name":%q,"start":%q,"end":%q,"status":"ok","service.name":"r","attributes":{"gh.job_id":"%d","gh.job":"job %d","cicd.pipeline.run.id":"900","vcs.repository.url.full":"https://github.com/o/r","vcs.ref.head.name":"main"}}`,
		trace, id, parent, name, start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano), 1000+job, job)
	r, ok := record.NormalizeSpan([]byte(line))
	if !ok {
		panic("bad span " + line)
	}
	r.AppKey = "r"
	return r
}

// each calls add with every record of the jobs keep keeps, and returns how
// many there were and their _raw bytes.
func (b *scaleBuild) each(keep func(job int) bool, add func(record.Record)) (n, raw int) {
	const trace = "00000000000000000000000005ca1e00"
	for j := range b.jobs {
		if !keep(j) {
			continue
		}
		js := b.start.Add(time.Duration(j) * time.Minute)
		recs := []record.Record{b.span(trace, b.jobSpans[j], "00000000005ca1e0", fmt.Sprintf("job %d", j), js, js.Add(time.Minute), j)}
		for s := range scaleSteps {
			ss := js.Add(time.Duration(s) * 10 * time.Second)
			recs = append(recs, b.span(trace, fmt.Sprintf("%016x", 0x5ca1f0000+j*16+s), b.jobSpans[j], fmt.Sprintf("step %d", s), ss, ss.Add(10*time.Second), j))
		}
		for _, r := range recs {
			add(r)
			n++
			raw += len(r.Raw)
		}
		for i := range b.perJob {
			at := js.Add(time.Duration(i) * time.Minute / time.Duration(b.perJob))
			msg := fmt.Sprintf("ok   github.com/o/r/internal/pkg%03d  0.%03ds  test output line %d of job %d", i%997, i%1000, i, j)
			line := at.UTC().Format("2006-01-02T15:04:05.0000000Z") + " " + msg
			add(record.Record{Source: record.SourceLog, AppKey: "r", Time: at, Raw: []byte(line),
				Fields: map[string]any{"message": msg, "gh.job": fmt.Sprintf("job %d", j), "gh.job_id": strconv.Itoa(1000 + j),
					"cicd.pipeline.run.id": "900", "vcs.repository.url.full": "https://github.com/o/r", "vcs.ref.head.name": "main"}})
			n++
			raw += len(line)
		}
	}
	return n, raw
}

// TestImportAtScale imports one build of about 212 MB of _raw
// (LOGHORN_SPEED_N: MB) five times on one day through BeginImport, the
// second to fifth asking StoredSpansSQL first and skipping the jobs it
// finds, as a GitHub import does, while a live producer adds 1,000
// records a second. It checks where the rows went (loghorn.duckdb barely
// grows, the archive only at the first import, duckdb-import/ empty after
// Close), peak RSS, that the repeats store nothing, that no live record is
// lost and that the live Add is no slower than without imports (+50 ms).
// It is slow, so it runs only with LOGHORN_SPEED=1.
func TestImportAtScale(t *testing.T) {
	if os.Getenv("LOGHORN_SPEED") == "" {
		t.Skip("set LOGHORN_SPEED=1 to import at scale")
	}
	mb := 212
	if v, err := strconv.Atoi(os.Getenv("LOGHORN_SPEED_N")); err == nil {
		mb = v
	}
	dir := t.TempDir()
	c := newClock(dayNow)
	s := openLive(t, dir, c)
	closed := false
	defer func() {
		if !closed {
			s.Close()
		}
	}()
	s.SetImportIdle(time.Second) // publish soon after each import, not after 30 s
	ctx := context.Background()
	count := func(q string, tests bool) int {
		t.Helper()
		res, err := s.SQL(ctx, q, 10, nil, SQLOptions{Tests: tests})
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		n, err := strconv.Atoi(fmt.Sprint(res.Rows[0][0]))
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	const countAll = "SELECT (SELECT count(*) FROM logs) + (SELECT count(*) FROM spans)"
	dbSize := func() int64 {
		t.Helper()
		s.Flush()
		resume := s.e.PauseWriter()
		_, err := s.e.DB().Exec("CHECKPOINT loghorn_db")
		resume()
		if err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(filepath.Join(dir, "loghorn.duckdb"))
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	archSize := func() int64 {
		var n int64
		m, _ := filepath.Glob(filepath.Join(dir, duckstore.ArchiveDir, "*.parquet"))
		for _, f := range m {
			if fi, err := os.Stat(f); err == nil {
				n += fi.Size()
			}
		}
		return n
	}
	importLeft := func() []string {
		ents, _ := os.ReadDir(filepath.Join(dir, duckstore.ImportDir))
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		return names
	}
	published := func() {
		t.Helper()
		deadline := time.Now().Add(5 * time.Minute)
		for {
			var markers int
			func() {
				defer s.read()()
				if err := s.e.DB().QueryRow("SELECT count(*) FROM loghorn_db.main._meta WHERE key LIKE 'import-applied:%'").Scan(&markers); err != nil {
					t.Fatal(err)
				}
			}()
			if markers == 0 && !strings.Contains(strings.Join(importLeft(), " "), ".duckdb") {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("imports not published: %v in %s/, %d markers", importLeft(), duckstore.ImportDir, markers)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}

	// The live producer: 1,000 records a second, each Add timed.
	var liveN int
	live := func(stop <-chan struct{}) (n int, worst time.Duration) {
		t0 := time.Now()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return n, worst
			default:
			}
			if d := time.Until(t0.Add(time.Duration(i) * time.Millisecond)); d > 0 {
				time.Sleep(d)
			}
			r := msgRec("live "+strconv.Itoa(liveN), c.now())
			st := time.Now()
			s.Add(r, time.Time{})
			worst = max(worst, time.Since(st))
			liveN++
			n++
		}
	}
	runLive := func(f func()) (n int, worst time.Duration) {
		stop, done := make(chan struct{}), make(chan struct{})
		go func() { defer close(done); n, worst = live(stop) }()
		defer func() { close(stop); <-done }() // also when f fails t
		f()
		return
	}

	// Without imports first: the producer's own worst Add, and how much its
	// records grow loghorn.duckdb.
	size0 := dbSize()
	baseN, baseWorst := runLive(func() { time.Sleep(20 * time.Second) })
	size1 := dbSize()
	perLive := float64(size1-size0) / float64(baseN)
	t.Logf("live alone: %d records in 20 s, worst Add %v, loghorn.duckdb %.2f MB → %.2f MB", baseN, baseWorst, float64(size0)/(1<<20), float64(size1)/(1<<20))

	b := newScaleBuild(mb<<20, dayNow.Add(-3*time.Hour))
	arch0 := archSize()
	var archAfter []int64
	var stored []int
	var importsDur []time.Duration
	liveN2, worst := runLive(func() {
		for k := range 5 {
			st := time.Now()
			skip := map[string]bool{}
			if k > 0 {
				res, err := s.SQL(ctx, StoredSpansSQL(b.jobSpans, b.start, b.end()), 100000, nil, SQLOptions{Tests: true})
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range res.Rows {
					skip[fmt.Sprint(row[0])] = true
				}
			}
			before := count(countAll, true)
			q, err := s.BeginImport()
			if err != nil {
				t.Fatal(err)
			}
			n, raw := b.each(func(j int) bool { return !skip[b.jobSpans[j]] }, func(r record.Record) { q.Add(r, c.now()) })
			if refused, err := q.Flush(); err != nil || refused != 0 {
				t.Fatalf("import %d: %d refused, %v", k+1, refused, err)
			}
			q.End()
			published()
			got := count(countAll, true) - before
			importsDur = append(importsDur, time.Since(st))
			stored = append(stored, got)
			archAfter = append(archAfter, archSize())
			t.Logf("import %d: sent %d records (%.1f MB of _raw), %d skipped jobs, stored %d, published in %v total; archive %.1f MB",
				k+1, n, float64(raw)/(1<<20), len(skip), got, time.Since(st).Round(time.Millisecond), float64(archSize())/(1<<20))
			if k == 0 && got != n {
				t.Errorf("import 1 stored %d of %d records", got, n)
			}
			if k > 0 && (got != 0 || n != 0) {
				t.Errorf("import %d sent %d records and stored %d, want 0", k+1, n, got)
			}
		}
	})
	size2 := dbSize()
	t.Logf("live during imports: %d records, worst Add %v (alone %v)", liveN2, worst, baseWorst)

	// Where the rows went.
	liveGrowth := float64(liveN2) * perLive
	grew := float64(size2-size1) - liveGrowth
	t.Logf("loghorn.duckdb %.2f MB → %.2f MB; less the live records' share (%.2f MB): %.2f MB", float64(size1)/(1<<20), float64(size2)/(1<<20), liveGrowth/(1<<20), grew/(1<<20))
	if grew >= 1<<20 {
		t.Errorf("loghorn.duckdb grew %.2f MB beyond the live records', want under 1 MB", grew/(1<<20))
	}
	func() {
		defer s.read()()
		var n int
		if err := s.e.DB().QueryRow("SELECT count(*) FROM loghorn_db.main.records WHERE _test").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%d imported rows in loghorn.duckdb, want none", n)
		}
	}()
	t.Logf("duckdb-archive %.1f MB → %.1f MB", float64(arch0)/(1<<20), float64(archAfter[0])/(1<<20))
	if archAfter[0] <= arch0 {
		t.Errorf("archive did not grow at the first import")
	}
	for k := 1; k < 5; k++ {
		if archAfter[k] != archAfter[0] {
			t.Errorf("archive %d bytes after import %d, want %d (the first import's)", archAfter[k], k+1, archAfter[0])
		}
	}

	// The live run lost nothing, and was not held up.
	if n := count("SELECT count(*) FROM logs", false); n != baseN+liveN2 {
		t.Errorf("%d live records stored, want %d", n, baseN+liveN2)
	}
	if worst > baseWorst+50*time.Millisecond {
		t.Errorf("worst live Add %v during imports, want at most %v (alone) + 50 ms", worst, baseWorst)
	}

	// Memory: the engine's limit plus 512 MiB.
	var lim string
	if err := s.e.DB().QueryRow("SELECT current_setting('memory_limit')").Scan(&lim); err != nil {
		t.Fatal(err)
	}
	limit := parseBytes(t, lim)
	if rss := peakRSS(); rss > 0 {
		t.Logf("peak RSS %d MB; memory_limit %s", rss>>20, lim)
		if rss > limit+512<<20 {
			t.Errorf("peak RSS %d MB, want at most memory_limit %d MB + 512 MB", rss>>20, limit>>20)
		}
	}

	closed = true
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if left := importLeft(); len(left) != 0 {
		t.Errorf("%s/ holds %v after Close, want nothing", duckstore.ImportDir, left)
	}
}

// parseBytes reads a DuckDB size setting such as "12.7 GiB".
func parseBytes(t *testing.T, s string) int64 {
	t.Helper()
	num, unit, _ := strings.Cut(strings.TrimSpace(s), " ")
	f, err := strconv.ParseFloat(num, 64)
	if err != nil {
		t.Fatalf("memory_limit %q: %v", s, err)
	}
	mult := map[string]float64{"bytes": 1, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12}[unit]
	if mult == 0 {
		t.Fatalf("memory_limit %q: unknown unit", s)
	}
	return int64(f * mult)
}
