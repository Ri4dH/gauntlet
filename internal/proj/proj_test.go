package proj

import (
	"encoding/json"
	"testing"

	"gauntlet/internal/events"
)

func ev(t *testing.T, seq int64, gen, round int, p events.Payload) events.Event {
	t.Helper()
	e, err := events.New(events.Meta{SeasonID: "s", Generation: gen, Round: round}, events.ActorSystem, p)
	if err != nil {
		t.Fatal(err)
	}
	e.Seq = seq
	return e
}

func TestAgentStatesFollowTheirWork(t *testing.T) {
	s := New()
	var seq int64
	apply := func(gen, round int, p events.Payload) {
		seq++
		s.Apply(ev(t, seq, gen, round, p))
	}
	state := func(id string) string { a, _ := s.Agent(id); return a.State }
	g, _ := json.Marshal(map[string]any{"model": "fake-good", "runtime": "builtin", "generation_born": 1})
	for _, id := range []string{"a1", "a2", "a3"} {
		apply(1, 0, events.AgentSpawned{AgentID: id, Name: id, GenomeID: "g_" + id, Genome: g, ParentGenomeIDs: []string{}})
	}
	apply(1, 0, events.GenerationStarted{Generation: 1, TicketIDs: []string{"T1"}})
	apply(1, 0, events.TicketCreated{TicketID: "T1", Kind: "feature", Title: "t", Difficulty: 4, Bounty: 100, Deps: []string{}})
	apply(1, 1, events.BidSubmitted{TicketID: "T1", AgentID: "a1", Price: 50})
	apply(1, 1, events.BidSubmitted{TicketID: "T1", AgentID: "a2", Price: 60})
	apply(1, 1, events.BidDeclined{TicketID: "T1", AgentID: "a3", Reason: "no_bid"})
	if state("a1") != AgentBidding || state("a3") != AgentBidding {
		t.Fatalf("bidding states: %s %s", state("a1"), state("a3"))
	}
	apply(1, 1, events.AuctionResolved{TicketID: "T1", WinnerIDs: []string{"a1", "a2"}, Race: true})
	if state("a3") != AgentIdle {
		t.Fatalf("a3 after the auction: %s", state("a3"))
	}
	apply(1, 1, events.AttemptStarted{AttemptID: "x1", TicketID: "T1", AgentID: "a1", RaceGroup: "r"})
	apply(1, 1, events.AttemptStarted{AttemptID: "x2", TicketID: "T1", AgentID: "a2", RaceGroup: "r"})
	apply(1, 1, events.ReviewAssigned{AttemptID: "x1", ReviewerID: "a3"})
	if state("a1") != AgentWorking || state("a3") != AgentReviewing {
		t.Fatalf("working/reviewing: %s %s", state("a1"), state("a3"))
	}
	apply(1, 1, events.ReviewSubmitted{AttemptID: "x1", ReviewerID: "a3", Verdict: "approve"})
	apply(1, 1, events.AttemptCancelled{AttemptID: "x2", Reason: "race_lost"})
	apply(1, 1, events.MergeSucceeded{AttemptID: "x1", TicketID: "T1", Commit: "c"})
	apply(1, 1, events.TicketMerged{TicketID: "T1", AttemptID: "x1", Commit: "c"})
	apply(1, 1, events.AgentBankrupt{AgentID: "a2"})
	apply(1, 1, events.AgentEliminated{AgentID: "a2", Reason: "bankrupt"})
	apply(1, 1, events.RoundEnded{Round: 1})
	a1, _ := s.Agent("a1")
	a2, _ := s.Agent("a2")
	if a1.State != AgentIdle || a1.CurrentAttempt != "" || a1.Season.TicketsMerged != 1 || a1.Season.Attempts != 1 || a1.Season.RoundsSurvived != 1 {
		t.Errorf("a1 = %+v", a1)
	}
	if a2.Alive || a2.State != AgentEliminated || a2.EliminatedReason != "bankrupt" || a2.Season.Attempts != 0 || a2.Season.RoundsSurvived != 0 {
		t.Errorf("a2 (race lost, then bankrupt) = %+v", a2)
	}
	if tk, _ := s.Ticket("T1"); tk.State != TicketMerged || len(tk.Attempts) != 2 {
		t.Errorf("ticket = %+v", tk)
	}
	if rows := s.Leaderboard("model", "season"); len(rows) != 1 || rows[0].Agents != 3 || rows[0].Metrics.TicketsMerged != 1 {
		t.Errorf("model rows = %+v", rows)
	}
	// A new generation resets the board but keeps agents and attempts.
	apply(2, 0, events.GenerationStarted{Generation: 2, TicketIDs: []string{}})
	if len(s.Tickets()) != 0 || len(s.Agents()) != 3 {
		t.Error("generation reset is wrong")
	}
	if _, ok := s.Attempt("x1"); !ok {
		t.Error("attempts of earlier generations must stay available")
	}
}
