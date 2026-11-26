package tests

import (
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/gitx"
	"gauntlet/internal/judge"
	"gauntlet/internal/ledger"
	"gauntlet/internal/llm"
	"gauntlet/internal/market"
	"gauntlet/internal/meter"
	"gauntlet/internal/review"
	"gauntlet/internal/runtime"
	"gauntlet/internal/runtime/builtin"
)

// claimInjector makes the fake reviewer submit a given repro test.
type claimInjector struct {
	inner llm.Client
	test  *string
}

func (c claimInjector) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	if req.Meta[llm.MetaPurpose] == "review" && *c.test != "" {
		req.Meta[llm.MetaFakeClaimTest] = *c.test
	}
	return c.inner.Complete(ctx, req)
}

// withReference gives the judge a reference chain whose T01 patch is the
// correct add().
func withReference(t *testing.T) judgeOption {
	return func(o *judge.Options, repo *gitx.Repo, base string) {
		ctx := context.Background()
		wt, err := repo.CreateWorktree(ctx, filepath.Join(t.TempDir(), "ref"), "reference/T01", base)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(wt.Path, "calc.py"), []byte("def add(a, b):\n    return a + b\n"), 0o644)
		head, err := wt.Commit(ctx, "reference T01")
		if err != nil {
			t.Fatal(err)
		}
		patch, err := repo.Diff(ctx, base, head)
		if err != nil {
			t.Fatal(err)
		}
		o.Reference = judge.NewReferenceChain(repo, base, []string{"T01"}, func(string) (string, error) { return patch, nil })
	}
}

const (
	sloppyAdd  = "def add(a, b):\n    return a + b if a >= 0 else b - a\n"
	goodAdd    = "def add(a, b):\n    return a + b\n"
	validRepro = "from calc import add\n\n\ndef test_negative_numbers():\n    assert add(-2, -3) == -5\n"
	bogusRepro = "from calc import add\n\n\ndef test_wrong_expectation():\n    assert add(2, 2) == 5\n"
)

// TestReviewAcceptance is the acceptance test for build step 7: a fake
// reviewer's valid repro test is verified and paid, and an invalid one is
// rejected and charged the claim fee. Reviews run in real containers and
// claims are checked with real pytest against the reference implementation.
func TestReviewAcceptance(t *testing.T) {
	e := newJudgeEnv(t, withReference(t))
	ctx := context.Background()
	rec := events.NewWriter(e.store, events.Meta{SeasonID: "judge-it", Generation: 1})
	l := ledger.New(rec)
	prices, _ := meter.NewPriceTable(map[string]config.Price{"fake-good": {USDPerMTok: config.TokenPrices{Input: 1, Output: 1}}})
	m := meter.New(meter.Config{Prices: prices}, l, rec)
	mk := market.New(config.DefaultEconomy(), l, rec)
	if err := mk.StartGeneration(ctx, []string{"author", "rev"}, []market.Ticket{{ID: "T01", Difficulty: 1}}); err != nil {
		t.Fatal(err)
	}

	claim := ""
	rt, err := builtin.New(builtin.Options{
		Clients:             builtin.MeteredClients(m, claimInjector{llm.NewFake(1, nil), &claim}),
		TestCommandPatterns: []string{"pytest"}, AgentTestCommand: "python -m pytest -q",
	})
	if err != nil {
		t.Fatal(err)
	}
	session := &review.BuiltinSession{
		Runtime: rt, Engine: docker(t), Image: toyImage(t), Limits: testLimits,
		Trees: e.judge, Export: e.repo, Budgets: m, Scratch: t.TempDir(),
		Genome: func(string) (evolution.Genome, bool) { return evolution.DefaultGenome("fake-good").WithID(), true },
		Progress: func(attemptID, reviewerID string) runtime.ProgressSink {
			return runtime.NewEventSink(rec, attemptID+"-review", reviewerID, 0)
		},
	}
	reviewer := review.NewReviewer(session, e.judge, mk, rec, rand.New(rand.NewSource(1)))
	request := func(a judge.Attempt) review.Request {
		return review.Request{
			Attempt: a,
			Author:  review.Candidate{ID: "author", Family: "fake", Lineage: "g1", Alive: true},
			Candidates: []review.Candidate{{ID: "author", Family: "fake", Alive: true},
				{ID: "rev", Family: "other", Lineage: "g2", Alive: true}},
			Ticket: runtime.TicketView{ID: "T01", Title: "Fix add", Description: "add(a, b) returns a + b.", Difficulty: 1},
			Bounty: 4000,
		}
	}
	reviewCost := func() int64 {
		var total int64
		evs, _ := e.store.ReadFrom(ctx, 1, 0)
		for _, ev := range evs {
			if ev.Type == "TokensMetered" {
				p, _ := ev.Decode()
				if tm := p.(*events.TokensMetered); tm.AgentID == "rev" && tm.Purpose == "review" {
					total += tm.Cost
				}
			}
		}
		return total
	}
	gate := func(a judge.Attempt) judge.GateResult {
		tree, _, err := e.judge.RebasedTree(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		g, err := e.judge.Gate(ctx, a, tree)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}

	// 1. A sloppy add() passes the gate; the reviewer proves the bug.
	sloppy := e.submit("T01", map[string]string{"calc.py": sloppyAdd})
	if g := gate(sloppy); !g.Passed {
		t.Fatalf("the sloppy attempt should pass the gate: %+v", g)
	}
	if err := mk.LockDeposit(ctx, sloppy.ID, "author", "T01", 3000, ""); err != nil {
		t.Fatal(err)
	}
	claim = validRepro
	out, err := reviewer.Review(ctx, request(sloppy))
	if err != nil {
		t.Fatal(err)
	}
	if out.ReviewerID != "rev" || out.Verified == nil {
		t.Fatalf("valid claim not verified: %+v", out)
	}
	// Review fee ceil(0.1 x 4000) = 400, the author's deposit 600, bug bonus ceil(0.25 x 3000) = 750.
	if got, want := l.Balance(ledger.AgentAccount("rev")), int64(20000+400+600+750)-reviewCost(); got != want {
		t.Errorf("reviewer balance = %d, want %d", got, want)
	}
	if l.Balance(ledger.AgentAccount("author")) != 20000-600 {
		t.Errorf("author balance = %d", l.Balance(ledger.AgentAccount("author")))
	}

	// The verified repro now guards T01: the same sloppy code fails the gate.
	again := e.submit("T01", map[string]string{"calc.py": sloppyAdd})
	if g := gate(again); g.Passed || g.Hidden.Failed != 1 || g.Hidden.Passed != 1 {
		t.Fatalf("the repro test should now be part of T01's acceptance set: %+v", g)
	}

	// 2. A correct add() with a bogus claim: rejected, claim fee charged.
	good := e.submit("T01", map[string]string{"calc.py": goodAdd})
	if g := gate(good); !g.Passed {
		t.Fatalf("the good attempt should pass: %+v", g)
	}
	if err := mk.LockDeposit(ctx, good.ID, "author", "T01", 3000, ""); err != nil {
		t.Fatal(err)
	}
	before := l.Balance(ledger.AgentAccount("rev")) + reviewCost()
	claim = bogusRepro
	out, err = reviewer.Review(ctx, request(good))
	if err != nil {
		t.Fatal(err)
	}
	if out.Verified != nil {
		t.Fatalf("bogus claim verified: %+v", out)
	}
	if got, want := l.Balance(ledger.AgentAccount("rev"))+reviewCost(), before+400-300; got != want {
		t.Errorf("reviewer after a rejected claim = %d, want %d (fee 400, claim fee 300)", got, want)
	}

	counts := map[string]int{}
	evs, _ := e.store.ReadFrom(ctx, 1, 0)
	for _, ev := range evs {
		counts[ev.Type]++
	}
	if counts["BugClaimVerified"] != 1 || counts["BugClaimRejected"] != 1 || counts["ReviewAssigned"] != 2 || counts["AttemptFailed"] != 1 {
		t.Errorf("event counts = %v", counts)
	}
	if l.Total()+l.Balance(ledger.Mint) != 0 {
		t.Error("ledger invariant broken")
	}
}
