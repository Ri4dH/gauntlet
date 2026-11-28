package tests

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"gauntlet/internal/api"
	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/gitx"
	"gauntlet/internal/proj"
	"gauntlet/internal/report"
	"gauntlet/internal/season"
)

func runShortSeason(t *testing.T, ctx context.Context, dataDir, control string) season.Result {
	t.Helper()
	d := docker(t)
	src, _ := filepath.Abs(filepath.Join("..", "seasons", "season0"))
	dir := filepath.Join(t.TempDir(), "season0")
	copyDir(t, src, dir)
	cfg, _ := os.ReadFile(filepath.Join(dir, "season0.fake.yaml"))
	variant := setKey(setKey(string(cfg), "generations", "2"), "max_rounds_per_generation", "4")
	os.WriteFile(filepath.Join(dir, "variant.yaml"), []byte(variant), 0o644)
	git, err := gitx.New(gitx.Options{ExcludesFile: filepath.Join(t.TempDir(), "excludes")})
	if err != nil {
		t.Fatal(err)
	}
	g := config.DefaultGlobal()
	g.Sandbox.MaxParallel = 4
	res, err := season.Run(ctx, season.RunOptions{Global: g, SeasonFile: filepath.Join(dir, "variant.yaml"), Control: control,
		DataDir: dataDir, Docker: d, Git: git})
	if err != nil {
		t.Fatalf("season run (%s): %v", control, err)
	}
	return res
}

// TestReportAndExport is build step 14's acceptance: the report of a fake
// season (with a respawn control) has every file of docs/season0.md, and
// every export format produces a valid file.
func TestReportAndExport(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs two fake seasons in containers")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	data := t.TempDir()
	evo := runShortSeason(t, ctx, data, "none")
	ctl := runShortSeason(t, ctx, data, "respawn")

	var runs []*report.Run
	for _, id := range []string{evo.RunID, ctl.RunID} {
		r, err := report.LoadRun(ctx, data, id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Config == nil {
			t.Errorf("%s: season.json was not saved with the run", id)
		}
		runs = append(runs, r)
	}
	out := filepath.Join(t.TempDir(), "report")
	if err := report.Write(runs, out); err != nil {
		t.Fatal(err)
	}
	for _, name := range report.OutputFiles {
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Errorf("missing %s", name)
			continue
		}
		switch filepath.Ext(name) {
		case ".csv":
			rows, err := csv.NewReader(bytes.NewReader(b)).ReadAll()
			if err != nil || (name != "bugs.csv" && len(rows) < 2) {
				t.Errorf("%s: %d rows, %v", name, len(rows), err)
			}
		case ".json":
			var v map[string]any
			if err := json.Unmarshal(b, &v); err != nil || v[evo.RunID] == nil || v[ctl.RunID] == nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	gens, _ := os.ReadFile(filepath.Join(out, "generations.csv"))
	if n := strings.Count(string(gens), "\n"); n != 5 { // header + 2 runs × 2 generations
		t.Errorf("generations.csv has %d lines", n)
	}
	charts, _ := filepath.Glob(filepath.Join(out, "charts", "*.json"))
	if len(charts) < 8 {
		t.Errorf("%d chart files", len(charts))
	}
	md, _ := os.ReadFile(filepath.Join(out, "report.md"))
	for _, part := range []string{"## Setup", "- Economy: starting balance 20000 cr", "### evolution (1 run)", "### respawn (1 run)",
		"Last generation, evolution minus respawn", "## Verdict: ", "## Caveats", "## Best genome per arm", "````markdown",
		"## Highlights"} {
		if !strings.Contains(string(md), part) {
			t.Errorf("report.md lacks %q", part)
		}
	}

	// Every export format, through the API as the UI downloads it.
	store, err := events.OpenSQLite(filepath.Join(evo.Dir, "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	evs, _ := events.ReadAll(ctx, store, 1)
	state := proj.Build(evs)
	srv := api.New(api.Options{AllowedHosts: []string{"127.0.0.1"}, Exporter: report.StoreExporter{Store: func() events.Store { return store }}})
	srv.SetSource(&api.Source{RunID: evo.RunID, Store: store, State: state, Replay: true})
	hs := httptest.NewServer(srv)
	defer hs.Close()
	agent := state.Agents()[0]
	var want evolution.Genome
	json.Unmarshal(agent.Genome, &want)
	get := func(format string) (string, []byte) {
		resp, err := http.Get(hs.URL + "/api/genomes/" + agent.GenomeID + "/export?format=" + format)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("export %s: %d %s", format, resp.StatusCode, b)
		}
		return resp.Header.Get("Content-Disposition"), b
	}
	_, y := get("yaml")
	var got evolution.Genome
	if err := yaml.Unmarshal(y, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("yaml export does not round-trip: %v", err)
	}
	for _, f := range []string{"claude-md", "agents-md"} {
		disp, b := get(f)
		for _, part := range []string{"Exported by Gauntlet", "season: " + evo.RunID, "# Working style", "# Additional guidance", "# Recommended model"} {
			if !strings.Contains(string(b), part) {
				t.Errorf("%s (%s) lacks %q", f, disp, part)
			}
		}
		if strings.Contains(string(b), "tests/T") || strings.Contains(string(b), "reference") {
			t.Errorf("%s leaks fixture content", f)
		}
	}
	disp, z := get("skill")
	zr, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if err != nil || len(zr.File) != 1 || !strings.HasSuffix(zr.File[0].Name, "/SKILL.md") || !strings.Contains(disp, ".zip") {
		t.Fatalf("skill export: %v %s", err, disp)
	}
	rc, _ := zr.File[0].Open()
	skill, _ := io.ReadAll(rc)
	rc.Close()
	front, _, ok := strings.Cut(strings.TrimPrefix(string(skill), "---\n"), "\n---\n")
	var meta struct{ Name, Description string }
	if !ok || yaml.Unmarshal([]byte(front), &meta) != nil || meta.Name != strings.Split(zr.File[0].Name, "/")[0] ||
		meta.Description != "Working style evolved by Gauntlet for season0" {
		t.Errorf("skill frontmatter: %+v\n%s", meta, skill)
	}
}
