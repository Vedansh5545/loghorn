package main

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jimbeveridge/loghorn/internal/adapter"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/duckstore"
	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/testenv"
)

const sinceRefused = "-gh-since reads a repository's runs; give no file, -gh-job or -gh-run"

func TestImportSource(t *testing.T) {
	const run = "https://github.com/o/r/actions/runs/43954926722"
	const job = run + "/job/133607019104"
	const repo = "https://github.com/o/r"
	for _, c := range []struct {
		pos, job, run string
		since         bool
		want          importSrc
		err           string
	}{
		{pos: "log.txt", want: importSrc{"file", "log.txt"}},
		{pos: "-", want: importSrc{"stdin", ""}},
		{pos: job, want: importSrc{"gh-job", job}},
		{pos: run, want: importSrc{"gh-run", run}},
		{job: "5", want: importSrc{"gh-job", "5"}},
		{run: "6", want: importSrc{"gh-run", "6"}},
		{pos: "a.log", job: "5", err: "import needs one log"},
		{job: "5", run: "6", err: "import needs one log"},
		{err: "import needs one log"},
		{since: true, want: importSrc{"gh-since", ""}},
		{since: true, pos: repo, want: importSrc{"gh-since", repo}},
		{since: true, pos: repo + "/", want: importSrc{"gh-since", repo + "/"}},
		{since: true, pos: "a.log", err: sinceRefused},
		{since: true, pos: run, err: sinceRefused},
		{since: true, run: "6", err: sinceRefused},
		{since: true, job: "5", err: sinceRefused},
	} {
		got, err := importSource(c.pos, c.job, c.run, c.since)
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if c.err == "" && (err != nil || got != c.want) || c.err != "" && !strings.HasPrefix(msg, c.err) {
			t.Errorf("importSource(%q, %q, %q, %v) = %+v, %v; want %+v, %q", c.pos, c.job, c.run, c.since, got, err, c.want, c.err)
		}
	}
}

// The command after -- is the command's, flags and all; a flag before the
// source is still import's.
func TestImportSplitDashDash(t *testing.T) {
	flags, cmd, dash := splitDashDash([]string{"-temp", "f", "--", "loghorn", "query", "-tests", "x"})
	if !dash || !reflect.DeepEqual(flags, []string{"-temp", "f"}) || !reflect.DeepEqual(cmd, []string{"loghorn", "query", "-tests", "x"}) {
		t.Errorf("split = %q %q %v", flags, cmd, dash)
	}
	flags, cmd, dash = splitDashDash([]string{"-tests", "f", "-app", "a"})
	if dash || cmd != nil || len(flags) != 4 {
		t.Errorf("no --: %q %q %v", flags, cmd, dash)
	}
	flags, cmd, dash = splitDashDash([]string{"-temp", "f", "--"})
	if !dash || len(cmd) != 0 || len(flags) != 2 {
		t.Errorf("trailing --: %q %q %v", flags, cmd, dash)
	}
}

// runImport runs cmdImport in this process, for arguments that end before
// it reads anything.
// A -gh-since window test must not use it: the stub gh (runs.json,
// workflows.json, jobs901.json) serves only child processes, and this would
// reach the real gh.
func runImport(args ...string) (code int, stderr string) {
	var out, errb bytes.Buffer
	code = cmdImport(args, cliEnv{stdout: &out, stderr: &errb})
	return code, errb.String()
}

func TestImportUsageErrors(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-temp", "f"}, "-temp needs a reader: '-- <command>' to run one against it, or -serve to keep it up until Ctrl-C"},
		{[]string{"-temp", "-serve", "f", "--", "true"}, "-temp takes -serve or '-- <command>', not both"},
		{[]string{"-serve", "f"}, "-serve needs -temp: a stored import goes to the running serve"},
		{[]string{"f", "--", "true"}, "a command after -- needs -temp: a stored import is read through serve"},
		{[]string{"-temp", "f", "--"}, "-- needs a command"},
		{[]string{"-gh-workflow", "ci.yml", "-gh-run", "6"}, "-gh-workflow needs -gh-since"},
		{[]string{"-gh-branch", "main", "-gh-run", "6"}, "-gh-branch needs -gh-since"},
		{[]string{"-gh-since", "3d", "f"}, sinceRefused},
		{[]string{"-gh-since", "3d", "-gh-run", "6"}, sinceRefused},
		{[]string{"-gh-job", "6", "-gh-max-mb", "5"}, "-gh-max-mb needs -gh-run or -gh-since"},
		{[]string{"f", "-gh-max-mb", "5"}, "-gh-max-mb needs -gh-run or -gh-since"},
		{[]string{"-gh-job", "6", "-gh-no-artifacts"}, "-gh-no-artifacts needs -gh-run or -gh-since"},
		{[]string{"f", "-gh-no-artifacts"}, "-gh-no-artifacts needs -gh-run or -gh-since"},
		{[]string{"-", "-gh-no-artifacts"}, "-gh-no-artifacts needs -gh-run or -gh-since"},
		{[]string{"-gh-run", "6", "-gh-all-jobs", "-gh-max-mb", "-1"}, "-gh-max-mb wants 0 (no limit) to"},
		{[]string{"-gh-run", "6", "-gh-trace"}, "-gh-trace needs -temp: a stored import always stores the trace"},
		{[]string{"-web-port", "0", "f"}, "-web-port needs -temp"},
		{[]string{"-replace", "f"}, "-replace needs a GitHub import: other logs have no ID to find the earlier copy by"},
		{[]string{"-replace", "-temp", "-serve", "-gh-run", "6"}, "-replace can't be used with -temp: a temporary store holds no earlier copy"},
		{[]string{"-gh-since", "soon"}, `-gh-since "soon": want a relative time such as 3d or 12h, or RFC 3339`},
		{[]string{"-temp", "-gh-job", "5", "-gh-all-jobs", "--", "true"}, "-gh-all-jobs needs a GitHub Actions run"},
		{[]string{}, "import needs one log"},
		{[]string{"a.log", "-gh-job", "5"}, "import needs one log"},
		{[]string{"a.log", "b.log"}, "import takes one log"},
	} {
		code, stderr := runImport(c.args...)
		if code != 2 || !strings.HasPrefix(stderr, "loghorn: "+c.want) {
			t.Errorf("%q: code %d stderr %q; want 2 and %q", c.args, code, stderr, c.want)
		}
	}
}

// -gh-since takes -gh-all-jobs, -gh-trace and -tests, which change nothing
// there; a relative or RFC 3339 time parses.
func TestImportFilterViewUnknown(t *testing.T) {
	for _, f := range []string{"-filter", "-view"} {
		code, stderr := runImport(f, "f")
		if code != 2 || !strings.Contains(stderr, "flag provided but not defined: "+f) {
			t.Errorf("%s: code %d stderr %q", f, code, stderr)
		}
	}
}

func TestDefaultApp(t *testing.T) {
	for _, c := range []struct {
		src  importSrc
		repo string
		want string
	}{
		{importSrc{"file", "/tmp/x/capture.json"}, "", "capture"},
		{importSrc{"file", "loghorn-2026-11-20.log"}, "", "loghorn-2026-11-20"},
		{importSrc{"stdin", ""}, "", record.DefaultApp},
		{importSrc{"gh-run", "9"}, "o/loghorn", "loghorn"},
		{importSrc{"gh-job", "9"}, "", record.DefaultApp},
	} {
		if got := defaultApp(c.src, c.repo); got != c.want {
			t.Errorf("defaultApp(%+v, %q) = %q; want %q", c.src, c.repo, got, c.want)
		}
		if got := importApp("mine", c.src, c.repo); got != "mine" {
			t.Errorf("-app mine with %+v = %q", c.src, got)
		}
	}
	// A folder may be named by whoever wrote the workflow.
	for _, kind := range []string{"dir", "file"} {
		if got := importApp("", importSrc{kind, "/tmp/te\x1b[31ml"}, ""); got != "tel" {
			t.Errorf("app of a %s with an escape sequence in its name: %q", kind, got)
		}
		if got := importApp("", importSrc{kind, "/tmp/\x1b[31m"}, ""); got != record.DefaultApp {
			t.Errorf("app of a %s with nothing else in its name: %q", kind, got)
		}
	}
}

// TestImportName: the view's title names a file by its base name, stdin as
// stdin, and a GitHub job by its repository and ID.
func TestImportName(t *testing.T) {
	for _, c := range []struct {
		src  importSrc
		ref  ghjob.Ref
		want string
	}{
		{importSrc{"file", "/var/log/app/build.log"}, ghjob.Ref{}, "build.log"},
		{importSrc{"stdin", ""}, ghjob.Ref{}, "stdin"},
		{importSrc{"gh-job", "123"}, ghjob.Ref{Job: "123"}, "GitHub job 123"},
		{importSrc{"gh-run", "https://github.com/o/r/actions/runs/9"}, ghjob.Ref{Repo: "o/r", Job: "77"}, "o/r job 77"},
		{importSrc{"gh-run", "9"}, ghjob.Ref{}, "GitHub run"},
	} {
		if got := importName(c.src, c.ref); got != c.want {
			t.Errorf("importName(%+v, %+v) = %q; want %q", c.src, c.ref, got, c.want)
		}
	}
}

func TestLoadLine(t *testing.T) {
	for _, c := range []struct {
		got, want string
	}{
		{loadLine(220117, 61, "run 43954926722", "", false, duckstore.ModeCount{Logs: 1 << 20}), "loghorn: loaded 220,117 records and 61 spans from run 43954926722, as test data (add -tests to query them)"},
		{loadLine(18204, 0, "capture.json", "capture", false, duckstore.ModeCount{}), "loghorn: loaded 18,204 records from capture.json, as app capture"},
		{loadLine(18204, 0, "capture.json", "capture", false, duckstore.ModeCount{Logs: 1 << 20}), "loghorn: loaded 18,204 records from capture.json, as test data in app capture (add -tests to query them)"},
		{loadLine(1, 1, "job 5", "", false, duckstore.ModeCount{Logs: 1 << 20}), "loghorn: loaded 1 record and 1 span from job 5, as test data (add -tests to query them)"},
		{loadLine(3, 2, "cap", "capture", false, duckstore.ModeCount{Logs: 1, Spans: 2}), "loghorn: loaded 3 records and 2 spans from cap, as app capture, but 1 record and 2 spans as test data (add -tests to query them)"},
		{loadLine(0, 0, "stdin", "default", false, duckstore.ModeCount{}), "loghorn: loaded 0 records from stdin, as app default"},
		{loadLine(0, 0, "stdin", "default", true, duckstore.ModeCount{}), "loghorn: loaded 0 records from stdin, as test data in app default (add -tests to query them)"},
	} {
		if c.got != c.want {
			t.Errorf("got  %q\nwant %q", c.got, c.want)
		}
	}
}

// The temporary store rebuilds lines for display with the input config the
// recorder normalized them with, so a shown record matches its stored fields
// (review §5.3).
func TestImportViewUsesTheInputConfig(t *testing.T) {
	testenv.SetHome(t, t.TempDir())
	in := config.Input{Severity: config.SeverityNumeric}
	ws := startView(0, t.TempDir(), "", store.ModeHistorical, in, "", true)
	defer ws.srv.Close()
	line := []byte(`{"labels":{"schema":"web"},"severity":"ERROR","message":"m"}`)
	r, ok := record.Normalize(adapter.New(in).ParseLine(line), in)
	if !ok {
		t.Fatal("not a record")
	}
	ws.st.Add(r, time.Time{})
	recs := ws.st.Records()
	if len(recs) != 1 || recs[0].Fields["severity_text"] != "ERROR" || recs[0].Fields["severity_number"] != nil {
		t.Fatalf("records %v; with severity = numeric the text ERROR has no number", recs)
	}
}

// A job's attrs name its run, job and repository, and leave out what the
// listing doesn't give.
func TestJobAttrs(t *testing.T) {
	j := ghjob.Job{ID: 12, Name: "test\x1b[31m", RunID: 900, Branch: "main", HeadSHA: "abc"}
	want := map[string]string{
		"gh.job": "test", "gh.job_id": "12", "cicd.pipeline.run.id": "900",
		"vcs.repository.url.full": "https://github.com/o/r", "vcs.ref.head.name": "main", "vcs.ref.head.revision": "abc",
	}
	if got := jobAttrs("", "o/r", j); !reflect.DeepEqual(got, want) {
		t.Errorf("jobAttrs = %v\nwant %v", got, want)
	}
	got := jobAttrs("", "", ghjob.Job{ID: 5})
	if want := map[string]string{"gh.job": "", "gh.job_id": "5"}; !reflect.DeepEqual(got, want) {
		t.Errorf("bare job: %v", got)
	}
}

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Time{
		"3d":                   now.Add(-72 * time.Hour),
		"1d12h":                now.Add(-36 * time.Hour),
		"2026-12-13T10:00:00Z": time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC),
	} {
		got, err := parseSince(v, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", v, got, err, want)
		}
	}
	_, err := parseSince("soon", now)
	if want := `-gh-since "soon": want a relative time such as 3d or 12h, or RFC 3339`; err == nil || err.Error() != want {
		t.Errorf("parseSince(soon) error %v, want %q", err, want)
	}
}
