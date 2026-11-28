package season

import (
	"context"
	"errors"
	"fmt"
	"os"

	"gauntlet/internal/events"
	"gauntlet/internal/market"
	"gauntlet/internal/work"
)

// Result describes a finished season run.
type Result struct {
	RunID       string
	Dir         string
	Reason      string // SeasonEnded reason
	Generations int
	Hash        string // determinism hash of the event log
}

// Run runs an Arena season (docs/architecture.md, "Round loop (Arena)"):
// every generation resets the project and balances, plays rounds until it is
// done, evaluates the survivors on the held-out tickets, ranks them by
// fitness, and replaces the losers with offspring of the winners (or, for
// control runs, with seed copies or nothing).
func Run(ctx context.Context, o RunOptions) (Result, error) {
	switch o.Control {
	case "":
		o.Control = "none"
	case "none", "respawn", "static":
	default:
		return Result{}, fmt.Errorf("unknown control %q (use respawn or static)", o.Control)
	}
	if o.Docker == nil || o.Git == nil {
		return Result{}, errors.New("season run needs Docker and git")
	}
	r := &runner{o: o, control: o.Control}
	if err := r.setup(ctx); err != nil {
		if r.store != nil {
			r.store.Close()
		}
		return Result{RunID: r.runID, Dir: r.dir}, err
	}
	defer r.store.Close()
	res := Result{RunID: r.runID, Dir: r.dir}
	if o.Started != nil {
		o.Started(r.runID, r.dir, r.obs, r.repo)
	}
	reason, gens, err := r.season(ctx)
	res.Generations = gens
	if err != nil {
		if ctx.Err() != nil {
			reason = "stopped"
		} else {
			return res, err
		}
	}
	res.Reason = reason
	if rerr := r.rec.Record(context.WithoutCancel(ctx), events.ActorSystem, events.SeasonEnded{Reason: reason}); rerr != nil && err == nil {
		err = rerr
	}
	if h, herr := r.store.Hash(context.WithoutCancel(ctx), r.runID); herr == nil {
		res.Hash = h
	} else if err == nil {
		err = herr
	}
	return res, err
}

// season plays the generations and returns the SeasonEnded reason.
func (r *runner) season(ctx context.Context) (string, int, error) {
	if err := r.rec.Record(ctx, events.ActorSystem, events.SeasonStarted{SeasonID: r.runID, Mode: "arena", Seed: r.seed,
		Control: r.control, ConfigHash: configHash(r.s)}); err != nil {
		return "", 0, err
	}
	r.setMeta(1, 0)
	if err := r.initialPopulation(ctx); err != nil {
		return "", 0, err
	}
	last := r.s.Evolution.Generations
	for gen := 1; gen <= last; gen++ {
		end, res, err := r.generation(ctx, gen)
		if err != nil {
			return "", gen, err
		}
		switch {
		case end == work.EndBudgetCap:
			return "budget_cap", gen, nil
		case len(r.roster.Alive()) == 0 && r.control == "none":
			return "all_bankrupt", gen, nil
		case gen == last:
			return "completed", gen, nil
		}
		if err := r.nextPopulation(ctx, gen+1, res); err != nil {
			return "", gen, err
		}
		if len(r.roster.Alive()) == 0 {
			return "all_bankrupt", gen, nil
		}
	}
	return "completed", last, nil
}

func (r *runner) setMeta(gen, round int) {
	m := r.writer.Meta()
	m.Generation, m.Round = gen, round
	r.writer.SetMeta(m)
}

// generation runs one generation and records GenerationEnded.
func (r *runner) generation(ctx context.Context, gen int) (string, genResult, error) {
	r.setMeta(gen, 0)
	seq, err := r.store.LastSeq(ctx)
	if err != nil {
		return "", genResult{}, err
	}
	r.genStart = seq + 1
	r.fitness, r.fitGen = market.NewFitness(), gen
	r.popStart = r.population()
	r.logf("generation %d: %d agents", gen, len(r.popStart))

	// Reset: a fresh main from the fixture base, a fresh copy of the hidden
	// tests (verified bug claims were added to it), fresh judge state.
	if main, err := r.repo.RevParse(ctx, "main"); err != nil {
		return "", genResult{}, err
	} else if main != r.base {
		if err := r.repo.UpdateBranch(ctx, "main", r.base, main); err != nil {
			return "", genResult{}, err
		}
	}
	if err := os.RemoveAll(r.hidden); err != nil {
		return "", genResult{}, err
	}
	if err := copyDir(r.hiddenSrc, r.hidden); err != nil {
		return "", genResult{}, err
	}
	r.judge.Reset()
	ids := make([]string, len(r.set.Tickets))
	tickets := make([]market.Ticket, len(r.set.Tickets))
	for i, t := range r.set.Tickets {
		ids[i] = t.ID
		tickets[i] = market.Ticket{ID: t.ID, Title: t.Title, Description: t.Description, Difficulty: t.Difficulty,
			Bounty: t.BountyFor(r.s.Economy.BaseRate)}
	}
	if err := r.rec.Record(ctx, events.ActorSystem, events.GenerationStarted{Generation: gen, BaseCommit: r.base, TicketIDs: ids}); err != nil {
		return "", genResult{}, err
	}
	for i, t := range r.set.Tickets {
		if err := r.rec.Record(ctx, events.ActorSystem, events.TicketCreated{TicketID: t.ID, Kind: "feature", Title: t.Title,
			Difficulty: t.Difficulty, Bounty: tickets[i].Bounty, Deps: append([]string{}, t.Deps...),
			Description: t.Description, AcceptanceCriteria: t.AcceptanceCriteria}); err != nil {
			return "", genResult{}, err
		}
	}
	agentIDs := make([]string, len(r.popStart))
	for i, a := range r.popStart {
		agentIDs[i] = a.ID
	}
	if err := r.market.StartGeneration(ctx, agentIDs, tickets); err != nil {
		return "", genResult{}, err
	}

	env, err := r.env(gen)
	if err != nil {
		return "", genResult{}, err
	}
	g, err := work.NewGeneration(env, gen, r.set.Tickets)
	if err != nil {
		return "", genResult{}, err
	}
	end, rounds, err := g.Run(ctx)
	if err != nil {
		return "", genResult{}, err
	}
	r.logf("generation %d: %s after %d rounds, %d of %d tickets merged", gen, end, rounds,
		g.Board().Merged("feature"), len(r.set.Tickets))
	r.setMeta(gen, 0)
	if end != work.EndBudgetCap {
		if err := r.heldout(ctx, gen); err != nil {
			return "", genResult{}, err
		}
	}
	res, err := r.generationResult(ctx, gen, g, r.set.Tickets)
	if err != nil {
		return "", genResult{}, err
	}
	if err := r.market.EndGeneration(ctx); err != nil {
		return "", genResult{}, err
	}
	if err := r.rec.Record(ctx, events.ActorSystem, events.GenerationEnded{Generation: gen, Stats: res.stats}); err != nil {
		return "", genResult{}, err
	}
	return end, res, nil
}
