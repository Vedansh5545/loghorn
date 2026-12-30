package duckstore

import (
	"cmp"
	"errors"
	"slices"
	"strings"
)

// DefaultMergeBytes bounds a merged archive when FileOptions.MergeBytes is
// 0.
const DefaultMergeBytes = 128 << 20

// mergeBucketDays is the span of a merge bucket: files merge only within
// one bucket (day / mergeBucketDays), so a merged file never crosses one.
const mergeBucketDays = 7

func (e *Engine) mergeBytes() int64 {
	if e.files.MergeBytes > 0 {
		return e.files.MergeBytes
	}
	return DefaultMergeBytes
}

// mergeArchives merges small archives into one file per tag and bucket of
// days. Candidates are the tagged files whose days have no hot rows and end
// before yesterday (yesterday's file stays alone, so late rows rarely land
// on a merged day); a bucket holding a current mixed (untagged) file merges
// nothing, of either tag, until the split replaces it. Within a tag's
// bucket they merge oldest first while the running total of their bytes
// stays within MergeBytes; a group of one is left alone. A group never
// leaves out a current file of its tag whose days overlap its range
// (mergeGroups), so markSuperseded can tell the files a merge consumed from
// its name alone. Each group is one commit replacing its files with
// records-<first>_<last>.<tag>.g<gen>.parquet, deduplicated and checked
// like an export; a failed group keeps its files and is tried again next
// time. Writer side, wmu held, schemaMu not held.
func (e *Engine) mergeArchives(today int) error {
	if e.files.NoMerge {
		return nil
	}
	hot, ok := e.hotDays()
	if !ok {
		return nil // which days are hot is unknown: merge nothing
	}
	type bucket struct {
		tag string
		b   int
	}
	mixed := map[int]bool{} // the buckets holding a current mixed file
	for _, f := range e.arch.files {
		if f.tag == "" && !f.superseded {
			for b := f.first / mergeBucketDays; b <= f.last/mergeBucketDays; b++ {
				mixed[b] = true
			}
		}
	}
	buckets := map[bucket][]archiveFile{}
	blocked := map[string]bool{}
	var keys []bucket
	for _, f := range e.arch.files { // oldest first
		b := f.first / mergeBucketDays
		if f.tag == "" || f.superseded || f.last/mergeBucketDays != b || mixed[b] {
			continue
		}
		isHot := false
		for d := f.first; d <= f.last && !isHot; d++ {
			isHot = hot[d]
		}
		blocked[f.path] = isHot || f.last >= today-1
		k := bucket{f.tag, b}
		if _, seen := buckets[k]; !seen {
			keys = append(keys, k)
		}
		buckets[k] = append(buckets[k], f)
	}
	slices.SortFunc(keys, func(x, y bucket) int {
		if x.b != y.b {
			return cmp.Compare(x.b, y.b)
		}
		return strings.Compare(x.tag, y.tag)
	})
	var errs []error
	for _, k := range keys {
		for _, g := range mergeGroups(buckets[k], blocked, e.mergeBytes()) {
			if err := e.mergeGroup(g); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// mergeGroups splits a bucket's current files of one tag (oldest first) into
// runs whose bytes total at most limit, dropping runs of one file and runs of
// one day (a day's import files: their merge would be named like an export of
// the day, which supersedes the day's files of the other tag too; archiveDay
// collapses them instead). Files
// whose days overlap (a merged file and late rows for one of its days) go
// together or not at all, and a run never reaches past a blocked file (hot
// or too recent), so a merged file's range holds no current file of its tag it
// didn't consume. An overlapping set over limit, or with a blocked file,
// isn't merged.
func mergeGroups(files []archiveFile, blocked map[string]bool, limit int64) [][]archiveFile {
	// Sets of files whose days overlap, as the files are sorted by first day.
	var sets [][]archiveFile
	last := 0
	for _, f := range files {
		if len(sets) > 0 && f.first <= last {
			sets[len(sets)-1] = append(sets[len(sets)-1], f)
			last = max(last, f.last)
			continue
		}
		sets = append(sets, []archiveFile{f})
		last = f.last
	}
	var out [][]archiveFile
	var cur []archiveFile
	var total int64
	flush := func() {
		oneDay := func(f archiveFile) bool { return f.first == cur[0].first && f.last == cur[0].first }
		if len(cur) > 1 && slices.ContainsFunc(cur, func(f archiveFile) bool { return !oneDay(f) }) {
			out = append(out, cur)
		}
		cur, total = nil, 0
	}
	for _, s := range sets {
		var n int64
		stop := false
		for _, f := range s {
			n += f.bytes
			stop = stop || blocked[f.path]
		}
		if stop || (len(s) > 1 && n > limit) {
			flush()
			continue
		}
		if len(cur) > 0 && total+n > limit {
			flush()
		}
		cur = append(cur, s...)
		total += n
	}
	flush()
	return out
}

// mergeGroup replaces the archives g, all of one tag, with one file of
// their rows.
func (e *Engine) mergeGroup(g []archiveFile) error {
	first, last := g[0].first, g[0].last
	paths := make([]string, len(g))
	for i, f := range g {
		first, last = min(first, f.first), max(last, f.last)
		paths[i] = f.path
	}
	name := archiveName(first, last, g[0].tag, e.nextGen())
	return e.commit([]newFile{{name: name, src: archiveSelect(paths)}}, g, 0, 0)
}
