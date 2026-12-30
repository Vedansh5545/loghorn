package duckstore

import (
	"fmt"
	"math"
)

// maxJSONBatch is the most rows jsonBatch gives.
var maxJSONBatch = 20_000

// jsonBatch is how many rows of query src a statement that parses
// attributes as JSON (attrIdentitySQL) takes at a time: a
// 1/jsonBatchShare of memoryLimit by the rows' average attributes, at most
// maxJSONBatch. Such a statement held about 15 times the attributes it
// read: under 256 MB, 5,000 rows of 1.7 KB passed and 10,000 ran out.
func (e *Engine) jsonBatch(src string) (int, error) {
	var width float64
	if err := e.wc.QueryRowContext(bg, "SELECT coalesce(avg(strlen(CAST(attributes AS VARCHAR))), 0) FROM ("+src+")").Scan(&width); err != nil {
		return 0, err
	}
	n := clampRows(memoryLimit / jsonBatchShare / (int64(width) + exportRowOverhead))
	return int(min(n, int64(maxJSONBatch))), nil
}

// jsonBatchShare: jsonBatch's rows hold 1/jsonBatchShare of memoryLimit in
// attributes.
const jsonBatchShare = 64

// idBounds are the upper bounds of the _id ranges that split the rows of
// query src into batches of n rows, read from _id alone. A batch
// read as "_id > last ORDER BY _id LIMIT n" instead runs out of memory on a
// large table: every thread keeps its own top n rows, _raw and all, and a
// 1 GB limit holds no more than a few of them. Even ranges between min(_id)
// and max(_id) don't bound a batch either: _id is day<<32 + seq, so a source
// that spans days puts each whole day in one range.
func (e *Engine) idBounds(src string, n int) ([]int64, error) {
	bq := "SELECT _id FROM (SELECT _id, row_number() OVER (ORDER BY _id) AS n FROM (" + src + ") WHERE _id IS NOT NULL) WHERE n % " + itoa(n) + " = 0 ORDER BY _id"
	rows, err := e.wc.QueryContext(bg, bq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bounds []int64
	for rows.Next() {
		var b int64
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		bounds = append(bounds, b)
	}
	return bounds, rows.Err()
}

// idRanges are the conditions that split src's rows at idBounds' bounds:
// (lo, hi], the last range open above, then the rows with no _id, so the
// ranges cover every row once. Each is a plain comparison, which a Parquet
// scan prunes by; an OR (_id IS NULL in the last range) stopped that, and
// the range read the whole file.
func idRanges(bounds []int64) []string {
	var out []string
	lo := int64(math.MinInt64)
	for _, hi := range bounds {
		out = append(out, fmt.Sprintf("_id > %d AND _id <= %d", lo, hi))
		lo = hi
	}
	return append(out, fmt.Sprintf("_id > %d", lo), "_id IS NULL")
}
