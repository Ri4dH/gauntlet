package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fakeSeason = `
name: season0
mode: arena
image: { dockerfile: Dockerfile }
install_command: null
visible_test_command: "pytest -q"
seed: 7
budget: { max_usd: 1000.00, attempt_max_usd: 0.50 }
economy:
  starting_balance: 30000
  reliability_prior: { alpha: 3 }
evolution:
  generations: 2
  mutator_model: fake-good
  model_pool: [fake-good, fake-sloppy, fake-bad]
population:
  size: 4
  seeds:
    - { model: fake-good }
    - { model: fake-sloppy, traits: { planning: detailed, context: { max_file_reads: 20 } } }
prices:
  fake-good:   { usd_per_mtok: { input: 1, output: 1 } }
  fake-sloppy: { usd_per_mtok: { input: 1, output: 1 } }
  fake-bad:    { usd_per_mtok: { input: 1, output: 1 } }
`

func TestExampleGlobalParses(t *testing.T) {
	g, err := LoadGlobal(filepath.Join("..", "..", "config", "gauntlet.example.yaml"))
	if err != nil {
		t.Fatalf("example gauntlet.yaml: %v", err)
	}
	if g.Sandbox.Memory != 1<<30 || g.Sandbox.AttemptTimeout.Std() != 15*time.Minute {
		t.Errorf("sandbox not parsed: %+v", g.Sandbox)
	}
	if p, ok := g.ProviderFor("claude-haiku-5-5"); !ok || p.Kind != KindAnthropic {
		t.Errorf("ProviderFor haiku = %+v, %v", p, ok)
	}
	if g.FamilyColor(g.Family("claude-haiku-5-5")) != DefaultFamilyColors["anthropic"] {
		t.Error("default family color not applied")
	}
}

func TestSeasonDefaultsSurvivePartialSections(t *testing.T) {
	s, err := ParseSeason([]byte(fakeSeason), "season.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if s.Economy.StartingBalance != 30000 {
		t.Errorf("starting_balance = %d", s.Economy.StartingBalance)
	}
	if s.Economy.BaseRate != 4000 || s.Economy.DepositRatio != 0.20 {
		t.Errorf("economy defaults lost: %+v", s.Economy)
	}
	if s.Economy.ReliabilityPrior.Alpha != 3 || s.Economy.ReliabilityPrior.Beta != 2 {
		t.Errorf("nested default lost: %+v", s.Economy.ReliabilityPrior)
	}
	if s.Evolution.TournamentK != 3 || s.Evolution.Generations != 2 {
		t.Errorf("evolution = %+v", s.Evolution)
	}
	if s.InstallCommand != nil {
		t.Error("install_command: null should be nil")
	}
	if s.Judge.HiddenFeedback != "counts" || len(s.Judge.ForbiddenPatterns) == 0 {
		t.Errorf("judge defaults lost: %+v", s.Judge)
	}
	if got := *s.Population.Seeds[1].Traits.Context.MaxFileReads; got != 20 {
		t.Errorf("seed trait = %d", got)
	}
}

func TestSeasonRejectsUnknownKeys(t *testing.T) {
	_, err := ParseSeason([]byte(fakeSeason+"\nbogus_key: 1\n"), "season.yaml")
	if err == nil || !strings.Contains(err.Error(), "bogus_key") {
		t.Fatalf("want unknown-key error, got %v", err)
	}
	nested := strings.Replace(fakeSeason, "starting_balance: 30000", "starting_balance: 30000\n  startng_balance: 1", 1)
	if _, err := ParseSeason([]byte(nested), "season.yaml"); err == nil {
		t.Fatal("want error for misspelled nested key")
	}
}

func TestSeasonValidationReportsAllProblems(t *testing.T) {
	bad := strings.NewReplacer(
		"mode: arena", "mode: workspace",
		"max_usd: 1000.00", "max_usd: 0",
		"size: 4", "size: 1",
		"model: fake-sloppy, traits: { planning: detailed", "model: fake-sloppy, traits: { planning: extreme",
		"project_dir", "project_dir",
	).Replace(fakeSeason) + "project_dir: ../outside\n"
	_, err := ParseSeason([]byte(bad), "season.yaml")
	if err == nil {
		t.Fatal("expected validation error")
	}
	for _, want := range []string{"mode", "budget.max_usd", "population.size", "traits.planning", "project_dir"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s:\n%v", want, err)
		}
	}
}

func TestCrossValidationRequiresPrices(t *testing.T) {
	g := DefaultGlobal()
	s, err := ParseSeason([]byte(fakeSeason), "season.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateSeason(g, s); err != nil {
		t.Fatalf("fake models with season prices should validate: %v", err)
	}
	delete(s.Prices, "fake-bad")
	if err := ValidateSeason(g, s); err == nil || !strings.Contains(err.Error(), "fake-bad") {
		t.Fatalf("want missing price error, got %v", err)
	}
	s.Evolution.ModelPool = append(s.Evolution.ModelPool, "claude-haiku-5-5")
	s.Prices["fake-bad"] = Price{}
	if err := ValidateSeason(g, s); err == nil || !strings.Contains(err.Error(), "not served") {
		t.Fatalf("want provider error, got %v", err)
	}
}

func TestGlobalRejectsKeysInConfig(t *testing.T) {
	yml := `
providers:
  - { name: anthropic, kind: anthropic, api_key_env: sk-ant-123, models: [m1] }
`
	_, err := ParseGlobal([]byte(yml), "gauntlet.yaml")
	if err == nil || !strings.Contains(err.Error(), "api_key_env") || !strings.Contains(err.Error(), "no price") {
		t.Fatalf("want api_key_env and price errors, got %v", err)
	}
}

func TestLoadSeasonRejectsEscapingDockerfile(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "project")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "season.yaml")
	if err := os.WriteFile(path, []byte(fakeSeason), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSeason(path); err == nil {
		t.Fatal("want error: project_dir symlink escapes the season dir")
	}
}

func TestWorkspaceValidation(t *testing.T) {
	yml := `
repo: /tmp/repo
image: { tag: "img:latest" }
test_command: "pytest -q --junitxml=/out/report.xml"
budget: { max_usd: 10, per_request_max_usd: 1 }
ticket_writer_model: fake-good
evolution: { mutator_model: fake-good, model_pool: [fake-good] }
population: { size: 3, seeds: [ { model: fake-good } ] }
`
	w, err := ParseWorkspace([]byte(yml), "workspace.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !w.RequireUserApproval || w.IntegrationBranch != "gauntlet/integration" {
		t.Errorf("defaults lost: %+v", w)
	}
	bad := strings.Replace(yml, "/out/report.xml", "/tmp/r.xml", 1)
	if _, err := ParseWorkspace([]byte(bad), "workspace.yaml"); err == nil {
		t.Fatal("want error: test_command must write /out/report.xml")
	}
	if validBranch("feat..x") || validBranch("-x") || !validBranch("gauntlet/T01") {
		t.Error("validBranch rules wrong")
	}
}

func TestParseByteSize(t *testing.T) {
	cases := map[string]int64{"1024": 1024, "2k": 2048, "512m": 512 << 20, "2G": 2 << 30}
	for in, want := range cases {
		if got, err := ParseByteSize(in); err != nil || got != want {
			t.Errorf("ParseByteSize(%q) = %d, %v", in, got, err)
		}
	}
	if _, err := ParseByteSize("-1m"); err == nil {
		t.Error("negative size accepted")
	}
}
