package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jimbeveridge/loghorn/internal/alert"
	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/entry"
	"github.com/jimbeveridge/loghorn/internal/ingest"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/svcconf"
	"github.com/jimbeveridge/loghorn/internal/web"
)

// configuredFrame frames input with the config file's format.
func configuredFrame(cfg config.Config) func(io.Reader, func([]byte)) error {
	return func(r io.Reader, emit func([]byte)) error {
		return ingest.Records(r, cfg.Input.Format, emit)
	}
}

// notifier turns -notify into the recorder's Alert, or nil without it. The
// recorder calls it under its lock, so the coalescer needs none of its own.
func notifier(o opts, stderr io.Writer) func(entry.Entry) {
	if !o.notify {
		return nil
	}
	return alertTo(alert.NewCoalescer(o.notifyMaxAge, o.notifyReset, nil),
		alert.BeeepNotifier{Sound: o.notifySound}, stderr)
}

// alertTo sends the notifications c decides on to n. The first error
// is reported on stderr; a notifier that can't work would fail on every burst.
// An error doesn't prove nothing was shown: beeep also returns one when only
// the sound, or the first of two ways to deliver, failed.
func alertTo(c *alert.Coalescer, n alert.Notifier, stderr io.Writer) func(entry.Entry) {
	warned := false
	return func(e entry.Entry) {
		fire, title, body := c.Observe(e)
		if !fire {
			return
		}
		if err := n.Notify(title, body); err != nil && !warned {
			warned = true
			fmt.Fprintln(stderr, "loghorn: warning: sending a desktop notification failed:", err)
		}
	}
}

// webServer is the web side of 'loghorn import -temp”s temporary store;
// the zero value (nil) is "no view".
type webServer struct {
	st      *store.Store
	srv     *http.Server
	handler http.Handler // also served on the temporary socket
	url     string
}

func (w *webServer) store() *store.Store {
	if w == nil {
		return nil
	}
	return w.st
}

func (w *webServer) close() {
	if w != nil {
		w.srv.Close()
	}
}

// startView listens on port (0 picks a free one) and serves an empty store of
// the given mode for import -temp to fill; it does not print the URL. socket
// is the temporary socket /api/session names, which import binds only after
// the load (so a failed load leaves no socket behind), and temp marks the
// session as a temporary store. A config base or listen failure exits:
// nothing is launched and no socket exists yet, so there is nothing to
// clean up.
func startView(port int, cwd, source string, mode store.Mode, in config.Input, socket string, temp bool) *webServer {
	base, err := svcconf.BaseFromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "loghorn: config dir:", err)
		os.Exit(1)
	}
	if msg := repoConfigNotice(cwd, base); msg != "" {
		fmt.Fprintln(os.Stderr, msg)
	}
	// Lines are rebuilt for display with the input config they were
	// normalized with.
	st := store.NewWithInput(mode, in)
	ln, err := web.Listen(port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loghorn:", err)
		os.Exit(1)
	}
	handler := web.New(web.Options{
		Store: st, ConfigBase: base, Source: source,
		PID: os.Getpid(), Cwd: cwd, Port: ln.Addr().(*net.TCPAddr).Port, Started: time.Now(),
		Socket: socket, Version: version(), Temp: temp,
		Logf: func(format string, a ...any) { fmt.Fprintf(os.Stderr, "loghorn: "+format+"\n", a...) },
	})
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return &webServer{st: st, srv: srv, handler: handler, url: "http://" + ln.Addr().String() + "/"}
}

// childService returns the value of the last OTEL_SERVICE_NAME entry in env,
// or "" when there is none.
func childService(env []string) string {
	out := ""
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "OTEL_SERVICE_NAME="); ok {
			out = v
		}
	}
	return out
}
