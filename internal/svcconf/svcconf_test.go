package svcconf

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/testenv"
)

var keys = []string{"shop-api", "a.b_c", "ns/svc", "..", ".", ".hidden", "%", "日本", "*", "../x", "a/../../b", strings.Repeat("k", 300), "a b\x00c"}

func TestBase(t *testing.T) {
	if got, err := Base("/x", "/h"); err != nil || got != filepath.FromSlash("/x/loghorn") {
		t.Errorf("xdg: %q %v", got, err)
	}
	if got, err := Base("", "/h"); err != nil || got != filepath.FromSlash("/h/.config/loghorn") {
		t.Errorf("home: %q %v", got, err)
	}
	if _, err := Base("", ""); err == nil {
		t.Error("expected error")
	}
}

func TestBaseFromEnv(t *testing.T) {
	testenv.SetHome(t, "/h")
	t.Setenv("USERPROFILE", "/h") // the home folder on Windows
	t.Setenv("XDG_CONFIG_HOME", "/x")
	if got, err := BaseFromEnv(); err != nil || got != filepath.FromSlash("/x/loghorn") {
		t.Errorf("xdg: %q %v", got, err)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	if got, err := BaseFromEnv(); err != nil || got != filepath.FromSlash("/h/.config/loghorn") {
		t.Errorf("home: %q %v", got, err)
	}
}

func TestEscapeKeyRoundTrip(t *testing.T) {
	for _, k := range keys {
		got, err := UnescapeKey(EscapeKey(k))
		if err != nil || got != k {
			t.Errorf("%q -> %q -> %q, %v", k, EscapeKey(k), got, err)
		}
	}
	if EscapeKey("") != "default" {
		t.Error("empty key")
	}
	if EscapeKey("ns/svc") != "ns%2Fsvc" {
		t.Errorf("ns/svc = %q", EscapeKey("ns/svc"))
	}
	if EscapeKey("..") != "%2E." {
		t.Errorf(".. = %q", EscapeKey(".."))
	}
	for _, bad := range []string{"%", "%2", "%zz", "%2e"} {
		if _, err := UnescapeKey(bad); err == nil {
			t.Errorf("UnescapeKey(%q) accepted", bad)
		}
	}
}

func TestServiceDirStaysUnderBase(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "services")
	for _, k := range append([]string{""}, keys...) {
		rel, err := filepath.Rel(root, Dir(base, k))
		if err != nil {
			t.Fatal(err)
		}
		if rel == "" || rel == "." || strings.ContainsRune(rel, filepath.Separator) {
			t.Errorf("key %q -> rel %q is not a single element", k, rel)
		}
		for _, el := range strings.Split(rel, string(filepath.Separator)) {
			if el == ".." || el == "." {
				t.Errorf("key %q -> rel %q has a dot element", k, rel)
			}
		}
		if strings.HasPrefix(rel, ".") {
			t.Errorf("key %q -> hidden element %q", k, rel)
		}
	}
}
