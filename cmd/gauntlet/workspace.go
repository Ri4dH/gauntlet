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
	"time"

	"gauntlet/internal/api"
	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
	"gauntlet/internal/proj"
	"gauntlet/internal/report"
	"gauntlet/internal/sandbox"
	"gauntlet/internal/workspace"
	"gauntlet/web"
)

const workspaceUsage = `usage: gauntlet workspace serve --config workspace.yaml [--global gauntlet.yaml] [--data-dir DIR]
                                [--listen ADDR] [--auth-token TOKEN]`

func workspaceCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "serve" {
		fmt.Fprintln(stderr, workspaceUsage)
		return 2
	}
	fs := flag.NewFlagSet("workspace serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgFile := fs.String("config", "", "path to workspace.yaml")
	globalFile := fs.String("global", "gauntlet.yaml", "path to gauntlet.yaml")
	dataDir := fs.String("data-dir", "", "data directory (default: data_dir from gauntlet.yaml)")
	listen := fs.String("listen", "", "listen address (default: api.listen from gauntlet.yaml)")
	token := fs.String("auth-token", "", "bearer token required on every request (default: $api.auth_token_env)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *cfgFile == "" {
		fmt.Fprintln(stderr, workspaceUsage)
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
	docker, err := sandbox.NewDocker(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "Workspace mode needs Docker:", err)
		return 1
	}
	defer docker.Close()
	scratch, err := os.MkdirTemp("", "gauntlet-workspace-")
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
	r, err := workspace.New(ctx, workspace.Options{Global: g, ConfigFile: *cfgFile, DataDir: data, Docker: docker, Git: git, Log: stderr})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer r.Close()
	state := proj.New()
	go proj.Follow(ctx, r.Store(), state)
	var srv *api.Server
	srv = api.New(api.Options{AuthToken: tok, Families: g.ModelFamilies, Colors: familyColors(g), Workspace: r,
		Banner: r.Banner, Static: web.Handler(), Exporter: report.StoreExporter{Store: func() events.Store { return sourceStore(srv) }}})
	srv.SetSource(&api.Source{RunID: r.ID(), Store: r.Store(), State: state, Repo: r.Repo(), RunDir: r.Dir(),
		CapUSD: r.CapUSD(), Arm: "workspace", Season: r.ID()})

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	fmt.Fprintf(stdout, "workspace %s: serving on http://%s\n", r.ID(), ln.Addr())
	go func() {
		if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(stderr, err)
			stop()
		}
	}()
	reason, err := r.Run(ctx)
	fmt.Fprintf(stderr, "workspace %s ended: %s\n", r.ID(), reason)
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = hs.Shutdown(sctx)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
