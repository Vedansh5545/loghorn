package scripts

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeGH stands in for gh: $STATE/tags holds a file per tag with its commit,
// $STATE/newest the latest release, and $STATE/refuse the refs that GitHub
// won't create ("tag" or "all"). Like gh, it prints an error's body on stdout.
const fakeGH = `#!/bin/bash
refused() { echo '{"status":"'$1'"}'; echo "gh: HTTP $1" >&2; exit 1; }
case "$*" in
*releases/latest*) cat "$STATE/newest" ;;
*"-X DELETE"*)
	[ -f "$STATE/tags/${4##*/}" ] || refused 422
	rm "$STATE/tags/${4##*/}" ;;
*git/ref/tags/*) cat "$STATE/tags/${2##*/}" 2>/dev/null || refused 404 ;;
*git/refs*)
	name=${4##*/}
	case $(cat "$STATE/refuse") in "$name" | all) refused 403 ;; esac
	[ ! -f "$STATE/tags/$name" ] || refused 422
	printf %s "${6#sha=}" >"$STATE/tags/$name" ;;
*) echo "unexpected: gh $*" >&2; exit 2 ;;
esac
`

func TestMoveLatestTag(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the release scripts run on Linux")
	}
	for _, tt := range []struct {
		name, newest, refuse string
		tags                 map[string]string
		wantLatest           string // "" is no tag
		wantMoved, wantErr   bool
	}{
		{name: "the first release", newest: "v1.2.3", wantLatest: "new", wantMoved: true},
		{name: "a later release", newest: "v1.2.3", tags: map[string]string{"latest": "old"}, wantLatest: "new", wantMoved: true},
		{name: "a probe left over", newest: "v1.2.3", tags: map[string]string{"latest": "old", "latest-check": "old"}, wantLatest: "new", wantMoved: true},
		{name: "refused", newest: "v1.2.3", refuse: "all", tags: map[string]string{"latest": "old"}, wantLatest: "old", wantErr: true},
		{name: "refused, first release", newest: "v1.2.3", refuse: "all", wantErr: true},
		{name: "refused after the probe", newest: "v1.2.3", refuse: "latest", tags: map[string]string{"latest": "old"}, wantErr: true},
		{name: "moved by hand", newest: "v1.2.3", refuse: "all", tags: map[string]string{"latest": "new"}, wantLatest: "new", wantMoved: true},
		{name: "no longer the latest release", newest: "v1.3.0", tags: map[string]string{"latest": "old"}, wantLatest: "old"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "gh", []byte(fakeGH))
			write(t, dir, "newest", []byte(tt.newest))
			write(t, dir, "refuse", []byte(tt.refuse))
			write(t, dir, "output", nil)
			tags := filepath.Join(dir, "tags")
			if err := os.Mkdir(tags, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, commit := range tt.tags {
				write(t, tags, name, []byte(commit))
			}
			out, err := run(t, []string{
				"PATH=" + dir + ":" + os.Getenv("PATH"), "STATE=" + dir,
				"GH_REPO=o/r", "GITHUB_OUTPUT=" + filepath.Join(dir, "output"),
			}, "bash", "move-latest-tag.sh", "v1.2.3", "new")
			if (err != nil) != tt.wantErr {
				t.Fatalf("error %v, want one: %v\n%s", err, tt.wantErr, out)
			}
			if tt.wantErr && !strings.Contains(out, "git push -f origin 'v1.2.3^{commit}:refs/tags/latest'") {
				t.Errorf("no command to run by hand:\n%s", out)
			}
			latest, _ := os.ReadFile(filepath.Join(tags, "latest"))
			if string(latest) != tt.wantLatest {
				t.Errorf("latest is at %q, want %q\n%s", latest, tt.wantLatest, out)
			}
			if _, err := os.Stat(filepath.Join(tags, "latest-check")); err == nil {
				t.Error("the probe tag is left over")
			}
			output, _ := os.ReadFile(filepath.Join(dir, "output"))
			if moved := string(output) == "moved=true\n"; moved != tt.wantMoved {
				t.Errorf("output %q, want moved: %v", output, tt.wantMoved)
			}
		})
	}
}
