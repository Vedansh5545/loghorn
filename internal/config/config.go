// Package config reads loghorn's configuration file.
//
// The file is .config/loghorn/config.toml. One name serves both project and
// user-level configuration, because ~/.config/loghorn/config.toml is simply
// what the upward walk finds on reaching the home directory — there is no
// second mechanism and no separate project filename. The first file found
// wins entirely and nothing is merged across levels, so one file explains all
// of loghorn's configured behaviour and -config can name it.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// RelPath is the config file's path relative to each directory the walk tests.
const RelPath = ".config/loghorn/config.toml"

// Format selects how ingest frames a byte stream into records.
type Format string

const (
	FormatAuto Format = "auto"
	FormatJSON Format = "json"
	FormatYAML Format = "yaml"
	FormatText Format = "text"
)

// FieldNaming selects which spelling of a LogEntry field name is accepted.
type FieldNaming string

const (
	NamingAuto  FieldNaming = "auto"
	NamingCamel FieldNaming = "camel"
	NamingSnake FieldNaming = "snake"
)

// SeverityMode selects which encoding of a severity value is accepted.
type SeverityMode string

const (
	SeverityAuto    SeverityMode = "auto"
	SeverityString  SeverityMode = "string"
	SeverityNumeric SeverityMode = "numeric"
)

// Input is the [input] section: how a producer's bytes become entries.
type Input struct {
	Format      Format       `toml:"format"`
	FieldNaming FieldNaming  `toml:"field-naming"`
	Severity    SeverityMode `toml:"severity"`
}

// Config is the whole file. Later sections (saved filters, keybindings) become
// sibling fields here.
type Config struct {
	Input Input       `toml:"input"`
	Serve ServeConfig `toml:"serve"`
	Run   RunConfig   `toml:"run"`
}

// Default ports of loghorn serve.
const (
	DefaultWebPort      = 4380
	DefaultOTLPHTTPPort = 4318
	DefaultOTLPGRPCPort = 4317
)

// ServeConfig is [serve]: the ports loghorn serve binds and how long it
// keeps records. Zero (or empty) means the default. Only the user-level file
// is read for it (see LoadUser).
type ServeConfig struct {
	OTLPHTTPPort int `toml:"otlp-http-port,omitzero"`
	OTLPGRPCPort int `toml:"otlp-grpc-port,omitzero"`
	WebPort      int `toml:"web-port,omitzero"`
	// KeepDays is how many days before today the archive keeps (1-3650).
	KeepDays int `toml:"keep-days,omitzero"`
	// ArchiveCap bounds the Parquet archive's bytes: a size with an
	// optional KiB/MiB/GiB/TiB suffix; "0" is no cap.
	ArchiveCap string `toml:"archive-cap,omitempty"`
}

// Retention defaults and bounds.
const (
	DefaultKeepDays   = 60
	MaxKeepDays       = 3650
	DefaultArchiveCap = 10 << 30
)

// Retention returns serve's keep-days and archive cap in bytes, with
// defaults applied (a cap of 0 is no cap). The values are validated when the
// file is loaded; one that doesn't parse here gets the default.
func (c ServeConfig) Retention() (keepDays int, capBytes int64) {
	keepDays = c.KeepDays
	if keepDays <= 0 {
		keepDays = DefaultKeepDays
	}
	capBytes = DefaultArchiveCap
	if c.ArchiveCap != "" {
		if n, err := ParseSize(c.ArchiveCap); err == nil {
			capBytes = n
		}
	}
	return keepDays, capBytes
}

// sizeUnits are ParseSize's suffixes, longest match first.
var sizeUnits = []struct {
	suffix string
	shift  uint
}{{"KiB", 10}, {"MiB", 20}, {"GiB", 30}, {"TiB", 40}}

// ParseSize parses a byte count with an optional binary suffix (KiB, MiB,
// GiB, TiB): "512MiB", "10GiB", "100". Decimal suffixes (GB) and negative
// or overflowing values are errors.
func ParseSize(s string) (int64, error) {
	num, shift := strings.TrimSpace(s), uint(0)
	for _, u := range sizeUnits {
		if n, ok := strings.CutSuffix(num, u.suffix); ok {
			num, shift = strings.TrimSpace(n), u.shift
			break
		}
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n < 0 || num == "" || num[0] == '+' || n > math.MaxInt64>>shift {
		return 0, fmt.Errorf("%q is not a size (bytes, with an optional KiB, MiB, GiB or TiB suffix)", s)
	}
	return n << shift, nil
}

// FormatSize writes a byte count with the largest binary unit it reaches
// and one decimal, dropping a ".0": "512 B", "2.1 GiB", "10 GiB".
func FormatSize(n int64) string {
	for i := len(sizeUnits) - 1; i >= 0; i-- {
		u := sizeUnits[i]
		// Rounded first, so 1 MiB − 1 is "1 MiB", not "1024 KiB".
		v := math.Round(float64(n)/float64(int64(1)<<u.shift)*10) / 10
		if v >= 1 {
			return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0") + " " + u.suffix
		}
	}
	return strconv.FormatInt(n, 10) + " B"
}

// Ports are serve's three ports.
type Ports struct{ Web, OTLPHTTP, OTLPGRPC int }

// Resolved returns serve's ports with defaults applied.
func (c ServeConfig) Resolved() Ports {
	p := Ports{Web: c.WebPort, OTLPHTTP: c.OTLPHTTPPort, OTLPGRPC: c.OTLPGRPCPort}
	if p.Web == 0 {
		p.Web = DefaultWebPort
	}
	if p.OTLPHTTP == 0 {
		p.OTLPHTTP = DefaultOTLPHTTPPort
	}
	if p.OTLPGRPC == 0 {
		p.OTLPGRPC = DefaultOTLPGRPCPort
	}
	return p
}

// RunConfig is [run].
type RunConfig struct {
	// Spool makes run record to the data folder's incoming/, for serve to
	// adopt, when serve isn't running; otherwise run fails before starting
	// the command. run -spool sets it per run.
	Spool bool `toml:"spool,omitempty"`
}

// Default is the configuration used when no file is found: every input key
// "auto".
func Default() Config {
	return Config{
		Input: Input{
			Format:      FormatAuto,
			FieldNaming: NamingAuto,
			Severity:    SeverityAuto,
		},
	}
}

// String renders the effective settings the way the file would spell them, for
// -config.
func (c Config) String() string {
	return fmt.Sprintf("[input]\nformat       = %q\nfield-naming = %q\nseverity     = %q\n",
		string(c.Input.Format), string(c.Input.FieldNaming), string(c.Input.Severity))
}

// Loader resolves the config file. Its fields exist so tests can aim the walk
// and the user-level stop at a temporary tree rather than the real working
// directory and the developer's own home.
type Loader struct {
	Dir  string       // directory the upward walk starts from
	XDG  string       // XDG_CONFIG_HOME; empty means unset
	Home string       // home directory; empty means unknown
	Warn func(string) // one call per unknown setting; nil discards them
}

// Load reads the configuration that applies to dir. The returned string is the
// path actually read, empty when no file was found and defaults were used.
func Load(dir string) (Config, string, error) {
	home, _ := os.UserHomeDir()
	return Loader{
		Dir:  dir,
		XDG:  os.Getenv("XDG_CONFIG_HOME"),
		Home: home,
		Warn: func(msg string) { fmt.Fprintln(os.Stderr, "loghorn:", msg) },
	}.Load()
}

// Load resolves and parses the configuration. See the package comment.
func (l Loader) Load() (Config, string, error) {
	path, data, err := l.find()
	if err != nil {
		return Config{}, "", err
	}
	if path == "" {
		return Default(), "", nil
	}
	cfg, err := l.parse(path, data)
	if err != nil {
		return Config{}, "", err
	}
	return cfg, path, nil
}

// find walks up from l.Dir returning the first config file's path and contents,
// then falls through to the user-level file. A file that exists but can't be
// read is an error rather than a miss: the nearest file decides, so one made
// unreadable by permissions must not be skipped in favour of a more distant
// one that might say something different. This mirrors logfile.SourceTree.
func (l Loader) find() (string, []byte, error) {
	dir, err := filepath.Abs(l.Dir)
	if err != nil {
		return "", nil, err
	}
	for {
		p := filepath.Join(dir, RelPath)
		switch data, err := os.ReadFile(p); {
		case err == nil:
			return p, data, nil
		case !errors.Is(err, fs.ErrNotExist):
			return "", nil, fmt.Errorf("%s: %w", p, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return l.userLevel()
		}
		dir = parent
	}
}

// userLevel is the walk's final stop. Without it, personal defaults would
// apply only when the working directory happened to sit under the home
// directory: started from /opt/service the walk never passes through it. When
// the working directory is already under home and XDG is unset, the walk has
// already tested ~/.config/loghorn/config.toml and this stop changes nothing
// — but when XDG_CONFIG_HOME is set, this stop tests $XDG_CONFIG_HOME instead
// of ~/.config, and the walk reaches the literal ~/.config/loghorn/config.toml
// first and returns before this stop is ever consulted. So for anyone working
// inside their own home tree, XDG_CONFIG_HOME stops redirecting config as soon
// as ~/.config/loghorn/config.toml exists; with no file there the walk runs to
// the root and this stop honours XDG_CONFIG_HOME as usual.
func (l Loader) userLevel() (string, []byte, error) {
	var p string
	switch {
	case l.XDG != "":
		p = filepath.Join(l.XDG, "loghorn", "config.toml")
	case l.Home != "":
		p = filepath.Join(l.Home, ".config", "loghorn", "config.toml")
	default:
		return "", nil, nil
	}
	switch data, err := os.ReadFile(p); {
	case err == nil:
		return p, data, nil
	case !errors.Is(err, fs.ErrNotExist):
		return "", nil, fmt.Errorf("%s: %w", p, err)
	}
	return "", nil, nil
}

// parse decodes one file over the defaults, so an absent key keeps its
// default, then warns about settings this binary doesn't know and rejects
// values it can't honour.
func (l Loader) parse(path string, data []byte) (Config, error) {
	cfg := Default()
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	// [display] configured the terminal UI, which has been removed. A file
	// written for it still loads: one warning for the section, and none for
	// its keys.
	if md.IsDefined("display") {
		l.warn(fmt.Sprintf("%s: [display] is ignored: it configured the terminal UI, which has been removed", path))
	}
	// An unknown section or key warns rather than fails, so an older binary
	// tolerates a file written for a newer one.
	for _, key := range md.Undecoded() {
		if len(key) > 0 && key[0] == "display" {
			continue
		}
		l.warn(fmt.Sprintf("%s: unknown setting %q, ignored", path, key.String()))
	}
	if err := cfg.validate(path); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (l Loader) warn(msg string) {
	if l.Warn != nil {
		l.Warn(msg)
	}
}

// LoadUser reads only the user-level config file, never a repo's: loghorn
// serve has no project directory, and whether a run spools is the user's
// choice, not a repo's. Defaults apply when there is no file.
func LoadUser() (Config, string, error) {
	home, _ := os.UserHomeDir()
	return Loader{
		XDG:  os.Getenv("XDG_CONFIG_HOME"),
		Home: home,
		Warn: func(msg string) { fmt.Fprintln(os.Stderr, "loghorn:", msg) },
	}.LoadUser()
}

// LoadUser is LoadUser for this loader's XDG and Home; Dir is ignored.
func (l Loader) LoadUser() (Config, string, error) {
	path, data, err := l.userLevel()
	if err != nil {
		return Config{}, "", err
	}
	if path == "" {
		return Default(), "", nil
	}
	cfg, err := l.parse(path, data)
	if err != nil {
		return Config{}, "", err
	}
	return cfg, path, nil
}

// validate rejects a value outside a key's permitted set. Unlike an unknown
// key, an unknown value can't be ignored: the user asked for behaviour this
// binary doesn't have, and guessing which of the permitted values they meant
// would be worse than stopping.
func (c Config) validate(path string) error {
	for _, k := range []struct {
		key     string
		got     string
		allowed []string
	}{
		{"input.format", string(c.Input.Format), []string{"auto", "json", "yaml", "text"}},
		{"input.field-naming", string(c.Input.FieldNaming), []string{"auto", "camel", "snake"}},
		{"input.severity", string(c.Input.Severity), []string{"auto", "string", "numeric"}},
	} {
		if !slices.Contains(k.allowed, k.got) {
			return fmt.Errorf("%s: %s = %q is not one of %s",
				path, k.key, k.got, strings.Join(k.allowed, ", "))
		}
	}
	for _, p := range []struct {
		key  string
		port int
	}{{"serve.web-port", c.Serve.WebPort}, {"serve.otlp-http-port", c.Serve.OTLPHTTPPort},
		{"serve.otlp-grpc-port", c.Serve.OTLPGRPCPort}} {
		if p.port < 0 || p.port > 65535 {
			return fmt.Errorf("%s: %s = %d is not a port (1-65535, or 0 for the default)", path, p.key, p.port)
		}
	}
	if k := c.Serve.KeepDays; k < 0 || k > MaxKeepDays {
		return fmt.Errorf("%s: serve.keep-days = %d is not 1-%d (or 0 for the default, %d)", path, k, MaxKeepDays, DefaultKeepDays)
	}
	if c.Serve.ArchiveCap != "" {
		if _, err := ParseSize(c.Serve.ArchiveCap); err != nil {
			return fmt.Errorf("%s: serve.archive-cap: %v", path, err)
		}
	}
	return nil
}
