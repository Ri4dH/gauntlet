package tests

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/gitx"
	"gauntlet/internal/ledger"
	"gauntlet/internal/llm"
	"gauntlet/internal/meter"
	"gauntlet/internal/runtime"
	"gauntlet/internal/runtime/builtin"
)

// toyFixture serves the toy project's reference patch to the fake provider.
type toyFixture struct{}

func (toyFixture) Patch(ticketID string, sloppy bool) (string, bool) {
	if sloppy || ticketID != "T01" {
		return "", false
	}
	b, err := os.ReadFile(filepath.Join("testdata", "toy", "T01.patch"))
	return string(b), err == nil
}

type worktreeWS struct{ wt *gitx.Worktree }

func (w worktreeWS) Root() string                             { return w.wt.Path }
func (w worktreeWS) Diff(ctx context.Context) (string, error) { return w.wt.Diff(ctx) }

// TestE2EBuiltinFakeGoodFixesToyRepo is the acceptance test for build step 3:
// with the fake provider and a toy repo, the builtin runtime (tools running in
// a real container) makes the correct edit and submits.
func TestE2EBuiltinFakeGoodFixesToyRepo(t *testing.T) {
	first := runToyAttempt(t)
	second := runToyAttempt(t)
	if first != second {
		t.Fatalf("event-log hashes differ between identical runs: %s vs %s", first, second)
	}
}

// runToyAttempt runs one fake-good attempt end to end and returns the
// event-log hash.
func runToyAttempt(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	git, err := gitx.New(gitx.Options{ExcludesFile: filepath.Join(t.TempDir(), "excludes")})
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	repo, base, err := git.InitFromDir(ctx, filepath.Join("testdata", "toy", "project"), filepath.Join(data, "repo"), "base")
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.CreateWorktree(ctx, filepath.Join(data, "worktrees", "att1"), "attempt/att1", "main")
	if err != nil {
		t.Fatal(err)
	}
	h := startAgent(t, wt.Path)

	store := events.NewMemStore()
	rec := events.NewWriter(store, events.Meta{SeasonID: "e2e", Generation: 1, Round: 1})
	l := ledger.New(rec)
	if err := l.Mint(ctx, ledger.AgentAccount("a1"), 20000, "gen1"); err != nil {
		t.Fatal(err)
	}
	prices, _ := meter.NewPriceTable(map[string]config.Price{"fake-good": {USDPerMTok: config.TokenPrices{Input: 1, Output: 1}}})
	m := meter.New(meter.Config{Prices: prices}, l, rec)
	m.SetBudget("att1", 5000)
	fake := llm.NewFake(1, toyFixture{})

	rt, err := builtin.New(builtin.Options{
		Clients: func(s runtime.AttemptSpec) llm.Client {
			return m.Client(fake, meter.Scope{Purpose: "attempt", AgentID: s.AgentID, AttemptID: s.AttemptID})
		},
		ProtectedGlobs: config.DefaultProtectedGlobs, TestCommandPatterns: []string{"pytest", "python -m pytest"},
		AgentTestCommand: "python -m pytest -q",
	})
	if err != nil {
		t.Fatal(err)
	}
	spec := runtime.AttemptSpec{
		AttemptID: "att1", AgentID: "a1", Genome: evolution.DefaultGenome("fake-good").WithID(),
		Ticket:    runtime.TicketView{ID: "T01", Title: "Fix add", Description: "add(a, b) must return the sum.", Difficulty: 1},
		Container: h, Workspace: worktreeWS{wt}, Budget: 5000,
	}
	sink := runtime.NewEventSink(rec, "att1", "a1", 0)
	res, err := rt.Run(ctx, spec, sink)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Submitted {
		t.Fatalf("not submitted: %+v", res)
	}

	head, err := wt.Commit(ctx, "attempt att1")
	if err != nil {
		t.Fatal(err)
	}
	diff, err := repo.Diff(ctx, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "-    return a - b") || !strings.Contains(diff, "+    return a + b") {
		t.Fatalf("wrong diff:\n%s", diff)
	}
	st, _ := repo.DiffStat(ctx, base, head)
	if len(st.Files) != 1 || st.Files[0] != "calc.py" {
		t.Fatalf("unexpected files changed (caches leaked?): %+v", st)
	}

	evs, _ := store.ReadFrom(ctx, 1, 0)
	counts := map[string]int{}
	var kinds []string
	for _, e := range evs {
		counts[e.Type]++
		if e.Type == "AttemptProgress" {
			p, _ := e.Decode()
			kinds = append(kinds, p.(*events.AttemptProgress).Kind)
		}
	}
	if got := strings.Join(kinds, ","); got != "plan,search,run,test,think,submit" {
		t.Errorf("progress kinds = %s", got)
	}
	if counts["TokensMetered"] != 6 || counts["BudgetRefused"] != 0 {
		t.Errorf("event counts = %v", counts)
	}
	if spent := m.BudgetSpent("att1"); spent <= 0 || l.Balance(ledger.AgentAccount("a1")) != 20000-spent {
		t.Errorf("tokens not charged: spent %d, balance %d", spent, l.Balance(ledger.AgentAccount("a1")))
	}
	hash, err := store.Hash(ctx, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	return hash
}
