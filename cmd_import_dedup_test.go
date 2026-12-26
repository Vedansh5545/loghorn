package main

import (
	"encoding/hex"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/sock"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

// dupLine is an artifact's log line as MapLogs makes it: at 1,790,000,000.000s
// with a fraction of a millisecond, which the key drops.
const dupLine = `{"loghorn.source":"otlp","timestamp":"2026-09-21T14:13:20.0001Z","message":"from app","span_id":"0000000000000001"}`

const dupJSON = `{"timestamp":"2026-09-21T14:13:20Z","message":"from app","span_id":"0000000000000001"}`

// keysOf is the keys of artifact lines.
func keysOf(lines ...string) *dupKeys {
	d := &dupKeys{}
	for _, l := range lines {
		d.add([]byte(l))
	}
	return d
}

// filtered is what filter leaves of lines, and how many it dropped.
func filtered(d *dupKeys, lines ...string) (string, int) {
	kept, n := d.filter([]byte(strings.Join(lines, "\n")+"\n"), config.Default().Input)
	return string(kept), n
}

func TestDupKeysOneForOne(t *testing.T) {
	d := keysOf(dupLine, dupLine, dupLine)
	stamped := "2026-11-16T20:00:21.0000000Z " + dupJSON
	kept, n := filtered(d, dupJSON, stamped, dupJSON, dupJSON)
	if n != 3 || kept != dupJSON+"\n" {
		t.Errorf("dropped %d, kept %q; want 3 and one line", n, kept)
	}
	if kept, n := filtered(d, dupJSON); n != 0 || kept != dupJSON+"\n" {
		t.Errorf("a key used up matched again: %d, %q", n, kept)
	}
}

func TestDupKeysNeedsAll(t *testing.T) {
	lines := []string{
		`{"timestamp":"2026-09-21T14:13:20Z","message":"from app"}`,
		`{"message":"from app","span_id":"0000000000000001"}`,
		`2026-09-21T14:13:20.0000000Z {"message":"from app","span_id":"0000000000000001"}`,
		`{"timestamp":"2026-09-21T14:13:20Z","span_id":"0000000000000001"}`,
		`{"timestamp":"2026-09-21T14:13:20Z","message":"from app","span_id":"0000000000000000"}`,
		`{"timestamp":"2026-09-21T14:13:20.001Z","message":"from app","span_id":"0000000000000001"}`,
		`{"timestamp":"2026-09-21T14:13:20Z","message":"other","span_id":"0000000000000001"}`,
		`{"timestamp":"2026-09-21T14:13:20Z","message":"from app","span_id":"0000000000000002"}`,
		// Stored as a span, not as a log.
		`{"timestamp":"2026-09-21T14:13:20Z","message":"from app","span_id":"0000000000000001","trace_id":"00000000000000000000000000000001","name":"op","start":"2026-09-21T14:13:20Z","end":"2026-09-21T14:13:21Z"}`,
		"2026-09-21T14:13:20.0000000Z from app",
		// Plain text, as ghLogData frames it.
		strings.TrimSuffix(string(ghjob.LogEntries([]byte("2026-09-21T14:13:20.0000000Z from app\n"), ghjob.EntryOptions{Job: "test", JobID: "12"})), "\n"),
	}
	d := keysOf(dupLine, `{"message":"from app","span_id":"0000000000000001"}`, `{"timestamp":"2026-09-21T14:13:20Z","message":"from app"}`)
	kept, n := filtered(d, lines...)
	if n != 0 || kept != strings.Join(lines, "\n")+"\n" {
		t.Errorf("dropped %d, kept:\n%s", n, kept)
	}
}

func TestDupKeysFormats(t *testing.T) {
	for name, line := range map[string]string{
		"epoch ms, msg":      `{"time":1790000000000,"msg":"from app","span_id":"0000000000000001"}`,
		"offset, spanId":     `{"timestamp":"2026-09-21T15:13:20+01:00","message":"from app","spanId":"0000000000000001"}`,
		"time string":        `{"time":"2026-09-21T14:13:20.000999Z","message":"from app","span_id":"0000000000000001"}`,
		"GCP's span field":   `{"timestamp":"2026-09-21T14:13:20Z","message":"from app","logging.googleapis.com/spanId":"0000000000000001"}`,
		"escaped span key":   `{"timestamp":"2026-09-21T14:13:20Z","message":"from app","\u0073pan_id":"0000000000000001"}`,
		"colored, unstamped": `{"timestamp":"2026-09-21T14:13:20Z","message":"\u001b[31mfrom app","span_id":"0000000000000001"}`,
	} {
		if _, n := filtered(keysOf(dupLine), line); n != 1 {
			t.Errorf("%s: not dropped: %s", name, line)
		}
	}
	// The job log's side loses a message's line breaks when it is cleaned; the
	// artifact's keeps them.
	d := keysOf(`{"timestamp":"2026-09-21T14:13:20Z","message":"boom\n\tat x","span_id":"000000000000000a"}`)
	log := ghjob.LogEntries([]byte(`{"time":1790000000000,"msg":"boom\n\tat x","span_id":"000000000000000A"}`+"\n"), ghjob.EntryOptions{})
	if _, n := d.filter(log, config.Default().Input); n != 1 {
		t.Errorf("a multi-line message was not matched: %s", log)
	}
}

func TestImportGHArtifactDuplicates(t *testing.T) {
	const span = "0000000000000001"
	id, err := hex.DecodeString(span)
	if err != nil {
		t.Fatal(err)
	}
	rec := telLog("from app")
	rec.SpanId = id
	body := zipOf(t, "l.jsonl", telLines(t, telLogs(telRes("loghorn.run.id", "r1"), "lib", rec, rec)))
	const stamp = "2026-11-16T20:00:21.0000000Z "
	line := stamp + `{"time":1790000000000,"msg":"from app","span_id":"` + span + `"}` + "\n"
	log := stubLog12 + line + line + line + stamp + "from app\n" + stamp + `{"message":"from app"}` + "\n"
	e := newServeEnv(t)
	e.startServe(t)
	env, _ := withStubGH(t, artFiles(t, map[string]string{"log12.txt": log}, "900", stubArt{id: 501, name: "tel", body: body}))
	r := e.importGH(t, env, 0, "-gh-run", stubRunURL, "-gh-all-jobs")
	wantStderr(t, r, "loghorn: run 900: stored 2 jobs (", "; 2 job-log lines also in an artifact, not stored twice\n")
	// The artifact's two, the line past them, the plain line and the line with
	// no span ID.
	got := e.sql(t, true, `SELECT count(*) FILTER (WHERE "otel.scope.name" = 'lib') AS art, count(*) FILTER (WHERE "otel.scope.name" IS NULL) AS job
		FROM logs WHERE message = 'from app' OR attributes ->> '/msg' = 'from app'`)
	if got != "art\tjob\n2\t3\n" {
		t.Errorf("stored %q; want the artifact's 2 and 3 of the job's", got)
	}
}

// Only what serve confirmed counts: an artifact it refused, or one with a
// record it could not store, removes no line. The stub answers once it has read
// the whole request, so every line has been sent by then.
func TestImportGHArtifactSendFails(t *testing.T) {
	for _, c := range []struct {
		name, answer string
		status       int
		dropped      int
	}{
		{"refused", "storing failed", http.StatusInternalServerError, 0},
		{"a record not stored", `{"records":2,"skipped":1,"first_id":1}`, http.StatusOK, 0},
		{"stored", `{"records":3,"first_id":1}`, http.StatusOK, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			testenv.SetHome(t, t.TempDir())
			path := sockPath(t)
			ln, err := sock.Listen(path)
			if err != nil {
				t.Fatal(err)
			}
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.answer)
			})}
			go func() { _ = srv.Serve(ln) }()
			t.Cleanup(func() { srv.Close() })
			dir := t.TempDir()
			rec := telLog("from app")
			rec.SpanId = []byte{0, 0, 0, 0, 0, 0, 0, 1}
			writeStub(t, dir, "a.zip", zipOf(t, "l.jsonl", telLines(t, telLogs(telRes("loghorn.run.id", "r1"), "lib", rec))))
			var dup dupKeys
			var n artifactCounts
			_, err = sendArtifact(path, ghjob.RunRef{Repo: "o/r", Run: "900"}, fetchedArtifact{a: ghjob.Artifact{ID: 501, Name: "tel"}, path: filepath.Join(dir, "a.zip")},
				artifactSource{app: "r"}, config.Default(), &n, &dup, io.Discard)
			if (err != nil) != (c.status != http.StatusOK) {
				t.Fatalf("sendArtifact: %v", err)
			}
			line := `{"time":1790000000000,"msg":"from app","span_id":"0000000000000001"}`
			if _, dropped := filtered(&dup, line); dropped != c.dropped {
				t.Errorf("%d lines dropped, want %d", dropped, c.dropped)
			}
		})
	}
}
