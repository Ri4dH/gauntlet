package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/ledger"
	"gauntlet/internal/work"
)

// spawn adds an agent with genome g in slot and records AgentSpawned.
func (r *Runner) spawn(ctx context.Context, slot, generation int, g evolution.Genome) error {
	r.nextAgent++
	id := fmt.Sprintf("a%02d", r.nextAgent)
	root := g.ID
	if len(g.Parents) > 0 {
		if pr, ok := r.roots[g.Parents[0]]; ok {
			root = pr
		}
	}
	if _, ok := r.roots[g.ID]; !ok {
		r.roots[g.ID] = root
	}
	family := r.o.Global.ModelFamilies[g.Model]
	if family == "" {
		family = "other"
	}
	a := work.Agent{ID: id, Name: r.namer.Name(generation), Slot: slot, Genome: g, Family: family, Lineage: r.roots[g.ID], Alive: true}
	raw, err := json.Marshal(g)
	if err != nil {
		return err
	}
	r.roster.Add(a)
	return r.rec.Record(ctx, events.ActorSystem, events.AgentSpawned{AgentID: id, Name: a.Name, Slot: slot,
		GenomeID: g.ID, Genome: raw, ParentGenomeIDs: append([]string{}, g.Parents...)})
}

// initialPopulation spawns the seeds, then fills the remaining slots with
// mutated seeds (docs/evolution.md, "Population setup").
func (r *Runner) initialPopulation(ctx context.Context) error {
	var seeds []evolution.Genome
	taken := map[string]bool{}
	for _, spec := range r.w.Population.Seeds {
		g := evolution.FromSpec(spec, 1)
		seeds = append(seeds, g)
		taken[g.ID] = true
	}
	slot := 0
	for _, g := range seeds {
		slot++
		if err := r.spawn(ctx, slot, 1, g); err != nil {
			return err
		}
	}
	for i := 0; slot < r.w.Population.Size && len(seeds) > 0; i++ {
		slot++
		child := r.breeder.MutateSeed(seeds[i%len(seeds)], 1, taken)
		taken[child.Genome.ID] = true
		if err := r.rec.Record(ctx, events.ActorSystem, child.Event()); err != nil {
			return err
		}
		if err := r.spawn(ctx, slot, 1, child.Genome); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) population() []work.Agent {
	out := r.roster.Alive()
	sort.Slice(out, func(i, j int) bool { return out[i].Slot < out[j].Slot })
	return out
}

type genResult struct {
	stats  events.GenerationStats
	scores []evolution.Score
	perf   map[string]evolution.Performance
}

// generationResult folds the generation's events into GenerationStats.
// Completion is merged tickets over tickets worked on.
func (r *Runner) generationResult(ctx context.Context, gen int) (genResult, error) {
	evs, err := events.ReadAll(ctx, r.store, r.genStart)
	if err != nil {
		return genResult{}, err
	}
	type tally struct {
		attempts, merged, escaped int
		cost, tokens              int64
	}
	tallies := map[string]*tally{}
	get := func(id string) *tally {
		if tallies[id] == nil {
			tallies[id] = &tally{}
		}
		return tallies[id]
	}
	attemptAgent, tickets := map[string]string{}, map[string]bool{}
	var merged, escaped int
	var agentCost, systemCost, totalCost int64
	for _, e := range evs {
		if e.Generation != gen {
			continue
		}
		p, err := e.Decode()
		if err != nil {
			return genResult{}, err
		}
		switch v := p.(type) {
		case *events.TicketCreated:
			if v.Kind != "sub" {
				tickets[v.TicketID] = true
			}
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
		}
	}
	st := events.GenerationStats{TicketsMerged: merged, TotalCostUSD: ledger.CreditsToUSD(totalCost),
		SystemCostUSD: ledger.CreditsToUSD(systemCost), PopulationComposition: map[string]int{},
		AgentBalances: map[string]int64{}, AgentFitness: map[string]int64{}}
	if len(tickets) > 0 {
		st.Completion = float64(merged) / float64(len(tickets))
	}
	st.CostPerMergedTicket = float64(agentCost) / float64(max(1, merged))
	st.EscapedBugsPerMergedTicket = float64(escaped) / float64(max(1, merged))
	res := genResult{perf: map[string]evolution.Performance{}}
	for _, a := range r.popStart {
		st.PopulationComposition[a.Genome.Model]++
		st.AgentBalances[a.ID] = r.ledger.Balance(ledger.AgentAccount(a.ID))
		st.AgentFitness[a.ID] = r.fitness.Of(a.ID)
		t := get(a.ID)
		res.perf[a.ID] = evolution.Performance{Merged: t.merged, Attempts: t.attempts, EscapedBugs: t.escaped,
			CostPerMerged: t.cost / int64(max(1, t.merged)), Failures: r.g.Failures(a.ID)}
	}
	for _, a := range r.roster.Alive() {
		t := get(a.ID)
		res.scores = append(res.scores, evolution.Score{AgentID: a.ID, Fitness: r.fitness.Of(a.ID), EscapedBugs: t.escaped, Tokens: t.tokens})
	}
	res.stats = st
	return res, nil
}

// nextPopulation eliminates the bottom ranks and breeds replacements
// (docs/evolution.md, "Selection", "Breeding").
func (r *Runner) nextPopulation(ctx context.Context, next int, res genResult) error {
	ev := r.w.Evolution
	sel := evolution.Select(res.scores, ev.EliteCount, ev.EliminatePerGeneration)
	rank := map[string]int{}
	for i, s := range sel.Ranked {
		rank[s.AgentID] = i + 1
	}
	for _, e := range sel.Eliminated {
		if err := r.rec.Record(ctx, events.ActorSystem, events.AgentEliminated{AgentID: e.AgentID, Reason: "bottom_rank",
			Rank: rank[e.AgentID], Fitness: e.Fitness}); err != nil {
			return err
		}
		r.roster.Kill(e.AgentID)
	}
	r.setMeta(next, 0)
	used := map[int]bool{}
	for _, a := range r.roster.Alive() {
		used[a.Slot] = true
	}
	var survivors []evolution.Score
	for _, s := range sel.Ranked {
		for _, id := range sel.Survivors {
			if id == s.AgentID {
				survivors = append(survivors, s)
			}
		}
	}
	if len(survivors) == 0 {
		return nil
	}
	living := map[string]bool{}
	for _, a := range r.roster.Alive() {
		living[a.Genome.ID] = true
	}
	parent := func(s evolution.Score) evolution.Parent {
		a, _ := r.roster.Get(s.AgentID)
		p := res.perf[s.AgentID]
		p.Rank, p.Of = rank[s.AgentID], len(sel.Ranked)
		return evolution.Parent{Genome: a.Genome, Performance: p}
	}
	for slot := 1; slot <= r.w.Population.Size; slot++ {
		if used[slot] {
			continue
		}
		pa, err := evolution.Tournament(survivors, ev.TournamentK, r.breeder.RNG)
		if err != nil {
			return err
		}
		pb := pa
		if len(survivors) > 1 {
			if pb, err = evolution.Tournament(survivors, ev.TournamentK, r.breeder.RNG); err != nil {
				return err
			}
		}
		child, err := r.breeder.Breed(ctx, parent(pa), parent(pb), next, living)
		if err != nil {
			return err
		}
		living[child.Genome.ID] = true
		if err := r.rec.Record(ctx, events.ActorSystem, child.Event()); err != nil {
			return err
		}
		if err := r.spawn(ctx, slot, next, child.Genome); err != nil {
			return err
		}
	}
	return nil
}
