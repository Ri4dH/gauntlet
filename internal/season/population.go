package season

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/work"
)

// spawn adds an agent with genome g in slot and records AgentSpawned.
func (r *runner) spawn(ctx context.Context, slot, generation int, g evolution.Genome) error {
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

// initialPopulation spawns the seeds, then fills the remaining slots by
// mutating seeds round-robin (docs/evolution.md, "Population setup").
func (r *runner) initialPopulation(ctx context.Context) error {
	taken := map[string]bool{}
	for _, spec := range r.s.Population.Seeds {
		g := evolution.FromSpec(spec, 1)
		r.seeds = append(r.seeds, g)
		taken[g.ID] = true
	}
	slot := 0
	for _, g := range r.seeds {
		slot++
		if err := r.spawn(ctx, slot, 1, g); err != nil {
			return err
		}
	}
	for i := 0; slot < r.s.Population.Size; i++ {
		slot++
		child := r.breeder.MutateSeed(r.seeds[i%len(r.seeds)], 1, taken)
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

// emptySlots returns the slots without a living agent, sorted.
func (r *runner) emptySlots() []int {
	used := map[int]bool{}
	for _, a := range r.roster.Alive() {
		used[a.Slot] = true
	}
	var out []int
	for s := 1; s <= r.s.Population.Size; s++ {
		if !used[s] {
			out = append(out, s)
		}
	}
	return out
}

// nextPopulation runs selection and refills the empty slots for generation
// next (docs/evolution.md, "Selection", "Breeding", "Control runs").
func (r *runner) nextPopulation(ctx context.Context, next int, res genResult) error {
	if r.control == "static" {
		// No elimination; bankrupt agents come back as copies of themselves.
		for _, a := range r.popStart {
			if ag, _ := r.roster.Get(a.ID); !ag.Alive {
				if err := r.spawn(ctx, a.Slot, next, a.Genome); err != nil {
					return err
				}
			}
		}
		return nil
	}
	ev := r.s.Evolution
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
	m := r.writer.Meta()
	m.Generation, m.Round = next, 0
	r.writer.SetMeta(m)

	slots := r.emptySlots()
	if r.control == "respawn" {
		for _, slot := range slots {
			g := r.seeds[r.respawnRR%len(r.seeds)]
			r.respawnRR++
			if err := r.spawn(ctx, slot, next, g); err != nil {
				return err
			}
		}
		return nil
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
	for _, slot := range slots {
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

// population returns the living agents, sorted by slot.
func (r *runner) population() []work.Agent {
	out := r.roster.Alive()
	sort.Slice(out, func(i, j int) bool { return out[i].Slot < out[j].Slot })
	return out
}
