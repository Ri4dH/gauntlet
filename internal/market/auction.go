package market

import (
	"context"
	"fmt"
	"math/rand"
	"sort"

	"gauntlet/internal/events"
	"gauntlet/internal/ledger"
)

// Reliability is success × quality for an agent (a new agent is 0.5 × 1):
//
//	success = (merged + alpha) / (attempts + alpha + beta)
//	quality = 1 / (1 + quality_lambda × escaped / max(1, merged))
func (m *Market) Reliability(s AgentStats) float64 {
	a, b := m.cfg.ReliabilityPrior.Alpha, m.cfg.ReliabilityPrior.Beta
	success := (float64(s.Merged) + a) / (float64(s.Attempts) + a + b)
	quality := 1 / (1 + m.cfg.QualityLambda*float64(s.EscapedBugs)/float64(max(1, s.Merged)))
	return success * quality
}

// Award is one auction outcome: the winners of a ticket.
type Award struct {
	Ticket    Ticket
	Winners   []Bid // one, or two for a race
	RaceGroup string
}

// candidate is a bid with its effective price and a tie-break key.
type candidate struct {
	bid       Bid
	effective float64
	key       int64
}

// RunAuctions resolves the round's auctions. Tickets are resolved in order
// of (bounty desc, ticket id asc); the bidder with the lowest effective
// price (price / reliability) wins, ties going to the lower price, then to
// the seeded RNG. An agent wins at most one ticket per round. Tickets at or
// above race_min_difficulty with at least two available bidders go to the
// two best, who race. Tickets with no valid bids are escalated, and after
// max_escalations become unassignable. It records AuctionResolved,
// BountyEscalated and TicketUnassignable.
func (m *Market) RunAuctions(ctx context.Context, openTicketIDs []string, bids []Bid, stats *Stats, rng *rand.Rand, round int) ([]Award, error) {
	tickets := make([]Ticket, 0, len(openTicketIDs))
	for _, id := range openTicketIDs {
		t, ok := m.Ticket(id)
		if !ok {
			return nil, fmt.Errorf("unknown ticket %s", id)
		}
		tickets = append(tickets, t)
	}
	sort.Slice(tickets, func(i, j int) bool {
		if tickets[i].Bounty != tickets[j].Bounty {
			return tickets[i].Bounty > tickets[j].Bounty
		}
		return tickets[i].ID < tickets[j].ID
	})
	byTicket := map[string][]Bid{}
	for _, b := range bids {
		byTicket[b.TicketID] = append(byTicket[b.TicketID], b)
	}
	won := map[string]bool{}
	var awards []Award
	for _, t := range tickets {
		tb := byTicket[t.ID]
		if len(tb) == 0 {
			if err := m.escalate(ctx, t); err != nil {
				return nil, err
			}
			continue
		}
		sort.Slice(tb, func(i, j int) bool { return tb[i].AgentID < tb[j].AgentID })
		effective := map[string]float64{}
		var cands []candidate
		for _, b := range tb {
			var s AgentStats
			if stats != nil {
				s = stats.Get(b.AgentID)
			}
			e := float64(b.Price) / m.Reliability(s)
			effective[b.AgentID] = e
			c := candidate{bid: b, effective: e, key: rng.Int63()}
			// The bid's deposit check used the balance at bid time; bids on
			// later tickets have cost tokens since.
			affordable := m.ledger.Balance(ledger.AgentAccount(b.AgentID)) >= m.Deposit(b.Price)
			if !won[b.AgentID] && affordable {
				cands = append(cands, c)
			}
		}
		sort.Slice(cands, func(i, j int) bool {
			a, b := cands[i], cands[j]
			if a.effective != b.effective {
				return a.effective < b.effective
			}
			if a.bid.Price != b.bid.Price {
				return a.bid.Price < b.bid.Price
			}
			return a.key < b.key
		})
		if len(cands) == 0 {
			continue // every bidder already won a ticket this round
		}
		n := 1
		race := t.Difficulty >= m.cfg.RaceMinDifficulty && len(cands) >= 2
		if race {
			n = 2
		}
		award := Award{Ticket: t}
		var ids []string
		for _, c := range cands[:n] {
			award.Winners = append(award.Winners, c.bid)
			won[c.bid.AgentID] = true
			ids = append(ids, c.bid.AgentID)
		}
		if race {
			award.RaceGroup = fmt.Sprintf("race-r%d-%s", round, t.ID)
		}
		if err := m.rec.Record(ctx, events.ActorSystem, events.AuctionResolved{TicketID: t.ID, WinnerIDs: ids,
			Race: race, EffectivePrices: effective}); err != nil {
			return nil, err
		}
		awards = append(awards, award)
	}
	return awards, nil
}

// escalate raises the bounty of a ticket nobody bid on (funding the client
// with the increase), or marks it unassignable after max_escalations.
func (m *Market) escalate(ctx context.Context, t Ticket) error {
	m.mu.Lock()
	n := m.escalations[t.ID]
	m.mu.Unlock()
	if n >= m.cfg.MaxEscalations {
		return m.rec.Record(ctx, events.ActorSystem, events.TicketUnassignable{TicketID: t.ID})
	}
	bounty := ledger.CeilMul(1+m.cfg.EscalationRatio, t.Bounty)
	m.mu.Lock()
	m.escalations[t.ID] = n + 1
	m.tickets[t.ID].Bounty = bounty
	m.mu.Unlock()
	if bounty > t.Bounty {
		if err := m.ledger.Mint(ctx, ledger.Client, bounty-t.Bounty, "escalation:"+t.ID); err != nil {
			return err
		}
	}
	return m.rec.Record(ctx, events.ActorSystem, events.BountyEscalated{TicketID: t.ID, Bounty: bounty, Escalation: n + 1})
}

// Unassignable reports whether a ticket has used up its escalations.
func (m *Market) Unassignable(ticketID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.escalations[ticketID] >= m.cfg.MaxEscalations
}
