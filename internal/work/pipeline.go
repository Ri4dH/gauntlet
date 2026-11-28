package work

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/market"
	"gauntlet/internal/review"
	"gauntlet/internal/runtime"
)

// pipeline runs the sequential part of the judge pipeline for the round's
// attempts, in (ticket priority, attempt ID) order: review, the merge queue,
// post-merge regression and attribution, and settlement.
func (g *Generation) pipeline(ctx context.Context, atts []*attempt) error {
	ordered := g.pipelineOrder(atts)
	done := map[*attempt]bool{}
	for _, a := range ordered {
		if done[a] {
			continue
		}
		group := []*attempt{a}
		if a.raceGroup != "" {
			for _, b := range ordered {
				if b != a && b.raceGroup == a.raceGroup {
					group = append(group, b)
				}
			}
		}
		for _, m := range group {
			done[m] = true
		}
		if err := g.finishGroup(ctx, group); err != nil {
			return err
		}
	}
	return nil
}

// pipelineOrder sorts by ticket priority (bounty desc, ticket ID), then
// attempt ID.
func (g *Generation) pipelineOrder(atts []*attempt) []*attempt {
	out := append([]*attempt(nil), atts...)
	bounty := func(id string) int64 {
		t, _ := g.env.Market.Ticket(id)
		return t.Bounty
	}
	sort.SliceStable(out, func(i, j int) bool {
		bi, bj := bounty(out[i].ticketID), bounty(out[j].ticketID)
		if bi != bj {
			return bi > bj
		}
		if out[i].ticketID != out[j].ticketID {
			return out[i].ticketID < out[j].ticketID
		}
		return out[i].id < out[j].id
	})
	return out
}

// finishGroup reviews the passing attempts of one ticket (one attempt, or
// the two of a race), merges the cheapest survivor, cancels the other and
// settles the failures.
func (g *Generation) finishGroup(ctx context.Context, group []*attempt) error {
	var passing []*attempt
	for _, a := range group {
		if a.fail != "" {
			continue
		}
		ok, err := g.review(ctx, a, group)
		if err != nil {
			return err
		}
		if ok {
			passing = append(passing, a)
		}
	}
	for _, a := range group {
		if a.fail != "" && a.fail != "bug_claim" {
			if err := g.failAttempt(ctx, a); err != nil {
				return err
			}
		}
	}
	sort.SliceStable(passing, func(i, j int) bool {
		ci, cj := g.env.Meter.BudgetSpent(passing[i].id), g.env.Meter.BudgetSpent(passing[j].id)
		if ci != cj {
			return ci < cj
		}
		return passing[i].id < passing[j].id
	})
	for _, loser := range passing[min(1, len(passing)):] {
		if err := g.env.Rec.Record(ctx, events.ActorSystem, events.AttemptCancelled{AttemptID: loser.id, Reason: "race_lost"}); err != nil {
			return err
		}
		if err := g.env.Market.SettleRaceLost(ctx, loser.id); err != nil {
			return err
		}
	}
	merged := false
	if len(passing) > 0 && g.mustPark(passing[0]) {
		g.park(passing[0]) // Workspace: the user decides (Decide)
		return nil
	}
	if len(passing) > 0 {
		a := passing[0]
		ok, err := g.merge(ctx, a)
		if err != nil {
			return err
		}
		if ok {
			merged = true
		} else if err := g.failAttempt(ctx, a); err != nil {
			return err
		}
	}
	if !merged {
		reason := "failed"
		for _, a := range group {
			if a.fail != "" {
				reason = a.fail
				break
			}
		}
		g.board.Reopen(group[0].ticketID)
		if err := g.env.Rec.Record(ctx, events.ActorSystem, events.TicketReopened{TicketID: group[0].ticketID, Reason: reason}); err != nil {
			return err
		}
	}
	return nil
}

// failAttempt records AttemptFailed and settles the deposit. Verified bug
// claims are recorded and settled by the reviewer.
func (g *Generation) failAttempt(ctx context.Context, a *attempt) error {
	if err := g.env.Rec.Record(ctx, events.ActorSystem, events.AttemptFailed{AttemptID: a.id, Reason: a.fail}); err != nil {
		return err
	}
	if a.note.Kind == "" {
		a.note = evolution.Failure{Kind: a.fail, Summary: "attempt failed: " + a.fail}
	}
	g.addFailure(a.agentID, a.note)
	return g.env.Market.SettleFailed(ctx, a.id, a.fail)
}

// review runs peer review. It returns false if the attempt failed (a
// verified bug claim, or a revision after request_changes that did not get
// through static checks and the gate).
func (g *Generation) review(ctx context.Context, a *attempt, group []*attempt) (bool, error) {
	author, ok := g.env.Roster.Get(a.agentID)
	if !ok {
		return false, fmt.Errorf("work: unknown author %s", a.agentID)
	}
	var exclude []string
	if g.env.Subs != nil {
		exclude = append(exclude, g.env.Subs.Subcontractors(a.id)...)
	}
	for _, m := range group {
		exclude = append(exclude, m.agentID)
	}
	diff, err := g.env.Repo.Diff(ctx, a.wt.Base, a.head)
	if err != nil {
		return false, err
	}
	bounty := int64(0)
	if t, ok := g.env.Market.Ticket(a.ticketID); ok {
		bounty = t.Bounty
	}
	visible := fmt.Sprintf("visible tests: %d passed, %d failed", a.gate.Visible.Passed, a.gate.Visible.Failed)
	out, err := g.env.Reviewer.Review(ctx, review.Request{Attempt: a.judgeAttempt(), Author: g.env.Roster.Candidate(author),
		Candidates: g.env.Roster.Candidates(), Exclude: exclude, Ticket: a.view, Bounty: bounty, Diff: diff, VisibleResults: visible})
	if err != nil {
		return false, err
	}
	a.disputed = out.Disputed
	if out.Verified != nil {
		a.fail = "bug_claim"
		g.addFailure(a.agentID, evolution.Failure{Kind: "bug_claim", Summary: out.Verified.Title})
		return false, nil
	}
	if out.Verdict != "request_changes" || !a.genome.Traits.ReviseOnReview {
		return true, nil
	}
	fb := runtime.Feedback{Kind: runtime.FeedbackReview, Untrusted: true,
		Text: "The reviewer requested changes:\n" + review.CommentsFeedback(out.Comments)}
	ok, reason, err := g.runTurn(ctx, a, []runtime.Feedback{fb})
	if err != nil {
		return false, err
	}
	if !ok {
		a.fail = reason
		return false, nil
	}
	if err := g.gateLoop(ctx, a); err != nil {
		return false, err
	}
	return a.fail == "", nil
}

// merge runs the merge queue for one attempt: one conflict-resolution turn
// on a conflict, and gate retries if main moved and the re-run gate fails.
// It reports whether the attempt merged; otherwise a.fail is set.
func (g *Generation) merge(ctx context.Context, a *attempt) (bool, error) {
	conflictTurn := false
	for {
		res, err := g.env.Judge.Merge(ctx, a.judgeAttempt())
		if err != nil {
			return false, err
		}
		switch {
		case res.Merged:
			a.merged = res.Commit
			return true, g.settleMerge(ctx, a)
		case len(res.Conflicts) > 0:
			if conflictTurn {
				a.fail = "merge_conflict"
				return false, nil
			}
			conflictTurn = true
			if err := g.resolveConflict(ctx, a, res.Conflicts); err != nil {
				return false, err
			}
		case res.Gate != nil:
			a.gate = *res.Gate
			a.note = evolution.Failure{Kind: "gate", Summary: clipRunes(res.Gate.Feedback, 300)}
			reason := "gate"
			if conflictTurn {
				reason = "merge_conflict"
			}
			ok, err := g.retry(ctx, a, runtime.Feedback{Kind: runtime.FeedbackGate, Text: res.Gate.Feedback}, reason)
			if err != nil || !ok {
				return false, err
			}
			if err := g.gateLoop(ctx, a); err != nil {
				return false, err
			}
		default:
			return false, errors.New("work: merge neither merged nor failed")
		}
		if a.fail != "" {
			if conflictTurn {
				a.fail = "merge_conflict"
			}
			return false, nil
		}
	}
}

// resolveConflict rebases the worktree onto main (leaving conflict markers)
// and gives the author one turn to resolve them, then re-runs static checks
// and the gate. Any failure after a conflict counts as merge_conflict.
func (g *Generation) resolveConflict(ctx context.Context, a *attempt, files []string) error {
	marked, err := a.wt.Rebase(ctx, g.env.Cfg.Branch)
	if err != nil {
		return err
	}
	if len(marked) == 0 {
		marked = files
	}
	fb := runtime.Feedback{Kind: runtime.FeedbackConflict, Text: "Your change conflicts with changes merged to main since you started. " +
		"Your worktree is now based on the current main; resolve the conflict markers in these files and submit:\n- " +
		strings.Join(marked, "\n- ")}
	ok, _, err := g.runTurn(ctx, a, []runtime.Feedback{fb})
	if err != nil {
		return err
	}
	if !ok {
		a.fail = "merge_conflict"
		return nil
	}
	return g.gateLoop(ctx, a)
}

// settleMerge pays the author, then runs the post-merge regression and
// attribution: clawbacks and fix tickets for escaped bugs.
func (g *Generation) settleMerge(ctx context.Context, a *attempt) error {
	if err := g.env.Market.SettleMerged(ctx, a.id); err != nil {
		return err
	}
	g.board.Merge(a.ticketID)
	if g.env.OnMerged != nil {
		if err := g.env.OnMerged(ctx, a.ticketID, a.id, a.merged); err != nil {
			return err
		}
	}
	reg, err := g.env.Judge.Regression(ctx, a.merged)
	if err != nil {
		return err
	}
	bugs, err := g.env.Judge.Attribute(ctx, reg)
	if err != nil {
		return err
	}
	for _, b := range bugs {
		if _, err := g.env.Market.Clawback(ctx, b.ID, b.AttemptID, b.Fix.ID); err != nil && !errors.Is(err, market.ErrUnknownAttempt) {
			return err
		}
		if err := g.env.Market.AddTicket(ctx, market.Ticket{ID: b.Fix.ID, Title: b.Fix.Title, Description: b.Fix.Description,
			Difficulty: b.Fix.Difficulty, Bounty: b.Fix.Bounty}); err != nil {
			return err
		}
		g.board.Add(BoardTicket{ID: b.Fix.ID, Title: b.Fix.Title, Description: b.Fix.Description,
			Difficulty: b.Fix.Difficulty, Deps: b.Fix.Deps, Kind: "fix"})
		names := make([]string, len(b.Tests))
		for i, t := range b.Tests {
			if k := strings.LastIndex(t, "::"); k >= 0 {
				t = t[k+2:]
			}
			names[i] = t
		}
		g.addFailure(b.AgentID, evolution.Failure{Kind: "escaped_bug", Summary: clipRunes(strings.Join(names, ", "), 300)})
	}
	return nil
}
