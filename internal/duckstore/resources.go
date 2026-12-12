package duckstore

import "runtime"

// DuckDB's memory and threads. Each thread needs its own working memory: a
// JSON function keeps about 16 MiB per thread for each place a query calls
// it, so a query with many such calls ran out of memory at 18 threads under
// 2 GiB (114 MiB a thread) and worked at 10 (205 MiB a thread). DuckDB's
// own guide gives 125 MB a thread as the minimum. So the memory limit comes
// from the machine's RAM, and the threads from the memory limit, not from
// the cores alone.
const (
	// memoryShare: the memory limit is RAM / memoryShare, between
	// minMemory and maxMemory. serve runs beside an editor, builds and a
	// browser, so it takes a small share.
	memoryShare = 8
	minMemory   = 1 << 30
	maxMemory   = 4 << 30
	// fallbackMemory is the limit when the RAM can't be read.
	fallbackMemory = 2 << 30
)

// threadMemory is the memory each DuckDB thread gets at least: about 25%
// over the ~200 MiB a JSON-heavy query was measured to need. A variable so
// the low-memory tests can keep every core's thread.
var threadMemory int64 = 256 << 20

// memoryFor is the memory limit for a machine with ram bytes (0: unknown).
func memoryFor(ram uint64) int64 {
	if ram == 0 {
		return fallbackMemory
	}
	return min(max(int64(ram/memoryShare), minMemory), maxMemory)
}

// threadsFor is DuckDB's thread count for a memory limit and core count:
// the cores, but no more than one per threadMemory, and at least one.
func threadsFor(limit int64, cores int) int {
	return max(1, min(cores, int(limit/threadMemory)))
}

// Resources reports the memory limit (bytes) and thread count each engine
// opened by this process uses, for serve's log.
func Resources() (memory int64, threads int) {
	return memoryLimit, threadsFor(memoryLimit, runtime.NumCPU())
}
