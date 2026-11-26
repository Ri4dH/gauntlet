package market

import (
	"context"
	"fmt"

	"gauntlet/internal/events"
	"gauntlet/internal/ledger"
)

// LockDeposit registers an awarded attempt and locks its deposit:
// deposit_lock agent -> escrow:<attempt>.
func (m *Market) LockDeposit(ctx context.Context, attemptID, agentID, ticketID string, price int64, raceGroup string) error {
	deposit := m.Deposit(price)
	m.mu.Lock()
	if _, dup := m.attempts[attemptID]; dup {
		m.mu.Unlock()
		return fmt.Errorf("attempt %s already has a deposit", attemptID)
	}
	m.attempts[attemptID] = &attempt{agentID: agentID, ticketID: ticketID, price: price, deposit: deposit, raceGroup: raceGroup}
	m.mu.Unlock()
	return m.transfer(ctx, events.AgentActor(agentID), ledger.Move{From: ledger.AgentAccount(agentID),
		To: ledger.EscrowAccount(attemptID), Amount: deposit, Reason: ledger.ReasonDepositLock, Ref: attemptID})
}

// Price returns the agreed price of an attempt.
func (m *Market) Price(attemptID string) (int64, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.attempts[attemptID]
	if !ok {
		return 0, false
	}
	return a.price, true
}

func (m *Market) returnDeposit(ctx context.Context, attemptID string, a *attempt) error {
	_, err := m.ledger.Release(ctx, events.ActorSystem, attemptID, ledger.AgentAccount(a.agentID), ledger.ReasonDepositReturn, attemptID)
	return err
}

// SettleMerged pays a merged attempt its price and returns its deposit. A
// fix ticket is paid first from its bug's clawback escrow
// (fix_bounty_funding), any shortfall from the client; the escrow's excess
// then goes to the penalty pool.
func (m *Market) SettleMerged(ctx context.Context, attemptID string) error {
	a, err := m.take(attemptID)
	if err != nil {
		return err
	}
	author := ledger.AgentAccount(a.agentID)
	remaining := a.price
	m.mu.Lock()
	bugID := m.fixEscrow[a.ticketID]
	m.mu.Unlock()
	if bugID != "" {
		esc := ledger.EscrowAccount("fix:" + bugID)
		fromEscrow := min(remaining, m.ledger.Balance(esc))
		if err := m.transfer(ctx, events.ActorSystem, ledger.Move{From: esc, To: author, Amount: fromEscrow,
			Reason: ledger.ReasonFixBountyFunding, Ref: attemptID}); err != nil {
			return err
		}
		remaining -= fromEscrow
		if _, err := m.ledger.Release(ctx, events.ActorSystem, "fix:"+bugID, ledger.PenaltyPool, ledger.ReasonFixBountyFunding, bugID); err != nil {
			return err
		}
	}
	if err := m.pay(ctx, author, remaining, ledger.ReasonPayment, attemptID); err != nil {
		return err
	}
	m.mu.Lock()
	a.paid = a.price
	m.mu.Unlock()
	return m.returnDeposit(ctx, attemptID, a)
}

// SettleFailed settles a failed attempt. An unresolved merge conflict
// returns the deposit (it is not the agent's fault); every other reason
// forfeits it to the penalty pool. Bug-claim failures use SettleBugClaim.
func (m *Market) SettleFailed(ctx context.Context, attemptID, reason string) error {
	if reason == "bug_claim" {
		return fmt.Errorf("use SettleBugClaim for verified bug claims")
	}
	a, err := m.take(attemptID)
	if err != nil {
		return err
	}
	if reason == "merge_conflict" {
		return m.returnDeposit(ctx, attemptID, a)
	}
	_, err = m.ledger.Release(ctx, events.ActorSystem, attemptID, ledger.PenaltyPool, ledger.ReasonDepositForfeit, attemptID)
	return err
}

// SettleBugClaim settles an attempt failed by a verified bug claim: the
// deposit goes to the reviewer (counted as bug bounty) and the client pays
// the reviewer ceil(bug_bonus_ratio × price).
func (m *Market) SettleBugClaim(ctx context.Context, attemptID, reviewerID string) error {
	a, err := m.take(attemptID)
	if err != nil {
		return err
	}
	reviewer := ledger.AgentAccount(reviewerID)
	if _, err := m.ledger.Release(ctx, events.ActorSystem, attemptID, reviewer, ledger.ReasonDepositForfeit, attemptID); err != nil {
		return err
	}
	return m.pay(ctx, reviewer, ledger.CeilMul(m.cfg.BugBonusRatio, a.price), ledger.ReasonBugBounty, attemptID)
}

// SettleRaceLost returns the deposit of the losing attempt of a race.
func (m *Market) SettleRaceLost(ctx context.Context, attemptID string) error {
	a, err := m.take(attemptID)
	if err != nil {
		return err
	}
	return m.returnDeposit(ctx, attemptID, a)
}

// ReviewFee returns ceil(review_fee_ratio × bounty).
func (m *Market) ReviewFee(bounty int64) int64 { return ledger.CeilMul(m.cfg.ReviewFeeRatio, bounty) }

// ReviewBudget is ceil(review_fee_ratio × bounty × 1.5) (docs/judge.md).
func (m *Market) ReviewBudget(bounty int64) int64 {
	return ledger.CeilMul(1.5, ledger.CeilMul(m.cfg.ReviewFeeRatio, bounty))
}

// PayReviewFee pays a reviewer for a review in valid format.
func (m *Market) PayReviewFee(ctx context.Context, reviewerID, ticketID string) error {
	t, ok := m.Ticket(ticketID)
	if !ok {
		return fmt.Errorf("unknown ticket %s", ticketID)
	}
	return m.pay(ctx, ledger.AgentAccount(reviewerID), m.ReviewFee(t.Bounty), ledger.ReasonReviewFee, ticketID)
}

// ChargeClaimFee charges a reviewer for a rejected bug claim, capped at the
// reviewer's balance (fees never push a balance below zero).
func (m *Market) ChargeClaimFee(ctx context.Context, reviewerID, claimID string) error {
	acc := ledger.AgentAccount(reviewerID)
	fee := min(m.cfg.ClaimFee, max(0, m.ledger.Balance(acc)))
	return m.transfer(ctx, events.AgentActor(reviewerID), ledger.Move{From: acc, To: ledger.PenaltyPool,
		Amount: fee, Reason: ledger.ReasonClaimFee, Ref: claimID})
}

// Clawback charges the author of an escaped bug ceil(penalty_multiplier ×
// price_paid) into escrow:fix:<bug> (even below zero) and links the fix
// ticket to that escrow. It returns the amount.
func (m *Market) Clawback(ctx context.Context, bugID, attemptID, fixTicketID string) (int64, error) {
	m.mu.Lock()
	a, ok := m.attempts[attemptID]
	if ok {
		m.fixEscrow[fixTicketID] = bugID
	}
	m.mu.Unlock()
	if !ok {
		return 0, fmt.Errorf("%w %s", ErrUnknownAttempt, attemptID)
	}
	amount := ledger.CeilMul(m.cfg.PenaltyMultiplier, a.paid)
	err := m.transfer(ctx, events.AgentActor(a.agentID), ledger.Move{From: ledger.AgentAccount(a.agentID),
		To: ledger.EscrowAccount("fix:" + bugID), Amount: amount, Reason: ledger.ReasonClawback, Ref: bugID})
	return amount, err
}

// ChargeRent charges rent_per_round to each living agent, capped at the
// agent's balance.
func (m *Market) ChargeRent(ctx context.Context, agentIDs []string) error {
	for _, id := range sortedCopy(agentIDs) {
		acc := ledger.AgentAccount(id)
		amount := min(m.cfg.RentPerRound, max(0, m.ledger.Balance(acc)))
		if err := m.transfer(ctx, events.AgentActor(id), ledger.Move{From: acc, To: ledger.RentSink,
			Amount: amount, Reason: ledger.ReasonRent, Ref: "rent"}); err != nil {
			return err
		}
	}
	return nil
}

// AgentState is what the bankruptcy check needs to know about an agent.
type AgentState struct {
	ID      string
	Busy    bool  // in an attempt, review or subcontract
	Fitness int64 // for the AgentEliminated event
}

// Bankruptcies runs the round-end check: an agent with no active work whose
// balance is negative, or who cannot afford the deposit on even the cheapest
// open ticket, is bankrupt and eliminated. It returns the eliminated IDs.
func (m *Market) Bankruptcies(ctx context.Context, agents []AgentState, openTicketIDs []string) ([]string, error) {
	cheapest := int64(-1)
	for _, id := range openTicketIDs {
		if t, ok := m.Ticket(id); ok {
			if d := m.MinDeposit(t.Bounty); cheapest < 0 || d < cheapest {
				cheapest = d
			}
		}
	}
	var out []string
	sorted := append([]AgentState(nil), agents...)
	sortAgents(sorted)
	for _, a := range sorted {
		if a.Busy {
			continue
		}
		bal := m.ledger.Balance(ledger.AgentAccount(a.ID))
		if bal >= 0 && (cheapest < 0 || bal >= cheapest) {
			continue
		}
		for _, p := range []events.Payload{
			events.AgentBankrupt{AgentID: a.ID, Balance: bal},
			events.AgentEliminated{AgentID: a.ID, Reason: "bankrupt", Fitness: a.Fitness},
		} {
			if err := m.rec.Record(ctx, events.ActorSystem, p); err != nil {
				return nil, err
			}
		}
		out = append(out, a.ID)
	}
	return out, nil
}

func sortAgents(a []AgentState) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j].ID < a[j-1].ID; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}
