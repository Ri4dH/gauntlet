package api

import (
	"context"
	"encoding/json"
	"testing"

	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/proj"
)

// seasonLog records a small but complete generation: two agents, one
// ticket bid on, won, built, gated, reviewed (with a rejected claim) and
// merged, and a second ticket still waiting on its dependency.
func seasonLog(t *testing.T) (*events.MemStore, *events.Writer) {
	t.Helper()
	ctx := context.Background()
	store := events.NewMemStore()
	w := events.NewWriter(store, events.Meta{SeasonID: "season0-s1-evolution-001"})
	rec := func(gen, round int, actor string, p events.Payload) {
		t.Helper()
		w.SetMeta(events.Meta{SeasonID: "season0-s1-evolution-001", Generation: gen, Round: round})
		if err := w.Record(ctx, actor, p); err != nil {
			t.Fatalf("record %s: %v", p.EventType(), err)
		}
	}
	good := evolution.DefaultGenome("fake-good").WithID()
	bad := evolution.DefaultGenome("fake-bad").WithID()
	gj, _ := json.Marshal(good)
	bj, _ := json.Marshal(bad)
	sys := events.ActorSystem
	rec(0, 0, sys, events.SeasonStarted{SeasonID: "season0-s1-evolution-001", Mode: "arena", Seed: 1, Control: "none", ConfigHash: "abc"})
	rec(1, 0, sys, events.AgentSpawned{AgentID: "a01", Name: "brisk-otter-g1", Slot: 1, GenomeID: good.ID, Genome: gj, ParentGenomeIDs: []string{}})
	rec(1, 0, sys, events.AgentSpawned{AgentID: "a02", Name: "calm-heron-g1", Slot: 2, GenomeID: bad.ID, Genome: bj, ParentGenomeIDs: []string{}})
	rec(1, 0, sys, events.GenerationStarted{Generation: 1, BaseCommit: "base", TicketIDs: []string{"T01", "T02"}})
	rec(1, 0, sys, events.TicketCreated{TicketID: "T01", Kind: "feature", Title: "Add expense", Difficulty: 1, Bounty: 4000,
		Deps: []string{}, Description: "add AMOUNT CATEGORY", AcceptanceCriteria: []string{"Prints Added #1"}})
	rec(1, 0, sys, events.TicketCreated{TicketID: "T02", Kind: "feature", Title: "List", Difficulty: 1, Bounty: 4000, Deps: []string{"T01"}})
	for _, a := range []string{"a01", "a02"} {
		rec(1, 0, sys, events.Transfer{From: "mint", To: "agent:" + a, Amount: 20000, Reason: "mint", Ref: "generation_start"})
	}
	rec(1, 0, sys, events.Transfer{From: "mint", To: "client", Amount: 8000, Reason: "mint", Ref: "generation_bounties"})
	rec(1, 1, sys, events.RoundStarted{Round: 1})
	rec(1, 1, sys, events.TicketOpened{TicketID: "T01"})
	rec(1, 1, "agent:a01", events.BidSubmitted{TicketID: "T01", AgentID: "a01", Price: 3000, Confidence: 0.8, EstTokens: 2000, Rationale: "easy"})
	rec(1, 1, "agent:a02", events.BidDeclined{TicketID: "T01", AgentID: "a02", Reason: "low_confidence"})
	rec(1, 1, sys, events.AuctionResolved{TicketID: "T01", WinnerIDs: []string{"a01"}, EffectivePrices: map[string]float64{"a01": 6000}})
	att := "g1-r1-T01-a01"
	rec(1, 1, "agent:a01", events.Transfer{From: "agent:a01", To: "escrow:" + att, Amount: 600, Reason: "deposit_lock", Ref: att})
	rec(1, 1, sys, events.AttemptStarted{AttemptID: att, TicketID: "T01", AgentID: "a01", Runtime: "builtin", BudgetCredits: 4500, BaseCommit: "base"})
	rec(1, 1, "agent:a01", events.AttemptProgress{AttemptID: att, Step: 1, Kind: "read", Label: "read tally/cli.py"})
	rec(1, 1, "agent:a01", events.TokensMetered{Account: "agent:a01", AgentID: "a01", AttemptID: att, Purpose: "attempt",
		Model: "fake-good", InputTokens: 1000, OutputTokens: 200, Cost: 12})
	rec(1, 1, "agent:a01", events.Transfer{From: "agent:a01", To: "provider", Amount: 12, Reason: "token_cost", Ref: att})
	rec(1, 1, "agent:a01", events.AttemptSubmitted{AttemptID: att, Summary: "done", FilesChanged: 1, LinesAdded: 10,
		BaseCommit: "base", HeadCommit: "head1"})
	rec(1, 1, sys, events.GateRun{AttemptID: att, Passed: true, Visible: events.TestCounts{Passed: 3}, Hidden: events.TestCounts{Passed: 9}})
	rec(1, 1, sys, events.ReviewAssigned{AttemptID: att, ReviewerID: "a02"})
	rec(1, 1, "agent:a02", events.ReviewSubmitted{AttemptID: att, ReviewerID: "a02", Verdict: "request_changes", CommentsCount: 1, ClaimsCount: 1})
	rec(1, 1, "agent:a02", events.BugClaimSubmitted{ClaimID: att + "-c1", AttemptID: att, ReviewerID: "a02"})
	rec(1, 1, sys, events.BugClaimRejected{ClaimID: att + "-c1", Reason: "passes on the attempt"})
	rec(1, 1, sys, events.MergeSucceeded{AttemptID: att, TicketID: "T01", Commit: "merge1"})
	rec(1, 1, sys, events.TicketMerged{TicketID: "T01", AttemptID: att, Commit: "merge1"})
	rec(1, 1, sys, events.Transfer{From: "client", To: "agent:a01", Amount: 3000, Reason: "payment", Ref: att})
	rec(1, 1, sys, events.Transfer{From: "escrow:" + att, To: "agent:a01", Amount: 600, Reason: "deposit_return", Ref: att})
	rec(1, 1, sys, events.RoundEnded{Round: 1})
	rec(1, 0, sys, events.GenerationEnded{Generation: 1, Stats: events.GenerationStats{Completion: 0.5, TicketsMerged: 1,
		PopulationComposition: map[string]int{"fake-good": 1, "fake-bad": 1}, AgentFitness: map[string]int64{"a01": 2988, "a02": 0}}})
	return store, w
}

// newTestServer serves the fixture log.
func newTestServer(t *testing.T, o Options) (*Server, *events.MemStore, *events.Writer) {
	t.Helper()
	store, w := seasonLog(t)
	evs, err := store.ReadFrom(context.Background(), 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	o.AllowedHosts = append(o.AllowedHosts, "example.com") // httptest's default Host
	if o.Families == nil {
		o.Families = map[string]string{"fake-good": "other"}
	}
	s := New(o)
	s.SetSource(&Source{RunID: "season0-s1-evolution-001", Store: store, State: proj.Build(evs), Arm: "evolution", CapUSD: 25,
		Diff: func(_ context.Context, a proj.Attempt) (string, bool, error) {
			return "diff --git a/x b/x\n+" + a.HeadCommit + "\n", false, nil
		}})
	return s, store, w
}
