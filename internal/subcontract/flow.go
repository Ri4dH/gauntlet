package subcontract

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gauntlet/internal/events"
	"gauntlet/internal/ledger"
	"gauntlet/internal/market"
	"gauntlet/internal/runtime"
)

// Settlement reasons (SubcontractSettled.reason).
const (
	ReasonAccepted         = "accepted"
	ReasonAcceptanceFailed = "acceptance_failed"
	ReasonNoBids           = "no_bids"
	ReasonCancelled        = "cancelled"
)

const maxOutputShown = 2000

// Subcontract runs one subcontract for a contractor's attempt and blocks
// until it settles or the subcontract timeout passes. Validation failures
// are *ValidationError; other errors mean the orchestrator failed or the
// contractor's context ended (escrow is settled either way).
func (m *Manager) Subcontract(ctx context.Context, c Contract, req runtime.SubcontractRequest) (runtime.SubcontractResult, error) {
	if c.Worktree == nil {
		return runtime.SubcontractResult{}, errors.New("subcontract: the contract has no worktree")
	}
	m.mu.Lock()
	st := m.state(c.AttemptID)
	if err := m.validate(c, req, st); err != nil {
		m.mu.Unlock()
		return runtime.SubcontractResult{}, err
	}
	st.count++
	st.committed += req.MaxPrice // reserved until the price is known
	m.seq++
	subID := fmt.Sprintf("%s-s%d", c.AttemptID, st.count)
	ticketID := fmt.Sprintf("SUB-%03d", m.seq)
	m.mu.Unlock()
	reserved := req.MaxPrice
	unreserve := func() {
		m.mu.Lock()
		st.committed -= reserved
		m.mu.Unlock()
	}

	snap, err := m.snapshot(ctx, c, subID)
	if err != nil {
		unreserve()
		return runtime.SubcontractResult{}, err
	}
	t := market.Ticket{ID: ticketID, Title: strings.TrimSpace(req.Title), Description: description(c, req),
		Difficulty: min(5, max(1, c.Difficulty)), Bounty: req.MaxPrice}
	for _, p := range []events.Payload{
		events.TicketCreated{TicketID: t.ID, Kind: "sub", Title: t.Title, Difficulty: t.Difficulty, Bounty: t.Bounty,
			Deps: []string{}, ParentAttemptID: c.AttemptID},
		events.SubcontractPosted{SubID: subID, ContractorAttemptID: c.AttemptID, SubTicketID: t.ID, MaxPrice: req.MaxPrice},
	} {
		if err := m.record(ctx, events.AgentActor(c.AgentID), p); err != nil {
			unreserve()
			return runtime.SubcontractResult{}, err
		}
	}

	winner, ok, err := m.award(ctx, c, t)
	if err != nil || !ok {
		unreserve()
		if err != nil {
			return runtime.SubcontractResult{}, err
		}
		err := m.record(ctx, events.ActorSystem, events.SubcontractSettled{SubID: subID, Accepted: false, Reason: ReasonNoBids})
		return runtime.SubcontractResult{Summary: "No agent took the subcontract. Nothing was charged."}, err
	}
	defer m.o.Pool.Release(winner.AgentID)
	m.mu.Lock()
	st.committed += winner.Price - reserved
	reserved = winner.Price
	st.subs = append(st.subs, winner.AgentID)
	m.mu.Unlock()
	if err := m.record(ctx, events.ActorSystem, events.SubcontractAwarded{SubID: subID, AgentID: winner.AgentID, Price: winner.Price}); err != nil {
		unreserve()
		return runtime.SubcontractResult{}, err
	}
	if err := m.o.Market.LockSubcontract(ctx, subID, c.AgentID, winner.AgentID, subID, t.ID, winner.Price); err != nil {
		unreserve()
		return runtime.SubcontractResult{}, err
	}

	v, runErr := m.run(ctx, c, req, subID, t, snap, winner)
	// Settle even if the contractor's context ended.
	sctx := context.WithoutCancel(ctx)
	res, err := m.settle(sctx, c, subID, snap, v)
	if v.outcome != market.SubAccepted {
		unreserve()
	}
	if runErr != nil {
		return runtime.SubcontractResult{}, errors.Join(runErr, err)
	}
	return res, err
}

func (m *Manager) record(ctx context.Context, actor string, p events.Payload) error {
	if err := m.o.Recorder.Record(ctx, actor, p); err != nil {
		return fmt.Errorf("subcontract: record %s: %w", p.EventType(), err)
	}
	return nil
}

// snapshot commits the contractor's current worktree on top of its base
// without touching the contractor's branch.
func (m *Manager) snapshot(ctx context.Context, c Contract, subID string) (string, error) {
	diff, err := c.Worktree.Diff(ctx)
	if err != nil {
		return "", fmt.Errorf("subcontract: snapshot: %w", err)
	}
	if strings.TrimSpace(diff) == "" {
		return c.Worktree.Base, nil
	}
	commit, err := m.o.Repo.ApplyPatch(ctx, c.Worktree.Base, diff, "subcontract snapshot "+subID)
	if err != nil {
		return "", fmt.Errorf("subcontract: snapshot: %w", err)
	}
	return commit, nil
}

// description is the sub ticket's text. Everything the contractor wrote is
// wrapped as untrusted content.
func description(c Contract, req runtime.SubcontractRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Another agent is paying you to do part of its ticket %s. It wrote:\n", c.TicketID)
	var in strings.Builder
	in.WriteString(strings.TrimSpace(req.Instructions))
	if len(req.Files) > 0 {
		in.WriteString("\n\nRelevant files: " + strings.Join(req.Files, ", "))
	}
	in.WriteString("\n\nAcceptance command (must exit 0 from /work): " + req.AcceptanceCommand)
	b.WriteString(runtime.WrapUntrusted(in.String()))
	b.WriteString("\nYou are paid only if the acceptance command passes on your result.")
	return b.String()
}

// award runs the mini-auction among idle agents other than the contractor
// and claims the best bidder that is still idle.
func (m *Manager) award(ctx context.Context, c Contract, t market.Ticket) (market.Bid, bool, error) {
	bids, err := m.o.Market.CollectBids(ctx, m.o.Bids, []market.Ticket{t}, m.o.Pool.Idle(c.AgentID), m.o.Stats)
	if err != nil {
		return market.Bid{}, false, err
	}
	m.mu.Lock()
	ranked := m.o.Market.RankBids(bids, m.o.Stats, m.o.RNG)
	m.mu.Unlock()
	for _, b := range ranked {
		if b.AgentID != c.AgentID && m.o.Pool.Claim(b.AgentID) {
			return b, true, nil
		}
	}
	return market.Bid{}, false, nil
}

// verdict is how the subcontractor's work ended.
type verdict struct {
	outcome    market.SubOutcome
	reason     string // SubcontractSettled.reason
	failReason string // AttemptFailed.reason when rejected
	head       string
	summary    string
	output     string // acceptance output when it failed
	exitCode   int
}

// run executes the subcontractor's attempt and the acceptance check. A
// non-nil error comes with a SubCancelled verdict.
func (m *Manager) run(ctx context.Context, c Contract, req runtime.SubcontractRequest, subID string, t market.Ticket, snap string, w market.Bid) (verdict, error) {
	runCtx, cancel := context.WithTimeout(ctx, m.o.Config.Timeout)
	defer cancel()
	budget := m.o.Market.AttemptBudget(m.o.Ledger.Balance(ledger.AgentAccount(w.AgentID)), w.Price, m.o.Config.BudgetCeiling)
	if err := m.record(ctx, events.ActorSystem, events.AttemptStarted{AttemptID: subID, TicketID: t.ID, AgentID: w.AgentID,
		Runtime: m.o.Config.Runtime, BudgetCredits: budget, BaseCommit: snap}); err != nil {
		return verdict{outcome: market.SubCancelled, reason: ReasonCancelled}, err
	}
	stopped := func(err error) (verdict, error, bool) {
		switch {
		case ctx.Err() != nil:
			return verdict{outcome: market.SubCancelled, reason: ReasonCancelled}, ctx.Err(), true
		case errors.Is(runCtx.Err(), context.DeadlineExceeded):
			return verdict{outcome: market.SubRejected, reason: runtime.FailTimeout, failReason: runtime.FailTimeout}, nil, true
		case err != nil:
			return verdict{outcome: market.SubCancelled, reason: ReasonCancelled}, err, true
		}
		return verdict{}, nil, false
	}
	wr, err := m.o.Worker.Work(runCtx, Job{AttemptID: subID, AgentID: w.AgentID, Ticket: runtime.TicketView{
		ID: t.ID, Title: t.Title, Description: t.Description, Difficulty: t.Difficulty}, Base: snap, Price: w.Price, Budget: budget})
	if v, err, done := stopped(err); done {
		return v, err
	}
	if !wr.Submitted {
		reason := wr.FailReason
		if reason == "" {
			reason = runtime.FailNoSubmission
		}
		return verdict{outcome: market.SubRejected, reason: reason, failReason: reason}, nil
	}
	if st, err := m.o.Repo.DiffStat(ctx, snap, wr.Head); err == nil {
		if err := m.record(ctx, events.AgentActor(w.AgentID), events.AttemptSubmitted{AttemptID: subID, Summary: wr.Summary,
			FilesChanged: len(st.Files), LinesAdded: st.Added, LinesRemoved: st.Removed, BaseCommit: snap, HeadCommit: wr.Head}); err != nil {
			return verdict{outcome: market.SubCancelled, reason: ReasonCancelled}, err
		}
	} else {
		return verdict{outcome: market.SubCancelled, reason: ReasonCancelled}, err
	}
	acc, err := m.o.Acceptor.RunAcceptance(runCtx, wr.Head, req.AcceptanceCommand)
	if v, err, done := stopped(err); done {
		return v, err
	}
	v := verdict{head: wr.Head, summary: wr.Summary, exitCode: acc.ExitCode}
	if acc.ExitCode != 0 {
		v.outcome, v.reason, v.failReason, v.output = market.SubRejected, ReasonAcceptanceFailed, "gate", acc.Output
		return v, nil
	}
	v.outcome, v.reason = market.SubAccepted, ReasonAccepted
	return v, nil
}

// settle moves the money, applies accepted work to the contractor's
// worktree and builds the tool result.
func (m *Manager) settle(ctx context.Context, c Contract, subID, snap string, v verdict) (runtime.SubcontractResult, error) {
	var res runtime.SubcontractResult
	switch v.outcome {
	case market.SubAccepted:
		patch, err := m.o.Repo.Diff(ctx, snap, v.head)
		if err != nil {
			return res, err
		}
		res.Accepted = true
		res.PatchApplied = c.Worktree.Apply(ctx, patch) == nil
		res.Summary = "The work passed your acceptance command."
		if res.PatchApplied {
			res.Summary += " Its changes are now in your worktree."
		} else {
			res.Summary += " Its patch did not apply to your worktree; it is in patch_text."
			res.PatchText = runtime.WrapUntrusted(patch)
		}
		if s := strings.TrimSpace(v.summary); s != "" {
			res.Summary += "\nThe subcontractor's summary:\n" + runtime.WrapUntrusted(s)
		}
	case market.SubRejected:
		if err := m.record(ctx, events.ActorSystem, events.AttemptFailed{AttemptID: subID, Reason: v.failReason}); err != nil {
			return res, err
		}
		res.Summary = rejectedSummary(v)
	case market.SubCancelled:
		if err := m.record(ctx, events.ActorSystem, events.AttemptCancelled{AttemptID: subID, Reason: "contractor_ended"}); err != nil {
			return res, err
		}
		res.Summary = "The subcontract was cancelled. Your escrow was refunded."
	}
	if err := m.o.Market.SettleSubcontract(ctx, subID, v.outcome); err != nil {
		return res, err
	}
	err := m.record(ctx, events.ActorSystem, events.SubcontractSettled{SubID: subID, Accepted: res.Accepted, Reason: v.reason})
	return res, err
}

func rejectedSummary(v verdict) string {
	var s string
	switch v.reason {
	case ReasonAcceptanceFailed:
		s = fmt.Sprintf("The work failed your acceptance command (exit code %d).", v.exitCode)
		if out := strings.TrimSpace(v.output); out != "" {
			if len(out) > maxOutputShown {
				out = "…" + out[len(out)-maxOutputShown:]
			}
			s += " Its output:\n" + runtime.WrapUntrusted(out)
		}
	case runtime.FailTimeout:
		s = "The subcontractor did not finish before the subcontract timeout."
	default:
		s = fmt.Sprintf("The subcontractor did not deliver (%s).", v.reason)
	}
	return s + "\nYour escrow was refunded and nothing was applied to your worktree."
}
