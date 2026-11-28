package evolution

import (
	"context"
	"encoding/json"
	"math/rand"

	"gauntlet/internal/config"
	"gauntlet/internal/events"
)

// maxDedupeTries is how many extra mutations are forced when a child equals a
// living genome.
const maxDedupeTries = 5

// Parent is a genome chosen for breeding, with its record.
type Parent struct {
	Genome      Genome
	Performance Performance
}

// Child is a bred genome and how it came about (the GenomeBred event).
type Child struct {
	Genome     Genome
	Crossover  map[string]string // trait -> parent genome ID
	Mutations  []events.Mutation
	ChangeNote string
}

// Event returns the GenomeBred payload for the child.
func (c Child) Event() events.GenomeBred {
	return events.GenomeBred{GenomeID: c.Genome.ID, ParentGenomeIDs: append([]string{}, c.Genome.Parents...),
		Crossover: c.Crossover, Mutations: append([]events.Mutation{}, c.Mutations...), ChangeNote: c.ChangeNote}
}

// Breeder makes children (docs/evolution.md, "Breeding"). RNG is the
// season's seeded evolution RNG; Mutator may be nil (no prompt changes).
type Breeder struct {
	Cfg     config.Evolution
	RNG     *rand.Rand
	Mutator *Mutator
}

// Breed makes one child of a and b (b may equal a for a single survivor,
// which mutates it instead of crossing). living holds the IDs of every
// living genome, for the dedupe step.
func (br *Breeder) Breed(ctx context.Context, a, b Parent, generation int, living map[string]bool) (Child, error) {
	pa, pb := a.Genome, b.Genome
	child := Child{Crossover: map[string]string{}}
	g := pa
	g.Parents = []string{pa.ID}
	if pb.ID != pa.ID {
		g.Parents = append(g.Parents, pb.ID)
	}
	g.GenerationBorn = generation

	// Crossover: uniform per leaf trait; model+runtime travel together.
	single := pa.ID == pb.ID
	if !single {
		for _, l := range leaves {
			from := pa
			if br.RNG.Intn(2) == 1 {
				from = pb
			}
			l.copyFrom(&g, &from)
			child.Crossover[l.name] = from.ID
		}
		from := pa
		if br.RNG.Intn(2) == 1 {
			from = pb
		}
		g.Model, g.Runtime = from.Model, from.Runtime
		child.Crossover["model"] = from.ID
	}

	// Prompt: one parent's addendum, or with p_prompt_crossover a merge.
	promptFrom := a
	if !single && br.RNG.Intn(2) == 1 {
		promptFrom = b
	}
	g.PromptAddendum = promptFrom.Genome.PromptAddendum
	merge := !single && br.RNG.Float64() < br.Cfg.PPromptCrossover
	mutatePrompt := br.RNG.Float64() < br.Cfg.PPromptMutate
	if !single {
		child.Crossover["prompt_addendum"] = promptFrom.Genome.ID
	}
	if br.Mutator != nil && merge {
		add, note, err := br.Mutator.MergePrompts(ctx, pa.PromptAddendum, pb.PromptAddendum)
		if err != nil {
			return Child{}, err
		}
		g.PromptAddendum, child.ChangeNote = add, note
		child.Crossover["prompt_addendum"] = "merge"
	}

	// Mutation of the leaf traits and the model.
	child.Mutations = br.mutateTraits(&g)
	if br.Mutator != nil && mutatePrompt {
		add, note, err := br.Mutator.MutatePrompt(ctx, g.PromptAddendum, promptFrom.Performance)
		if err != nil {
			return Child{}, err
		}
		if add != g.PromptAddendum {
			child.Mutations = append(child.Mutations, mutation("prompt_addendum", g.PromptAddendum, add))
			g.PromptAddendum = add
		}
		if note != "" {
			child.ChangeNote = note
		}
	}

	g = g.Clamp().WithID()
	child.Mutations = append(child.Mutations, br.dedupe(&g, living)...)
	child.Genome = g
	return child, nil
}

// MutateSeed fills an initial population slot by mutating a seed (no
// crossover, no prompt change), deduplicated against taken genomes.
func (br *Breeder) MutateSeed(seed Genome, generation int, taken map[string]bool) Child {
	g := seed
	g.Parents = []string{seed.ID}
	g.GenerationBorn = generation
	child := Child{Crossover: map[string]string{}}
	child.Mutations = br.mutateTraits(&g)
	g = g.Clamp().WithID()
	child.Mutations = append(child.Mutations, br.dedupe(&g, taken)...)
	child.Genome = g
	return child
}

// mutateTraits mutates each leaf with p_mutate and the model with
// p_model_mutate.
func (br *Breeder) mutateTraits(g *Genome) []events.Mutation {
	var out []events.Mutation
	for _, l := range leaves {
		if br.RNG.Float64() >= br.Cfg.PMutate {
			continue
		}
		before := l.value(g)
		if l.mutate(g, br.RNG) {
			out = append(out, events.Mutation{Trait: l.name, From: events.RawJSON(before), To: events.RawJSON(l.value(g))})
		}
	}
	if len(br.Cfg.ModelPool) > 1 && br.RNG.Float64() < br.Cfg.PModelMutate {
		next := br.Cfg.ModelPool[br.RNG.Intn(len(br.Cfg.ModelPool))]
		if next != g.Model {
			out = append(out, mutation("model", g.Model, next))
			g.Model = next
		}
	}
	return out
}

// dedupe forces extra trait mutations while the genome equals a taken one.
func (br *Breeder) dedupe(g *Genome, taken map[string]bool) []events.Mutation {
	var out []events.Mutation
	for try := 0; try < maxDedupeTries && taken[g.ID]; try++ {
		l := leaves[br.RNG.Intn(len(leaves))]
		before := l.value(g)
		if l.mutate(g, br.RNG) {
			out = append(out, events.Mutation{Trait: l.name, From: events.RawJSON(before), To: events.RawJSON(l.value(g))})
		}
		*g = g.Clamp().WithID()
	}
	return out
}

func mutation(trait string, from, to any) events.Mutation {
	f, _ := json.Marshal(from)
	t, _ := json.Marshal(to)
	return events.Mutation{Trait: trait, From: events.RawJSON(f), To: events.RawJSON(t)}
}
