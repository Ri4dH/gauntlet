package market

import (
	"math/rand"
	"strings"
	"testing"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
)

func TestBidValidationOutcomes(t *testing.T) {
	w := newWorld(t, nil)
	w.start([]string{"a"}, Ticket{ID: "T1", Difficulty: 2}) // bounty 8000, min price 800
	cases := []struct {
		answer string
		reason string // "" = valid
	}{
		{"not json", "invalid"},
		{`{"price": 5000}`, "invalid"},
		{`{"bid": false}`, "no_bid"},
		{bid(9000, 0.9), "invalid"},
		{bid(799, 0.9), "invalid"},
		{`{"bid": true, "price": 5000, "confidence": 1.5, "est_tokens": 10}`, "invalid"},
		{`{"bid": true, "price": 5000, "confidence": 0.5, "est_tokens": 0}`, "invalid"},
		{bid(5000, 0.2), "low_confidence"},
		{"```json\n" + bid(800, 0.9) + "\n```", ""},
	}
	for _, c := range cases {
		w.scripts["a"] = script{"T1": c.answer}
		tk, _ := w.market.Ticket("T1")
		_, ok, err := w.market.RequestBid(w.ctx, w.clients("a"), tk, w.bidders("a")[0], 0)
		w.must(err)
		declines := w.events("BidDeclined")
		switch {
		case c.reason == "" && !ok:
			t.Errorf("%q: declined", c.answer)
		case c.reason != "" && (ok || declines[len(declines)-1].(*events.BidDeclined).Reason != c.reason):
			t.Errorf("%q: want decline %s", c.answer, c.reason)
		}
	}
	if subs := w.events("BidSubmitted"); len(subs) != 1 || subs[0].(*events.BidSubmitted).Price != 800 {
		t.Errorf("submitted = %+v", subs)
	}
}

func TestEligibilityAffordabilityAndBudgetRefusal(t *testing.T) {
	w := newWorld(t, func(e *config.Economy) { e.StartingBalance = 1000 })
	w.start([]string{"rich", "poor", "broke", "meter"}, Ticket{ID: "T1", Difficulty: 2})
	w.must(w.ledger.Burn(w.ctx, "agent:poor", 1000-159, "test")) // 159 < min deposit 160: not asked
	w.must(w.ledger.Burn(w.ctx, "agent:meter", 1000-300, "test"))
	w.models["meter"] = "pricey"                     // one bid call costs far more than 300 credits
	w.scripts["rich"] = script{"T1": bid(8000, 0.9)} // deposit 1600 > 1000
	w.scripts["broke"] = script{"T1": bid(1000, 0.9)}
	w.round([]string{"T1"}, "rich", "poor", "broke", "meter")
	reasons := map[string]string{}
	for _, p := range w.events("BidDeclined") {
		d := p.(*events.BidDeclined)
		reasons[d.AgentID] = d.Reason
	}
	if reasons["rich"] != "unaffordable" || reasons["meter"] != "unaffordable" {
		t.Errorf("declines = %v", reasons)
	}
	if _, asked := reasons["poor"]; asked || w.balance("poor") != 159 {
		t.Errorf("ineligible agent was asked to bid (balance %d)", w.balance("poor"))
	}
	if len(w.events("BudgetRefused")) != 1 {
		t.Error("the pricey bid call should be refused by the meter")
	}
	if subs := w.events("BidSubmitted"); len(subs) != 1 || subs[0].(*events.BidSubmitted).AgentID != "broke" {
		t.Errorf("submitted = %+v", subs)
	}
}

func TestBidPromptMatchesSpec(t *testing.T) {
	w := newWorld(t, nil)
	w.start([]string{"a"}, Ticket{ID: "T6", Title: "Monthly summary", Description: "Totals.", Difficulty: 2})
	tk, _ := w.market.Ticket("T6")
	b := w.bidders("a")[0]
	sys, user := w.market.BidPrompt(tk, b, 42)
	for _, want := range []string{"You are a-g1, a coding agent", "deposit of 20% of your price", `{"bid": bool`} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt lacks %q:\n%s", want, sys)
		}
	}
	for _, want := range []string{"Ticket T6 (difficulty 2/5, bounty 8000 credits): Monthly summary", "Totals.",
		"Your stats: balance 20000, merged 0, attempts 0, escaped bugs 0, avg cost per merged ticket 0.",
		"Your bid strategy: markup 1.3, minimum confidence 0.4.", "Typical cost per call with your model: 42 credits."} {
		if !strings.Contains(user, want) {
			t.Errorf("user prompt lacks %q:\n%s", want, user)
		}
	}
}

func TestTiesGoToLowerPriceThenSeededRNG(t *testing.T) {
	winner := func(seed int64) string {
		w := newWorld(t, nil)
		w.rng = rand.New(rand.NewSource(seed))
		w.start([]string{"a", "b"}, Ticket{ID: "T1", Difficulty: 2})
		w.scripts["a"] = script{"T1": bid(5000, 0.9)}
		w.scripts["b"] = script{"T1": bid(5000, 0.9)}
		return w.round([]string{"T1"}, "a", "b")[0].Winners[0].AgentID
	}
	seen := map[string]bool{}
	for seed := int64(1); seed <= 20; seed++ {
		first := winner(seed)
		if winner(seed) != first {
			t.Fatalf("seed %d: tie-break is not deterministic", seed)
		}
		seen[first] = true
	}
	if len(seen) != 2 {
		t.Errorf("the RNG never picked both agents across 20 seeds: %v", seen)
	}
}

func TestReliabilityAndBudgets(t *testing.T) {
	w := newWorld(t, nil)
	m := w.market
	if r := m.Reliability(AgentStats{}); r != 0.5 {
		t.Errorf("new agent reliability = %v", r)
	}
	if r := m.Reliability(AgentStats{Attempts: 4, Merged: 2, EscapedBugs: 1}); r != (4.0/8.0)*(1/1.5) {
		t.Errorf("reliability = %v", r)
	}
	if m.Deposit(777) != 156 || m.MinDeposit(8000) != 160 || m.ReviewFee(8000) != 800 || m.ReviewBudget(8000) != 1200 {
		t.Error("derived amounts are wrong")
	}
	if got := m.AttemptBudget(20000, 6000, 0); got != 9000 {
		t.Errorf("attempt budget = %d, want ceil(1.5 x 6000)", got)
	}
	if got := m.AttemptBudget(5000, 6000, 0); got != 5000 {
		t.Errorf("attempt budget = %d, want the balance", got)
	}
	if got := m.AttemptBudget(20000, 6000, 5000); got != 5000 {
		t.Errorf("attempt budget = %d, want the season ceiling", got)
	}
}

func TestBankruptcyRules(t *testing.T) {
	w := newWorld(t, nil)
	w.start([]string{"busy", "poor", "ok"}, Ticket{ID: "T1", Difficulty: 2}, Ticket{ID: "T2", Difficulty: 5})
	w.must(w.ledger.Burn(w.ctx, "agent:busy", 19950, "test"))
	w.must(w.ledger.Burn(w.ctx, "agent:poor", 19850, "test")) // 150 < 160, the cheapest deposit
	out, err := w.market.Bankruptcies(w.ctx, []AgentState{{ID: "busy", Busy: true}, {ID: "poor", Fitness: -5}, {ID: "ok"}}, []string{"T1", "T2"})
	w.must(err)
	if len(out) != 1 || out[0] != "poor" {
		t.Fatalf("bankrupt = %v", out)
	}
	el := w.events("AgentEliminated")[0].(*events.AgentEliminated)
	if el.Reason != "bankrupt" || el.Fitness != -5 {
		t.Errorf("eliminated = %+v", el)
	}
	if b := w.events("AgentBankrupt")[0].(*events.AgentBankrupt); b.Balance != 150 {
		t.Errorf("bankrupt balance = %d", b.Balance)
	}
}

func TestFakeProviderBidsAreDeterministic(t *testing.T) {
	hash := func() string {
		w := newWorld(t, nil)
		ids := []string{"a1", "a2", "a3"}
		for _, id := range ids {
			w.models[id] = "fake-good"
		}
		w.start(ids, Ticket{ID: "T1", Difficulty: 2}, Ticket{ID: "T2", Difficulty: 4}, Ticket{ID: "T3", Difficulty: 1})
		awards := w.round([]string{"T1", "T2", "T3"}, ids...)
		if len(awards) == 0 {
			t.Fatal("no awards with fake bids")
		}
		h, err := w.store.Hash(w.ctx, "sim")
		w.must(err)
		return h
	}
	if hash() != hash() {
		t.Fatal("same seed, different event logs")
	}
}

func TestStatsCountSubcontractsButNotSubAttempts(t *testing.T) {
	s := NewStats()
	for _, p := range []events.Payload{
		&events.AttemptStarted{AttemptID: "a1", TicketID: "T01", AgentID: "boss"},
		&events.TicketCreated{TicketID: "SUB-001", Kind: "sub"},
		&events.SubcontractPosted{SubID: "a1-s1", ContractorAttemptID: "a1", SubTicketID: "SUB-001"},
		&events.SubcontractAwarded{SubID: "a1-s1", AgentID: "sub"},
		&events.AttemptStarted{AttemptID: "a1-s1", TicketID: "SUB-001", AgentID: "sub"},
		&events.SubcontractSettled{SubID: "a1-s1", Accepted: true},
	} {
		s.Apply(p)
	}
	boss, sub := s.Get("boss"), s.Get("sub")
	if boss.Attempts != 1 || boss.SubsGiven != 1 || sub.Attempts != 0 || sub.SubsTaken != 1 || sub.SubcontractAcceptanceRate() != 1 {
		t.Fatalf("boss %+v, sub %+v", boss, sub)
	}
}

// TestAuctionSkipsWinnersWhoCanNoLongerPayTheDeposit: a bid's deposit check
// uses the balance at bid time; if the agent's balance has dropped since,
// the next bidder wins instead of the deposit lock failing.
func TestAuctionSkipsWinnersWhoCanNoLongerPayTheDeposit(t *testing.T) {
	w := newWorld(t, nil)
	w.start([]string{"a", "b"}, Ticket{ID: "T1", Difficulty: 1})
	bids := []Bid{{TicketID: "T1", AgentID: "a", Price: 1000, Confidence: 0.9, EstTokens: 10},
		{TicketID: "T1", AgentID: "b", Price: 3000, Confidence: 0.9, EstTokens: 10}}
	// a's balance drops below its 200-credit deposit after bidding.
	w.must(w.ledger.Burn(w.ctx, "agent:a", 19900, "spent"))
	awards, err := w.market.RunAuctions(w.ctx, []string{"T1"}, bids, w.stats(), w.rng, 1)
	w.must(err)
	if len(awards) != 1 || awards[0].Winners[0].AgentID != "b" {
		t.Fatalf("awards = %+v", awards)
	}
	w.must(w.market.LockDeposit(w.ctx, "x", "b", "T1", 3000, ""))
}
