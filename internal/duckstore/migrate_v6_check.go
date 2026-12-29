package duckstore

import (
	"bytes"
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
)

// checkBatchBytes is about how much of each folder's _raw and attributes
// CheckV6 reads at a time.
const checkBatchBytes = 32 << 20

// CheckV6 compares a version 5 data folder, before, with its migrated copy,
// after, and writes a report to w. It reads both and changes neither. ok is
// false when a check failed; err is a folder that can't be read.
//
// Every file is compared with the file of its name, superseded archives
// included. It fails when the files or which are superseded differ, a file of
// before isn't at version 5 or one of after at version 6, a record is on one
// side only, its _raw, _time, _time_inherited, _app_key, _source or _test
// changed, a span has a level, or a record holds a severity its line doesn't
// have. The report also has what a person has to judge: each old severity
// against the new text and number, and what else changed in the attributes.
func CheckV6(before, after string, w io.Writer) (ok bool, err error) {
	e, err := open(config.Input{}, nil)
	if err != nil {
		return false, err
	}
	defer e.closeDB()
	tmp, err := os.MkdirTemp("", "loghorn-check-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(tmp)
	if err := e.exec("SET temp_directory = " + lit(tmp)); err != nil {
		return false, err
	}
	c := &checkV6{e: e, fails: map[string]*sample{}, days: map[dayKey]*[2]int64{}, levels: map[levelKey]int64{},
		keys: map[string]*[3]int64{}}
	if err := c.run(before, after); err != nil {
		return false, err
	}
	c.report(w)
	return len(c.fails) == 0, nil
}

// sample counts records and keeps the first _ids.
type sample struct {
	n   int64
	ids []int64
}

func (s *sample) add(id int64) {
	s.n++
	if len(s.ids) < 5 {
		s.ids = append(s.ids, id)
	}
}

func (s *sample) String() string {
	out := fmt.Sprint(s.n)
	if len(s.ids) > 0 {
		out += fmt.Sprintf(" (_id %s)", strings.Trim(fmt.Sprint(s.ids), "[]"))
	}
	return out
}

type dayKey struct {
	source string
	test   bool
	day    int64
}

type levelKey struct {
	source, old, text string
	number            int64
}

type checkV6 struct {
	e     *Engine
	files int
	// fails is each failed check, with the records that failed it.
	fails map[string]*sample
	days  map[dayKey]*[2]int64 // records before and after
	// levels counts the records by old severity and new level.
	levels map[levelKey]int64
	// changed are the records with another attribute than their level's
	// changed, and keys how many lost, gained and changed each attribute.
	changed sample
	keys    map[string]*[3]int64
	// ownSpan and ownLog are the records whose line has a severity that is
	// an ordinary field.
	ownSpan, ownLog int64
	// otlp are the OTLP logs whose line has a severity_text or
	// severity_number: in version 5 only an attribute wrote one, and it is
	// now read as the record's level.
	otlp sample
}

func (c *checkV6) fail(what string, ids ...int64) {
	s := c.fails[what]
	if s == nil {
		s = &sample{}
		c.fails[what] = s
	}
	for _, id := range ids {
		s.add(id)
	}
}

// folderV6 is one side: its files' versions, and which archives are
// superseded, by base name.
type folderV6 struct {
	versions   map[string]int
	superseded map[string]bool
}

func (c *checkV6) folder(dir string) (folderV6, error) {
	f := folderV6{map[string]int{}, map[string]bool{}}
	archives, err := readArchives(dir)
	if err != nil {
		return f, err
	}
	files, _, err := c.e.fileVersions(dir, archives)
	if err != nil {
		return f, err
	}
	for _, x := range files {
		f.versions[filepath.Base(x.path)] = x.version
	}
	if _, ok := f.versions[FileName]; !ok {
		return f, fmt.Errorf("no records in %s", filepath.Join(dir, FileName))
	}
	for _, a := range archives {
		f.superseded[filepath.Base(a.path)] = a.superseded
	}
	return f, importParts(dir)
}

func (c *checkV6) run(before, after string) error {
	old, err := c.folder(before)
	if err != nil {
		return err
	}
	new, err := c.folder(after)
	if err != nil {
		return err
	}
	for name, v := range old.versions {
		if v != 5 {
			c.fail(fmt.Sprintf("before: %s is at version %d, not 5", name, v))
		}
		if _, ok := new.versions[name]; !ok {
			c.fail("after: " + name + " is missing")
		}
	}
	for name, v := range new.versions {
		if v != 6 {
			c.fail(fmt.Sprintf("after: %s is at version %d, not 6", name, v))
		}
		if _, ok := old.versions[name]; !ok {
			c.fail("before: " + name + " is missing")
		}
		if old.superseded[name] != new.superseded[name] {
			c.fail(name + " is superseded on one side only")
		}
	}
	if len(c.fails) > 0 {
		return nil // the columns to read depend on the versions
	}
	const oldDB, newDB = "v6_before", "v6_after"
	for alias, dir := range map[string]string{oldDB: before, newDB: after} {
		path := filepath.Join(dir, FileName)
		if err := c.e.exec("ATTACH " + lit(path) + " AS " + alias + " (READ_ONLY)"); err != nil {
			return fmt.Errorf("%s: %w", path, errors.New(firstLine(err)))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(old.versions)) {
		src := func(dir, db string) string {
			if name == FileName {
				return "SELECT * FROM " + db + ".main." + recordsTable
			}
			return "SELECT * FROM read_parquet(" + lit(filepath.Join(dir, ArchiveDir, name)) + ")"
		}
		if err := c.file(name, src(before, oldDB), src(after, newDB)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		c.files++
	}
	if c.ownSpan+c.ownLog == 0 {
		var n int
		if err := c.e.wc.QueryRowContext(bg, "SELECT count(*) FROM "+newDB+".main._fields WHERE path = 'severity'").Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			c.fail("the field list still has severity, which no record holds")
		}
	}
	for k, n := range c.days {
		if n[0] != n[1] {
			c.fail(fmt.Sprintf("%s %s records of %s: %d before, %d after", mode(k.test), k.source, dayName(int(k.day)), n[0], n[1]))
		}
	}
	return nil
}

func mode(test bool) string {
	if test {
		return tagTest
	}
	return tagApp
}

// rowV6 is a stored row as the check compares it. text and number are the
// new columns, old the version 5 severity.
type rowV6 struct {
	source, app     string
	time            sql.NullInt64
	inherited, test bool
	attrs           string
	raw             []byte
	old, text       string
	number          int64
	level           bool // either new column isn't NULL
}

// file compares one file's rows, src before and dst after, in ranges of _id
// that hold about checkBatchBytes.
func (c *checkV6) file(name, src, dst string) error {
	cols, err := c.columns(dst)
	if err != nil {
		return err
	}
	var want []string
	for _, x := range columns {
		want = append(want, strings.Trim(x.name, `"`))
	}
	if !slices.Equal(cols, want) {
		c.fail(fmt.Sprintf("after: %s has the columns %v", name, cols))
		return nil
	}
	var width float64
	if err := c.e.wc.QueryRowContext(bg, "SELECT coalesce(avg(octet_length(_raw) + strlen(CAST(attributes AS VARCHAR))), 0) FROM ("+src+")").Scan(&width); err != nil {
		return err
	}
	n := min(clampRows(checkBatchBytes/(int64(width)+exportRowOverhead)), int64(migrateBatch))
	bounds, err := c.e.idBounds(src, int(n))
	if err != nil {
		return err
	}
	for _, in := range idRanges(bounds) {
		a, err := c.rows(src, "severity, NULL, NULL", in, 0)
		if err != nil {
			return fmt.Errorf("before: %w", err)
		}
		b, err := c.rows(dst, "NULL, severity_text, severity_number", in, 1)
		if err != nil {
			return fmt.Errorf("after: %w", err)
		}
		for _, id := range slices.Sorted(maps.Keys(a)) {
			if _, ok := b[id]; !ok {
				c.fail("records only in the folder before", id)
				continue
			}
			if err := c.row(id, a[id], b[id]); err != nil {
				return fmt.Errorf("_id %d: %w", id, err)
			}
		}
		for _, id := range slices.Sorted(maps.Keys(b)) {
			if _, ok := a[id]; !ok {
				c.fail("records only in the folder after", id)
			}
		}
	}
	return nil
}

func (c *checkV6) columns(src string) ([]string, error) {
	rows, err := c.e.wc.QueryContext(bg, src+" LIMIT 0")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return rows.Columns()
}

// rows reads the rows of src in the _id range in, by _id, counting them on
// side (0 before, 1 after).
func (c *checkV6) rows(src, levels, in string, side int) (map[int64]rowV6, error) {
	rows, err := c.e.wc.QueryContext(bg, "SELECT _id, coalesce(_source, ''), coalesce(_app_key, ''), epoch_ns(_time), coalesce(_time_inherited, false), coalesce(_test, false), "+
		"coalesce(CAST(attributes AS VARCHAR), '{}'), _raw, "+levels+" FROM ("+src+") WHERE "+in)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]rowV6{}
	for rows.Next() {
		var id sql.NullInt64
		var r rowV6
		var old, text sql.NullString
		var number sql.NullInt64
		if err := rows.Scan(&id, &r.source, &r.app, &r.time, &r.inherited, &r.test, &r.attrs, &r.raw, &old, &text, &number); err != nil {
			return nil, err
		}
		r.old, r.text, r.number, r.level = old.String, text.String, number.Int64, text.Valid || number.Valid
		if !id.Valid {
			c.fail("records without an _id")
			continue
		}
		if _, dup := out[id.Int64]; dup {
			c.fail("records with the _id of another in their file", id.Int64)
		}
		out[id.Int64] = r
		k := dayKey{r.source, r.test, id.Int64 >> 32}
		if c.days[k] == nil {
			c.days[k] = &[2]int64{}
		}
		c.days[k][side]++
	}
	return out, rows.Err()
}

// row compares one record before (a) and after (b).
func (c *checkV6) row(id int64, a, b rowV6) error {
	for _, x := range []struct {
		col  string
		same bool
	}{
		{"_raw", bytes.Equal(a.raw, b.raw)}, {"_time", a.time == b.time}, {"_time_inherited", a.inherited == b.inherited},
		{"_app_key", a.app == b.app}, {"_source", a.source == b.source}, {"_test", a.test == b.test},
	} {
		if !x.same {
			c.fail("records with another "+x.col, id)
		}
	}
	c.levels[levelKey{b.source, a.old, b.text, b.number}]++
	var was, is map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal([]byte(a.attrs), &was), json.Unmarshal([]byte(b.attrs), &is)); err != nil {
		return fmt.Errorf("attributes: %w", err)
	}
	span := b.source == record.SourceOtel
	if span && (b.level || is["severity_text"] != nil || is["severity_number"] != nil) {
		c.fail("spans with a level", id)
	}
	if is["severity"] != nil {
		switch {
		case !lineHasSeverity(b.raw, span):
			c.fail("records with a severity their line doesn't have", id)
		case span:
			c.ownSpan++
		default:
			c.ownLog++
		}
	}
	if !span {
		var line map[string]json.RawMessage
		if json.Unmarshal(b.raw, &line) == nil && string(line["loghorn.source"]) == `"`+record.OTLPSource+`"` &&
			(line["severity_text"] != nil || line["severity_number"] != nil) {
			c.otlp.add(id)
		}
	}
	for _, m := range []map[string]json.RawMessage{was, is} {
		for _, k := range []string{"severity", "severity_text", "severity_number"} {
			delete(m, k)
		}
	}
	differs := false
	count := func(key string, i int) {
		differs = true
		if c.keys[key] == nil {
			c.keys[key] = &[3]int64{}
		}
		c.keys[key][i]++
	}
	for k, v := range was {
		if w, ok := is[k]; !ok {
			count(k, 0)
		} else if !bytes.Equal(v, w) {
			count(k, 2)
		}
	}
	for k := range is {
		if _, ok := was[k]; !ok {
			count(k, 1)
		}
	}
	if differs {
		c.changed.add(id)
	}
	return nil
}

// yamlSeverity is a severity key of a line that isn't JSON.
var yamlSeverity = regexp.MustCompile(`(?m)^\s*["']?severity["']?\s*:`)

// lineHasSeverity reports whether a stored line has a key severity where a
// record's field severity comes from: the top level, a log's payload or a
// span's attributes.
func lineHasSeverity(raw []byte, span bool) bool {
	var line map[string]json.RawMessage
	i := bytes.IndexByte(raw, '{') // a GitHub Actions time may come first
	if i < 0 || json.Unmarshal(raw[i:], &line) != nil {
		return yamlSeverity.Match(raw)
	}
	if line["severity"] != nil {
		return true
	}
	under := []string{"jsonPayload", "json_payload"}
	if span {
		under = []string{"attributes"}
	}
	for _, k := range under {
		var m map[string]json.RawMessage
		if json.Unmarshal(line[k], &m) == nil && m["severity"] != nil {
			return true
		}
	}
	return false
}

// reportKeys is how many changed attributes the report names.
const reportKeys = 30

func (c *checkV6) report(w io.Writer) {
	total := map[dayKey]*[2]int64{} // day left 0
	for k, n := range c.days {
		k.day = 0
		if total[k] == nil {
			total[k] = &[2]int64{}
		}
		total[k][0] += n[0]
		total[k][1] += n[1]
	}
	fmt.Fprintf(w, "Files compared: %d\n\nRecords\n  %-6s %-6s %12s %12s\n", c.files, "mode", "source", "before", "after")
	for _, k := range slices.SortedFunc(maps.Keys(total), func(a, b dayKey) int {
		return cmp.Or(cmp.Compare(mode(a.test), mode(b.test)), cmp.Compare(a.source, b.source))
	}) {
		fmt.Fprintf(w, "  %-6s %-6s %12d %12d\n", mode(k.test), k.source, total[k][0], total[k][1])
	}
	fmt.Fprintf(w, "\nLevels\n  %-6s %-12s %-16s %-16s %12s\n", "source", "severity", "severity_text", "severity_number", "records")
	for _, k := range slices.SortedFunc(maps.Keys(c.levels), func(a, b levelKey) int {
		return cmp.Or(cmp.Compare(a.source, b.source), cmp.Compare(a.old, b.old), cmp.Compare(c.levels[b], c.levels[a]),
			cmp.Compare(a.text, b.text), cmp.Compare(a.number, b.number))
	}) {
		dash := func(s string) string {
			if s == "" || s == "0" {
				return "-"
			}
			return printable(s)
		}
		fmt.Fprintf(w, "  %-6s %-12s %-16s %-16s %12d\n", k.source, dash(k.old), dash(k.text), dash(fmt.Sprint(k.number)), c.levels[k])
	}
	fmt.Fprintf(w, "\nRecords with another attribute changed: %s\n", &c.changed)
	keys := slices.SortedFunc(maps.Keys(c.keys), func(a, b string) int {
		x, y := c.keys[a], c.keys[b]
		return cmp.Or(cmp.Compare(y[0]+y[1]+y[2], x[0]+x[1]+x[2]), cmp.Compare(a, b))
	})
	for i, k := range keys {
		if i == reportKeys {
			fmt.Fprintf(w, "  and %d more attributes\n", len(keys)-i)
			break
		}
		n := c.keys[k]
		fmt.Fprintf(w, "  %s: %d lost, %d new, %d changed\n", printable(k), n[0], n[1], n[2])
	}
	fmt.Fprintf(w, "Records with a severity field of their line's own: %d logs, %d spans\n", c.ownLog, c.ownSpan)
	fmt.Fprintf(w, "OTLP logs whose level is now read from an attribute: %s\n\n", &c.otlp)
	if len(c.fails) == 0 {
		fmt.Fprintln(w, "Every check passed.")
		return
	}
	for _, what := range slices.Sorted(maps.Keys(c.fails)) {
		s := c.fails[what]
		if s.n > 0 {
			fmt.Fprintf(w, "FAILED: %s: %s\n", what, s)
		} else {
			fmt.Fprintf(w, "FAILED: %s\n", what)
		}
	}
}

// printable is s for a terminal: stored text may hold anything.
func printable(s string) string {
	q := fmt.Sprintf("%q", s)
	if q != `"`+s+`"` {
		return q
	}
	return s
}
