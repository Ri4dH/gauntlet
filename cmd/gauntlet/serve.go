package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"gauntlet/internal/api"
	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
	"gauntlet/internal/report"
	"gauntlet/internal/sandbox"
	"gauntlet/internal/season"
	"gauntlet/web"
)

const serveUsage = `usage: gauntlet serve --replay <run_id> | --season <dir> [--config season.yaml] [--control respawn|static] [--seed N]
                      [--global gauntlet.yaml] [--data-dir DIR] [--listen ADDR] [--auth-token TOKEN] [--start]`

func serveCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	replay := fs.String("replay", "", "serve a finished run read-only")
	seasonDir := fs.String("season", "", "season directory: enables the Arena controls")
	configFile := fs.String("config", "season.yaml", "season config file, relative to --season")
	control := fs.String("control", "none", "control run for started seasons: respawn or static")
	seed := fs.Int64("seed", 0, "seed override for started seasons (0: the season's seed)")
	globalFile := fs.String("global", "gauntlet.yaml", "path to gauntlet.yaml")
	dataDir := fs.String("data-dir", "", "data directory (default: data_dir from gauntlet.yaml)")
	listen := fs.String("listen", "", "listen address (default: api.listen from gauntlet.yaml)")
	token := fs.String("auth-token", "", "bearer token required on every request (default: $api.auth_token_env)")
	start := fs.Bool("start", false, "start the season immediately")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if (*replay == "") == (*seasonDir == "") {
		fmt.Fprintln(stderr, serveUsage)
		return 2
	}
	g, err := config.LoadGlobal(*globalFile)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	data := *dataDir
	if data == "" {
		data = g.DataDir
	}
	if data, err = expandHome(data); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	addr := *listen
	if addr == "" {
		addr = g.API.Listen
	}
	tok := *token
	if tok == "" && g.API.AuthTokenEnv != "" {
		tok = os.Getenv(g.API.AuthTokenEnv)
	}
	if !loopback(addr) && tok == "" {
		fmt.Fprintf(stderr, "listening on %s needs an auth token (--auth-token or api.auth_token_env)\n", addr)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	scratch, err := os.MkdirTemp("", "gauntlet-serve-")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer os.RemoveAll(scratch)
	git, err := gitx.New(gitx.Options{ExcludesFile: filepath.Join(scratch, "git-excludes")})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	var srv *api.Server
	opts := api.Options{AuthToken: tok, Families: g.ModelFamilies, Colors: familyColors(g), Static: web.Handler(),
		Exporter: report.StoreExporter{Store: func() events.Store { return sourceStore(srv) }}}
	var ctl *season.Controller
	if *replay != "" {
		srv = api.New(opts)
		src, closeSrc, err := season.ReplaySource(ctx, git, data, *replay)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		defer closeSrc()
		srv.SetSource(src)
	} else {
		docker, err := sandbox.NewDocker(ctx)
		if err != nil {
			fmt.Fprintln(stderr, "running a season needs Docker:", err)
			return 1
		}
		defer docker.Close()
		abs, err := filepath.Abs(*seasonDir)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		file, err := sandbox.SafeJoin(abs, *configFile)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		runOpts := season.RunOptions{Global: g, SeasonFile: file, Seed: *seed, HasSeed: *seed != 0, Control: *control,
			DataDir: data, Docker: docker, Git: git, Log: stderr}
		var arena api.Arena
		opts.Arena = arenaProxy{&arena}
		srv = api.New(opts)
		if ctl, err = season.NewController(runOpts, srv); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		arena = ctl
		if *start {
			if err := ctl.Start(ctx); err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
		}
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	fmt.Fprintf(stdout, "serving on http://%s\n", ln.Addr())
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	if ctl != nil && (ctl.Status() == "running" || ctl.Status() == "paused") {
		_ = ctl.Stop()
		if d := ctl.Done(); d != nil {
			<-d
		}
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = hs.Shutdown(sctx)
	return 0
}

// sourceStore is the event store of the run the server shows (for exports).
func sourceStore(srv *api.Server) events.Store {
	if srv == nil {
		return nil
	}
	if src := srv.Source(); src != nil {
		return src.Store
	}
	return nil
}

// arenaProxy lets the server be built before the controller that needs it.
type arenaProxy struct{ a *api.Arena }

func (p arenaProxy) Start(ctx context.Context) error { return (*p.a).Start(ctx) }
func (p arenaProxy) Pause() error                    { return (*p.a).Pause() }
func (p arenaProxy) Resume() error                   { return (*p.a).Resume() }
func (p arenaProxy) Stop() error                     { return (*p.a).Stop() }
func (p arenaProxy) Status() string                  { return (*p.a).Status() }

// loopback reports whether addr binds only to a loopback interface.
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// familyColors merges the configured family colors over the defaults.
func familyColors(g config.Global) map[string]string {
	out := map[string]string{}
	for k, v := range config.DefaultFamilyColors {
		out[k] = v
	}
	for k, v := range g.FamilyColors {
		out[k] = v
	}
	return out
}
