package main

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The query forms against a temporary store's web URL, which the command
// import -temp runs reads from 'loghorn status': a positional URL, piped
// junk on stdin (ignored, nothing recorded), @file, @-, -o by extension and
// -to-sql.
func TestCLIQueryE2E(t *testing.T) {
	unixOnly(t, "the command is a shell script")
	fixture, err := filepath.Abs("testdata/web/app.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	clientDir := t.TempDir()
	q := `/?q=` + url.QueryEscape(`{"source":"log","app":"*","range":{"from":"all"}}`)
	script := `set -e
L="$1"; Q="$2"
B=$("$L" status | sed -n 's|^web: \(http://[^/]*\)/.*|\1|p')
"$L" "$B$Q" > pos.out
printf 'junk line\nmore junk\n' | "$L" "$B$Q" > piped.out
echo "$B$Q" > url.txt
"$L" query @url.txt > at.out
echo "$B$Q" | "$L" query @- > atdash.out
"$L" query "$B$Q" -o out.yaml
"$L" query -to-sql "$B$Q" > sql.out
`
	r := runLoghorn(t, clientDir, nil, "import", "-temp", fixture, "--", "sh", "-c", script, "sh", buildLoghorn(t), q)
	if r.code != 0 || r.stdout != "" {
		t.Fatalf("exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	read := func(name string) string { return readFile(t, filepath.Join(clientDir, name)) }
	want := read("pos.out")
	lines := strings.Split(strings.TrimRight(want, "\n"), "\n")
	if len(lines) != 4 || !strings.Contains(lines[0], "\t") {
		t.Fatalf("positional stdout = %q; want a TSV header and 3 rows", want)
	}
	for _, f := range []string{"piped.out", "at.out", "atdash.out"} {
		if got := read(f); got != want {
			t.Errorf("%s = %q, want %q", f, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(clientDir, ".loghorn")); !os.IsNotExist(err) {
		t.Errorf("query mode created .loghorn in its directory (stat err %v)", err)
	}
	if got := read("out.yaml"); !strings.HasPrefix(got, "view:") {
		t.Errorf("out.yaml = %q; want it to start with view:", got)
	}
	if got := read("sql.out"); !strings.Contains(got, "SELECT") {
		t.Errorf("-to-sql = %q", got)
	}
}

// A host-less URL goes to serve through its socket: records a run sent to
// serve come back as the query's rows.
func TestQueryHostlessThroughServe(t *testing.T) {
	e := newServeEnv(t)
	e.startServe(t)
	f, err := os.Open("testdata/web/app.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if r := e.run(t, f, nil, "run"); r.code != 0 {
		t.Fatalf("run: exit %d %s", r.code, r.stderr)
	}
	// Records a run sends carry its app; "*" asks for every app, as the
	// page's All does.
	q := "/?q=" + url.QueryEscape(`{"source":"log","app":"*","range":{"from":"all"}}`)
	deadline := time.Now().Add(5 * time.Second)
	for {
		r := e.run(t, nil, nil, "query", q)
		if r.code == 0 && len(strings.Split(strings.TrimRight(r.stdout, "\n"), "\n")) == 4 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("query: exit %d stdout %q stderr %q; want a header and 3 rows", r.code, r.stdout, r.stderr)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
