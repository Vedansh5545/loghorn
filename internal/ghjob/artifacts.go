package ghjob

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// Artifact is one artifact attached to a workflow run.
type Artifact struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"` // cleaned with CleanText
	Size      int64  `json:"size_in_bytes"`
	Expired   bool   `json:"expired"`
	CreatedAt string `json:"created_at"`
}

// ErrArtifactListCut comes with the artifacts Artifacts did list when the run
// has more than maxArtifactPages pages of them; the caller can warn and go on.
var ErrArtifactListCut = fmt.Errorf("the artifact list stops at %d artifacts", maxArtifactPages*100)

// maxArtifactPages bounds the artifact list at 1,000, so a wrong total_count
// can't keep it fetching.
const maxArtifactPages = 10

// Artifacts lists a run's artifacts in GitHub's order, expired ones too; a
// run with none is not an error. One listed on two pages is kept once. Past
// maxArtifactPages pages it returns what it has with ErrArtifactListCut.
func Artifacts(r RunRef) ([]Artifact, error) {
	var list []Artifact
	seen := map[int64]bool{}
	for page := 1; ; page++ {
		if page > maxArtifactPages {
			return list, ErrArtifactListCut
		}
		body, err := api(r.Host, fmt.Sprintf("%s/actions/runs/%s/artifacts?per_page=100&page=%d", repoPath(r.Repo), r.Run, page))
		if err != nil {
			return nil, err
		}
		var p struct {
			Total     int        `json:"total_count"`
			Artifacts []Artifact `json:"artifacts"`
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return nil, fmt.Errorf("reading the artifacts of run %s: %w", r.Run, err)
		}
		for _, a := range p.Artifacts {
			if !seen[a.ID] {
				seen[a.ID] = true
				a.Name = CleanText(a.Name)
				a.CreatedAt = CleanText(a.CreatedAt)
				list = append(list, a)
			}
		}
		if len(p.Artifacts) == 0 || len(list) >= p.Total {
			return list, nil
		}
	}
}

// streamGH runs gh with args and writes its stdout to w, for answers too big
// to hold. An error from w stops gh and is returned. A variable so tests can
// stand in for gh.
var streamGH = func(w io.Writer, args ...string) error {
	cmd := exec.Command("gh", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return ghError(args, err, nil)
	}
	if _, err := io.Copy(w, out); err != nil {
		// gh may still be writing: stop it, or Wait could block. Kill does
		// not reach the children of a gh that is a wrapper, so close the pipe
		// they write to, and don't wait long for them to let go of stderr.
		cmd.Process.Kill()
		out.Close()
		cmd.WaitDelay = 5 * time.Second
		cmd.Wait()
		return err
	}
	if err := cmd.Wait(); err != nil {
		return ghError(args, err, stderr.Bytes())
	}
	return nil
}

// streamArtifact writes an artifact's zip, or the bytes the header flags ask
// for, to w.
func streamArtifact(w io.Writer, r RunRef, id int64, header ...string) error {
	args := apiArgs(r.Host, header...)
	path := repoPath(r.Repo) + "/actions/artifacts/" + strconv.FormatInt(id, 10) + "/zip"
	return limitError(streamGH(w, append(args, path)...))
}

var errTooLong = errors.New("the answer is longer than expected")

// capWriter passes at most left bytes on to w, then fails.
type capWriter struct {
	w    io.Writer
	left int64
	n    int64 // bytes passed on
	over bool  // more than left arrived
}

func (c *capWriter) Write(p []byte) (int, error) {
	over := int64(len(p)) > c.left
	if over {
		p = p[:max(c.left, 0)]
	}
	n, err := c.w.Write(p)
	c.left -= int64(n)
	c.n += int64(n)
	if err == nil && over {
		c.over = true
		err = errTooLong
	}
	return n, err
}

// DownloadArtifact writes a's zip to path, a new file only its owner can read.
// It stops once more than a.Size bytes arrive and fails when fewer do; on any
// error the file is removed.
func DownloadArtifact(r RunRef, a Artifact, path string) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(path)
		}
	}()
	w := &capWriter{w: f, left: a.Size}
	err = streamArtifact(w, r, a.ID)
	switch {
	case w.over:
		return fmt.Errorf("artifact %d is more than the %d bytes GitHub listed", a.ID, a.Size)
	case err != nil:
		return err
	case w.n != a.Size:
		return fmt.Errorf("artifact %d: got %d of %d bytes", a.ID, w.n, a.Size)
	}
	return nil
}

// ErrRange says the answer to a range request wasn't the range asked for.
var ErrRange = errors.New("GitHub didn't answer with the range asked for")

// rangeChunk is how much of an artifact one range request reads at least.
const rangeChunk = 64 << 10

// ArtifactReader reads a's zip by range requests, so its list of files can be
// seen without downloading it. It fetches chunks of 64 KiB counted from the
// end, where a zip keeps that list, and keeps every chunk it fetched.
func ArtifactReader(r RunRef, a Artifact) *RangeReader {
	return &RangeReader{run: r, id: a.ID, size: a.Size, chunks: map[int64][]byte{}}
}

// RangeReader is an artifact's zip read by range requests (ArtifactReader).
type RangeReader struct {
	run      RunRef
	id, size int64

	mu      sync.Mutex // ReadAt may be called concurrently
	chunks  map[int64][]byte
	fetched int64
}

// Fetched is how many bytes were downloaded, those of a wrong answer included.
func (z *RangeReader) Fetched() int64 {
	z.mu.Lock()
	defer z.mu.Unlock()
	return z.fetched
}

// start is where chunk k begins; chunk 0 ends the file, and the last one may
// be short.
func (z *RangeReader) start(k int64) int64 {
	return max(z.size-(k+1)*rangeChunk, 0)
}

func (z *RangeReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("artifact %d: negative offset", z.id)
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= z.size {
		return 0, io.EOF
	}
	end := z.size
	if int64(len(p)) < z.size-off {
		end = off + int64(len(p))
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	// Chunks are numbered from the end, so k falls as the offset rises.
	first, last := (z.size-1-off)/rangeChunk, (z.size-end)/rangeChunk
	for k := first; k >= last; k-- {
		if z.chunks[k] != nil {
			continue
		}
		low := k
		for low > last && z.chunks[low-1] == nil {
			low--
		}
		if err := z.fetch(k, low); err != nil {
			return 0, err
		}
		k = low
	}
	n := 0
	for k := first; k >= last; k-- {
		from := max(off+int64(n)-z.start(k), 0)
		n += copy(p[n:end-off], z.chunks[k][from:])
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// fetch reads the adjoining chunks high down to low in one request.
func (z *RangeReader) fetch(high, low int64) error {
	from, to := z.start(high), z.size-low*rangeChunk // [from, to)
	var buf bytes.Buffer
	w := &capWriter{w: &buf, left: to - from + 1} // one byte over shows a longer answer
	err := streamArtifact(w, z.run, z.id, "-H", fmt.Sprintf("Range: bytes=%d-%d", from, to-1))
	z.fetched += w.n
	switch {
	case w.over || w.n > to-from:
		return fmt.Errorf("artifact %d: %w", z.id, ErrRange)
	case err != nil:
		return err
	case w.n != to-from:
		return fmt.Errorf("artifact %d: %w", z.id, ErrRange)
	}
	b := buf.Bytes()
	for k := high; k >= low; k-- {
		z.chunks[k] = b[z.start(k)-from : z.size-k*rangeChunk-from]
	}
	return nil
}
