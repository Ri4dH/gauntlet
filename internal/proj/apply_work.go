package proj

import (
	"strings"

	"gauntlet/internal/events"
)

// Ticket states (docs/economy.md, "Ticket lifecycle").
const (
	TicketCreated      = "created"
	TicketOpen         = "open"
	TicketAuctioning   = "auctioning"
	TicketAssigned     = "assigned"
	TicketInProgress   = "in_progress"
	TicketSubmitted    = "submitted"
	TicketGating       = "gating"
	TicketInReview     = "in_review"
	TicketQueued       = "queued"
	TicketMerged       = "merged"
	TicketUnassignable = "unassignable"
	TicketAwaitingUser = "awaiting_user"
)

func (s *State) ticket(id string) *Ticket { return s.tickets[id] }

// ticketOf returns the ticket of an attempt, if it is on the current board.
func (s *State) ticketOf(attemptID string) *Ticket {
	if a := s.attempts[attemptID]; a != nil {
		return s.tickets[a.TicketID]
	}
	return nil
}

func setTicket(t *Ticket, state string) {
	if t != nil && t.State != TicketMerged {
		t.State = state
	}
}

func (s *State) applyTickets(e events.Event, p events.Payload) {
	switch v := p.(type) {
	case *events.TicketCreated:
		if _, ok := s.tickets[v.TicketID]; !ok {
			s.ticketOrder = append(s.ticketOrder, v.TicketID)
		}
		s.tickets[v.TicketID] = &Ticket{ID: v.TicketID, Kind: v.Kind, Title: v.Title, Description: v.Description,
			AcceptanceCriteria: append([]string{}, v.AcceptanceCriteria...), Difficulty: v.Difficulty, Bounty: v.Bounty,
			Deps: append([]string{}, v.Deps...), State: TicketCreated, Assignees: []string{}, Bids: []Bid{}, Attempts: []string{},
			SourceBugID: v.SourceBugID, ParentAttemptID: v.ParentAttemptID, Generation: e.Generation}
	case *events.TicketOpened:
		setTicket(s.ticket(v.TicketID), TicketOpen)
	case *events.TicketReopened:
		if t := s.ticket(v.TicketID); t != nil {
			setTicket(t, TicketOpen)
			t.Reopened++
			t.Assignees = []string{}
		}
	case *events.TicketUnassignable:
		setTicket(s.ticket(v.TicketID), TicketUnassignable)
	case *events.BountyEscalated:
		if t := s.ticket(v.TicketID); t != nil {
			t.Bounty, t.Escalations = v.Bounty, v.Escalation
		}
	case *events.BidSubmitted:
		if t := s.ticket(v.TicketID); t != nil {
			setTicket(t, TicketAuctioning)
			t.Bids = append(t.Bids, Bid{AgentID: v.AgentID, Round: e.Round, Price: v.Price, Confidence: v.Confidence,
				EstTokens: v.EstTokens, Rationale: v.Rationale})
		}
	case *events.BidDeclined:
		if t := s.ticket(v.TicketID); t != nil {
			t.Bids = append(t.Bids, Bid{AgentID: v.AgentID, Round: e.Round, Declined: v.Reason})
		}
	case *events.AuctionResolved:
		if t := s.ticket(v.TicketID); t != nil {
			setTicket(t, TicketAssigned)
			t.Assignees = append([]string{}, v.WinnerIDs...)
			won := map[string]bool{}
			for _, id := range v.WinnerIDs {
				won[id] = true
			}
			for i := range t.Bids {
				b := &t.Bids[i]
				if b.Round != e.Round {
					continue
				}
				b.Effective = v.EffectivePrices[b.AgentID]
				b.Won = won[b.AgentID] && b.Declined == ""
			}
		}
	case *events.TicketMerged:
		if t := s.ticket(v.TicketID); t != nil {
			t.State, t.MergedAttempt, t.MergeCommit = TicketMerged, v.AttemptID, v.Commit
		}
	case *events.AttemptStarted:
		if t := s.ticket(v.TicketID); t != nil {
			setTicket(t, TicketInProgress)
			t.Attempts = append(t.Attempts, v.AttemptID)
		}
	case *events.AttemptSubmitted:
		setTicket(s.ticketOf(v.AttemptID), TicketSubmitted)
	case *events.GateRun:
		setTicket(s.ticketOf(v.AttemptID), TicketGating)
	case *events.ReviewAssigned:
		setTicket(s.ticketOf(v.AttemptID), TicketInReview)
	case *events.ReviewSubmitted:
		setTicket(s.ticketOf(v.AttemptID), TicketQueued)
	}
}

func (s *State) attempt(id string) *Attempt { return s.attempts[id] }

func (s *State) applyAttempts(e events.Event, p events.Payload) {
	switch v := p.(type) {
	case *events.AttemptStarted:
		isSub := strings.HasPrefix(v.TicketID, "SUB-")
		s.attempts[v.AttemptID] = &Attempt{ID: v.AttemptID, TicketID: v.TicketID, AgentID: v.AgentID, Runtime: v.Runtime,
			RaceGroup: v.RaceGroup, Generation: e.Generation, Round: e.Round, BudgetCredits: v.BudgetCredits, IsSub: isSub,
			State: AttemptWorking, BaseCommit: v.BaseCommit, Steps: []Step{}, Gates: []Gate{}, Violations: []events.Violation{},
			Conflicts: []string{}, Subcontracts: []string{}}
		if !isSub {
			s.metrics(v.AgentID, e.Generation).Attempts++
		}
	case *events.AttemptProgress:
		if a := s.attempt(v.AttemptID); a != nil {
			a.Steps = append(a.Steps, Step{Step: v.Step, Kind: v.Kind, Label: v.Label})
		}
	case *events.AttemptSubmitted:
		if a := s.attempt(v.AttemptID); a != nil {
			a.State, a.Summary = AttemptSubmitted, v.Summary
			a.Submissions++
			a.FilesChanged, a.LinesAdded, a.LinesRemoved = v.FilesChanged, v.LinesAdded, v.LinesRemoved
			if v.BaseCommit != "" {
				a.BaseCommit = v.BaseCommit
			}
			a.HeadCommit = v.HeadCommit
		}
	case *events.StaticCheckFailed:
		if a := s.attempt(v.AttemptID); a != nil {
			a.Violations = append([]events.Violation{}, v.Violations...)
		}
	case *events.GateRun:
		if a := s.attempt(v.AttemptID); a != nil {
			a.State = AttemptGating
			a.Gates = append(a.Gates, Gate{Passed: v.Passed, Visible: v.Visible, Hidden: v.Hidden, Retry: v.Retry})
		}
	case *events.ReviewAssigned:
		if a := s.attempt(v.AttemptID); a != nil {
			a.State = AttemptInReview
			a.Review = &Review{ReviewerID: v.ReviewerID, Claims: []Claim{}}
		}
	case *events.ReviewSubmitted:
		if a := s.attempt(v.AttemptID); a != nil {
			a.State = AttemptQueued
			if a.Review == nil {
				a.Review = &Review{Claims: []Claim{}}
			}
			a.Review.ReviewerID, a.Review.Verdict = v.ReviewerID, v.Verdict
			a.Review.CommentsCount, a.Review.ClaimsCount = v.CommentsCount, v.ClaimsCount
		}
	case *events.BugClaimSubmitted:
		if a := s.attempt(v.AttemptID); a != nil && a.Review != nil {
			a.Review.Claims = append(a.Review.Claims, Claim{ID: v.ClaimID, Status: "submitted"})
		}
	case *events.BugClaimVerified:
		s.resolveClaim(v.ClaimID, "verified", v.Reason)
	case *events.BugClaimRejected:
		s.resolveClaim(v.ClaimID, "rejected", v.Reason)
	case *events.MergeConflict:
		if a := s.attempt(v.AttemptID); a != nil {
			a.Conflicts = append([]string{}, v.Files...)
		}
	case *events.MergeSucceeded:
		if a := s.attempt(v.AttemptID); a != nil {
			a.State, a.MergeCommit = AttemptMerged, v.Commit
			s.metrics(a.AgentID, e.Generation).TicketsMerged++
		}
	case *events.AttemptFailed:
		if a := s.attempt(v.AttemptID); a != nil {
			a.State, a.FailReason = AttemptFailed, v.Reason
		}
	case *events.AttemptCancelled:
		if a := s.attempt(v.AttemptID); a != nil {
			a.State, a.CancelReason = AttemptCancelled, v.Reason
			if v.Reason == "race_lost" && !a.IsSub {
				s.metrics(a.AgentID, a.Generation).Attempts--
			}
		}
	case *events.SubcontractPosted:
		s.subs[v.SubID] = &Subcontract{ID: v.SubID, ContractorAttemptID: v.ContractorAttemptID, SubTicketID: v.SubTicketID, MaxPrice: v.MaxPrice}
		if a := s.attempt(v.ContractorAttemptID); a != nil {
			a.Subcontracts = append(a.Subcontracts, v.SubID)
			s.metrics(a.AgentID, e.Generation).SubcontractsGiven++
		}
	case *events.SubcontractAwarded:
		if sub := s.subs[v.SubID]; sub != nil {
			sub.AgentID, sub.Price = v.AgentID, v.Price
		}
		s.metrics(v.AgentID, e.Generation).SubcontractsTaken++
	case *events.SubcontractSettled:
		if sub := s.subs[v.SubID]; sub != nil {
			sub.Settled, sub.Accepted, sub.Reason = true, v.Accepted, v.Reason
			if v.Accepted && sub.AgentID != "" {
				s.metrics(sub.AgentID, e.Generation).SubcontractsAccepted++
			}
		}
	}
}

func (s *State) resolveClaim(claimID, status, reason string) {
	a := s.attempt(s.claims[claimID])
	if a == nil || a.Review == nil {
		return
	}
	for i := range a.Review.Claims {
		if a.Review.Claims[i].ID == claimID {
			a.Review.Claims[i].Status, a.Review.Claims[i].Reason = status, reason
		}
	}
}
