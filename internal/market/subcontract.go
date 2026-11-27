package market

import (
	"context"
	"fmt"
	"math/rand"
	"sort"

	"gauntlet/internal/events"
	"gauntlet/internal/ledger"
)

// subcontract is the market's record of an awarded subcontract.
type subcontract struct {
	contractorID string
	attemptID    string // the subcontractor's attempt
	settled      bool
}

// SubOutcome is how a subcontract ended.
type SubOutcome int

// Subcontract outcomes.
const (
	// SubAccepted: the acceptance command passed. The escrow pays the
	// subcontractor and its deposit is returned.
	SubAccepted SubOutcome = iota
	// SubRejected: the work failed or never came. The escrow is refunded to
	// the contractor and the subcontractor's deposit is forfeited.
	SubRejected
	// SubCancelled: the contractor's attempt ended (or the orchestrator
	// failed) before the work could be judged. The escrow is refunded and
	// the deposit returned, since the subcontractor is not at fault.
	SubCancelled
)

// SubEscrowRef is the escrow reference holding a subcontract's price.
func SubEscrowRef(subID string) string { return "sub:" + subID }

// RankBids orders the bids of a subcontract mini-auction best first: lowest
// effective price (price / reliability), then lower price, then the seeded
// RNG. There is no racing and no escalation.
func (m *Market) RankBids(bids []Bid, stats *Stats, rng *rand.Rand) []Bid {
	sorted := append([]Bid(nil), bids...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].AgentID < sorted[j].AgentID })
	cands := make([]candidate, len(sorted))
	for i, b := range sorted {
		var s AgentStats
		if stats != nil {
			s = stats.Get(b.AgentID)
		}
		cands[i] = candidate{bid: b, effective: float64(b.Price) / m.Reliability(s), key: rng.Int63()}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.effective != b.effective {
			return a.effective < b.effective
		}
		if a.bid.Price != b.bid.Price {
			return a.bid.Price < b.bid.Price
		}
		return a.key < b.key
	})
	out := make([]Bid, len(cands))
	for i, c := range cands {
		out[i] = c.bid
	}
	return out
}

// LockSubcontract registers the subcontractor's attempt with its deposit
// locked (deposit_lock), then locks the agreed price from the contractor
// into escrow:sub:<subID> (subcontract_escrow).
func (m *Market) LockSubcontract(ctx context.Context, subID, contractorID, subAgentID, subAttemptID, subTicketID string, price int64) error {
	m.mu.Lock()
	if _, dup := m.subs[subID]; dup {
		m.mu.Unlock()
		return fmt.Errorf("subcontract %s already exists", subID)
	}
	m.mu.Unlock()
	if price <= 0 {
		return fmt.Errorf("subcontract %s: price must be > 0", subID)
	}
	if err := m.LockDeposit(ctx, subAttemptID, subAgentID, subTicketID, price, ""); err != nil {
		return err
	}
	err := m.transfer(ctx, events.AgentActor(contractorID), ledger.Move{From: ledger.AgentAccount(contractorID),
		To: ledger.EscrowAccount(SubEscrowRef(subID)), Amount: price, Reason: ledger.ReasonSubcontractEscrow, Ref: subID})
	if err != nil {
		// Undo the deposit so nothing stays locked for a subcontract that
		// never started.
		if a, terr := m.take(subAttemptID); terr == nil {
			if rerr := m.returnDeposit(ctx, subAttemptID, a); rerr != nil {
				return fmt.Errorf("%w (and returning the deposit: %v)", err, rerr)
			}
		}
		return err
	}
	m.mu.Lock()
	m.subs[subID] = &subcontract{contractorID: contractorID, attemptID: subAttemptID}
	m.mu.Unlock()
	return nil
}

// SettleSubcontract moves a subcontract's escrow and the subcontractor's
// deposit according to the outcome.
func (m *Market) SettleSubcontract(ctx context.Context, subID string, outcome SubOutcome) error {
	m.mu.Lock()
	s, ok := m.subs[subID]
	if ok && s.settled {
		ok = false
	}
	if ok {
		s.settled = true
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("subcontract %s is unknown or already settled", subID)
	}
	a, err := m.take(s.attemptID)
	if err != nil {
		return err
	}
	ref := SubEscrowRef(subID)
	switch outcome {
	case SubAccepted:
		if _, err := m.ledger.Release(ctx, events.ActorSystem, ref, ledger.AgentAccount(a.agentID), ledger.ReasonSubcontractPayment, subID); err != nil {
			return err
		}
		m.mu.Lock()
		a.paid = a.price
		m.mu.Unlock()
		return m.returnDeposit(ctx, s.attemptID, a)
	case SubRejected, SubCancelled:
		if _, err := m.ledger.Release(ctx, events.ActorSystem, ref, ledger.AgentAccount(s.contractorID), ledger.ReasonSubcontractRefund, subID); err != nil {
			return err
		}
		if outcome == SubCancelled {
			return m.returnDeposit(ctx, s.attemptID, a)
		}
		_, err := m.ledger.Release(ctx, events.ActorSystem, s.attemptID, ledger.PenaltyPool, ledger.ReasonDepositForfeit, s.attemptID)
		return err
	}
	return fmt.Errorf("unknown subcontract outcome %d", outcome)
}
