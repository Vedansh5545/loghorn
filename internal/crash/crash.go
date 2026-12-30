// Package crash keeps serve's crash output in the data folder, so a crash
// that went to a login service's log (or a closed terminal) can still be
// found and reported with 'loghorn bug'.
//
// Watch points the Go runtime's crash output (debug.SetCrashOutput) at
// crash/running-<pid>.out. A clean stop removes the file; the runtime writes
// to it only on an unrecovered panic or a fatal error, so a non-empty one
// left behind is a crash. The next Watch keeps it as crash-<time>-<pid>.txt.
// Nothing here sends anything anywhere: the files stay on this machine.
package crash

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
)

// Dir is the data folder's subfolder for crash output.
const Dir = "crash"

// keep is how many crash reports Watch leaves in the folder.
const keep = 5

const (
	runningPrefix = "running-"
	runningSuffix = ".out"
	reportPrefix  = "crash-"
	reportSuffix  = ".txt"
)

// Watcher holds this process's crash output file.
type Watcher struct {
	f    *os.File
	path string
}

// Watch keeps the crash output earlier runs left in dataDir's crash folder
// and sends this process's to a new file there. It returns the reports it
// kept (newest first), each a crash since the last Watch. The caller must
// hold the data folder's lock: every running file found belongs to a
// process that is gone. On error the runtime's crash output is unchanged.
func Watch(dataDir string) (*Watcher, []Report, error) {
	dir := filepath.Join(dataDir, Dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, err
	}
	found, err := collect(dir)
	if err != nil {
		return nil, nil, err
	}
	path := filepath.Join(dir, fmt.Sprintf("%s%d%s", runningPrefix, os.Getpid(), runningSuffix))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, found, err
	}
	mu.Lock()
	defer mu.Unlock()
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		f.Close()
		os.Remove(path)
		return nil, found, err
	}
	w := &Watcher{f: f, path: path}
	current = w
	return w, found, nil
}

// The runtime has one crash output per process, so with two watchers in one
// process (tests start several serves) only the newest one's file receives
// it, and stopping an older one must leave it on.
var (
	mu      sync.Mutex
	current *Watcher
)

// Stop sends crash output back to stderr alone and removes this process's
// file. Safe on a nil Watcher and to call twice.
func (w *Watcher) Stop() {
	if w == nil || w.f == nil {
		return
	}
	mu.Lock()
	if current == w {
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		current = nil
	}
	mu.Unlock()
	w.f.Close()
	os.Remove(w.path)
	w.f = nil
}

// Report is one crash's output on disk.
type Report struct {
	Path string
	Time time.Time // when the output was written: the crash
}

// collect turns the running files of gone processes into reports: an empty
// one (a clean stop that couldn't remove it, or a kill) is deleted, any
// other renamed. Then it deletes all but the newest keep reports.
func collect(dir string) ([]Report, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var found []Report
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, runningPrefix) || !strings.HasSuffix(name, runningSuffix) {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.Size() == 0 {
			os.Remove(path)
			continue
		}
		pid := strings.TrimSuffix(strings.TrimPrefix(name, runningPrefix), runningSuffix)
		t := info.ModTime()
		dst := filepath.Join(dir, reportPrefix+t.UTC().Format("20060102T150405Z")+"-"+pid+reportSuffix)
		if err := os.Rename(path, dst); err != nil {
			return nil, err
		}
		found = append(found, Report{Path: dst, Time: t})
	}
	sortNewest(found)
	reports, err := list(dir, false)
	if err != nil {
		return found, err
	}
	for _, r := range reports[min(keep, len(reports)):] {
		os.Remove(r.Path)
	}
	return found, nil
}

// Latest returns the newest crash in dataDir: a kept report, or the output
// of a crashed serve that hasn't been restarted since. ok is false when
// there is none.
func Latest(dataDir string) (r Report, ok bool, err error) {
	dir := filepath.Join(dataDir, Dir)
	reports, err := list(dir, true)
	if errors.Is(err, fs.ErrNotExist) {
		// Windows says this of a file in the folder's place too.
		if _, serr := os.Lstat(dir); serr != nil {
			return Report{}, false, nil
		}
	}
	if err != nil {
		return Report{}, false, err
	}
	if len(reports) == 0 {
		return Report{}, false, nil
	}
	return reports[0], true, nil
}

// list returns the reports in dir, newest first; with running, also the
// non-empty running files.
func list(dir string, running bool) ([]Report, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []Report
	for _, e := range entries {
		name := e.Name()
		isReport := strings.HasPrefix(name, reportPrefix) && strings.HasSuffix(name, reportSuffix)
		isRunning := running && strings.HasPrefix(name, runningPrefix) && strings.HasSuffix(name, runningSuffix)
		if !isReport && !isRunning {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() == 0 {
			continue
		}
		out = append(out, Report{Path: filepath.Join(dir, name), Time: info.ModTime()})
	}
	sortNewest(out)
	return out, nil
}

func sortNewest(rs []Report) {
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].Time.After(rs[j].Time) })
}
