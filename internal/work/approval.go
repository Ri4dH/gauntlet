package work

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/review"
)

// Workspace mode (docs/workspace.md): an attempt that passed the gate and
// review waits for the user ("awaiting_user") when require_user_approval is
// set or a bug claim is disputed. It is parked across rounds; its worktree
// and container are gone, but its commits and its locked deposit remain.

// ErrNotAwaiting is returned for a decision on an attempt that is not waiting.
var ErrNotAwaiting = errors.New("the attempt is not awaiting a decision")

type parked struct {
	a        *attempt
	disputed []review.Disputed
}

// park keeps an attempt for the user's decision.
func (g *Generation) park(a *attempt) {
	if g.parked == nil {
		g.parked = map[string]*parked{}
	}
	g.parked[a.id] = &parked{a: a, disputed: a.disputed}
}

// mustPark reports whether a passing attempt waits for the user.
func (g *Generation) mustPark(a *attempt) bool {
	return g.env.Cfg.UserApproval || len(a.disputed) > 0
}

// Awaiting lists the attempts waiting for the user, sorted.
func (g *Generation) Awaiting() []string {
	out := make([]string, 0, len(g.parked))
	for id := range g.parked {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// IsAwaiting reports whether an attempt waits for the user.
func (g *Generation) IsAwaiting(attemptID string) bool { _, ok := g.parked[attemptID]; return ok }

// DisputedClaim finds the waiting attempt that has a disputed claim.
func (g *Generation) DisputedClaim(claimID string) (string, bool) {
	for id, p := range g.parked {
		for _, d := range p.disputed {
			if d.Claim.ID == claimID {
				return id, true
			}
		}
	}
	return "", false
}

// Decide applies the user's decision on a waiting attempt. Accept merges it
// into the integration branch (claims still disputed are judged not to be
// bugs), pays it and calls Env.OnMerged; if it no longer merges cleanly or
// no longer passes the gate, it fails. Reject fails it with user_rejected
// (the deposit is forfeited) and reopens the ticket with the reason added
// to its description.
func (g *Generation) Decide(ctx context.Context, attemptID string, accept bool, reason string) error {
	p, ok := g.parked[attemptID]
	if !ok {
		return ErrNotAwaiting
	}
	a := p.a
	decision := "reject"
	if accept {
		decision = "accept"
	}
	if err := g.env.Rec.Record(ctx, events.ActorUser, events.UserDecision{AttemptID: a.id, Decision: decision, Reason: reason}); err != nil {
		return err
	}
	delete(g.parked, attemptID)
	if !accept {
		a.fail = "user_rejected"
		a.note = evolution.Failure{Kind: "user_rejected", Summary: clipRunes(reason, 300)}
		if err := g.failAttempt(ctx, a); err != nil {
			return err
		}
		g.board.AppendDescription(a.ticketID, "\n\nPrevious attempt rejected because: "+reason)
		return g.reopen(ctx, a.ticketID, "user_rejected")
	}
	for _, d := range p.disputed {
		if err := g.env.Reviewer.ResolveDisputed(ctx, a.id, d.Claim, false); err != nil {
			return err
		}
	}
	res, err := g.env.Judge.Merge(ctx, a.judgeAttempt())
	if err != nil {
		return err
	}
	if !res.Merged {
		a.fail = "merge_conflict"
		if res.Gate != nil {
			a.fail = "gate"
		}
		if err := g.failAttempt(ctx, a); err != nil {
			return err
		}
		return g.reopen(ctx, a.ticketID, a.fail)
	}
	a.merged = res.Commit
	return g.settleMerge(ctx, a)
}

// ResolveClaim applies the user's decision on a disputed claim. A valid bug
// fails the attempt (bug_claim) and reopens its ticket; otherwise the claim
// is rejected and the attempt keeps waiting.
func (g *Generation) ResolveClaim(ctx context.Context, claimID string, valid bool) error {
	attemptID, ok := g.DisputedClaim(claimID)
	if !ok {
		return ErrNotAwaiting
	}
	p := g.parked[attemptID]
	for i, d := range p.disputed {
		if d.Claim.ID != claimID {
			continue
		}
		if err := g.env.Reviewer.ResolveDisputed(ctx, attemptID, d.Claim, valid); err != nil {
			return err
		}
		p.disputed = append(p.disputed[:i], p.disputed[i+1:]...)
		break
	}
	if !valid {
		if len(p.disputed) == 0 && !g.env.Cfg.UserApproval {
			delete(g.parked, attemptID) // nothing left for the user to decide
			return g.mergeParked(ctx, p.a)
		}
		return nil
	}
	delete(g.parked, attemptID)
	g.addFailure(p.a.agentID, evolution.Failure{Kind: "bug_claim", Summary: "the user confirmed a reviewer's bug claim"})
	return g.reopen(ctx, p.a.ticketID, "bug_claim")
}

func (g *Generation) mergeParked(ctx context.Context, a *attempt) error {
	res, err := g.env.Judge.Merge(ctx, a.judgeAttempt())
	if err != nil {
		return err
	}
	if !res.Merged {
		a.fail = "merge_conflict"
		if res.Gate != nil {
			a.fail = "gate"
		}
		if err := g.failAttempt(ctx, a); err != nil {
			return err
		}
		return g.reopen(ctx, a.ticketID, a.fail)
	}
	a.merged = res.Commit
	return g.settleMerge(ctx, a)
}

func (g *Generation) reopen(ctx context.Context, ticketID, reason string) error {
	g.board.Reopen(ticketID)
	return g.env.Rec.Record(ctx, events.ActorSystem, events.TicketReopened{TicketID: ticketID, Reason: reason})
}

// AddTicket puts a new ticket (a confirmed request) on the board.
func (g *Generation) AddTicket(t BoardTicket) { g.board.Add(t) }

// HasWork reports whether a round could award anything: a ticket that is
// open or ready to open.
func (g *Generation) HasWork() bool {
	return len(g.board.Open()) > 0 || len(g.board.OpenReady()) > 0
}

// MergedCount is how many tickets merged in this generation.
func (g *Generation) MergedCount() int { return g.board.Merged("") }

// PlayRound plays one round (Workspace mode drives rounds one at a time).
func (g *Generation) PlayRound(ctx context.Context, round int) error {
	g.setRound(round)
	return g.round(ctx, round)
}

// capTickets drops tickets whose attempt budgets have used up the
// per-ticket cap (Workspace: per_request_max_usd) and marks them unassignable.
func (g *Generation) capTickets(ctx context.Context, open []string) ([]string, error) {
	limit := g.env.Cfg.TicketCap
	if limit <= 0 {
		return open, nil
	}
	out := open[:0:0]
	for _, id := range open {
		if g.ticketSpent[id] < limit {
			out = append(out, id)
			continue
		}
		g.board.MarkUnassignable(id)
		if err := g.env.Rec.Record(ctx, events.ActorSystem, events.TicketUnassignable{TicketID: id}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ticketBudget caps an attempt's budget by what is left of its ticket's cap.
func (g *Generation) ticketBudget(ticketID string, budget int64) int64 {
	if g.env.Cfg.TicketCap <= 0 {
		return budget
	}
	return max(1, min(budget, g.env.Cfg.TicketCap-g.ticketSpent[ticketID]))
}

func (g *Generation) String() string { return fmt.Sprintf("generation %d", g.gen) }

// DisputedClaims lists the claims waiting for the user, sorted.
func (g *Generation) DisputedClaims() []string {
	var out []string
	for _, p := range g.parked {
		for _, d := range p.disputed {
			out = append(out, d.Claim.ID)
		}
	}
	sort.Strings(out)
	return out
}

// Unmerged returns the tickets that have not merged, in board order (a
// Workspace generation carries them into the next).
func (g *Generation) Unmerged() []BoardTicket {
	var out []BoardTicket
	for _, id := range g.board.order {
		if t := g.board.tickets[id]; t.State != StateMerged {
			out = append(out, *t)
		}
	}
	return out
}
