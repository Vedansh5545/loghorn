package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/capture"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/otlp"
)

const (
	// probeOver is the size past which an artifact is looked into before it
	// is downloaded: a release build's hold no telemetry, and are large.
	probeOver = 1 << 20
	// probeEntries is how many of its files are looked at.
	probeEntries = 32
)

// fetchedArtifact is an artifact looked at and not yet stored.
type fetchedArtifact struct {
	a     ghjob.Artifact
	path  string // the zip; "" = looked at, no telemetry
	bytes int64  // unzipped telemetry
	again bool   // serve has an earlier copy to delete
}

// artifactCounts counts what an import did with artifacts.
type artifactCounts struct {
	stored   int
	skipped  int // already stored
	expired  int
	left     int  // not reached because of GitHub's rate limit
	unlisted bool // the rate limit stopped the listing, so how many are left isn't known
	logs     int
	spans    int
}

func (n *artifactCounts) add(o artifactCounts) {
	n.stored += o.stored
	n.skipped += o.skipped
	n.expired += o.expired
	n.left += o.left
	n.unlisted = n.unlisted || o.unlisted
	n.logs += o.logs
	n.spans += o.spans
}

// artifactIndex is what the serve at path holds of earlier imports, or nil
// when artifacts aren't wanted.
func artifactIndex(o importOpts, path string) (*importIndex, error) {
	if o.gh.noArtifacts {
		return nil, nil
	}
	have, err := readCaptures(path)
	if err == nil {
		err = have.addSelfMarked() // artifacts are test data
	}
	if err != nil {
		return nil, fmt.Errorf("can't check which artifacts are stored (%v); not importing, so as not to store them twice (-gh-no-artifacts imports the jobs alone)", err)
	}
	return &have.test, nil
}

// overLimit says an artifact doesn't fit in what is left of -gh-max-mb.
type overLimit struct {
	cost     int64
	unzipped bool  // cost is its telemetry's size, not the download's
	probed   int64 // what looking into it downloads besides
}

func (overLimit) Error() string { return "over the -gh-max-mb limit" }

// fetchArtifacts downloads to dir the artifacts of run that hold telemetry
// and that ix doesn't list as finished (with -replace, those too), smallest
// first, as far as -gh-max-mb goes. One without telemetry is returned with no
// path, for a finish record that keeps the next import from looking again.
// What goes wrong with one artifact, or with the list, is a warning. The error
// is errRateLimit, with what was fetched before it.
//
// An artifact with a finish record is stored, even if an older partial copy
// is still there (an import killed before it deleted that): -replace mends it.
func fetchArtifacts(run ghjob.RunRef, ix importIndex, o importOpts, dir string, stderr io.Writer) (got []fetchedArtifact, n artifactCounts, err error) {
	list, err := ghjob.Artifacts(run)
	switch {
	case errors.Is(err, ghjob.ErrRateLimited):
		n.unlisted = true
		return nil, n, errRateLimit
	case errors.Is(err, ghjob.ErrArtifactListCut):
		fmt.Fprintf(stderr, "loghorn: warning: run %s: %v; the rest are not imported\n", run.Run, err)
	case err != nil:
		fmt.Fprintf(stderr, "loghorn: warning: can't list run %s's artifacts (%s); import again to read them\n", run.Run, ghjob.CleanText(err.Error()))
		return nil, n, nil
	}
	var todo []ghjob.Artifact
	for _, a := range list {
		id := strconv.FormatInt(a.ID, 10)
		switch {
		case ix.finished[id] && !o.replace:
			if !ix.empty[id] {
				n.skipped++
			}
		case a.Expired: // a stored copy stays
			n.expired++
		default:
			todo = append(todo, a)
		}
	}
	slices.SortFunc(todo, func(a, b ghjob.Artifact) int {
		return cmp.Or(cmp.Compare(a.Size, b.Size), cmp.Compare(a.ID, b.ID))
	})
	for i, a := range todo {
		f, err := fetchArtifact(run, a, dir, o.gh.budget)
		var over overLimit
		switch {
		case errors.Is(err, ghjob.ErrRateLimited):
			n.left = len(todo) - i
			return got, n, errRateLimit
		case errors.As(err, &over):
			again := ""
			if !o.temp {
				again = continueHint(o.replace) // -temp stores nothing to continue from
			}
			fmt.Fprint(stderr, artifactLimitWarning(a.Name, over, o.gh.budget, again))
		case err != nil:
			fmt.Fprintf(stderr, "loghorn: warning: skipping artifact %s: %s\n", a.Name, ghjob.CleanText(err.Error()))
		default:
			id := strconv.FormatInt(a.ID, 10)
			f.again = ix.started[id] || ix.finished[id]
			got = append(got, f)
		}
	}
	return got, n, nil
}

// fetchArtifact looks into a and downloads it if it holds telemetry, or if
// only a download can tell. The error is an overLimit when it doesn't fit.
func fetchArtifact(run ghjob.RunRef, a ghjob.Artifact, dir string, budget *ghBudget) (fetchedArtifact, error) {
	f := fetchedArtifact{a: a}
	if a.Size > budget.left() {
		return f, overLimit{cost: a.Size}
	}
	var probed int64
	if a.Size > probeOver {
		r := ghjob.ArtifactReader(run, a)
		found, sure, err := capture.Probe(r, a.Size, probeEntries)
		if probed = r.Fetched(); probed > 0 {
			budget.addArtifact(probed)
		}
		switch {
		case errors.Is(err, ghjob.ErrRange): // ranges aren't answered: download it
		case err != nil:
			return f, err
		case sure && !found:
			return f, nil
		}
		if a.Size > budget.left() {
			return f, overLimit{cost: a.Size, probed: probed}
		}
	}
	path := filepath.Join(dir, "artifact-"+strconv.FormatInt(a.ID, 10)+".zip")
	if err := ghjob.DownloadArtifact(run, a, path); err != nil {
		return f, err
	}
	src, err := capture.OpenZip(path)
	if err != nil {
		budget.addArtifact(a.Size)
		_ = os.Remove(path)
		return f, err
	}
	empty, size := src.Empty(), src.Bytes()
	_ = src.Close()
	cost := max(a.Size, size)
	fits := cost <= budget.left()
	if !fits {
		cost = a.Size // what it did download
	}
	budget.addArtifact(cost)
	if !fits || empty {
		_ = os.Remove(path)
	}
	switch {
	case !fits:
		return f, overLimit{cost: size, unzipped: true, probed: probed}
	case !empty:
		f.path, f.bytes = path, size
	}
	return f, nil
}

// artifactLimitWarning is the warning for an artifact left out at -gh-max-mb.
// One larger than the whole limit would be left out every time; again ends the
// warning for any other (continueHint).
func artifactLimitWarning(name string, over overLimit, b *ghBudget, again string) string {
	size := byteSize64(over.cost)
	if over.unzipped {
		size += " unzipped"
	}
	s := fmt.Sprintf("loghorn: warning: artifact %s (%s) not read: ", name, size)
	if over.cost+over.probed > int64(b.max) {
		return s + fmt.Sprintf("it is larger than the whole -gh-max-mb limit of %d MB; raise it, or 0 for no limit\n", b.max>>20)
	}
	return s + fmt.Sprintf("%s of %s were downloaded, and it would pass the -gh-max-mb limit (raise it, or 0 for no limit)%s\n",
		byteSize(b.used), b.what(), again)
}

// expiredLine says how many artifacts GitHub no longer has; "" for none.
func expiredLine(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "loghorn: 1 artifact has expired and can't be imported\n"
	}
	return fmt.Sprintf("loghorn: %d artifacts have expired and can't be imported\n", n)
}

// artifactSource says how the records of a run's artifacts are stored.
type artifactSource struct {
	app  string
	fill map[string]string // the run's vcs.* attributes
	// skip is the run IDs of the captures a folder or file import stored; nil
	// with -replace and -temp. Those another artifact stored are not in it: the
	// ID is that file's word, and one capture may be split over two artifacts.
	skip map[string]bool
}

// sendArtifact stores one artifact of run in the serve at path, with its
// import records, and adds what it did to n. Once serve has stored all of the
// artifact's records, their keys join dup.
func sendArtifact(path string, run ghjob.RunRef, f fetchedArtifact, from artifactSource, cfg config.Config, n *artifactCounts, dup *dupKeys, stderr io.Writer) (telemetryStored, error) {
	t, err := artifactTelemetry(run, f, from)
	if err != nil {
		return telemetryStored{}, err
	}
	if t.src != nil {
		defer t.src.Close()
	}
	label := t.label
	var keys dupKeys
	t.onLog = keys.add
	s, err := sendTelemetry(path, t, cfg)
	if err != nil {
		return s, fmt.Errorf("can't store %s (%w); importing again stores the whole of it again", label, err)
	}
	if s.Refused > 0 {
		fmt.Fprintf(stderr, "loghorn: warning: serve could not store %s of %s\n", count(s.Refused, "record"), label)
	} else {
		// Which records serve refused isn't known, so then none counts: a job
		// line dropped for one of them would be lost.
		dup.merge(keys)
	}
	if t.src != nil {
		noteArtifact(label, f.bytes, s.Stats, s.Incomplete, n, stderr)
	}
	return s, nil
}

// artifactTelemetry is the telemetry of one artifact of run. The caller closes
// its source, which is nil for an artifact that holds none.
func artifactTelemetry(run ghjob.RunRef, f fetchedArtifact, from artifactSource) (telemetry, error) {
	label := "artifact " + ghjob.CleanText(f.a.Name)
	app := ghjob.CleanText(from.app)
	t := telemetry{label: label, app: app, clean: ghjob.CleanText, skip: from.skip,
		set: []otlp.ResourceAttr{
			{Key: duckstore.ArtifactIDKey, Value: strconv.FormatInt(f.a.ID, 10)},
			{Key: "gh.artifact_name", Value: ghjob.CleanText(f.a.Name)},
			{Key: "cicd.pipeline.run.id", Value: run.Run}},
		fill: []otlp.ResourceAttr{{Key: otlp.AttrRunID, Value: otlp.NewRunID(time.Now())}, {Key: "service.name", Value: app}}}
	for _, k := range slices.Sorted(maps.Keys(from.fill)) {
		if strings.HasPrefix(k, "vcs.") {
			t.fill = append(t.fill, otlp.ResourceAttr{Key: k, Value: from.fill[k]})
		}
	}
	if f.path != "" {
		src, err := capture.OpenZip(f.path)
		if err != nil {
			return t, fmt.Errorf("can't read back %s: %s", label, ghjob.CleanText(err.Error()))
		}
		t.src = src
	}
	return t, nil
}

// noteArtifact says what was read of an artifact that holds telemetry and was
// stored, or loaded (-temp), and adds it to n.
func noteArtifact(label string, bytes int64, s capture.Stats, incomplete string, n *artifactCounts, stderr io.Writer) {
	fmt.Fprintln(stderr, "loghorn:", telemetryLine(label, bytes, s))
	if incomplete != "" {
		fmt.Fprintf(stderr, "loghorn: warning: %s: %s\n", label, incomplete)
	}
	if s.Logs+s.Spans == 0 && len(s.RunsSkipped) > 0 {
		n.skipped++ // from a folder or file
	} else {
		n.stored++
	}
	n.logs += s.Logs
	n.spans += s.Spans
}
