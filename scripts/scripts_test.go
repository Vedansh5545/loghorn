// Package scripts tests the release scripts and install.sh, which find a
// release's files by the same names.
package scripts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// tgz is an archive that holds one executable, name.
func tgz(t *testing.T, name, text string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(text))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// release fills a folder with the files that build.yml uploads for v1.2.3.
func release(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the release scripts run on Linux")
	}
	dir := filepath.Join(t.TempDir(), "assets")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64"} {
		write(t, dir, "loghorn_"+target+".tar.gz", tgz(t, "loghorn", "loghorn for "+target))
		write(t, dir, "loghorn-ci_"+target+".tar.gz", []byte("ci "+target))
	}
	write(t, dir, "loghorn-ci_windows_amd64.tar.gz", []byte("ci windows"))
	write(t, dir, "loghorn_1.2.3_windows_amd64.zip", []byte("zip"))
	write(t, dir, "loghorn-setup-1.2.3.exe", []byte("setup"))
	return dir
}

func write(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o755); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, env []string, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// checksums runs release-checksums.sh over a complete release.
func checksums(t *testing.T) string {
	t.Helper()
	dir := release(t)
	if out, err := run(t, nil, "bash", "release-checksums.sh", dir, "v1.2.3"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return dir
}

func TestReleaseChecksums(t *testing.T) {
	dir := checksums(t)
	sums, err := os.ReadFile(filepath.Join(dir, "checksums.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"install.sh", "loghorn-ci_linux_arm64.tar.gz", "loghorn-setup-1.2.3.exe"} {
		if !strings.Contains(string(sums), "  "+name+"\n") {
			t.Errorf("checksums.txt lacks %s:\n%s", name, sums)
		}
	}
	if n := strings.Count(string(sums), "\n"); n != 12 {
		t.Errorf("checksums.txt has %d files, want 12:\n%s", n, sums)
	}
}

func TestReleaseChecksumsRefuses(t *testing.T) {
	for _, tt := range []struct {
		name, version, want string
		change              func(t *testing.T, dir string)
	}{
		{"a missing file", "v1.2.3", "< loghorn-ci_darwin_arm64.tar.gz", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "loghorn-ci_darwin_arm64.tar.gz")); err != nil {
				t.Fatal(err)
			}
		}},
		{"a folder", "v1.2.3", "> dist", func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "dist"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"another version's files", "v1.2.4", "< loghorn-setup-1.2.4.exe", func(*testing.T, string) {}},
		{"an installer in a nightly", "nightly", "> loghorn-setup-1.2.3.exe", func(*testing.T, string) {}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := release(t)
			tt.change(t, dir)
			out, err := run(t, nil, "bash", "release-checksums.sh", dir, tt.version)
			if err == nil || !strings.Contains(out, tt.want) {
				t.Errorf("err = %v, want a failure with %q:\n%s", err, tt.want, out)
			}
		})
	}
}

func TestHomebrewFormula(t *testing.T) {
	dir := checksums(t)
	out, err := run(t, nil, "bash", "homebrew-formula.sh", "v1.2.3", filepath.Join(dir, "checksums.txt"))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	const base = "https://github.com/jimbeveridge/loghorn/releases/download/v1.2.3/loghorn_"
	for _, want := range []string{
		`loghorn service install`, base + "darwin_arm64.tar.gz", base + "darwin_amd64.tar.gz",
		base + "linux_arm64.tar.gz", base + "linux_amd64.tar.gz",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the formula lacks %q:\n%s", want, out)
		}
	}
}

func TestInstall(t *testing.T) {
	const system = `#!/bin/sh
case "$(basename "$0") $*" in
"uname -s") echo "$FAKE_OS" ;;
"uname -m") echo "$FAKE_ARCH" ;;
"sysctl -n hw.optional.arm64") echo "${FAKE_ARM64:-0}" ;;
"sw_vers -productVersion") echo "${FAKE_MACOS:-15.1}" ;;
"getconf GNU_LIBC_VERSION") echo "glibc ${FAKE_GLIBC:-2.39}" ;;
curl*) cp "$FAKE_FILES/${4##*/}" "$3" ;;
*) echo "unexpected: $0 $*" >&2; exit 1 ;;
esac
`
	for _, tt := range []struct {
		name string
		env  []string
		want string // what the installed file holds, or else fail is in the output
		fail string
	}{
		{"Linux x86_64", []string{"FAKE_OS=Linux", "FAKE_ARCH=x86_64"}, "linux_amd64", ""},
		{"Linux ARM64", []string{"FAKE_OS=Linux", "FAKE_ARCH=aarch64"}, "linux_arm64", ""},
		{"Mac, Apple silicon", []string{"FAKE_OS=Darwin", "FAKE_ARCH=arm64", "FAKE_ARM64=1"}, "darwin_arm64", ""},
		{"Mac, Rosetta shell", []string{"FAKE_OS=Darwin", "FAKE_ARCH=x86_64", "FAKE_ARM64=1"}, "darwin_arm64", ""},
		{"Mac, Intel", []string{"FAKE_OS=Darwin", "FAKE_ARCH=x86_64"}, "darwin_amd64", ""},
		{"old macOS", []string{"FAKE_OS=Darwin", "FAKE_ARCH=arm64", "FAKE_MACOS=12.7"}, "", "macOS 13"},
		{"old glibc", []string{"FAKE_OS=Linux", "FAKE_ARCH=x86_64", "FAKE_GLIBC=2.35"}, "", "glibc 2.39"},
		{"32-bit ARM", []string{"FAKE_OS=Linux", "FAKE_ARCH=armv7l"}, "", "not armv7l"},
		{"wrong checksum", []string{"FAKE_OS=Linux", "FAKE_ARCH=x86_64"}, "", "checksum mismatch"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			files := checksums(t)
			if tt.name == "wrong checksum" {
				write(t, files, "loghorn_linux_amd64.tar.gz", tgz(t, "loghorn", "changed"))
			}
			bin, dir := t.TempDir(), t.TempDir()
			for _, name := range []string{"uname", "sysctl", "sw_vers", "getconf", "curl"} {
				write(t, bin, name, []byte(system))
			}
			env := append([]string{
				"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
				"FAKE_FILES=" + files, "LOGHORN_INSTALL_DIR=" + dir, "LOGHORN_VERSION=v1.2.3",
			}, tt.env...)
			out, err := run(t, env, "sh", "../install.sh")
			got, _ := os.ReadFile(filepath.Join(dir, "loghorn"))
			if tt.fail != "" {
				if err == nil || !strings.Contains(out, tt.fail) || len(got) != 0 {
					t.Errorf("err = %v, installed %q, want a failure with %q:\n%s", err, got, tt.fail, out)
				}
				return
			}
			if err != nil || string(got) != "loghorn for "+tt.want {
				t.Errorf("err = %v, installed %q, want the one for %s:\n%s", err, got, tt.want, out)
			}
		})
	}
}
