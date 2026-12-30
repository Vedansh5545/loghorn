// Package action tests the scripts behind action.yml.
package action

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

// stub stands for loghorn-ci: it writes its arguments, one per line, to
// $STUB_ARGS and runs the command after "--".
const stub = `#!/bin/bash
if [ -n "${STUB_ARGS:-}" ]; then printf '%s\n' "$@" > "$STUB_ARGS"; fi
while [ $# -gt 0 ] && [ "$1" != -- ]; do shift; done
if [ $# -gt 0 ]; then shift; exec "$@"; fi
echo "stub loghorn-ci"
`

// job is one step's surroundings on a runner, all in temporary places.
type job struct {
	t                          *testing.T
	temp, workspace, bin       string // RUNNER_TEMP, GITHUB_WORKSPACE, first on PATH
	pathFile, outputFile, home string
}

func newJob(t *testing.T) *job {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the scripts run on GitHub's Windows runners, in the action workflow")
	}
	// Resolved, as the scripts compare physical paths and macOS's temporary
	// folder is behind a symlink.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	j := &job{
		t:         t,
		temp:      filepath.Join(root, "runner temp"),
		workspace: filepath.Join(root, "work space"),
		bin:       filepath.Join(root, "bin"),
		home:      filepath.Join(root, "home"),
	}
	for _, d := range []string{j.temp, j.workspace, j.bin, j.home} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	j.pathFile = filepath.Join(root, "github_path")
	j.outputFile = filepath.Join(root, "github_output")
	j.script("sleep", "#!/bin/bash\n") // retries don't wait
	return j
}

// script puts an executable on the job's PATH.
func (j *job) script(name, text string) {
	j.t.Helper()
	if err := os.WriteFile(filepath.Join(j.bin, name), []byte(text), 0o755); err != nil {
		j.t.Fatal(err)
	}
}

// run runs one of the action's scripts from the workspace, with env added to
// the job's own variables and nothing of the test's environment but PATH. It
// returns what the script printed and its exit status.
func (j *job) run(script string, env ...string) (string, int) {
	j.t.Helper()
	file, err := filepath.Abs(script)
	if err != nil {
		j.t.Fatal(err)
	}
	// Truncated, so each run's outputs are its own.
	for _, f := range []string{j.pathFile, j.outputFile} {
		if err := os.WriteFile(f, nil, 0o644); err != nil {
			j.t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", file)
	cmd.Dir = j.workspace
	cmd.Env = append([]string{
		"PATH=" + j.bin + ":" + os.Getenv("PATH"),
		"HOME=" + j.home,
		"RUNNER_OS=Linux", "RUNNER_ARCH=X64", "RUNNER_TEMP=" + j.temp,
		"GITHUB_PATH=" + j.pathFile, "GITHUB_OUTPUT=" + j.outputFile,
		"GITHUB_WORKSPACE=" + j.workspace, "GITHUB_JOB=unit",
	}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		j.t.Fatal(err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// outputs reads what the last script wrote to GITHUB_OUTPUT.
func (j *job) outputs() map[string]string {
	j.t.Helper()
	data, err := os.ReadFile(j.outputFile)
	if err != nil {
		j.t.Fatal(err)
	}
	out := map[string]string{}
	for line := range strings.Lines(string(data)) {
		k, v, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		if !ok {
			j.t.Errorf("output line %q has no =", line)
		}
		out[k] = v
	}
	return out
}

// installedStub runs loghorn-ci from the folder the last script added to
// GITHUB_PATH, and returns what it printed.
func (j *job) installedStub() string {
	j.t.Helper()
	data, err := os.ReadFile(j.pathFile)
	if err != nil {
		j.t.Fatal(err)
	}
	dir := strings.TrimSuffix(string(data), "\n")
	if dir == "" || strings.Contains(dir, "\n") {
		j.t.Fatalf("GITHUB_PATH holds %q, want one folder", data)
	}
	if !strings.HasPrefix(dir, j.temp+"/") {
		j.t.Errorf("installed in %s, want a folder under %s", dir, j.temp)
	}
	out, err := exec.Command(filepath.Join(dir, "loghorn-ci")).CombinedOutput()
	if err != nil {
		j.t.Fatalf("run the installed binary: %v\n%s", err, out)
	}
	return string(out)
}

// release returns a release's files for the given <os>_<arch> targets, each
// archive's stub printing its target.
func release(t *testing.T, targets ...string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	var sums bytes.Buffer
	for _, target := range targets {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for _, f := range []struct{ name, text string }{
			{"loghorn-ci", stub + "echo " + target + "\n"},
			{"LICENSE", "license\n"},
		} {
			if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.text))}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte(f.text)); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		name := "loghorn-ci_" + target + ".tar.gz"
		files[name] = buf.Bytes()
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(buf.Bytes()), name)
	}
	files["checksums.txt"] = sums.Bytes()
	return files
}

func serve(t *testing.T, files map[string][]byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func hasLine(out, prefix string) bool {
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func TestInstall(t *testing.T) {
	for _, tt := range []struct{ os, arch, target string }{
		{"Linux", "X64", "linux_amd64"},
		{"Linux", "ARM64", "linux_arm64"},
		{"macOS", "ARM64", "darwin_arm64"},
	} {
		t.Run(tt.target, func(t *testing.T) {
			j := newJob(t)
			base := serve(t, release(t, "linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64"))
			out, code := j.run("install.sh", "RUNNER_OS="+tt.os, "RUNNER_ARCH="+tt.arch,
				"LOGHORN_CI_BASE_URL="+base, "LOGHORN_ACTION_HAS_RUN=true")
			if code != 0 {
				t.Fatalf("exit %d\n%s", code, out)
			}
			if got := j.installedStub(); !strings.Contains(got, tt.target) {
				t.Errorf("installed binary printed %q, want %s's", got, tt.target)
			}
			if o := j.outputs(); o["installed"] != "true" || o["version"] != "latest" {
				t.Errorf("outputs = %v, want installed=true and version=latest", o)
			}
		})
	}
}

// fakeCurl answers for github.com: the latest release is v9.9.9, and every
// release has the files in $FAKE_FILES. It appends each address to $FAKE_LOG.
const fakeCurl = `#!/bin/bash
file=
while [ $# -gt 1 ]; do
	if [ "$1" = -o ]; then file=$2; fi
	shift
done
echo "$1" >> "$FAKE_LOG"
case $1 in
*/releases/latest) : > "$file"; printf '200 %s' "${1%latest}$FAKE_LATEST" ;;
*) cp "$FAKE_FILES/${1##*/}" "$file"; printf '200 %s' "$1" ;;
esac
`

func TestInstallVersion(t *testing.T) {
	const sha = "a2ac741f0b1c2d3e4f5061728394a5b6c7d8e9f0"
	for _, tt := range []struct {
		name, input, ref, want string
		latest                 bool
	}{
		{"input wins over a tag", "v1.2.3", "v2.0.0", "v1.2.3", false},
		{"input at a branch", "v1.2.3", "main", "v1.2.3", false},
		{"tag", "", "v1.2.3", "v1.2.3", false},
		{"nightly tag", "", "nightly", "nightly", false},
		{"input wins over nightly", "v1.2.3", "nightly", "v1.2.3", false},
		{"branch", "", "main", "v9.9.9", true},
		{"major tag", "", "v1", "v9.9.9", true},
		{"latest tag", "", "latest", "v9.9.9", true},
		{"input at a commit", "v1.2.3", sha, "v1.2.3", false},
		{"none", "", "", "v9.9.9", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			j := newJob(t)
			j.script("curl", fakeCurl)
			files, log := t.TempDir(), filepath.Join(j.home, "curl.log")
			for name, data := range release(t, "linux_amd64") {
				if err := os.WriteFile(filepath.Join(files, name), data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out, code := j.run("install.sh", "LOGHORN_ACTION_HAS_RUN=true",
				"LOGHORN_ACTION_VERSION="+tt.input, "LOGHORN_ACTION_REF="+tt.ref,
				"FAKE_FILES="+files, "FAKE_LOG="+log, "FAKE_LATEST=tag/v9.9.9")
			if code != 0 {
				t.Fatalf("exit %d\n%s", code, out)
			}
			const repo = "https://github.com/jimbeveridge/loghorn/releases/"
			want := repo + "download/" + tt.want + "/checksums.txt\n" +
				repo + "download/" + tt.want + "/loghorn-ci_linux_amd64.tar.gz\n"
			if tt.latest {
				want = repo + "latest\n" + want
			}
			got, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != want {
				t.Errorf("asked for\n%swant\n%s", got, want)
			}
			if v := j.outputs()["version"]; v != tt.want {
				t.Errorf("version output = %q, want %q", v, tt.want)
			}
			// At latest it is what was asked for, so nothing to explain.
			if says := strings.Contains(out, "latest release, v9.9.9"); says != (tt.latest && tt.ref != "latest") {
				t.Errorf("the log explains the latest release: %v\n%s", says, out)
			}
		})
	}
}

func TestInstallFails(t *testing.T) {
	good := func(t *testing.T) map[string][]byte { return release(t, "linux_amd64") }
	for _, tt := range []struct {
		name  string
		files func(t *testing.T) map[string][]byte
		env   []string
		want  string // in the ::error:: line
	}{
		{"wrong checksum", func(t *testing.T) map[string][]byte {
			f := good(t)
			f["checksums.txt"] = []byte(strings.Repeat("0", 64) + "  loghorn-ci_linux_amd64.tar.gz\n")
			return f
		}, nil, "checksum"},
		{"no checksum", func(t *testing.T) map[string][]byte {
			f := good(t)
			f["checksums.txt"] = []byte(strings.Repeat("0", 64) + "  other.tar.gz\n")
			return f
		}, nil, "checksum"},
		{"no such release", func(t *testing.T) map[string][]byte { return nil }, nil, "version"},
		{"no archive in the release", func(t *testing.T) map[string][]byte {
			f := good(t)
			delete(f, "loghorn-ci_linux_amd64.tar.gz")
			return f
		}, nil, "version"},
		{"unsupported platform", good, []string{"RUNNER_OS=Windows", "RUNNER_ARCH=ARM64"}, "Windows ARM64"},
		{"not a tag", good, []string{"LOGHORN_ACTION_VERSION=a/../b"}, "version"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			j := newJob(t)
			env := append([]string{
				"LOGHORN_CI_BASE_URL=" + serve(t, tt.files(t)), "LOGHORN_ACTION_HAS_RUN=true",
			}, tt.env...)
			out, code := j.run("install.sh", env...)
			if code != 1 {
				t.Errorf("exit %d, want 1", code)
			}
			if !regexp.MustCompile(`(?m)^::error::.*` + tt.want).MatchString(out) {
				t.Errorf("no ::error:: line about %q:\n%s", tt.want, out)
			}
			if data, _ := os.ReadFile(j.pathFile); len(data) != 0 {
				t.Errorf("GITHUB_PATH got %q", data)
			}
		})
	}

	// Whoever pins a commit wants nothing to change under them, so the latest
	// release must not be installed, or even asked for.
	for name, ref := range map[string]string{
		"commit without a version":           "a2ac741f0b1c2d3e4f5061728394a5b6c7d8e9f0",
		"SHA-256 commit without a version":   strings.Repeat("a2ac741f", 8),
		"uppercase commit without a version": "A2AC741F0B1C2D3E4F5061728394A5B6C7D8E9F0",
	} {
		t.Run(name, func(t *testing.T) {
			j := newJob(t)
			j.script("curl", fakeCurl)
			log := filepath.Join(j.home, "curl.log")
			out, code := j.run("install.sh", "LOGHORN_ACTION_HAS_RUN=true", "LOGHORN_ACTION_REF="+ref,
				"FAKE_LOG="+log, "FAKE_FILES=/nonexistent", "FAKE_LATEST=tag/v9.9.9")
			if code != 1 || !regexp.MustCompile(`(?m)^::error::.*set its version`).MatchString(out) {
				t.Errorf("exit %d, want 1 and an ::error:: line about version:\n%s", code, out)
			}
			if data, _ := os.ReadFile(log); len(data) != 0 {
				t.Errorf("asked for\n%s", data)
			}
		})
	}

	t.Run("no release yet", func(t *testing.T) {
		j := newJob(t)
		j.script("curl", fakeCurl)
		// GitHub sends releases/latest to the empty list of releases.
		out, code := j.run("install.sh", "LOGHORN_ACTION_HAS_RUN=true",
			"FAKE_LOG=/dev/null", "FAKE_FILES=/nonexistent", "FAKE_LATEST=")
		if code != 1 || !hasLine(out, "::error::") {
			t.Errorf("exit %d, want 1 and an ::error:: line:\n%s", code, out)
		}
	})
}

func TestInstallOutage(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	j := newJob(t)
	out, code := j.run("install.sh", "LOGHORN_CI_BASE_URL="+srv.URL, "LOGHORN_ACTION_HAS_RUN=true")
	if code != 0 || !hasLine(out, "::warning::") {
		t.Errorf("with a run: exit %d, want 0 and a ::warning:: line:\n%s", code, out)
	}
	if o := j.outputs(); o["installed"] != "false" {
		t.Errorf("with a run: outputs = %v, want installed=false", o)
	}
	if n := asked.Load(); n != 4 {
		t.Errorf("asked %d times, want 4 (3 retries)", n)
	}

	out, code = j.run("install.sh", "LOGHORN_CI_BASE_URL="+srv.URL, "LOGHORN_ACTION_HAS_RUN=false")
	if code != 1 || !hasLine(out, "::error::") {
		t.Errorf("without a run: exit %d, want 1 and an ::error:: line:\n%s", code, out)
	}

	// A server that isn't there is an outage too.
	srv.Close()
	out, code = j.run("install.sh", "LOGHORN_CI_BASE_URL="+srv.URL, "LOGHORN_ACTION_HAS_RUN=true")
	if code != 0 || j.outputs()["installed"] != "false" {
		t.Errorf("no server: exit %d, want 0 and installed=false:\n%s", code, out)
	}
}

func TestRunScript(t *testing.T) {
	const script = "echo \"a b\"\nx='$HOME'; echo \"$x\"\nfalse\necho never"
	for _, tt := range []struct {
		name, installed, grpc string
		ports                 [2]string // HTTP and gRPC
		want                  []string  // collect's arguments before the command
	}{
		{"collect", "true", "false", [2]string{}, []string{"collect", "-output-dir", "DIR", "--"}},
		{"grpc", "true", "true", [2]string{}, []string{"collect", "-grpc", "-output-dir", "DIR", "--"}},
		{"ports", "true", "false", [2]string{"0", "5317"}, []string{"collect", "-otlp-http-port", "0", "-otlp-grpc-port", "5317", "-output-dir", "DIR", "--"}},
		{"not installed", "false", "false", [2]string{"0", ""}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			j := newJob(t)
			j.script("loghorn-ci", stub)
			args, dir := filepath.Join(j.home, "args"), filepath.Join(j.workspace, "my out")
			out, code := j.run("run.sh", "STUB_ARGS="+args, "LOGHORN_ACTION_RUN="+script,
				"LOGHORN_ACTION_INSTALLED="+tt.installed, "LOGHORN_ACTION_GRPC="+tt.grpc,
				"LOGHORN_ACTION_HTTP_PORT="+tt.ports[0], "LOGHORN_ACTION_GRPC_PORT="+tt.ports[1],
				"LOGHORN_ACTION_OUTPUT_DIR="+dir)
			if out != "a b\n$HOME\n" || code != 1 {
				t.Errorf("printed %q and exited %d, want %q and 1", out, code, "a b\n$HOME\n")
			}
			data, err := os.ReadFile(args)
			if tt.want == nil {
				if err == nil {
					t.Errorf("loghorn-ci ran, with %q", data)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(strings.TrimSpace(string(data)), "\n")
			want := append(tt.want, "bash", "-eo", "pipefail")
			for i, a := range want {
				if a == "DIR" {
					a = dir
				}
				if i >= len(got) || got[i] != a {
					t.Fatalf("collect got %q, want %q and the command's file", got, want)
				}
			}
			if len(got) != len(want)+1 || !strings.HasPrefix(got[len(want)], j.temp+"/") {
				t.Errorf("collect got %q, want one file under RUNNER_TEMP last", got)
			}
		})
	}
}

// The command sees the job's environment, not the action's, and runs in
// working-directory.
func TestRunScriptSurroundings(t *testing.T) {
	j := newJob(t)
	sub := filepath.Join(j.workspace, "a b")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, installed := range []string{"true", "false"} {
		j.script("loghorn-ci", stub)
		out, code := j.run("run.sh", "LOGHORN_ACTION_RUN=pwd -P; env | grep ^LOGHORN_ACTION_ || true; exit 7",
			"LOGHORN_ACTION_INSTALLED="+installed, "LOGHORN_ACTION_GRPC=false",
			"LOGHORN_ACTION_OUTPUT_DIR="+j.temp, "LOGHORN_ACTION_WORKING_DIRECTORY=a b")
		if out != sub+"\n" || code != 7 {
			t.Errorf("installed=%s: printed %q and exited %d, want %q and 7", installed, out, code, sub+"\n")
		}
	}

	// loghorn-ci gets the matrix; a command run without it sees none.
	for installed, want := range map[string]string{"true": "{\"shard\":2}|2\n", "false": "|\n"} {
		out, code := j.run("run.sh", `LOGHORN_ACTION_RUN=echo "${LOGHORN_CI_MATRIX:-}|${LOGHORN_CI_LABEL:-}"`,
			"LOGHORN_ACTION_INSTALLED="+installed, "LOGHORN_ACTION_GRPC=false", "LOGHORN_ACTION_OUTPUT_DIR="+j.temp,
			`LOGHORN_ACTION_MATRIX={"shard":2}`, "LOGHORN_ACTION_LABEL=2")
		if out != want || code != 0 {
			t.Errorf("installed=%s: printed %q and exited %d, want %q and 0", installed, out, code, want)
		}
	}

	out, code := j.run("run.sh", "LOGHORN_ACTION_RUN=echo ran", "LOGHORN_ACTION_INSTALLED=true",
		"LOGHORN_ACTION_GRPC=false", "LOGHORN_ACTION_OUTPUT_DIR="+j.temp, "LOGHORN_ACTION_WORKING_DIRECTORY=missing")
	if code != 1 || !hasLine(out, "::error::") || hasLine(out, "ran") {
		t.Errorf("missing working-directory: exit %d, want 1 and an ::error:: line:\n%s", code, out)
	}
}

func TestPrepare(t *testing.T) {
	bools := []string{"LOGHORN_ACTION_GRPC=false", "LOGHORN_ACTION_UPLOAD=true"}
	prepare := func(t *testing.T, j *job, env ...string) map[string]string {
		t.Helper()
		out, code := j.run("prepare.sh", append(env, bools...)...)
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		o := j.outputs()
		if fi, err := os.Stat(o["output-dir"]); err != nil || !fi.IsDir() {
			t.Errorf("output-dir %q isn't a folder: %v", o["output-dir"], err)
		}
		return o
	}

	t.Run("defaults", func(t *testing.T) {
		j := newJob(t)
		name := regexp.MustCompile(`^loghorn-[A-Za-z0-9_-]+-[0-9a-f]{8}$`)
		a := prepare(t, j, "GITHUB_JOB=unit tests/é.1")
		b := prepare(t, j, "GITHUB_JOB=unit tests/é.1")
		for _, o := range []map[string]string{a, b} {
			if !strings.HasPrefix(o["output-dir"], j.temp+"/") {
				t.Errorf("output-dir = %q, want a folder under %s", o["output-dir"], j.temp)
			}
			if !name.MatchString(o["artifact-name"]) {
				t.Errorf("artifact-name = %q, want a match of %s", o["artifact-name"], name)
			}
		}
		if a["output-dir"] == b["output-dir"] || a["artifact-name"] == b["artifact-name"] {
			t.Errorf("two uses share a folder or a name: %v, %v", a, b)
		}
	})

	t.Run("matrix", func(t *testing.T) {
		j := newJob(t)
		for _, tt := range []struct{ matrix, label string }{
			{"2", "2"},
			{"ubuntu-latest-3.12", "ubuntu-latest-3-12"},
			{"a/b\nc=d é", "a-b-c-d---"},
			{strings.Repeat("x", 100), strings.Repeat("x", 60)},
			{"", ""},
		} {
			o := prepare(t, j, "LOGHORN_ACTION_MATRIX_VALUES="+tt.matrix)
			if o["label"] != tt.label {
				t.Errorf("%q: label = %q, want %q", tt.matrix, o["label"], tt.label)
			}
			want := "loghorn-unit-"
			if tt.label != "" {
				want += tt.label + "-"
			}
			if hex, ok := strings.CutPrefix(o["artifact-name"], want); !ok || len(hex) != 8 {
				t.Errorf("%q: artifact-name = %q, want %s<8 hex>", tt.matrix, o["artifact-name"], want)
			}
			if o := prepare(t, j, "LOGHORN_ACTION_MATRIX_VALUES="+tt.matrix, "LOGHORN_ACTION_ARTIFACT_NAME=mine"); o["artifact-name"] != "mine" {
				t.Errorf("artifact-name = %q, want the one given", o["artifact-name"])
			}
		}
	})

	t.Run("given", func(t *testing.T) {
		j := newJob(t)
		o := prepare(t, j, "LOGHORN_ACTION_OUTPUT_DIR=my out",
			"LOGHORN_ACTION_WORKING_DIRECTORY=sub", "LOGHORN_ACTION_ARTIFACT_NAME=my name")
		if want := j.workspace + "/my out"; o["output-dir"] != want {
			t.Errorf("output-dir = %q, want %q", o["output-dir"], want)
		}
		if o["artifact-name"] != "my name" {
			t.Errorf("artifact-name = %q", o["artifact-name"])
		}
		abs := filepath.Join(j.home, "abs", "out")
		if o := prepare(t, j, "LOGHORN_ACTION_OUTPUT_DIR="+abs); o["output-dir"] != abs {
			t.Errorf("output-dir = %q, want %q", o["output-dir"], abs)
		}
	})

	for name, env := range map[string]string{
		"output-dir of two lines":    "LOGHORN_ACTION_OUTPUT_DIR=a\nb=c",
		"artifact-name of two lines": "LOGHORN_ACTION_ARTIFACT_NAME=a\nb=c",
		"output-dir is a file":       "LOGHORN_ACTION_OUTPUT_DIR=/dev/null",
		"the workspace itself":       "LOGHORN_ACTION_OUTPUT_DIR=.",
		"above the workspace":        "LOGHORN_ACTION_OUTPUT_DIR=..",
		"grpc isn't a boolean":       "LOGHORN_ACTION_GRPC=yes",
		"upload isn't a boolean":     "LOGHORN_ACTION_UPLOAD=1",
		"a port isn't a number":      "LOGHORN_ACTION_HTTP_PORT=http",
		"a port is too high":         "LOGHORN_ACTION_GRPC_PORT=65536",
		"a port reads as octal":      "LOGHORN_ACTION_GRPC_PORT=0317",

		"artifact-name with a quote":     `LOGHORN_ACTION_ARTIFACT_NAME=a"b`,
		"artifact-name with a colon":     "LOGHORN_ACTION_ARTIFACT_NAME=a:b",
		"artifact-name with <":           "LOGHORN_ACTION_ARTIFACT_NAME=a<b",
		"artifact-name with >":           "LOGHORN_ACTION_ARTIFACT_NAME=a>b",
		"artifact-name with a bar":       "LOGHORN_ACTION_ARTIFACT_NAME=a|b",
		"artifact-name with a star":      "LOGHORN_ACTION_ARTIFACT_NAME=a*b",
		"artifact-name with ?":           "LOGHORN_ACTION_ARTIFACT_NAME=a?b",
		"artifact-name with a backslash": `LOGHORN_ACTION_ARTIFACT_NAME=a\b`,
		"artifact-name with a slash":     "LOGHORN_ACTION_ARTIFACT_NAME=telemetry-feature/x",

		"output-dir with [":      "LOGHORN_ACTION_OUTPUT_DIR=a[b",
		"output-dir with ]":      "LOGHORN_ACTION_OUTPUT_DIR=a]b",
		"output-dir with a star": "LOGHORN_ACTION_OUTPUT_DIR=a*b",
		"output-dir with ?":      "LOGHORN_ACTION_OUTPUT_DIR=a?b",

		"output-dir is .git":       "LOGHORN_ACTION_OUTPUT_DIR=.git",
		"output-dir in .git":       "LOGHORN_ACTION_OUTPUT_DIR=repo/.git/otel",
		"output-dir is a checkout": "LOGHORN_ACTION_OUTPUT_DIR=repo",
		"output-dir is a worktree": "LOGHORN_ACTION_OUTPUT_DIR=tree",
		"output-dir holds one":     "LOGHORN_ACTION_OUTPUT_DIR=deps",
	} {
		t.Run(name, func(t *testing.T) {
			j := newJob(t)
			// Checkouts in the workspace; a worktree's .git is a file.
			for _, d := range []string{"repo/.git", "tree", "deps/lib/.git"} {
				if err := os.MkdirAll(filepath.Join(j.workspace, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(j.workspace, "tree", ".git"), []byte("gitdir: x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			out, code := j.run("prepare.sh", append(bools[:len(bools):len(bools)], env)...)
			if code != 1 || !hasLine(out, "::error::") {
				t.Errorf("exit %d, want 1 and an ::error:: line:\n%s", code, out)
			}
			if o := j.outputs(); len(o) != 0 {
				t.Errorf("outputs = %v, want none", o)
			}
		})
	}
}

// An input pasted into a script could change the script, so action.yml may
// use ${{ }} only outside run:. Each variable a script reads must be set.
func TestActionYAML(t *testing.T) {
	data, err := os.ReadFile("action.yml")
	if err != nil {
		t.Fatal(err)
	}
	// A checkout on Windows has CRLF line ends.
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	runs := regexp.MustCompile(`(?m)^\s+(?:- )?run: (.*)$`).FindAllStringSubmatch(text, -1)
	if len(runs) != 3 {
		t.Errorf("%d run: lines, want 3", len(runs))
	}
	for _, r := range runs {
		if !regexp.MustCompile(`^exec bash "\$GITHUB_ACTION_PATH/[a-z]+\.sh"$`).MatchString(r[1]) {
			t.Errorf("run: %s, want only one of the action's scripts", r[1])
		}
	}
	for _, script := range []string{"install.sh", "prepare.sh", "run.sh"} {
		src, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		_, step, _ := strings.Cut(text, "GITHUB_ACTION_PATH/"+script)
		step, _, _ = strings.Cut(step, "\n    - ")
		for _, v := range regexp.MustCompile(`LOGHORN_ACTION_[A-Z_]+`).FindAllString(string(src), -1) {
			if !strings.Contains(step, " "+v+": ") {
				t.Errorf("%s reads %s, which its step doesn't set after run:", script, v)
			}
		}
	}
}
