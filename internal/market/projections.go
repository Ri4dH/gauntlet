// Package market runs the economy: bids, auctions, racing, deposits,
// payments, rent, clawbacks, bounty escalation and bankruptcy
// (docs/economy.md). It moves money only through the ledger.
package market

import (
	"strings"

	"gauntlet/internal/events"
)

// AgentStats are an agent's lifetime counters, used for reliability.
type AgentStats struct {
	Attempts    int   // attempts started, excluding races lost
	Merged      int   // verified merges (MergeSucceeded)
	EscapedBugs int   // BugAttributed to the agent
	CostTotal   int64 // token cost paid by the agent (all purposes)
	// Subcontract counters: posted as contractor, taken as subcontractor,
	// and taken work that was accepted.
	SubsGiven, SubsTaken, SubsAccepted int
}

// SubcontractAcceptanceRate is accepted / taken (0 when none were taken).
func (s AgentStats) SubcontractAcceptanceRate() float64 {
	if s.SubsTaken == 0 {
		return 0
	}
	return float64(s.SubsAccepted) / float64(s.SubsTaken)
}

// AvgCostPerMerged returns cost_total / max(1, merged).
func (s AgentStats) AvgCostPerMerged() int64 {
	return s.CostTotal / int64(max(1, s.Merged))
}

// Stats is a projection over the event log: per-agent lifetime stats and
// the average cost per call of each model.
type Stats struct {
	Agents       map[string]*AgentStats
	attemptAgent map[string]string
	subTickets   map[string]bool   // tickets of kind sub
	subTaker     map[string]string // sub id -> subcontractor
	modelCost    map[string]int64
	modelCalls   map[string]int64
}

// NewStats returns empty stats.
func NewStats() *Stats {
	return &Stats{Agents: map[string]*AgentStats{}, attemptAgent: map[string]string{},
		subTickets: map[string]bool{}, subTaker: map[string]string{}, modelCost: map[string]int64{}, modelCalls: map[string]int64{}}
}

// BuildStats folds stored events.
func BuildStats(evs []events.Event) (*Stats, error) {
	s := NewStats()
	for _, e := range evs {
		p, err := e.Decode()
		if err != nil {
			return nil, err
		}
		s.Apply(p)
	}
	return s, nil
}

func (s *Stats) agent(id string) *AgentStats {
	a := s.Agents[id]
	if a == nil {
		a = &AgentStats{}
		s.Agents[id] = a
	}
	return a
}

// Get returns a copy of an agent's stats.
func (s *Stats) Get(agentID string) AgentStats {
	if a := s.Agents[agentID]; a != nil {
		return *a
	}
	return AgentStats{}
}

// ModelAvgCallCost returns the average cost per call of a model (0 if unknown).
func (s *Stats) ModelAvgCallCost(model string) int64 {
	if s.modelCalls[model] == 0 {
		return 0
	}
	return s.modelCost[model] / s.modelCalls[model]
}

// Apply folds one payload.
func (s *Stats) Apply(p events.Payload) {
	switch e := p.(type) {
	case *events.TicketCreated:
		if e.Kind == "sub" {
			s.subTickets[e.TicketID] = true
		}
	case *events.AttemptStarted:
		s.attemptAgent[e.AttemptID] = e.AgentID
		// Work on a sub ticket is judged by its acceptance command, not by
		// merging, so it does not count toward reliability.
		if !s.subTickets[e.TicketID] {
			s.agent(e.AgentID).Attempts++
		}
	case *events.SubcontractPosted:
		if a, ok := s.attemptAgent[e.ContractorAttemptID]; ok {
			s.agent(a).SubsGiven++
		}
	case *events.SubcontractAwarded:
		s.subTaker[e.SubID] = e.AgentID
		s.agent(e.AgentID).SubsTaken++
	case *events.SubcontractSettled:
		if a, ok := s.subTaker[e.SubID]; ok && e.Accepted {
			s.agent(a).SubsAccepted++
		}
	case *events.AttemptCancelled:
		if a, ok := s.attemptAgent[e.AttemptID]; ok && e.Reason == "race_lost" {
			s.agent(a).Attempts--
		}
	case *events.MergeSucceeded:
		if a, ok := s.attemptAgent[e.AttemptID]; ok {
			s.agent(a).Merged++
		}
	case *events.BugAttributed:
		s.agent(e.AgentID).EscapedBugs++
	case *events.TokensMetered:
		if e.AgentID != "" && strings.HasPrefix(e.Account, "agent:") {
			s.agent(e.AgentID).CostTotal += e.Cost
		}
		s.modelCost[e.Model] += e.Cost
		s.modelCalls[e.Model]++
	}
}

// Fitness is profit within a generation (docs/economy.md, "Fitness"):
// inflows (payment, review_fee, bug_bounty, subcontract_payment, and
// fix_bounty_funding or forfeited deposits received) minus outflows
// (token_cost, rent, deposit_forfeit of the agent's own deposits, clawback,
// claim_fee, and subcontract escrow that was not refunded). Locked and
// returned deposits cancel out and are not counted.
type Fitness struct {
	value map[string]int64
	owner map[string]string // escrow account -> agent who funded it
}

// NewFitness returns an empty fitness projection.
func NewFitness() *Fitness {
	return &Fitness{value: map[string]int64{}, owner: map[string]string{}}
}

// FitnessOf folds the Transfer events of one generation.
func FitnessOf(evs []events.Event, generation int) (*Fitness, error) {
	f := NewFitness()
	for _, e := range evs {
		if e.Type != "Transfer" || e.Generation != generation {
			continue
		}
		p, err := e.Decode()
		if err != nil {
			return nil, err
		}
		f.Apply(*p.(*events.Transfer))
	}
	return f, nil
}

func agentOf(account string) string {
	id, ok := strings.CutPrefix(account, "agent:")
	if !ok {
		return ""
	}
	return id
}

// Apply folds one transfer.
func (f *Fitness) Apply(t events.Transfer) {
	from, to := agentOf(t.From), agentOf(t.To)
	switch t.Reason {
	case "payment", "review_fee", "bug_bounty", "subcontract_payment", "fix_bounty_funding":
		if to != "" {
			f.value[to] += t.Amount
		}
	case "deposit_lock", "subcontract_escrow":
		if from != "" {
			f.owner[t.To] = from
		}
		if t.Reason == "subcontract_escrow" && from != "" {
			f.value[from] -= t.Amount
		}
	case "subcontract_refund":
		if to != "" {
			f.value[to] += t.Amount
		}
	case "deposit_forfeit":
		if owner := f.owner[t.From]; owner != "" {
			f.value[owner] -= t.Amount
		}
		if to != "" { // a forfeited deposit paid to a reviewer counts as bug bounty
			f.value[to] += t.Amount
		}
	case "token_cost", "rent", "clawback", "claim_fee":
		if from != "" {
			f.value[from] -= t.Amount
		}
	}
}

// Of returns an agent's fitness.
func (f *Fitness) Of(agentID string) int64 { return f.value[agentID] }
