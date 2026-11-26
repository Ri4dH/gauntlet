package market

import (
	"strconv"
	"strings"
	"testing"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
	"gauntlet/internal/ledger"
)

func itoa(n int64) string   { return strconv.FormatInt(n, 10) }
func ftoa(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// Defaults: starting balance 20000, base_rate 4000, deposit 20%, rent 200,
// review fee 10% of bounty, bug bonus 25% of price, penalty 2x price.

func TestSimHappyPath(t *testing.T) {
	w := newWorld(t, nil)
	w.start([]string{"a", "b", "c"}, Ticket{ID: "T1", Difficulty: 2})
	w.scripts["a"] = script{"T1": bid(6000, 0.8)}
	w.scripts["b"] = script{"T1": bid(5000, 0.9)}
	// c declines (and still pays for the call).

	awards := w.round([]string{"T1"}, "a", "b", "c")
	// New agents have reliability 0.5: effective a = 12000, b = 10000.
	if len(awards) != 1 || awards[0].Winners[0].AgentID != "b" || awards[0].Winners[0].Price != 5000 {
		t.Fatalf("awards = %+v", awards)
	}
	w.startAttempt("att1", awards[0].Winners[0], "")
	if got := w.account(ledger.EscrowAccount("att1")); got != 1000 {
		t.Fatalf("deposit = %d, want ceil(0.2 x 5000) = 1000", got)
	}
	w.must(w.market.PayReviewFee(w.ctx, "a", "T1"))
	w.record(events.MergeSucceeded{AttemptID: "att1", TicketID: "T1", Commit: "c1"})
	w.must(w.market.SettleMerged(w.ctx, "att1"))
	w.must(w.market.ChargeRent(w.ctx, []string{"a", "b", "c"}))

	w.expectBalances(map[string]int64{
		"a": 20000 - bidCost + 800 - 200, // review fee ceil(0.1 x 8000)
		"b": 20000 - bidCost - 1000 + 5000 + 1000 - 200,
		"c": 20000 - bidCost - 200,
	})
	if got := w.account(ledger.Client); got != 8000-5000-800 {
		t.Errorf("client = %d", got)
	}
	if w.account(ledger.Provider) != 3*bidCost || w.account(ledger.RentSink) != 600 || w.account(ledger.EscrowAccount("att1")) != 0 {
		t.Error("provider, rent or escrow balances are wrong")
	}
	f := w.fitness()
	if f.Of("a") != 800-bidCost-200 || f.Of("b") != 5000-bidCost-200 || f.Of("c") != -bidCost-200 {
		t.Errorf("fitness a=%d b=%d c=%d", f.Of("a"), f.Of("b"), f.Of("c"))
	}
	if d := w.events("BidDeclined"); len(d) != 1 || d[0].(*events.BidDeclined).Reason != "no_bid" {
		t.Errorf("declines = %+v", d)
	}
	w.checkInvariant()
}

func TestSimFailureForfeitsDepositAndLowersReliability(t *testing.T) {
	w := newWorld(t, nil)
	w.start([]string{"a", "b"}, Ticket{ID: "T1", Difficulty: 2})
	w.scripts["a"] = script{"T1": bid(6000, 0.8)}
	w.scripts["b"] = script{"T1": bid(5000, 0.9)}

	first := w.round([]string{"T1"}, "a", "b")
	w.startAttempt("att1", first[0].Winners[0], "")
	w.record(events.AttemptFailed{AttemptID: "att1", Reason: "gate"})
	w.must(w.market.SettleFailed(w.ctx, "att1", "gate"))
	if w.balance("b") != 20000-bidCost-1000 || w.account(ledger.PenaltyPool) != 1000 {
		t.Fatalf("b = %d, pool = %d", w.balance("b"), w.account(ledger.PenaltyPool))
	}

	// b: reliability (0+2)/(1+2+2) = 0.4, effective 5000/0.4 = 12500 > a's 12000.
	second := w.round([]string{"T1"}, "a", "b")
	if second[0].Winners[0].AgentID != "a" {
		t.Fatalf("after failing, b should lose to a: %+v", second)
	}
	ar := w.events("AuctionResolved")[1].(*events.AuctionResolved)
	if ar.EffectivePrices["b"] != 12500 || ar.EffectivePrices["a"] != 12000 {
		t.Errorf("effective prices = %v", ar.EffectivePrices)
	}
	// A merge conflict returns the deposit.
	w.startAttempt("att2", second[0].Winners[0], "")
	w.must(w.market.SettleFailed(w.ctx, "att2", "merge_conflict"))
	if w.balance("a") != 20000-2*bidCost {
		t.Errorf("merge conflict did not return the deposit: a = %d", w.balance("a"))
	}
	w.checkInvariant()
}

func TestSimVerifiedBugClaimPaysReviewer(t *testing.T) {
	w := newWorld(t, nil)
	w.start([]string{"a", "c"}, Ticket{ID: "T1", Difficulty: 2})
	w.scripts["a"] = script{"T1": bid(6000, 0.8)}
	aw := w.round([]string{"T1"}, "a", "c")
	w.startAttempt("att1", aw[0].Winners[0], "")
	w.must(w.market.PayReviewFee(w.ctx, "c", "T1"))
	w.must(w.market.SettleBugClaim(w.ctx, "att1", "c"))
	// c receives a's deposit 1200 plus ceil(0.25 x 6000) = 1500, plus the 800 review fee.
	w.expectBalances(map[string]int64{"a": 20000 - bidCost - 1200, "c": 20000 - bidCost + 800 + 1200 + 1500})
	if f := w.fitness(); f.Of("c") != 800+1200+1500-bidCost || f.Of("a") != -1200-bidCost {
		t.Errorf("fitness a=%d c=%d", f.Of("a"), f.Of("c"))
	}
	// A rejected claim costs the claim fee.
	w.must(w.market.ChargeClaimFee(w.ctx, "c", "claim-2"))
	if w.balance("c") != 20000-bidCost+3500-300 {
		t.Errorf("claim fee not charged: %d", w.balance("c"))
	}
	w.checkInvariant()
}

func TestSimEscapedBugClawbackBankruptcyAndFix(t *testing.T) {
	w := newWorld(t, func(e *config.Economy) { e.StartingBalance = 5000 })
	w.start([]string{"a", "b"}, Ticket{ID: "T1", Difficulty: 2})
	w.scripts["a"] = script{"T1": bid(6000, 0.8)}
	aw := w.round([]string{"T1"}, "a", "b")
	w.startAttempt("att1", aw[0].Winners[0], "")
	w.record(events.MergeSucceeded{AttemptID: "att1", TicketID: "T1", Commit: "c1"})
	w.must(w.market.SettleMerged(w.ctx, "att1"))
	if w.balance("a") != 5000-bidCost+6000 {
		t.Fatalf("a after merge = %d", w.balance("a"))
	}

	// The escaped bug claws back 2 x 6000, pushing a below zero.
	w.record(events.BugAttributed{BugID: "BUG-001", AttemptID: "att1", AgentID: "a", Commit: "c1", Method: "direct"})
	amount, err := w.market.Clawback(w.ctx, "BUG-001", "att1", "FIX-001")
	w.must(err)
	if amount != 12000 || w.balance("a") != 5000-bidCost+6000-12000 {
		t.Fatalf("clawback %d, a = %d", amount, w.balance("a"))
	}
	w.must(w.market.ChargeRent(w.ctx, []string{"a", "b"}))
	if w.balance("a") != -1011 {
		t.Errorf("rent should not deepen a negative balance: %d", w.balance("a"))
	}
	out, err := w.market.Bankruptcies(w.ctx, []AgentState{{ID: "a"}, {ID: "b"}}, []string{"T1"})
	w.must(err)
	if len(out) != 1 || out[0] != "a" || len(w.events("AgentEliminated")) != 1 {
		t.Fatalf("bankrupt = %v", out)
	}

	// b fixes it for 3000: paid from the 12000 escrow; the other 9000 goes to the pool.
	w.must(w.market.AddTicket(w.ctx, Ticket{ID: "FIX-001", Difficulty: 1}))
	w.scripts["b"] = script{"FIX-001": bid(3000, 0.9)}
	fix := w.round([]string{"FIX-001"}, "b")
	w.startAttempt("att2", fix[0].Winners[0], "")
	clientBefore := w.account(ledger.Client)
	w.must(w.market.SettleMerged(w.ctx, "att2"))
	if w.balance("b") != 5000-2*bidCost-200+3000 {
		t.Errorf("b = %d", w.balance("b"))
	}
	if w.account(ledger.Client) != clientBefore || w.account(ledger.PenaltyPool) != 9000 || w.account(ledger.EscrowAccount("fix:BUG-001")) != 0 {
		t.Errorf("client %d (was %d), pool %d", w.account(ledger.Client), clientBefore, w.account(ledger.PenaltyPool))
	}
	if f := w.fitness(); f.Of("b") != 3000-2*bidCost-200 || f.Of("a") != 6000-12000-bidCost {
		t.Errorf("fitness a=%d b=%d", f.Of("a"), f.Of("b"))
	}
	w.checkInvariant()
}

func TestSimFixShortfallComesFromClient(t *testing.T) {
	w := newWorld(t, nil)
	w.start([]string{"a", "b"}, Ticket{ID: "T1", Difficulty: 1})
	w.scripts["a"] = script{"T1": bid(1000, 0.8)}
	aw := w.round([]string{"T1"}, "a")
	w.startAttempt("att1", aw[0].Winners[0], "")
	w.must(w.market.SettleMerged(w.ctx, "att1"))
	_, err := w.market.Clawback(w.ctx, "BUG-001", "att1", "FIX-001") // 2000 into escrow
	w.must(err)
	w.must(w.market.AddTicket(w.ctx, Ticket{ID: "FIX-001", Difficulty: 1}))
	w.scripts["b"] = script{"FIX-001": bid(3000, 0.9)}
	fix := w.round([]string{"FIX-001"}, "b")
	w.startAttempt("att2", fix[0].Winners[0], "")
	clientBefore := w.account(ledger.Client)
	w.must(w.market.SettleMerged(w.ctx, "att2"))
	if w.account(ledger.Client) != clientBefore-1000 || w.balance("b") != 20000-bidCost+3000 {
		t.Errorf("client paid %d, b = %d", clientBefore-w.account(ledger.Client), w.balance("b"))
	}
	w.checkInvariant()
}

func TestSimRaceAndOneTicketPerRound(t *testing.T) {
	w := newWorld(t, nil)
	w.start([]string{"a", "b", "c"}, Ticket{ID: "T1", Difficulty: 2}, Ticket{ID: "T2", Difficulty: 4})
	w.scripts["a"] = script{"T1": bid(5000, 0.9), "T2": bid(10000, 0.9)}
	w.scripts["b"] = script{"T1": bid(6000, 0.9), "T2": bid(12000, 0.9)}
	w.scripts["c"] = script{"T2": bid(11000, 0.9)}
	awards := w.round([]string{"T1", "T2"}, "a", "b", "c")
	// T2 (bounty 16000) is resolved first and raced by a and c; a's T1 bid is
	// void, so b wins T1.
	if len(awards) != 2 || awards[0].Ticket.ID != "T2" || awards[1].Ticket.ID != "T1" {
		t.Fatalf("awards = %+v", awards)
	}
	race := awards[0]
	if len(race.Winners) != 2 || race.Winners[0].AgentID != "a" || race.Winners[1].AgentID != "c" || race.RaceGroup == "" {
		t.Fatalf("race = %+v", race)
	}
	if awards[1].Winners[0].AgentID != "b" {
		t.Fatalf("T1 winner = %+v", awards[1].Winners)
	}
	if ar := w.events("AuctionResolved")[0].(*events.AuctionResolved); !ar.Race || strings.Join(ar.WinnerIDs, ",") != "a,c" {
		t.Errorf("AuctionResolved = %+v", ar)
	}
	w.startAttempt("r1", race.Winners[0], race.RaceGroup)
	w.startAttempt("r2", race.Winners[1], race.RaceGroup)
	w.must(w.market.SettleMerged(w.ctx, "r1"))
	w.record(events.AttemptCancelled{AttemptID: "r2", Reason: "race_lost"})
	w.must(w.market.SettleRaceLost(w.ctx, "r2"))
	w.expectBalances(map[string]int64{"a": 20000 - 2*bidCost + 10000, "c": 20000 - 2*bidCost}) // c also declined T1
	if s := w.stats().Get("c"); s.Attempts != 0 {
		t.Errorf("a lost race counts as an attempt: %+v", s)
	}
	w.checkInvariant()
}

func TestSimEscalationThenUnassignable(t *testing.T) {
	w := newWorld(t, nil)
	w.start([]string{"a"}, Ticket{ID: "T1", Difficulty: 2})
	want := []int64{9600, 11520, 13824}
	for i, bounty := range want {
		w.round([]string{"T1"}, "a")
		got, _ := w.market.Ticket("T1")
		if got.Bounty != bounty {
			t.Fatalf("escalation %d: bounty %d, want %d", i+1, got.Bounty, bounty)
		}
	}
	w.round([]string{"T1"}, "a")
	if len(w.events("BountyEscalated")) != 3 || len(w.events("TicketUnassignable")) != 1 || !w.market.Unassignable("T1") {
		t.Fatal("ticket should be unassignable after 3 escalations")
	}
	if w.account(ledger.Client) != 13824 {
		t.Errorf("client should be funded with the escalated bounty: %d", w.account(ledger.Client))
	}
	w.checkInvariant()
}

func TestSimGenerationEndBurnsAndResets(t *testing.T) {
	w := newWorld(t, nil)
	w.start([]string{"a", "b"}, Ticket{ID: "T1", Difficulty: 2})
	w.scripts["a"] = script{"T1": bid(6000, 0.8)}
	aw := w.round([]string{"T1"}, "a", "b")
	w.startAttempt("att1", aw[0].Winners[0], "")
	w.must(w.market.SettleFailed(w.ctx, "att1", "timeout"))
	w.must(w.market.ChargeRent(w.ctx, []string{"a", "b"}))
	w.must(w.market.EndGeneration(w.ctx))
	for _, acc := range []ledger.Account{ledger.PenaltyPool, ledger.Client, ledger.RentSink} {
		if w.account(acc) != 0 {
			t.Errorf("%s not burned: %d", acc, w.account(acc))
		}
	}
	w.start([]string{"a", "b"}, Ticket{ID: "T1", Difficulty: 2})
	w.expectBalances(map[string]int64{"a": 20000, "b": 20000})
	if w.account(ledger.Provider) != 2*bidCost {
		t.Error("token spend must survive the generation boundary")
	}
	w.checkInvariant()
}
