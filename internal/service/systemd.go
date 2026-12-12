package service

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const systemdUnit = "loghorn.service"

// systemdJournal is how to read the service's log.
const systemdJournal = "journalctl --user -u loghorn"

// systemdUnitPath is where the user manager looks for loghorn's unit:
// under its own XDG_CONFIG_HOME, which needn't be the installing shell's.
// err is the manager's failure to answer (no user manager); path is then
// the default, ~/.config/systemd/user.
func systemdUnitPath(h Host) (path string, err error) {
	base := filepath.Join(h.Home, ".config")
	out, err := h.Run("systemctl", "--user", "show-environment")
	if err != nil {
		err = errors.Join(errNoUserSystemd, commandError(err, out, "systemctl", "--user", "show-environment"))
	}
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, "XDG_CONFIG_HOME="); ok && err == nil && filepath.IsAbs(v) {
			base = v
		}
	}
	return filepath.Join(base, "systemd", "user", systemdUnit), err
}

// systemdQuote quotes one word of an ExecStart= or Environment= line:
// backslash and double quote escaped, % doubled (a specifier) and, when
// dollar is set, $ doubled (ExecStart= expands variables).
func systemdQuote(v string, dollar bool) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`)
	v = r.Replace(v)
	if dollar {
		v = strings.ReplaceAll(v, "$", "$$")
	}
	return `"` + v + `"`
}

// systemdUnitText is the user unit: serve starts with the user's session
// manager (at login, WantedBy=default.target) and again 5 s after a failure.
// Its stderr goes to the user's journal.
func systemdUnitText(s Spec) []byte {
	var b strings.Builder
	b.WriteString("[Unit]\nDescription=loghorn serve: the store for local apps' logs and traces\n\n[Service]\n")
	words := []string{}
	for _, a := range append([]string{s.Exe, "serve"}, s.Args...) {
		words = append(words, systemdQuote(a, true))
	}
	b.WriteString("ExecStart=" + strings.Join(words, " ") + "\n")
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		b.WriteString("Environment=" + systemdQuote(k+"="+s.Env[k], false) + "\n")
	}
	b.WriteString("Restart=on-failure\nRestartSec=5\n\n[Install]\nWantedBy=default.target\n")
	return []byte(b.String())
}

// errNoUserSystemd wraps a failed first systemctl --user call: no user
// manager (a container, WSL without systemd, a session without one).
var errNoUserSystemd = errors.New("systemd user services aren't available in this session; " +
	"start 'loghorn serve' from your session's startup instead")

func systemdInstall(h Host, s Spec) (Result, error) {
	unit, err := systemdUnitPath(h)
	if err != nil {
		return Result{}, err
	}
	had := exists(unit)
	if err := writeFile(unit, systemdUnitText(s)); err != nil {
		return Result{}, err
	}
	if err := h.run("systemctl", "--user", "daemon-reload"); err != nil {
		if !had {
			os.Remove(unit)
		}
		return Result{}, err
	}
	if err := h.run("systemctl", "--user", "enable", systemdUnit); err != nil {
		return Result{}, err
	}
	// restart, not start: a reinstall must stop the old serve and run the
	// new binary or flags.
	if err := h.run("systemctl", "--user", "restart", systemdUnit); err != nil {
		return Result{}, err
	}
	return Result{Path: unit, Log: systemdJournal, Notes: []string{
		"it runs while you're logged in; to keep it running after you log out: loginctl enable-linger",
	}}, nil
}

func systemdUninstall(h Host) (Result, error) {
	// Without a user manager the unit is looked for in the default place.
	unit, _ := systemdUnitPath(h)
	if !exists(unit) {
		return Result{}, ErrNotInstalled
	}
	// disable --now stops serve too. It fails without a user manager;
	// the file is removed either way, so a later login doesn't start it.
	stopErr := h.run("systemctl", "--user", "disable", "--now", systemdUnit)
	if err := os.Remove(unit); err != nil && exists(unit) {
		return Result{}, err
	}
	if stopErr != nil {
		return Result{Path: unit}, stopErr
	}
	if err := h.run("systemctl", "--user", "daemon-reload"); err != nil {
		return Result{Path: unit}, err
	}
	return Result{Path: unit}, nil
}

func systemdStart(h Host) error {
	unit, err := systemdUnitPath(h)
	if err != nil {
		return err
	}
	if !exists(unit) {
		return ErrNotInstalled
	}
	return h.run("systemctl", "--user", "start", systemdUnit)
}

// systemdStop stops serve; the unit stays enabled for the next login.
func systemdStop(h Host) error {
	unit, err := systemdUnitPath(h)
	if err != nil {
		return err
	}
	if !exists(unit) {
		return ErrNotInstalled
	}
	return h.run("systemctl", "--user", "stop", systemdUnit)
}
