package tests

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
	"gauntlet/internal/ledger"
	"gauntlet/internal/season"
)

// runFakeSeason copies seasons/season0 into a scratch directory (so a
// variant config can sit next to it), applies edit to season0.fake.yaml and
// runs the season once.
func runFakeSeason(t *testing.T, ctx context.Context, dataDir string, edit func(string) string) (season.Result, events.Store) {
	t.Helper()
	d := docker(t)
	src, _ := filepath.Abs(filepath.Join("..", "seasons", "season0"))
	dir := filepath.Join(t.TempDir(), "season0")
	copyDir(t, src, dir)
	cfg, err := os.ReadFile(filepath.Join(dir, "season0.fake.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "variant.yaml"), []byte(edit(string(cfg))), 0o644); err != nil {
		t.Fatal(err)
	}
	git, err := gitx.New(gitx.Options{ExcludesFile: filepath.Join(t.TempDir(), "excludes")})
	if err != nil {
		t.Fatal(err)
	}
	g := config.DefaultGlobal()
	g.Sandbox.MaxParallel = 4
	res, err := season.Run(ctx, season.RunOptions{Global: g, SeasonFile: filepath.Join(dir, "variant.yaml"),
		DataDir: dataDir, Docker: d, Git: git})
	if err != nil {
		t.Fatalf("season run %s: %v", res.RunID, err)
	}
	store, err := events.OpenSQLite(filepath.Join(res.Dir, "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return res, store
}

func setKey(cfg, key, value string) string {
	re := regexp.MustCompile(`(?m)^(\s*` + regexp.QuoteMeta(key) + `:).*$`)
	return re.ReplaceAllString(cfg, "${1} "+value)
}

// checkSeasonLog checks the invariants every finished season must hold.
func checkSeasonLog(t *testing.T, ctx context.Context, store events.Store, generations int) map[string]int {
	t.Helper()
	evs, err := events.ReadAll(ctx, store, 1)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, e := range evs {
		counts[e.Type]++
	}
	bal, err := ledger.Replay(evs)
	if err != nil {
		t.Fatalf("the ledger does not replay: %v", err)
	}
	if bal.Total()+bal.Balance(ledger.Mint) != 0 {
		t.Error("ledger invariant broken")
	}
	if counts["SeasonStarted"] != 1 || counts["SeasonEnded"] != 1 || counts["GenerationStarted"] != generations ||
		counts["GenerationEnded"] != generations || counts["MergeSucceeded"] == 0 || counts["HeldoutResult"] == 0 {
		t.Errorf("event counts = %v", counts)
	}
	return counts
}

// TestSeasonRunIsDeterministic runs a short fake season (two generations of
// four rounds, so selection, breeding and the mutator all run) twice with
// the same seed: the event-log hashes must be identical.
func TestSeasonRunIsDeterministic(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs two fake seasons in containers")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	edit := func(cfg string) string {
		cfg = setKey(cfg, "generations", "2")
		return setKey(cfg, "max_rounds_per_generation", "4")
	}
	data := t.TempDir()
	a, sa := runFakeSeason(t, ctx, data, edit)
	b, sb := runFakeSeason(t, ctx, data, edit)
	if a.RunID == b.RunID || a.Reason != "completed" || b.Reason != "completed" {
		t.Fatalf("runs %+v and %+v", a, b)
	}
	if a.Hash == "" || a.Hash != b.Hash {
		t.Fatalf("event-log hashes differ: %s vs %s", a.Hash, b.Hash)
	}
	counts := checkSeasonLog(t, ctx, sa, 2)
	checkSeasonLog(t, ctx, sb, 2)
	// Selection after generation 1: two bottom-ranked agents are replaced by
	// bred children (plus the mutated seed that filled slot 8 at the start).
	if counts["AgentEliminated"] < 2 || counts["GenomeBred"] < 3 || counts["AgentSpawned"] < 10 {
		t.Errorf("selection and breeding did not run: %v", counts)
	}
}

// TestFullFakeSeasonIsDeterministic is the acceptance test for build step 9:
// the full fake Season 0 (seasons/season0/season0.fake.yaml) runs twice with
// the same seed and produces identical event-log hashes. It takes a long
// time, so it only runs with GAUNTLET_FULL_SEASON=1.
func TestFullFakeSeasonIsDeterministic(t *testing.T) {
	if os.Getenv("GAUNTLET_FULL_SEASON") != "1" {
		t.Skip("set GAUNTLET_FULL_SEASON=1 to run the full fake season twice")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Hour)
	defer cancel()
	same := func(cfg string) string { return cfg }
	data := t.TempDir()
	a, sa := runFakeSeason(t, ctx, data, same)
	b, _ := runFakeSeason(t, ctx, data, same)
	if a.Hash == "" || a.Hash != b.Hash {
		t.Fatalf("event-log hashes differ: %s vs %s", a.Hash, b.Hash)
	}
	checkSeasonLog(t, ctx, sa, a.Generations)
}
