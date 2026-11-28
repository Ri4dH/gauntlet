package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"gauntlet/internal/gitx"
	"gauntlet/internal/sandbox"
	"gauntlet/internal/season"
)

func seasonCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: gauntlet season validate|run <dir> [flags]")
		return 2
	}
	switch args[0] {
	case "validate":
		return seasonValidate(args[1:], stdout, stderr)
	case "run":
		return seasonRun(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "gauntlet season %s: not implemented yet\n", args[0])
		return 1
	}
}

// splitDir takes a leading positional directory so flags may follow it.
func splitDir(args []string) (string, []string) {
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		return args[0], args[1:]
	}
	return "", args
}

func seasonValidate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("season validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configFile := fs.String("config", "season.yaml", "season config file, relative to <dir>")
	keep := fs.Bool("keep", false, "keep the scratch directory")
	parallel := fs.Int("parallel", 4, "judge containers to run at once")
	// Allow flags after the positional directory.
	var dir string
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		dir, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if dir == "" && fs.NArg() == 1 {
		dir = fs.Arg(0)
	}
	if dir == "" {
		fmt.Fprintln(stderr, "usage: gauntlet season validate <dir> [--config season.yaml]")
		return 2
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	scratch, err := os.MkdirTemp("", "gauntlet-validate-")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if *keep {
		fmt.Fprintln(stdout, "scratch directory:", scratch)
	} else {
		defer os.RemoveAll(scratch)
	}
	docker, err := sandbox.NewDocker(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "gauntlet season validate needs Docker:", err)
		return 1
	}
	defer docker.Close()
	git, err := gitx.New(gitx.Options{ExcludesFile: filepath.Join(scratch, "git-excludes")})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	fmt.Fprintf(stdout, "Validating %s\n", abs)
	start := time.Now()
	report, err := season.Validate(ctx, abs, *configFile, season.ValidateOptions{
		Docker: docker, Git: git, ScratchDir: scratch, Log: stdout, Timeout: 5 * time.Minute, Parallel: *parallel,
		Limits: sandbox.Limits{CPUs: 2, Memory: 1 << 30, PidsLimit: 256},
	})
	fmt.Fprintln(stdout)
	report.Write(stdout)
	fmt.Fprintf(stdout, "(%s)\n", time.Since(start).Round(time.Second))
	if err != nil {
		fmt.Fprintln(stderr, "validation aborted:", err)
		return 1
	}
	if !report.OK() {
		return 1
	}
	return 0
}
