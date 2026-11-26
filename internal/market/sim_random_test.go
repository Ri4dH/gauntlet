package market

import (
	"fmt"
	"math/rand"
	"testing"

	"gauntlet/internal/events"
)

// TestSimRandomGenerationsKeepTheBooks runs many random rounds (fake bids,
// random outcomes, reviews, claims, clawbacks, rent) and checks that money
// is conserved and that every agent's fitness equals its balance change
// once no deposit is outstanding.
func TestSimRandomGenerationsKeepTheBooks(t *testing.T) {
	totalMerges, totalClawbacks := 0, 0
	for seed := int64(1); seed <= 25; seed++ {
		rng := rand.New(rand.NewSource(seed))
		w := newWorld(t, nil)
		w.rng = rand.New(rand.NewSource(seed))
		agents := []string{"a1", "a2", "a3", "a4", "a5"}
		var tickets []Ticket
		var ids []string
		for i := 1; i <= 6; i++ {
			tk := Ticket{ID: fmt.Sprintf("T%d", i), Difficulty: 1 + rng.Intn(5)}
			tickets = append(tickets, tk)
			ids = append(ids, tk.ID)
		}
		w.start(agents, tickets...)
		alive := map[string]bool{}
		for _, a := range agents {
			alive[a] = true
			w.scripts[a] = script{}
		}
		merged := map[string]string{} // attempt -> agent, for clawbacks
		seq := 0
		for round := 1; round <= 8; round++ {
			var living []string
			for _, a := range agents {
				if alive[a] {
					living = append(living, a)
				}
			}
			for _, a := range living {
				for _, tk := range tickets {
					cur, _ := w.market.Ticket(tk.ID)
					price := cur.Bounty/10 + rng.Int63n(cur.Bounty-cur.Bounty/10+1)
					w.scripts[a][tk.ID] = bid(price, 0.4+rng.Float64()*0.6)
				}
			}
			awards := w.round(ids, living...)
			for _, aw := range awards {
				for i, b := range aw.Winners {
					seq++
					id := fmt.Sprintf("s%d-att%d", seed, seq)
					w.startAttempt(id, b, aw.RaceGroup)
					reviewer := living[rng.Intn(len(living))]
					switch {
					case aw.RaceGroup != "" && i == 1:
						w.must(w.market.SettleRaceLost(w.ctx, id))
					case rng.Intn(4) == 0 && reviewer != b.AgentID:
						w.must(w.market.PayReviewFee(w.ctx, reviewer, b.TicketID))
						w.must(w.market.SettleBugClaim(w.ctx, id, reviewer))
					case rng.Intn(3) == 0:
						w.must(w.market.SettleFailed(w.ctx, id, []string{"gate", "timeout", "merge_conflict", "static_check"}[rng.Intn(4)]))
					default:
						if reviewer != b.AgentID {
							w.must(w.market.PayReviewFee(w.ctx, reviewer, b.TicketID))
							if rng.Intn(3) == 0 {
								w.must(w.market.ChargeClaimFee(w.ctx, reviewer, id+"-claim"))
							}
						}
						w.record(events.MergeSucceeded{AttemptID: id, TicketID: b.TicketID, Commit: id})
						w.must(w.market.SettleMerged(w.ctx, id))
						merged[id] = b.AgentID
						totalMerges++
						if rng.Intn(4) == 0 {
							totalClawbacks++
							bug := fmt.Sprintf("BUG-%d", seq)
							_, err := w.market.Clawback(w.ctx, bug, id, "FIX-"+bug)
							w.must(err)
						}
					}
				}
			}
			w.must(w.market.ChargeRent(w.ctx, living))
			var states []AgentState
			for _, a := range living {
				states = append(states, AgentState{ID: a})
			}
			out, err := w.market.Bankruptcies(w.ctx, states, ids)
			w.must(err)
			for _, a := range out {
				alive[a] = false
			}
			w.checkInvariant()
		}
		f := w.fitness()
		for _, a := range agents {
			if got, want := f.Of(a), w.balance(a)-20000; got != want {
				t.Fatalf("seed %d: fitness of %s = %d, balance change = %d", seed, a, got, want)
			}
		}
		w.must(w.market.EndGeneration(w.ctx))
		w.checkInvariant()
	}
	if totalMerges < 100 || totalClawbacks < 20 {
		t.Fatalf("simulation too thin: %d merges, %d clawbacks", totalMerges, totalClawbacks)
	}
	t.Logf("%d merges, %d clawbacks across 25 seeds", totalMerges, totalClawbacks)
}
