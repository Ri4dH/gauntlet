package season

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
	"gauntlet/internal/judge"
	"gauntlet/internal/ledger"
	"gauntlet/internal/runtime"
	"gauntlet/internal/sandbox"
	"gauntlet/internal/work"
)

type discardSink struct{}

func (discardSink) Progress(context.Context, string, string) error { return nil }

type heldoutWS struct{ wt *gitx.Worktree }

func (w heldoutWS) Root() string                             { return w.wt.Path }
func (w heldoutWS) Diff(ctx context.Context) (string, error) { return w.wt.Diff(ctx) }

// heldoutRun is one genome on one held-out ticket.
type heldoutRun struct {
	id     string
	agent  work.Agent
	ticket work.Ticket
	buf    *events.Buffer
}

// heldout evaluates each surviving genome on each held-out ticket alone:
// no market and no review, starting from the full reference
// implementation, judged by the ticket's acceptance and edge tests, paid by
// the system account (purpose heldout). Runs go in parallel; their events
// are buffered and flushed in a fixed order.
func (r *runner) heldout(ctx context.Context, gen int) error {
	ev := r.s.Evolution
	if ev.HeldoutEvery <= 0 || gen%ev.HeldoutEvery != 0 || len(r.set.HeldOut) == 0 || len(r.set.Tickets) == 0 {
		return nil
	}
	ref, err := r.refs.ReferenceCommit(ctx, r.set.Tickets[len(r.set.Tickets)-1].ID)
	if err != nil {
		return fmt.Errorf("held-out: full reference: %w", err)
	}
	dir := filepath.Join(r.dir, fmt.Sprintf("g%d", gen), "heldout")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ph, err := sandbox.WriteGitPlaceholder(filepath.Join(dir, "meta"))
	if err != nil {
		return err
	}
	var runs []*heldoutRun
	seen := map[string]bool{}
	for _, a := range r.roster.Alive() { // sorted by agent ID: the first agent stands for its genome
		if seen[a.Genome.ID] {
			continue
		}
		seen[a.Genome.ID] = true
		for _, t := range r.set.HeldOut {
			runs = append(runs, &heldoutRun{id: fmt.Sprintf("g%d-heldout-%s-%s", gen, t.ID, a.ID), agent: a, ticket: t,
				buf: events.NewBuffer(r.writer.Meta())})
		}
	}
	errs := make([]error, len(runs))
	sem := make(chan struct{}, max(1, r.o.Global.Sandbox.MaxParallel))
	var wg sync.WaitGroup
	var wts []*gitx.Worktree
	defer func() {
		for _, wt := range wts {
			wt.Remove(context.WithoutCancel(ctx)) //nolint:errcheck // best effort
		}
	}()
	for i, run := range runs {
		// Worktrees are created and removed sequentially; git's worktree
		// list is shared.
		wt, err := r.repo.CreateWorktree(ctx, filepath.Join(dir, run.id), "heldout/"+run.id, ref)
		if err != nil {
			wg.Wait()
			return err
		}
		wts = append(wts, wt)
		wg.Add(1)
		go func(i int, run *heldoutRun) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			errs[i] = r.heldoutOne(events.WithRecorder(ctx, run.buf), run, wt, ph)
		}(i, run)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	for _, run := range runs {
		if _, err := run.buf.Flush(ctx, r.obs); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) heldoutOne(ctx context.Context, run *heldoutRun, wt *gitx.Worktree, ph string) error {
	h, release, err := runtime.StartAgent(ctx, r.o.Docker, r.runtime, runtime.ProvisionRequest{AttemptID: run.id, AgentID: run.agent.ID,
		Genome: run.agent.Genome, Heldout: true}, r.image, wt.Path, ph, r.limits,
		map[string]string{"gauntlet.role": "heldout", "gauntlet.attempt": run.id})
	if err != nil {
		return fmt.Errorf("held-out: start container: %w", err)
	}
	defer release()
	defer h.Close(context.WithoutCancel(ctx)) //nolint:errcheck // best effort
	bounty := run.ticket.BountyFor(r.s.Economy.BaseRate)
	budget := ledger.CeilMul(r.s.Economy.AttemptBudgetMultiplier, bounty)
	if c := ledger.USDToCredits(r.s.Budget.AttemptMaxUSD); c > 0 {
		budget = min(budget, c)
	}
	r.meter.SetBudget(run.id, budget)
	defer r.meter.ClearBudget(run.id)

	tctx, cancel := ctx, context.CancelFunc(func() {})
	if t := r.o.Global.Sandbox.AttemptTimeout.Std(); t > 0 {
		tctx, cancel = context.WithTimeout(ctx, t)
	}
	res, err := r.runtime.Run(tctx, runtime.AttemptSpec{AttemptID: run.id, AgentID: run.agent.ID, Genome: run.agent.Genome,
		Ticket: runtime.TicketView{ID: run.ticket.ID, Title: run.ticket.Title, Description: run.ticket.Description,
			AcceptanceCriteria: run.ticket.AcceptanceCriteria, Difficulty: run.ticket.Difficulty},
		Container: h, Workspace: heldoutWS{wt}, Budget: budget, Mode: runtime.ModeHeldout}, discardSink{})
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("held-out %s: %w", run.id, err)
	}
	passed := false
	if res.Submitted {
		head, err := wt.Commit(ctx, "held-out "+run.id)
		if err != nil {
			return err
		}
		out, err := r.judge.Heldout(ctx, judge.Attempt{ID: run.id, TicketID: run.ticket.ID, AgentID: run.agent.ID,
			Base: wt.Base, Head: head})
		if err != nil {
			return err
		}
		passed = out.Passed
	}
	return r.rec.Record(ctx, events.ActorSystem, events.HeldoutResult{GenomeID: run.agent.Genome.ID, AgentID: run.agent.ID,
		TicketID: run.ticket.ID, Passed: passed, Cost: r.meter.BudgetSpent(run.id)})
}
