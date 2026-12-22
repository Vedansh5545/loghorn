package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeUserConfig writes body as home's user-level config file.
func writeUserConfig(t *testing.T, home, body string) string {
	t.Helper()
	p := filepath.Join(home, ".config", "loghorn", "config.toml")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestServeAndRunSections(t *testing.T) {
	home := t.TempDir()
	writeUserConfig(t, home, "[serve]\nweb-port = 5000\notlp-grpc-port = 5317\n\n[run]\nspool = true\n")
	cfg, _, err := Loader{Home: home}.LoadUser()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.Serve.Resolved(), (Ports{Web: 5000, OTLPHTTP: 4318, OTLPGRPC: 5317}); got != want {
		t.Fatalf("Resolved = %+v; want %+v", got, want)
	}
	if !cfg.Run.Spool {
		t.Fatal("Run.Spool = false; want true")
	}
}

func TestServeDefaults(t *testing.T) {
	got := Default().Serve.Resolved()
	if want := (Ports{Web: 4380, OTLPHTTP: 4318, OTLPGRPC: 4317}); got != want ||
		DefaultWebPort != 4380 || DefaultOTLPHTTPPort != 4318 || DefaultOTLPGRPCPort != 4317 {
		t.Fatalf("Resolved defaults = %+v", got)
	}
	if Default().Run.Spool {
		t.Fatal("run spools by default; want it off")
	}
}

func TestServePortRange(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"web-port", "otlp-grpc-port"} {
		writeUserConfig(t, home, "[serve]\n"+key+" = 70000\n")
		_, _, err := Loader{Home: home}.LoadUser()
		if err == nil || !strings.Contains(err.Error(), "serve."+key) {
			t.Fatalf("err = %v; want a serve.%s range error", err, key)
		}
	}
}

func TestLoadUserIgnoresRepo(t *testing.T) {
	home := t.TempDir()
	userPath := writeUserConfig(t, home, "[input]\nformat = \"json\"\n")
	repo := t.TempDir()
	repoCfg := filepath.Join(repo, RelPath)
	if err := os.MkdirAll(filepath.Dir(repoCfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(repoCfg, []byte("[input]\nformat = \"yaml\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, path, err := Loader{Dir: repo, Home: home}.LoadUser()
	if err != nil {
		t.Fatal(err)
	}
	if path != userPath || cfg.Input.Format != FormatJSON {
		t.Fatalf("LoadUser = %q, %q; want the user file", path, cfg.Input.Format)
	}
}

func TestLoadUserNoFile(t *testing.T) {
	cfg, path, err := Loader{Home: t.TempDir()}.LoadUser()
	if err != nil || path != "" || cfg.Input.Format != FormatAuto {
		t.Fatalf("LoadUser = %+v, %q, %v; want defaults", cfg, path, err)
	}
}
