package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gauntlet/internal/config"
	"gauntlet/internal/gitx"
	"gauntlet/internal/sandbox"
	"gauntlet/internal/season"
)

func seasonRun(args []string, stdout, stderr io.Writer) int {
	usage := "usage: gauntlet season run <dir> [--config season.yaml] [--global gauntlet.yaml] [--seed N | --seeds 1,2,3] [--control respawn|static] [--data-dir DIR]"
	fs := flag.NewFlagSet("season run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configFile := fs.String("config", "season.yaml", "season config file, relative to <dir>")
	globalFile := fs.String("global", "gauntlet.yaml", "path to gauntlet.yaml")
	seedFlag := fs.String("seed", "", "seed (default: the season's seed)")
	seedsFlag := fs.String("seeds", "", "comma-separated seeds: one season per seed, one after another")
	control := fs.String("control", "none", "control run: respawn or static")
	dataDir := fs.String("data-dir", "", "data directory (default: data_dir from gauntlet.yaml)")
	dir, rest := splitDir(args)
	if err := fs.Parse(rest); err != nil {
		return 2
	}
	if dir == "" && fs.NArg() == 1 {
		dir = fs.Arg(0)
	}
	if dir == "" || (*seedFlag != "" && *seedsFlag != "") {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	var seeds []int64
	for _, s := range strings.Split(strings.Trim(*seedFlag+*seedsFlag, ","), ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			fmt.Fprintf(stderr, "invalid seed %q\n", s)
			return 2
		}
		seeds = append(seeds, n)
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
	absDir, err := filepath.Abs(dir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	seasonFile, err := sandbox.SafeJoin(absDir, *configFile)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	docker, err := sandbox.NewDocker(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "gauntlet season run needs Docker:", err)
		return 1
	}
	defer docker.Close()
	scratch, err := os.MkdirTemp("", "gauntlet-run-")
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
	if len(seeds) == 0 {
		seeds = []int64{0}
	}
	code := 0
	for _, seed := range seeds {
		start := time.Now()
		res, err := season.Run(ctx, season.RunOptions{Global: g, SeasonFile: seasonFile, Seed: seed, HasSeed: *seedFlag != "" || *seedsFlag != "",
			Control: *control, DataDir: data, Docker: docker, Git: git, Log: stderr})
		if err != nil {
			fmt.Fprintf(stderr, "season run %s failed: %v\n", res.RunID, err)
			return 1
		}
		fmt.Fprintf(stderr, "%s: %s after %d generations (%s), event hash %s\n", res.RunID, res.Reason, res.Generations,
			time.Since(start).Round(time.Second), res.Hash)
		fmt.Fprintln(stdout, res.RunID)
		if res.Reason == "stopped" {
			code = 1
			break
		}
	}
	return code
}

// expandHome expands a leading ~/ to the user's home directory.
func expandHome(p string) (string, error) {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return filepath.Abs(p)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, strings.TrimPrefix(p, "~")), nil
}
