// Command gauntlet is the Gauntlet orchestrator.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"gauntlet/internal/config"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, "gauntlet", version)
		return 0
	case "config":
		return configCmd(args[1:], stdout, stderr)
	case "help", "--help", "-h":
		usage(stdout)
		return 0
	case "season":
		return seasonCmd(args[1:], stdout, stderr)
	case "serve":
		return serveCmd(args[1:], stdout, stderr)
	case "workspace":
		return workspaceCmd(args[1:], stdout, stderr)
	case "report":
		return reportCmd(args[1:], stdout, stderr)
	case "export":
		return exportCmd(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "gauntlet: unknown command %q\n", args[0])
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage: gauntlet <command> [flags]

commands:
  version                        print the version
  config check --global FILE     validate gauntlet.yaml, and optionally
         [--season FILE | --workspace FILE] a season or workspace file against it
  season validate <dir>          validate a season fixture (needs Docker)
         [--config season.yaml]
  season run <dir>               run an Arena season (needs Docker); prints the run ID
         [--config season.yaml] [--global gauntlet.yaml] [--seed N | --seeds 1,2,3]
         [--control respawn|static] [--data-dir DIR]
  serve --replay <run_id>        serve the UI and API for a finished run
  serve --season <dir>           serve the API with Arena controls (needs Docker)
         [--config season.yaml] [--listen ADDR] [--auth-token TOKEN] [--start]
  workspace serve                run Workspace mode on your repository, with the UI (needs Docker)
         --config workspace.yaml [--global gauntlet.yaml] [--data-dir DIR] [--listen ADDR]
  report <run_id>...             write the report (CSV, JSON, report.md, charts/)
         [--compare <run_id>...] --out DIR [--data-dir DIR]
  export --genome <id>           export a genome: yaml, claude-md, agents-md or skill
         --format F [--out PATH] [--run <run_id>] [--data-dir DIR]
`)
}

func configCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "check" {
		fmt.Fprintln(stderr, "usage: gauntlet config check --global FILE [--season FILE | --workspace FILE]")
		return 2
	}
	fs := flag.NewFlagSet("config check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	global := fs.String("global", "gauntlet.yaml", "path to gauntlet.yaml")
	season := fs.String("season", "", "path to a season file")
	workspace := fs.String("workspace", "", "path to workspace.yaml")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *season != "" && *workspace != "" {
		fmt.Fprintln(stderr, "gauntlet config check: use --season or --workspace, not both")
		return 2
	}
	g, err := config.LoadGlobal(*global)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	switch {
	case *season != "":
		s, err := config.LoadSeason(*season)
		if err == nil {
			err = config.ValidateSeason(g, s)
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	case *workspace != "":
		w, err := config.LoadWorkspace(*workspace)
		if err == nil {
			err = config.ValidateWorkspace(g, w)
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	fmt.Fprintln(stdout, "config OK")
	return 0
}
