package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/ghjob"
	"github.com/jimbeveridge/loghorn/internal/query"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/textformat"
)

const importUsage = `Usage: loghorn import [flags] <file | folder | - | GitHub Actions URL>
       loghorn import [flags] -gh-job ID
       loghorn import [flags] -gh-run ID [-gh-all-jobs] [-gh-no-artifacts]
       loghorn import [flags] -gh-since TIME [-gh-workflow W] [-gh-branch B] [repo URL]
       loghorn import -temp [flags] <source> -- <command> [args]
       loghorn import -temp -serve [flags] <source>

Store a finished log in loghorn serve: a file, stdin (-), or GitHub Actions
jobs fetched with the gh CLI. Lines that name no app take -app (default: the
file's or folder's base name, 'default' for stdin, the repository's name for
GitHub). A folder is searched for telemetry, files of OTLP/JSON as 'loghorn
collect' writes them, and its logs and spans are stored; such a file by itself
is read the same way. A capture already stored is skipped.
GitHub records are test data ('loghorn query -tests'), as are others with
-tests or of a process that marks a test ('loghorn help tests'). A GitHub job
already stored is skipped, or with -replace fetched and stored again, and its
earlier copy deleted once the new one is in. A run imports its first failed
job (or its first job), -gh-all-jobs every job, and -gh-since every job of
every completed run since TIME (3d, 12h, or RFC 3339) in the current
repository or the one the URL names. A stored GitHub job comes with its trace:
a span per job and step, with its error and warning lines as events. -gh-run
and -gh-since also store the logs and spans in the run's artifacts, found by
what the files hold; -gh-no-artifacts leaves them out.

With -temp nothing is stored and no serve is needed: the records go to a
temporary store with its own socket. '-- <command>' runs the command with
LOGHORN_SOCKET set to that socket, so 'loghorn query', 'ui', 'here' and
'status' inside it read the import, then exits with the command's status;
import's own messages go to stderr. -serve instead prints the socket path on
stdout (the web URL and the rest on stderr) and serves until Ctrl-C.
-gh-trace (a run's trace, only failed jobs' logs) is a -temp flag.
`

// importSrc is the one source import reads.
type importSrc struct {
	kind  string // "file", "dir", "stdin", "gh-job", "gh-run" or "gh-since"
	value string // the path, URL or ID; for gh-since the repository URL, "" for the current one
}

// repoURL matches a repository's own URL, https://github.com/owner/name,
// which is the one positional -gh-since takes.
var repoURL = regexp.MustCompile(`^https?://github\.com/[^/]+/[^/]+/?$`)

// importSource decides import's source from its positional argument, its
// GitHub flags and whether -gh-since was given. A path that is a folder is a
// "dir". A GitHub URL with /job/ in
// its path names a job, any other one a run; with -gh-since the only
// positional taken is a repository URL.
func importSource(pos, ghJob, ghRun string, since bool) (importSrc, error) {
	if since {
		if ghJob != "" || ghRun != "" || pos != "" && !repoURL.MatchString(pos) {
			return importSrc{}, errors.New("-gh-since reads a repository's runs; give no file, -gh-job or -gh-run")
		}
		return importSrc{"gh-since", pos}, nil
	}
	var srcs []importSrc
	switch {
	case pos == "":
	case pos == "-":
		srcs = append(srcs, importSrc{"stdin", ""})
	case strings.HasPrefix(pos, "https://github.com/") || strings.HasPrefix(pos, "http://github.com/"):
		if strings.Contains(pos, "/job/") {
			srcs = append(srcs, importSrc{"gh-job", pos})
		} else {
			srcs = append(srcs, importSrc{"gh-run", pos})
		}
	default:
		kind := "file"
		if info, err := os.Stat(pos); err == nil && info.IsDir() {
			kind = "dir"
		}
		srcs = append(srcs, importSrc{kind, pos})
	}
	if ghJob != "" {
		srcs = append(srcs, importSrc{"gh-job", ghJob})
	}
	if ghRun != "" {
		srcs = append(srcs, importSrc{"gh-run", ghRun})
	}
	if len(srcs) != 1 {
		return importSrc{}, errors.New("import needs one log: a file, a folder, -, a GitHub Actions URL, -gh-job ID, -gh-run ID or -gh-since TIME")
	}
	return srcs[0], nil
}

// github reports whether the source is read from GitHub Actions.
func (s importSrc) github() bool { return strings.HasPrefix(s.kind, "gh-") }

// splitDashDash splits import's arguments at the first literal "--": the
// flags and source before it, the command after it, unparsed, so its flags
// stay its own. dash reports whether there was a "--".
func splitDashDash(args []string) (flags, command []string, dash bool) {
	for i, a := range args {
		if a == "--" {
			return args[:i], args[i+1:], true
		}
	}
	return args, nil, false
}

// defaultApp is the app of records that name none when -app isn't given:
// for GitHub the repository's name (the part after "/"), for a file its base
// name without its last extension, for a folder its base name, and otherwise
// record.DefaultApp.
func defaultApp(src importSrc, repo string) string {
	switch {
	case src.github():
		if _, name, ok := strings.Cut(repo, "/"); ok && name != "" {
			return name
		}
	case src.kind == "file":
		b := filepath.Base(src.value)
		if n := strings.TrimSuffix(b, filepath.Ext(b)); n != "" {
			return n
		}
	case src.kind == "dir":
		if n := dirApp(src.value); n != "" {
			return n
		}
	}
	return record.DefaultApp
}

// importApp is -app when given, else defaultApp, cleaned: 'gh run download'
// names folders after artifacts, whose names the workflow chooses.
func importApp(flagApp string, src importSrc, repo string) string {
	return cmp.Or(ghjob.CleanText(flagApp), ghjob.CleanText(defaultApp(src, repo)), record.DefaultApp)
}

// importOpts are import's parsed flags.
type importOpts struct {
	src                importSrc
	app                string // -app; "" = defaultApp, decided once the repository is known
	tests, temp, serve bool
	replace            bool     // -replace: import stored GitHub jobs again, in place of the stored copy
	command            []string // after --
	webPort            int
	gh                 ghRunOpts
	since              time.Time // -gh-since; zero without it
	workflow, branch   string
}

// parseSince reads -gh-since: a relative time (3d, 1d12h) back from now,
// else an absolute one as query reads it (RFC 3339).
func parseSince(v string, now time.Time) (time.Time, error) {
	if ago, ok := query.ParseAgo(v); ok {
		return now.Add(-ago), nil
	}
	if t, err := query.ParseTime(v); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("-gh-since %q: want a relative time such as 3d or 12h, or RFC 3339", v)
}

func cmdImport(args []string, env cliEnv) int {
	flagArgs, command, dash := splitDashDash(args)
	fs := newFlagSet("import", importUsage, env)
	temp := fs.Bool("temp", false, "load into a temporary store with its own socket instead of serve; nothing is stored (needs '-- <command>' or -serve)")
	serveFlag := fs.Bool("serve", false, "with -temp, keep the temporary store up until Ctrl-C; its socket path is the one line on stdout")
	app := fs.String("app", "", "app of records that name none (default: the file's or folder's base name, 'default' for stdin, the repository's name for GitHub)")
	tests := fs.Bool("tests", false, "store a file's, folder's or stdin's records as test data (GitHub records always are)")
	replace := fs.Bool("replace", false, "with a GitHub import, store jobs and artifacts already stored again and delete their earlier copy (default: skip them)")
	webPort := fs.Int("web-port", 0, "with -temp, port for the web view (0 picks a free one)")
	ghJob := fs.String("gh-job", "", "a GitHub Actions job's log, by job ID or job URL (needs gh)")
	ghRun := fs.String("gh-run", "", "the first failed job of a GitHub Actions run, by run ID or run URL (needs gh)")
	ghAllJobs := fs.Bool("gh-all-jobs", false, "with a run, every job's log, each record tagged with its job (gh.job, gh.job_id)")
	ghTrace := fs.Bool("gh-trace", false, "with -temp and a run, a trace of its jobs and steps with their errors as events; reads only failed jobs' logs")
	ghMaxMB := fs.Int("gh-max-mb", defaultGHMaxMB, "with -gh-run or -gh-since, stop downloading job logs and artifacts once this many MB are downloaded (0: no limit)")
	ghNoArtifacts := fs.Bool("gh-no-artifacts", false, "with -gh-run or -gh-since, don't look for telemetry in the runs' artifacts")
	ghSince := fs.String("gh-since", "", "every job of every completed run created since this time (3d, 12h, or RFC 3339)")
	ghWorkflow := fs.String("gh-workflow", "", "with -gh-since, only this workflow's runs: its name, file (ci.yml) or ID")
	ghBranch := fs.String("gh-branch", "", "with -gh-since, only runs whose head branch is this")
	pos, code, ok := parseCmd(fs, flagArgs, true)
	if !ok {
		return code
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if len(pos) > 1 {
		return usageError(env, "import takes one log; got %q", pos)
	}
	first := ""
	if len(pos) == 1 {
		first = pos[0]
	}
	since := set["gh-since"]
	src, err := importSource(first, *ghJob, *ghRun, since)
	if err != nil {
		return usageError(env, "%v", err)
	}
	switch {
	case dash && len(command) == 0:
		return usageError(env, "-- needs a command")
	case *serveFlag && !*temp:
		return usageError(env, "-serve needs -temp: a stored import goes to the running serve")
	case dash && !*temp:
		return usageError(env, "a command after -- needs -temp: a stored import is read through serve")
	case *temp && *serveFlag && dash:
		return usageError(env, "-temp takes -serve or '-- <command>', not both")
	case *temp && !*serveFlag && !dash:
		return usageError(env, "-temp needs a reader: '-- <command>' to run one against it, or -serve to keep it up until Ctrl-C")
	case set["web-port"] && !*temp:
		return usageError(env, "-web-port needs -temp")
	case *ghTrace && !*temp:
		return usageError(env, "-gh-trace needs -temp: a stored import always stores the trace")
	case *replace && !src.github():
		return usageError(env, "-replace needs a GitHub import: other logs have no ID to find the earlier copy by")
	case *replace && *temp:
		return usageError(env, "-replace can't be used with -temp: a temporary store holds no earlier copy")
	case set["gh-workflow"] && !since:
		return usageError(env, "-gh-workflow needs -gh-since")
	case set["gh-branch"] && !since:
		return usageError(env, "-gh-branch needs -gh-since")
	case *ghMaxMB < 0 || *ghMaxMB > maxGHMaxMB:
		return usageError(env, "-gh-max-mb wants 0 (no limit) to %d; got %d", maxGHMaxMB, *ghMaxMB)
	case set["gh-max-mb"] && src.kind != "gh-run" && !since:
		return usageError(env, "-gh-max-mb needs -gh-run or -gh-since")
	case *ghNoArtifacts && src.kind != "gh-run" && !since:
		return usageError(env, "-gh-no-artifacts needs -gh-run or -gh-since: nothing else has artifacts")
	}
	if !since {
		for _, f := range []struct {
			name string
			on   bool
		}{{"-gh-all-jobs", *ghAllJobs}, {"-gh-trace", *ghTrace}} {
			if f.on && src.kind != "gh-run" {
				return usageError(env, "%s needs a GitHub Actions run: -gh-run ID or a run URL", f.name)
			}
		}
	}
	o := importOpts{
		src: src, app: *app, tests: *tests, replace: *replace, temp: *temp, serve: *serveFlag, command: command,
		webPort: *webPort, workflow: *ghWorkflow, branch: *ghBranch,
		// One budget for the whole import, so a window of runs shares it.
		gh: ghRunOpts{allJobs: *ghAllJobs || since, trace: *ghTrace, noArtifacts: *ghNoArtifacts, budget: &ghBudget{max: *ghMaxMB << 20}},
	}
	if since {
		if o.since, err = parseSince(*ghSince, time.Now()); err != nil {
			return usageError(env, "%v", err)
		}
	}
	cfg, _, cwd, code, ok := loadRepoConfig(env)
	if !ok {
		return code
	}
	switch {
	case !o.temp && since:
		path, sess, code, ok := importTarget(env)
		if !ok {
			return code
		}
		return storeSince(o, path, sess, cfg, env)
	case !o.temp && o.src.github():
		path, sess, code, ok := importTarget(env)
		if !ok {
			return code
		}
		return storeGH(o, path, sess, cfg, env)
	case !o.temp:
		path, sess, code, ok := importTarget(env)
		if !ok {
			return code
		}
		return storeLog(o, path, sess, cfg, env)
	}
	return importTemp(o, cfg, cwd, env)
}

// storedLogName reports whether path is named like one of loghorn's own
// stored days (loghorn.log, loghorn-2026-11-20.log).
func storedLogName(path string) bool {
	b := filepath.Base(path)
	return strings.HasPrefix(b, "loghorn") && strings.HasSuffix(b, ".log")
}

// fetchGHLog fetches the whole log of the job src names (a run's first failed
// job, for a run), so a missing gh, a failed login or a wrong ID is reported
// before anything is served. Every failure exits.
func fetchGHLog(src importSrc, stderr io.Writer) (ghjob.Ref, ghjob.Job, []byte) {
	var ref ghjob.Ref
	if src.kind == "gh-job" {
		var err error
		if ref, err = ghjob.Parse(src.value); err != nil {
			fmt.Fprintln(stderr, "loghorn:", err)
			os.Exit(2)
		}
	} else {
		run, err := ghjob.ParseRun(src.value)
		if err != nil {
			fmt.Fprintln(stderr, "loghorn:", err)
			os.Exit(2)
		}
		ref = pickRunJob(run, stderr)
	}
	job, logBytes, err := ghjob.Fetch(ref)
	if err != nil {
		fmt.Fprintln(stderr, "loghorn:", err)
		if ref.Repo == "" {
			fmt.Fprintln(stderr, bareIDHint)
		}
		os.Exit(1)
	}
	fmt.Fprintln(stderr, "loghorn:", job.Describe(ref.Job))
	return ref, job, logBytes
}

// fileRefTime is the time that completes one the file's lines print only in
// part: the modification time, or one from a glog file's header (see
// textformat.FileReference). It leaves f's read position where it is.
func fileRefTime(f *os.File, fi os.FileInfo) time.Time {
	head := make([]byte, textformat.HeaderLen)
	n, _ := f.ReadAt(head, 0) // a pipe can't be read this way: no header
	return textformat.FileReference(head[:n], fi.ModTime(), time.Local)
}

// importName is what the view's title names for src: a file's base name,
// "stdin", or the GitHub job ref names (its repository when known).
func importName(src importSrc, ref ghjob.Ref) string {
	switch src.kind {
	case "file":
		return ghjob.CleanText(filepath.Base(src.value))
	case "stdin":
		return "stdin"
	}
	if ref.Job == "" {
		return "GitHub " + strings.TrimPrefix(src.kind, "gh-")
	}
	if ref.Repo != "" {
		return ref.Repo + " job " + ref.Job
	}
	return "GitHub job " + ref.Job
}

// pickRunJob chooses the run's job to import: its only job, or else the first
// failed one (the first job when none failed), listing them all on stderr so
// another can be named with -gh-job.
func pickRunJob(run ghjob.RunRef, stderr io.Writer) ghjob.Ref {
	jobs, err := ghjob.Jobs(run)
	if errors.Is(err, ghjob.ErrJobListCut) {
		fmt.Fprintf(stderr, "loghorn: warning: %v; choosing among the first %d\n", err, len(jobs))
		err = nil
	}
	if err != nil {
		fmt.Fprintln(stderr, "loghorn:", err)
		if run.Repo == "" {
			fmt.Fprintln(stderr, bareIDHint)
		}
		os.Exit(1)
	}
	if len(jobs) == 0 {
		fmt.Fprintf(stderr, "loghorn: run %s has no jobs\n", run.Run)
		os.Exit(1)
	}
	return run.JobRef(jobs[chooseRunJob(run, jobs, stderr)].ID)
}

// chooseRunJob is the index of the job of a run (jobs, not empty) that
// importing the run reads: its only job, or else the first failed one (the
// first job when none failed), after listing them all on stderr.
func chooseRunJob(run ghjob.RunRef, jobs []ghjob.Job, stderr io.Writer) int {
	if len(jobs) == 1 {
		return 0
	}
	chosen := ghjob.FirstFailed(jobs)
	describeJobs(stderr, run.Run, jobs, chosen)
	return chosen
}

// describeJobs tells which of a run's jobs -gh-run is importing, and lists
// the others so another can be named with -gh-job.
func describeJobs(w io.Writer, run string, jobs []ghjob.Job, chosen int) {
	which := "the first one"
	if jobs[chosen].Failed() {
		which = "the first failed one"
	}
	fmt.Fprintf(w, "loghorn: run %s has %d jobs; importing %s (pick another with -gh-job <id>):\n", run, len(jobs), which)
	items := jobItems(jobs)
	for i, j := range jobs {
		mark := "  "
		if i == chosen {
			mark = "* "
		}
		fmt.Fprintf(w, "  %s%d  %s\n", mark, j.ID, items[i])
	}
}
