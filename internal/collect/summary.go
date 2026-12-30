package collect

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// summary is the <stem>.collect.json file, written at the start of a collect
// and again at its end. Without ended, collect was killed.
type summary struct {
	Version            int               `json:"version"`
	RunID              string            `json:"run_id"`
	Started            time.Time         `json:"started"`
	Ended              time.Time         `json:"ended,omitzero"`
	ExitStatus         *int              `json:"exit_status,omitempty"` // nil until ended
	LogRecords         int               `json:"log_records"`
	Spans              int               `json:"spans"`
	Metrics            int               `json:"metrics"` // data points
	RefusedRequests    int               `json:"refused_requests"`
	CutOffRequests     int               `json:"cut_off_requests"` // or too late
	SpansMissingParent int               `json:"spans_missing_parent"`
	FailedWrites       int               `json:"failed_writes"`
	Resource           map[string]string `json:"resource"`
}

// write replaces the file at path through a temporary file beside it, so a
// reader sees the old summary or the new one.
func (s summary) write(path string) (err error) {
	if s.Resource == nil {
		s.Resource = map[string]string{}
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s); err != nil {
		return err
	}
	// CreateTemp makes the file with mode 0600, as the data files have.
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close() // already closed if the rename failed
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(b.Bytes()); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
