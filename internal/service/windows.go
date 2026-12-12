package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// windowsRunValue names loghorn's value under the user's Run key.
const windowsRunValue = "loghorn"

// windowsRunKey is the key, for messages.
const windowsRunKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`

func windowsLogPath(h Host) (string, error) {
	base := h.Getenv("LOCALAPPDATA")
	if base == "" {
		if h.Home == "" {
			return "", errors.New("can't find a folder for serve's log: LOCALAPPDATA is not set")
		}
		base = filepath.Join(h.Home, "AppData", "Local")
	}
	return filepath.Join(base, "loghorn", "logs", "serve.log"), nil
}

// windowsQuote quotes one argument of a Windows command line by the rules
// CommandLineToArgvW reads: backslashes are literal except in a run before a
// double quote, which is doubled.
func windowsQuote(v string) string {
	if v != "" && !strings.ContainsAny(v, " \t\"") {
		return v
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(v); i++ {
		switch c := v[i]; c {
		case '\\':
			slashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, 2*slashes+1))
			b.WriteByte('"')
			slashes = 0
		default:
			b.WriteString(strings.Repeat(`\`, slashes))
			b.WriteByte(c)
			slashes = 0
		}
	}
	b.WriteString(strings.Repeat(`\`, 2*slashes))
	b.WriteByte('"')
	return b.String()
}

// windowsSplit splits a command line as CommandLineToArgvW does (enough of
// it for what windowsQuote writes).
func windowsSplit(line string) []string {
	var out []string
	var cur strings.Builder
	in, started := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '\\':
			n := 0
			for i < len(line) && line[i] == '\\' {
				n++
				i++
			}
			if i < len(line) && line[i] == '"' {
				cur.WriteString(strings.Repeat(`\`, n/2))
				if n%2 == 1 {
					cur.WriteByte('"')
				} else {
					in = !in
				}
			} else {
				cur.WriteString(strings.Repeat(`\`, n))
				i--
			}
			started = true
		case c == '"':
			in, started = !in, true
		case (c == ' ' || c == '\t') && !in:
			if started {
				out = append(out, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteByte(c)
			started = true
		}
	}
	if started {
		out = append(out, cur.String())
	}
	return out
}

// windowsRunLine is the Run value: at login Windows runs
// 'loghorn service start', which starts serve with no window (a console
// program run from the Run key would keep one open). The serve flags follow,
// for start to read back.
func windowsRunLine(s Spec, log string) string {
	words := []string{s.Exe, "service", "start", "-log", log}
	words = append(words, s.Args...)
	for i, w := range words {
		words[i] = windowsQuote(w)
	}
	return strings.Join(words, " ")
}

// windowsServeCommand reads the Run value back as the serve to start.
func windowsServeCommand(line string) (exe string, args []string, err error) {
	w := windowsSplit(line)
	if len(w) < 3 || w[1] != "service" || w[2] != "start" {
		return "", nil, fmt.Errorf("%s\\%s is not loghorn's: %s", windowsRunKey, windowsRunValue, line)
	}
	return w[0], append([]string{"serve"}, w[3:]...), nil
}

func windowsInstall(h Host, s Spec) (Result, error) {
	log, err := windowsLogPath(h)
	if err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
		return Result{}, err
	}
	if err := h.Registry.Set(windowsRunValue, windowsRunLine(s, log)); err != nil {
		return Result{}, fmt.Errorf("writing %s\\%s: %w", windowsRunKey, windowsRunValue, err)
	}
	return Result{Path: windowsRunKey + `\` + windowsRunValue, Log: log}, nil
}

func windowsUninstall(h Host) (Result, error) {
	_, ok, err := h.Registry.Get(windowsRunValue)
	if err != nil {
		return Result{}, err
	}
	if !ok {
		return Result{}, ErrNotInstalled
	}
	if err := h.Registry.Delete(windowsRunValue); err != nil {
		return Result{}, fmt.Errorf("deleting %s\\%s: %w", windowsRunKey, windowsRunValue, err)
	}
	log, _ := windowsLogPath(h)
	return Result{Path: windowsRunKey + `\` + windowsRunValue, Log: log}, nil
}

func windowsStart(h Host) error {
	line, ok, err := h.Registry.Get(windowsRunValue)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotInstalled
	}
	exe, args, err := windowsServeCommand(line)
	if err != nil {
		return err
	}
	return h.Spawn(exe, args, h.SpawnEnv)
}
