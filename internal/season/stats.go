package season

import (
	"context"
	"strings"

	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/ledger"
	"gauntlet/internal/work"
)

// genResult is what selection and breeding need from a finished generation.
type genResult struct {
	stats  events.GenerationStats
	scores []evolution.Score                // living agents
	perf   map[string]evolution.Performance // per agent
}

// agentTally is one agent's numbers within a generation.
type agentTally struct {
	attempts, merged, escaped int
	cost, tokens              int64
}

// generationResult folds the generation's events into GenerationStats and
// per-agent records. gen is the generation; g is its finished round loop.
func (r *runner) generationResult(ctx context.Context, gen int, g *work.Generation, tickets []work.Ticket) (genResult, error) {
	evs, err := events.ReadAll(ctx, r.store, r.genStart)
	if err != nil {
		return genResult{}, err
	}
	original := map[string]bool{}
	for _, t := range tickets {
		original[t.ID] = true
	}
	tally := map[string]*agentTally{}
	get := func(id string) *agentTally {
		if tally[id] == nil {
			tally[id] = &agentTally{}
		}
		return tally[id]
	}
	attemptAgent := map[string]string{}
	var merged, originalMerged, escaped, heldoutRuns, heldoutPassed int
	var agentCost, systemCost, totalCost, heldoutCost int64
	for _, e := range evs {
		if e.Generation != gen {
			continue
		}
		p, err := e.Decode()
		if err != nil {
			return genResult{}, err
		}
		switch v := p.(type) {
		case *events.AttemptStarted:
			attemptAgent[v.AttemptID] = v.AgentID
			if !strings.HasPrefix(v.TicketID, "SUB-") {
				get(v.AgentID).attempts++
			}
		case *events.AttemptCancelled:
			if v.Reason == "race_lost" {
				get(attemptAgent[v.AttemptID]).attempts--
			}
		case *events.MergeSucceeded:
			merged++
			get(attemptAgent[v.AttemptID]).merged++
			if original[v.TicketID] {
				originalMerged++
			}
		case *events.BugAttributed:
			escaped++
			get(v.AgentID).escaped++
		case *events.TokensMetered:
			totalCost += v.Cost
			if strings.HasPrefix(v.Account, "agent:") {
				agentCost += v.Cost
				t := get(v.AgentID)
				t.cost += v.Cost
				t.tokens += v.InputTokens + v.OutputTokens + v.CacheReadTokens + v.CacheWriteTokens
			} else {
				systemCost += v.Cost
			}
		case *events.HeldoutResult:
			heldoutRuns++
			heldoutCost += v.Cost
			if v.Passed {
				heldoutPassed++
			}
		}
	}

	st := events.GenerationStats{TicketsMerged: merged, TotalCostUSD: ledger.CreditsToUSD(totalCost),
		SystemCostUSD: ledger.CreditsToUSD(systemCost), PopulationComposition: map[string]int{},
		AgentBalances: map[string]int64{}, AgentFitness: map[string]int64{}}
	if len(tickets) > 0 {
		st.Completion = float64(originalMerged) / float64(len(tickets))
	}
	st.CostPerMergedTicket = float64(agentCost) / float64(max(1, merged))
	st.EscapedBugsPerMergedTicket = float64(escaped) / float64(max(1, merged))
	if heldoutRuns > 0 {
		st.HeldoutPassRate = float64(heldoutPassed) / float64(heldoutRuns)
		st.HeldoutCostPerPass = float64(heldoutCost) / float64(max(1, heldoutPassed))
	}
	for _, a := range r.popStart {
		st.PopulationComposition[a.Genome.Model]++
		st.AgentBalances[a.ID] = r.ledger.Balance(ledger.AgentAccount(a.ID))
		st.AgentFitness[a.ID] = r.fitness.Of(a.ID)
	}

	res := genResult{stats: st, perf: map[string]evolution.Performance{}}
	for _, a := range r.popStart {
		t := get(a.ID)
		res.perf[a.ID] = evolution.Performance{Merged: t.merged, Attempts: t.attempts, EscapedBugs: t.escaped,
			CostPerMerged: t.cost / int64(max(1, t.merged)), Failures: g.Failures(a.ID)}
	}
	for _, a := range r.roster.Alive() {
		t := get(a.ID)
		res.scores = append(res.scores, evolution.Score{AgentID: a.ID, Fitness: r.fitness.Of(a.ID), EscapedBugs: t.escaped, Tokens: t.tokens})
	}
	return res, nil
}
