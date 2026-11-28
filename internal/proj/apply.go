package proj

import (
	"encoding/json"
	"strings"

	"gauntlet/internal/events"
	"gauntlet/internal/ledger"
	"gauntlet/internal/market"
)

// Apply folds one event. Events of unknown or undecodable types are skipped
// (the store validated them on append).
func (s *State) Apply(e events.Event) {
	p, err := e.Decode()
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.Seq > s.season.LastSeq {
		s.season.LastSeq = e.Seq
	}
	if e.Generation > 0 && e.Generation >= s.season.Generation {
		s.season.Generation = e.Generation
	}
	_ = s.lineage.Apply(e)
	switch v := p.(type) {
	case *events.SeasonStarted:
		s.season.ID, s.season.Mode, s.season.Seed = v.SeasonID, v.Mode, v.Seed
		s.season.Control, s.season.ConfigHash, s.season.Started = v.Control, v.ConfigHash, true
	case *events.SeasonEnded:
		s.season.Ended, s.season.EndReason = true, v.Reason
	case *events.GenerationStarted:
		s.season.Generation, s.season.Round = v.Generation, 0
		s.tickets, s.ticketOrder = map[string]*Ticket{}, nil
		s.generations = append(s.generations, &Generation{Generation: v.Generation, BaseCommit: v.BaseCommit})
	case *events.GenerationEnded:
		if g := s.gen(v.Generation); g != nil {
			g.Ended, g.Stats = true, v.Stats
		}
		for _, a := range s.agents {
			if a.Alive {
				s.metrics(a.ID, v.Generation).GenerationsSurvived++
			}
			if a.State == AgentBidding { // bids of the last round that never reached an auction
				a.State = AgentIdle
			}
		}
		s.bidding = map[string]bool{}
	case *events.RoundStarted:
		s.season.Round = v.Round
		if g := s.gen(e.Generation); g != nil {
			g.Rounds = v.Round
		}
	case *events.RoundEnded:
		for _, a := range s.agents {
			if a.Alive {
				s.metrics(a.ID, e.Generation).RoundsSurvived++
			}
		}
	case *events.Transfer:
		s.applyTransfer(e, *v)
	case *events.TokensMetered:
		s.season.SpendCredits += v.Cost
		s.season.SpendUSD = ledger.CreditsToUSD(s.season.SpendCredits)
		if v.AgentID != "" && strings.HasPrefix(v.Account, "agent:") {
			m := s.metrics(v.AgentID, e.Generation)
			m.CostTotal += v.Cost
			m.TokensTotal += v.InputTokens + v.OutputTokens + v.CacheReadTokens + v.CacheWriteTokens
		}
		if a := s.attempts[v.AttemptID]; a != nil {
			a.Cost += v.Cost
			a.Tokens += v.InputTokens + v.OutputTokens + v.CacheReadTokens + v.CacheWriteTokens
		}
	default:
		s.applyAgents(e, p)
		s.applyTickets(e, p)
		s.applyAttempts(e, p)
	}
}

func (s *State) gen(n int) *Generation {
	for _, g := range s.generations {
		if g.Generation == n {
			return g
		}
	}
	return nil
}

func (s *State) metrics(agentID string, gen int) *Metrics {
	m := s.agentGen[agentID]
	if m == nil {
		m = map[int]*Metrics{}
		s.agentGen[agentID] = m
	}
	if m[gen] == nil {
		m[gen] = &Metrics{}
	}
	return m[gen]
}

func (s *State) applyTransfer(e events.Event, t events.Transfer) {
	_ = s.balances.Apply(ledger.Move{From: ledger.Account(t.From), To: ledger.Account(t.To), Amount: t.Amount,
		Reason: ledger.Reason(t.Reason), Ref: t.Ref})
	f := s.fitness[e.Generation]
	if f == nil {
		f = market.NewFitness()
		s.fitness[e.Generation] = f
	}
	f.Apply(t)
	for _, acc := range []string{t.From, t.To} {
		if id, ok := strings.CutPrefix(acc, "agent:"); ok {
			if a := s.agents[id]; a != nil {
				a.Balance = s.balances.Balance(ledger.Account(acc))
			}
			s.metrics(id, e.Generation).Profit = f.Of(id)
		}
	}
}

func (s *State) setAgent(id, state string) {
	if a := s.agents[id]; a != nil && a.Alive {
		a.State = state
	}
}

func (s *State) applyAgents(e events.Event, p events.Payload) {
	switch v := p.(type) {
	case *events.AgentSpawned:
		var g struct {
			Model          string `json:"model"`
			Runtime        string `json:"runtime"`
			GenerationBorn int    `json:"generation_born"`
		}
		_ = json.Unmarshal(v.Genome, &g)
		s.agents[v.AgentID] = &Agent{ID: v.AgentID, Name: v.Name, Slot: v.Slot, GenomeID: v.GenomeID,
			Genome: append(json.RawMessage(nil), v.Genome...), Parents: append([]string{}, v.ParentGenomeIDs...),
			Model: g.Model, Runtime: g.Runtime, GenerationBorn: g.GenerationBorn, Lineage: s.lineage.Root(v.GenomeID),
			Alive: true, State: AgentIdle}
	case *events.AgentBankrupt:
		s.setAgent(v.AgentID, AgentEliminated)
	case *events.AgentEliminated:
		if a := s.agents[v.AgentID]; a != nil {
			a.Alive, a.State, a.CurrentAttempt = false, AgentEliminated, ""
			a.EliminatedReason, a.EliminatedGeneration = v.Reason, e.Generation
		}
	case *events.BidSubmitted:
		s.setAgent(v.AgentID, AgentBidding)
		s.bidding[v.AgentID] = true
	case *events.BidDeclined:
		s.setAgent(v.AgentID, AgentBidding)
		s.bidding[v.AgentID] = true
	case *events.AuctionResolved:
		for id := range s.bidding { // bidding is over once auctions resolve
			if a := s.agents[id]; a != nil && a.State == AgentBidding {
				a.State = AgentIdle
			}
		}
		s.bidding = map[string]bool{}
	case *events.AttemptStarted:
		state := AgentWorking
		if strings.HasPrefix(v.TicketID, "SUB-") {
			state = AgentSubcontracting
		}
		s.setAgent(v.AgentID, state)
		if a := s.agents[v.AgentID]; a != nil {
			a.CurrentAttempt = v.AttemptID
		}
	case *events.ReviewAssigned:
		s.setAgent(v.ReviewerID, AgentReviewing)
	case *events.ReviewSubmitted:
		if v.ReviewerID != "" {
			s.setAgent(v.ReviewerID, AgentIdle)
		}
	case *events.AttemptFailed:
		s.attemptDone(v.AttemptID)
	case *events.AttemptCancelled:
		s.attemptDone(v.AttemptID)
	case *events.MergeSucceeded:
		s.attemptDone(v.AttemptID)
	case *events.SubcontractSettled:
		if sub := s.subs[v.SubID]; sub != nil && sub.AgentID != "" {
			if a := s.agents[sub.AgentID]; a != nil && a.CurrentAttempt == v.SubID {
				a.CurrentAttempt = ""
				s.setAgent(a.ID, AgentIdle)
			}
		}
	case *events.BugClaimSubmitted:
		s.claims[v.ClaimID], s.claimBy[v.ClaimID] = v.AttemptID, v.ReviewerID
	case *events.BugClaimVerified:
		if r := s.claimBy[v.ClaimID]; r != "" {
			s.metrics(r, e.Generation).BugsCaught++
		}
	case *events.BugAttributed:
		s.metrics(v.AgentID, e.Generation).EscapedBugs++
	}
}

// attemptDone returns an attempt's agent to idle.
func (s *State) attemptDone(attemptID string) {
	at := s.attempts[attemptID]
	if at == nil {
		return
	}
	if a := s.agents[at.AgentID]; a != nil && a.CurrentAttempt == attemptID {
		a.CurrentAttempt = ""
		s.setAgent(a.ID, AgentIdle)
	}
}
