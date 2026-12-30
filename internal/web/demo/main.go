// Command demo serves the web query view over stored log files, for frontend
// work and manual checks:
//
//	go run ./internal/web/demo [-port 8790] [-spans SPANFILE] [-seed N] [-rate N] FILE...
//
// -spans loads a stored span file (lines as in .loghorn/loghorn.traces.jsonl)
// for the Spans mode, the trace waterfall and the aggregate view. -seed stores N
// synthetic log lines at start and -rate N more a second, for the Live view
// (livebench.mjs measures it). With any of the three, FILE may be left out.
//
// Favorites and field settings go to the user's config,
// $XDG_CONFIG_HOME/loghorn/ (global favorites, field settings) and
// services/<app>/ under it (the app's favorites; else ~/.config/loghorn/...),
// so run it with a scratch config:
//
//	XDG_CONFIG_HOME=$(mktemp -d) go run ./internal/web/demo FILE...
package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"time"

	"github.com/jimbeveridge/loghorn/internal/config"
	"github.com/jimbeveridge/loghorn/internal/record"
	"github.com/jimbeveridge/loghorn/internal/store"
	"github.com/jimbeveridge/loghorn/internal/svcconf"
	"github.com/jimbeveridge/loghorn/internal/web"
)

func main() {
	port := flag.Int("port", 8790, "TCP port on 127.0.0.1 (0 picks a free one)")
	spans := flag.String("spans", "", "a stored span file (JSON lines) to load")
	seed := flag.Int("seed", 0, "store this many synthetic log lines at start")
	rate := flag.Int("rate", 0, "store this many synthetic log lines a second")
	flag.Parse()
	if flag.NArg() == 0 && *spans == "" && *seed <= 0 && *rate <= 0 {
		fmt.Fprintln(os.Stderr, "usage: demo [-port N] [-spans SPANFILE] [-seed N] [-rate N] FILE...")
		os.Exit(2)
	}
	st := store.NewWithInput(store.ModeHistorical, config.Default().Input)
	if err := store.Preload(st, flag.Args(), config.Default().Input); err != nil {
		fmt.Fprintln(os.Stderr, "demo:", err)
		os.Exit(1)
	}
	base, err := svcconf.BaseFromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "demo:", err)
		os.Exit(1)
	}
	if *spans != "" {
		if err := loadSpans(st, *spans); err != nil {
			fmt.Fprintln(os.Stderr, "demo:", err)
			os.Exit(1)
		}
	}
	lines := newSynth(st, config.Default().Input)
	if err := lines.seed(*seed); err != nil {
		fmt.Fprintln(os.Stderr, "demo:", err)
		os.Exit(1)
	}
	l, err := web.Listen(*port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "demo:", err)
		os.Exit(1)
	}
	srv := &http.Server{Handler: web.New(web.Options{Store: st, ConfigBase: base, Host: "demo",
		Logf: func(format string, a ...any) { fmt.Fprintf(os.Stderr, "demo: "+format+"\n", a...) }}), ReadHeaderTimeout: 10 * time.Second}
	fmt.Printf("loghorn demo: http://%s/ (%d records)\n", l.Addr(), info(st).Count)
	if *rate > 0 {
		go func() {
			if err := lines.run(*rate); err != nil {
				fmt.Fprintln(os.Stderr, "demo:", err)
				os.Exit(1)
			}
		}()
	}
	go func() {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt)
		<-ch
		srv.Close()
	}()
	if err := srv.Serve(l); err != nil && err != http.ErrServerClosed {
		fmt.Fprintln(os.Stderr, "demo:", err)
		os.Exit(1)
	}
}

// loadSpans adds each span line of path to st, as the OTLP receiver does.
func loadSpans(st *store.Store, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		if r, ok := record.NormalizeSpan(bytes.Clone(sc.Bytes())); ok {
			st.Add(r, time.Time{})
		}
	}
	return sc.Err()
}

func info(st *store.Store) store.Info {
	in, err := st.Info()
	if err != nil {
		log.Fatal(err)
	}
	return in
}
