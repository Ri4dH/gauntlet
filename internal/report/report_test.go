package report

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
)

// fakeRun builds a run from per-generation (cost per merged, escaped per merged).
func fakeRun(t *testing.T, id string, gens [][2]float64) *Run {
	t.Helper()
	ctx := context.Background()
	store := events.NewMemStore()
	w := events.NewWriter(store, events.Meta{SeasonID: id})
	rec := func(gen int, p events.Payload) {
		t.Helper()
		w.SetMeta(events.Meta{SeasonID: id, Generation: gen})
		if err := w.Record(ctx, events.ActorSystem, p); err != nil {
			t.Fatal(err)
		}
	}
	rec(0, events.SeasonStarted{SeasonID: id, Mode: "arena", Seed: 1, Control: "none", ConfigHash: "x"})
	g := evolution.DefaultGenome("claude-haiku-5-5")
	g.Traits.Planning, g.Traits.Context.SearchFirst, g.Traits.Context.MaxFileReads = "detailed", true, 12
	g.PromptAddendum = "Prefer small diffs."
	g.SubcontractPolicy.Enabled, g.SubcontractPolicy.MaxShare = true, 0.25
	g = g.WithID()
	raw, _ := json.Marshal(g)
	rec(1, events.AgentSpawned{AgentID: "a01", Name: "brisk-otter-g1", Slot: 1, GenomeID: g.ID, Genome: raw, ParentGenomeIDs: []string{}})
	for i, s := range gens {
		gen := i + 1
		rec(gen, events.GenerationStarted{Generation: gen, BaseCommit: "b", TicketIDs: []string{"T1", "T2"}})
		rec(gen, events.GenerationEnded{Generation: gen, Stats: events.GenerationStats{CostPerMergedTicket: s[0],
			EscapedBugsPerMergedTicket: s[1], Completion: 0.5, PopulationComposition: map[string]int{"claude-haiku-5-5": 1},
			AgentFitness: map[string]int64{"a01": int64(100 * gen)}}})
	}
	r, err := FromStore(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestVerdictRules(t *testing.T) {
	evo := func(seed string, a, b [2]float64) *Run {
		return fakeRun(t, "s0-s"+seed+"-evolution-001", [][2]float64{a, b})
	}
	ctl := func(seed string, last [2]float64) *Run {
		return fakeRun(t, "s0-s"+seed+"-respawn-001", [][2]float64{{1000, 0.5}, last})
	}
	better := []*Run{evo("1", [2]float64{1000, 0.5}, [2]float64{400, 0.1}), evo("2", [2]float64{1000, 0.5}, [2]float64{500, 0.2}),
		evo("3", [2]float64{1000, 0.5}, [2]float64{1200, 0.6})}
	controls := []*Run{ctl("1", [2]float64{900, 0.4}), ctl("2", [2]float64{900, 0.4}), ctl("3", [2]float64{900, 0.4})}
	if v := verdict(better, controls); v.Word != "improved" {
		t.Errorf("2 of 3 seeds and the mean better: %s %v", v.Word, v.Holds)
	}
	if v := verdict(better, nil); v.Word != "mixed" || v.Holds[2] || v.Holds[3] {
		t.Errorf("without a control: %s %v", v.Word, v.Holds)
	}
	worse := []*Run{evo("1", [2]float64{500, 0.1}, [2]float64{900, 0.3})}
	if v := verdict(worse, []*Run{ctl("1", [2]float64{800, 0.2})}); v.Word != "no improvement" {
		t.Errorf("worse everywhere: %s %v", v.Word, v.Holds)
	}
	onlyOne := []*Run{evo("1", [2]float64{1000, 0.5}, [2]float64{100, 0.1}), evo("2", [2]float64{1000, 0.5}, [2]float64{1100, 0.6}),
		evo("3", [2]float64{1000, 0.5}, [2]float64{1100, 0.6})}
	if v := verdict(onlyOne, controls); v.Holds[0] {
		t.Errorf("one seed of three must not be enough even if the mean improves: %v", v.Holds)
	}
}

func TestExportFormats(t *testing.T) {
	r := fakeRun(t, "season0-s1-evolution-001", [][2]float64{{1000, 0.5}, {400, 0.1}})
	genomeID := r.State.Agents()[0].GenomeID
	want, _ := r.Genome(genomeID)

	files, err := Export(r, genomeID, "yaml")
	if err != nil {
		t.Fatal(err)
	}
	var got evolution.Genome
	if err := yaml.Unmarshal(files[0].Data, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("yaml does not round-trip: %v\n%s", err, files[0].Data)
	}
	if !strings.HasPrefix(string(files[0].Data), "# Exported by Gauntlet\n# season: season0-s1-evolution-001\n# generation: 2\n# fitness rank: 1 of 1\n") {
		t.Errorf("yaml provenance:\n%s", files[0].Data)
	}
	for _, f := range []string{"claude-md", "agents-md"} {
		files, err := Export(r, genomeID, f)
		if err != nil {
			t.Fatal(err)
		}
		md := string(files[0].Data)
		for _, part := range []string{"<!--\nExported by Gauntlet\n", "held-out pass rate: not evaluated", "parents: none (seed genome)",
			"# Working style\n", "- Search before reading files; read at most 12 files per task.", "plan of at most 10 steps",
			"# Additional guidance\n\nPrefer small diffs.", "# Recommended model\n\nclaude-haiku-5-5", "25% of the task's budget"} {
			if !strings.Contains(md, part) {
				t.Errorf("%s lacks %q:\n%s", f, part, md)
			}
		}
	}
	files, err = Export(r, genomeID, "skill")
	if err != nil {
		t.Fatal(err)
	}
	dir, file, _ := strings.Cut(files[0].Path, "/")
	body := string(files[0].Data)
	front, rest, ok := strings.Cut(strings.TrimPrefix(body, "---\n"), "\n---\n")
	var meta struct{ Name, Description string }
	if !strings.HasPrefix(body, "---\n") || !ok || yaml.Unmarshal([]byte(front), &meta) != nil {
		t.Fatalf("skill frontmatter:\n%s", body)
	}
	if file != "SKILL.md" || meta.Name != dir || meta.Description != "Working style evolved by Gauntlet for season0" ||
		!strings.Contains(rest, "# Working style") || len(meta.Name) > 64 {
		t.Errorf("skill %s: %+v", files[0].Path, meta)
	}
	name, ct, zipped, err := Bundle(files)
	if err != nil || ct != "application/zip" || name != dir+".zip" {
		t.Fatalf("bundle: %s %s %v", name, ct, err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil || len(zr.File) != 1 || zr.File[0].Name != dir+"/SKILL.md" {
		t.Errorf("zip: %v", err)
	}
	if _, err := Export(r, "g_missing", "yaml"); err == nil {
		t.Error("unknown genome exported")
	}
	if _, err := Export(r, genomeID, "pdf"); err == nil {
		t.Error("unknown format exported")
	}
}

func TestWriteProducesEveryFile(t *testing.T) {
	runs := []*Run{fakeRun(t, "season0-s1-evolution-001", [][2]float64{{1000, 0.5}, {400, 0.1}}),
		fakeRun(t, "season0-s1-respawn-001", [][2]float64{{1000, 0.5}, {900, 0.4}})}
	out := t.TempDir()
	if err := Write(runs, out); err != nil {
		t.Fatal(err)
	}
	CheckReportDir(t, out, []string{"evolution", "respawn"})
}

// CheckReportDir checks that every file of docs/season0.md is there and valid.
func CheckReportDir(t *testing.T, out string, arms []string) {
	t.Helper()
	for _, name := range OutputFiles {
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Errorf("missing %s", name)
			continue
		}
		switch filepath.Ext(name) {
		case ".csv":
			rows, err := csv.NewReader(bytes.NewReader(b)).ReadAll()
			if err != nil || len(rows) == 0 {
				t.Errorf("%s: %v", name, err)
			} else if name != "bugs.csv" && len(rows) < 2 {
				t.Errorf("%s has no rows", name)
			}
		case ".json":
			var v map[string]any
			if err := json.Unmarshal(b, &v); err != nil || len(v) == 0 {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	charts, _ := filepath.Glob(filepath.Join(out, "charts", "*.json"))
	if len(charts) < 8 {
		t.Errorf("%d chart files", len(charts))
	}
	for _, c := range charts {
		var v struct {
			Metric string
			Series []any
		}
		if b, _ := os.ReadFile(c); json.Unmarshal(b, &v) != nil || v.Metric == "" || len(v.Series) == 0 {
			t.Errorf("chart %s is not a series file", c)
		}
	}
	md, _ := os.ReadFile(filepath.Join(out, "report.md"))
	for _, part := range []string{"## Setup", "## Results by arm", "## Evolution vs control", "## Verdict: ", "## Caveats",
		"## Best genome per arm", "## Highlights", "### Biggest escaped bugs", "### Verified bug claims", "### Most profitable subcontract"} {
		if !strings.Contains(string(md), part) {
			t.Errorf("report.md lacks %q", part)
		}
	}
	for _, arm := range arms {
		if !strings.Contains(string(md), "### "+arm) {
			t.Errorf("report.md lacks the %s arm", arm)
		}
	}
}
