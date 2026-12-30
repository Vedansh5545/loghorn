package duckstore

import (
	"database/sql"
	"fmt"
	"os"
	"strconv"
)

// Archive files are written in (_time, _id) order, so a query's _time cut
// skips row groups, and with row groups sized by bytes, so DuckDB's
// per-thread state stays small however wide the rows are.
//
// DuckDB keeps about one row group per thread while it writes or reads
// Parquet, and a sort of whole rows does not spill: with 1 GB, 18 threads
// and ~3 KB rows, a day of 1M rows ran out of memory as one
// "COPY (... ORDER BY _id)" and even as a plain COPY with the default row
// groups (122,880 rows, ~370 MB each). So exportParquet sorts in ranges of
// _time, each written to a part file, then copies the parts in order: a
// read of several files keeps their order.
//
// Both sizes come from memoryLimit: every thread may hold a row group being
// written and one being read, and a range is sorted with the limit to spare.
var (
	// exportRowGroupBytes caps a row group's rows, as does memoryLimit /
	// (4 × threads).
	exportRowGroupBytes int64 = 16 << 20
	// exportRangeBytes caps the rows sorted at once, as does memoryLimit /
	// 16.
	exportRangeBytes int64 = 64 << 20
)

// exportZstdLevel is the zstd level of every archive file.
const exportZstdLevel = 9

// exportRowOverhead is added to each row's _raw and attributes for its other
// columns when sizing row groups and ranges.
//
// When the _raw column is removed, revisit the archive parameters: the row
// width here (exportParquet's size query reads _raw), and so the row-group
// and range sizes, roughly halves for rows like today's, where _raw and
// attributes hold the same text; compareRows and dedup's callers hash _raw
// too. Re-measure memory and time on a wide day before changing the sizes.
// Removing _raw would also take away the raw column and filter of logs
// (schema.OriginalSQL) and Search.
const exportRowOverhead = 256

// exportParquet writes the rows of src (the tables' columns), one per _id,
// to the Parquet file path in (_time, _id) order, untimed rows first. opts
// are extra COPY options, each starting ", " (kvMetadata). It runs on c.
func (e *Engine) exportParquet(c *sql.Conn, src, path, opts string) error {
	var n, bytes int64
	q := "SELECT count(*), coalesce(sum(octet_length(_raw)), 0) + coalesce(sum(strlen(CAST(attributes AS VARCHAR))), 0) FROM (" + src + ")"
	if err := c.QueryRowContext(bg, q).Scan(&n, &bytes); err != nil {
		return fmt.Errorf("export size: %w", err)
	}
	width := int64(exportRowOverhead)
	if n > 0 {
		width += bytes / n
	}
	var threads int64
	if err := c.QueryRowContext(bg, "SELECT current_setting('threads')").Scan(&threads); err != nil {
		return err
	}
	groupRows := clampRows(min(exportRowGroupBytes, memoryLimit/(4*max(threads, 1))) / width)
	rangeRows := clampRows(min(exportRangeBytes, memoryLimit/16) / width)
	// zstd level 9 (DuckDB's default is 3): on a day of spans the file was
	// 24% smaller (raw and attributes each about 30%), the write took about
	// 2.6x as long (1.3 s to 3.5 s for 280 MB) and scans were no slower.
	copyOpts := " (FORMAT parquet, COMPRESSION zstd, COMPRESSION_LEVEL " + strconv.Itoa(exportZstdLevel) + ", ROW_GROUP_SIZE " + strconv.FormatInt(groupRows, 10)
	sorted := func(where string) string {
		return dedup("SELECT * FROM ("+src+") WHERE "+where) + " ORDER BY _time ASC NULLS FIRST, _id"
	}
	bounds, err := e.exportBounds(c, src, rangeRows)
	if err != nil {
		return fmt.Errorf("export ranges: %w", err)
	}
	if len(bounds) > 0 {
		// Ranges split rows by _time. Copies of one _id with different
		// times (a file put back by hand, say) could land in two ranges and
		// both be kept: sort everything at once instead, as dedup needs.
		var split bool
		q := "SELECT count(*) > 0 FROM (SELECT _id FROM (" + src + ") GROUP BY _id HAVING count(DISTINCT _time) > 1 OR (count(_time) > 0 AND count(_time) < count(*)))"
		if err := c.QueryRowContext(bg, q).Scan(&split); err != nil {
			return fmt.Errorf("export ranges: %w", err)
		}
		if split {
			bounds = nil
		}
	}
	if len(bounds) == 0 {
		return execOn(c, "COPY ("+sorted("true")+") TO "+lit(path)+copyOpts+opts+")")
	}
	// Ranges of _time: (-inf or NULL, b0], (b0, b1], ..., (bn, +inf). Rows
	// sharing an _id share their _time (checked above), so they land in one
	// range and dedup sees them together.
	var parts []string
	defer func() {
		for _, p := range parts {
			os.Remove(p)
		}
	}()
	for i := 0; i <= len(bounds); i++ {
		var where string
		switch {
		case i == 0:
			where = "_time IS NULL OR _time <= " + tsNS(bounds[0])
		case i == len(bounds):
			where = "_time > " + tsNS(bounds[i-1])
		default:
			where = "_time > " + tsNS(bounds[i-1]) + " AND _time <= " + tsNS(bounds[i])
		}
		// The name ends in .parquet.tmp, so an open after a crash removes
		// it (listArchives).
		part := path + "." + strconv.Itoa(i) + ".part.parquet.tmp"
		os.Remove(part)
		parts = append(parts, part)
		if err := execOn(c, "COPY ("+sorted(where)+") TO "+lit(part)+copyOpts+")"); err != nil {
			return fmt.Errorf("export part %d of %d: %w", i+1, len(bounds)+1, err)
		}
	}
	if err := execOn(c, "COPY ("+archiveSelect(parts)+") TO "+lit(path)+copyOpts+opts+")"); err != nil {
		return fmt.Errorf("export of %d parts: %w", len(parts), err)
	}
	return nil
}

// exportBounds are the upper _time bounds (Unix ns) of src's ranges of
// about rows rows, in order and distinct; none when src fits in one range.
// Only _time and _id are sorted, which is cheap.
func (e *Engine) exportBounds(c *sql.Conn, src string, rows int64) ([]int64, error) {
	q := "SELECT DISTINCT epoch_ns(_time) AS b FROM (SELECT _time, row_number() OVER (ORDER BY _time, _id) AS n FROM (" + src + ") WHERE _time IS NOT NULL) WHERE n % " + strconv.FormatInt(rows, 10) + " = 0 ORDER BY b"
	r, err := c.QueryContext(bg, q)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []int64
	for r.Next() {
		var b int64
		if err := r.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, r.Err()
}

// tsNS is the TIMESTAMP_NS literal of Unix ns.
func tsNS(ns int64) string { return fmt.Sprintf("make_timestamp_ns(%d)", ns) }

// clampRows keeps a row count between 512 and DuckDB's default row group
// (122,880).
func clampRows(n int64) int64 { return min(max(n, 512), 122_880) }
