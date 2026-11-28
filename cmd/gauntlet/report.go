package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gauntlet/internal/config"
	"gauntlet/internal/report"
	"gauntlet/internal/sandbox"
)

const reportUsage = `usage: gauntlet report <run_id>... [--compare <run_id>...] --out DIR [--global gauntlet.yaml] [--data-dir DIR]`

// splitList collects run IDs from repeated flags and comma lists.
type splitList []string

func (s *splitList) String() string { return strings.Join(*s, ",") }
func (s *splitList) Set(v string) error {
	for _, x := range strings.Split(v, ",") {
		if x = strings.TrimSpace(x); x != "" {
			*s = append(*s, x)
		}
	}
	return nil
}

func dataDirFrom(globalFile, flagValue string) (string, error) {
	data := flagValue
	if data == "" {
		g, err := config.LoadGlobal(globalFile)
		if err != nil {
			return "", err
		}
		data = g.DataDir
	}
	return expandHome(data)
}

func reportCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var compare splitList
	fs.Var(&compare, "compare", "control run IDs (repeatable or comma-separated)")
	out := fs.String("out", "", "output directory")
	globalFile := fs.String("global", "gauntlet.yaml", "path to gauntlet.yaml")
	dataDir := fs.String("data-dir", "", "data directory (default: data_dir from gauntlet.yaml)")
	// Run IDs come before the flags or after them.
	var ids []string
	rest := args
	for len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		ids, rest = append(ids, rest[0]), rest[1:]
	}
	if err := fs.Parse(rest); err != nil {
		return 2
	}
	ids = append(ids, fs.Args()...)
	if len(ids) == 0 || *out == "" {
		fmt.Fprintln(stderr, reportUsage)
		return 2
	}
	data, err := dataDirFrom(*globalFile, *dataDir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	ctx := context.Background()
	var runs []*report.Run
	for _, id := range append(ids, compare...) {
		r, err := report.LoadRun(ctx, data, id)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		runs = append(runs, r)
	}
	if err := report.Write(runs, *out); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote the report for %d runs to %s\n", len(runs), *out)
	return 0
}

const exportUsage = `usage: gauntlet export --genome <id> --format yaml|claude-md|agents-md|skill [--out PATH] [--run <run_id>]
                       [--global gauntlet.yaml] [--data-dir DIR]`

func exportCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	genome := fs.String("genome", "", "genome ID")
	format := fs.String("format", "", "yaml, claude-md, agents-md or skill")
	out := fs.String("out", ".", "a directory, or a file path for yaml/claude-md/agents-md")
	runID := fs.String("run", "", "the run to export from (default: the newest run that has the genome)")
	globalFile := fs.String("global", "gauntlet.yaml", "path to gauntlet.yaml")
	dataDir := fs.String("data-dir", "", "data directory (default: data_dir from gauntlet.yaml)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *genome == "" || *format == "" {
		fmt.Fprintln(stderr, exportUsage)
		return 2
	}
	data, err := dataDirFrom(*globalFile, *dataDir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	ctx := context.Background()
	ids := []string{*runID}
	if *runID == "" {
		entries, err := os.ReadDir(filepath.Join(data, "runs"))
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		ids = nil
		for _, e := range entries {
			if e.IsDir() {
				ids = append(ids, e.Name())
			}
		}
		sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	}
	for _, id := range ids {
		r, err := report.LoadRun(ctx, data, id)
		if err != nil {
			continue
		}
		files, err := report.Export(r, *genome, *format)
		if err != nil {
			if *runID != "" || !strings.Contains(err.Error(), "unknown genome") {
				fmt.Fprintln(stderr, err)
				return 1
			}
			continue
		}
		written, err := writeExport(files, *out)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "exported %s from %s to %s\n", *genome, id, strings.Join(written, ", "))
		return 0
	}
	fmt.Fprintf(stderr, "genome %s not found in %s\n", *genome, filepath.Join(data, "runs"))
	return 1
}

// writeExport writes the files under out (a directory), or to out itself
// when it names a file and the export is a single file.
func writeExport(files []report.File, out string) ([]string, error) {
	var written []string
	if ext := filepath.Ext(out); ext != "" && len(files) == 1 && !strings.Contains(files[0].Path, "/") {
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return nil, err
		}
		return []string{out}, os.WriteFile(out, files[0].Data, 0o644)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	for _, f := range files {
		p, err := sandbox.SafeJoin(out, f.Path)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, f.Data, 0o644); err != nil {
			return nil, err
		}
		written = append(written, p)
	}
	return written, nil
}
