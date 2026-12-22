package service

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

// launchdLabel names the launchd agent; its plist is <label>.plist.
const launchdLabel = "com.github.jimbeveridge.loghorn"

// launchdRetry is the first wait before bootstrap is tried again.
var launchdRetry = 200 * time.Millisecond

func launchdPlistPath(h Host) string {
	return filepath.Join(h.Home, "Library", "LaunchAgents", launchdLabel+".plist")
}

func launchdLogPath(h Host) string {
	return filepath.Join(h.Home, "Library", "Logs", "loghorn", "serve.log")
}

// launchdDomain is the user's GUI login session, where per-user agents run.
func launchdDomain(h Host) string { return "gui/" + strconv.Itoa(h.UID) }

func launchdTarget(h Host) string { return launchdDomain(h) + "/" + launchdLabel }

// launchdPlist is the agent: serve starts at login and again if it fails
// (KeepAlive on an unsuccessful exit; launchd waits 10 s between tries). A
// clean stop (SIGTERM, serve exits 0) leaves it stopped. stdout and stderr go
// to log, so a panic lands there too.
func launchdPlist(s Spec, log string) []byte {
	var b bytes.Buffer
	esc := func(v string) string {
		var e bytes.Buffer
		xml.EscapeText(&e, []byte(v))
		return e.String()
	}
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + launchdLabel + `</string>
	<key>ProgramArguments</key>
	<array>
`)
	for _, a := range append([]string{s.Exe, "serve"}, s.Args...) {
		b.WriteString("\t\t<string>" + esc(a) + "</string>\n")
	}
	b.WriteString("\t</array>\n")
	if len(s.Env) > 0 {
		b.WriteString("\t<key>EnvironmentVariables</key>\n\t<dict>\n")
		keys := make([]string, 0, len(s.Env))
		for k := range s.Env {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			b.WriteString("\t\t<key>" + esc(k) + "</key>\n\t\t<string>" + esc(s.Env[k]) + "</string>\n")
		}
		b.WriteString("\t</dict>\n")
	}
	b.WriteString(`	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>StandardOutPath</key>
	<string>` + esc(log) + `</string>
	<key>StandardErrorPath</key>
	<string>` + esc(log) + `</string>
</dict>
</plist>
`)
	return b.Bytes()
}

// launchdLoaded reports whether the agent is loaded in the user's session.
func launchdLoaded(h Host) bool {
	_, err := h.Run("launchctl", "print", launchdTarget(h))
	return err == nil
}

// launchdBootout unloads the agent, stopping its serve, and waits until
// launchd has let it go. bootout can fail while the teardown is still under
// way ("Operation now in progress", 36), so its answer counts only if the
// agent is still loaded after the wait.
func launchdBootout(h Host) error {
	err := h.run("launchctl", "bootout", launchdTarget(h))
	for try := 0; try < 25; try++ {
		if !launchdLoaded(h) {
			return nil
		}
		time.Sleep(launchdRetry)
	}
	if err == nil {
		err = fmt.Errorf("launchctl bootout %s: the agent is still loaded", launchdTarget(h))
	}
	return err
}

// launchdBootstrap loads the plist, trying again for a moment: bootstrap
// can fail right after a bootout while launchd finishes ("Bootstrap
// failed: 5").
func launchdBootstrap(h Host, plist string) error {
	var err error
	for try := 0; try < 5; try++ {
		if err = h.run("launchctl", "bootstrap", launchdDomain(h), plist); err == nil {
			return nil
		}
		time.Sleep(time.Duration(try+1) * launchdRetry)
	}
	return err
}

func launchdInstall(h Host, s Spec) (Result, error) {
	plist, log := launchdPlistPath(h), launchdLogPath(h)
	if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
		return Result{}, err
	}
	old, oldErr := os.ReadFile(plist)
	// Unload an earlier install first: launchd keeps the plist it loaded,
	// and bootout stops its serve so the new one can take the socket.
	wasLoaded := launchdLoaded(h)
	if wasLoaded {
		if err := launchdBootout(h); err != nil {
			return Result{}, err
		}
	}
	if err := writeFile(plist, launchdPlist(s, log)); err != nil {
		return Result{}, err
	}
	if err := launchdBootstrap(h, plist); err != nil {
		// Leave things as they were: an earlier install back in place
		// (and loaded, if it was), else nothing.
		if oldErr == nil {
			if werr := writeFile(plist, old); werr == nil && wasLoaded {
				launchdBootstrap(h, plist)
			}
		} else {
			os.Remove(plist)
		}
		return Result{}, err
	}
	return Result{Path: plist, Log: log}, nil
}

func launchdUninstall(h Host) (Result, error) {
	plist := launchdPlistPath(h)
	loaded := launchdLoaded(h)
	if !loaded && !exists(plist) {
		return Result{}, ErrNotInstalled
	}
	if loaded {
		if err := launchdBootout(h); err != nil {
			return Result{}, err
		}
	}
	if err := os.Remove(plist); err != nil && exists(plist) {
		return Result{}, err
	}
	return Result{Path: plist, Log: launchdLogPath(h)}, nil
}

func launchdStart(h Host) error {
	if !launchdLoaded(h) {
		if !exists(launchdPlistPath(h)) {
			return ErrNotInstalled
		}
		// Installed but unloaded (booted out by hand): load it, which
		// starts it (RunAtLoad).
		return launchdBootstrap(h, launchdPlistPath(h))
	}
	if err := h.run("launchctl", "kickstart", launchdTarget(h)); err != nil {
		return fmt.Errorf("starting the service: %w", err)
	}
	return nil
}

// launchdStop unloads the agent, which stops serve (KeepAlive would restart
// a serve killed while it stays loaded). The plist stays, so the next login
// or Start loads it again.
func launchdStop(h Host) error {
	if !launchdLoaded(h) {
		if !exists(launchdPlistPath(h)) {
			return ErrNotInstalled
		}
		return nil
	}
	return launchdBootout(h)
}
