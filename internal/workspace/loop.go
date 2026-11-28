package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gauntlet/internal/events"
	"gauntlet/internal/gitx"
	"gauntlet/internal/ledger"
	"gauntlet/internal/market"
	"gauntlet/internal/work"
)

// idlePoll is how often an idle workspace checks the base branch.
const idlePoll = 2 * time.Second

// Run plays the workspace until ctx ends ("stopped") or the budget cap is
// reached ("budget_cap"), and records SeasonEnded.
func (r *Runner) Run(ctx context.Context) (string, error) {
	reason, err := r.run(ctx)
	if ctx.Err() != nil {
		reason, err = "stopped", nil
	}
	if reason != "" {
		if rerr := r.rec.Record(context.WithoutCancel(ctx), events.ActorSystem, events.SeasonEnded{Reason: reason}); err == nil {
			err = rerr
		}
	}
	return reason, err
}

func (r *Runner) run(ctx context.Context) (string, error) {
	b, _ := json.Marshal(r.w)
	h := sha256.Sum256(b)
	if err := r.rec.Record(ctx, events.ActorSystem, events.SeasonStarted{SeasonID: r.id, Mode: "workspace", Seed: r.seed,
		Control: "none", ConfigHash: hex.EncodeToString(h[:])[:16]}); err != nil {
		return "", err
	}
	r.setMeta(1, 0)
	if err := r.initialPopulation(ctx); err != nil {
		return "", err
	}
	tip, err := r.clone.RevParse(ctx, r.w.IntegrationBranch)
	if err != nil {
		return "", err
	}
	r.logf("workspace %s: running the baseline tests on %s", r.id, short(tip))
	if err := r.judge.Baseline(ctx, tip); err != nil {
		return "", err
	}
	base, err := r.clone.RevParse(ctx, "refs/remotes/origin/"+r.w.BaseBranch)
	if err != nil {
		return "", err
	}
	if err := r.startGeneration(ctx, 1, nil); err != nil {
		return "", err
	}
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if c := ledger.USDToCredits(r.w.Budget.MaxUSD); c > 0 && r.meter.SeasonSpent() >= c {
			r.setBanner("budget: the workspace budget is spent; raise budget.max_usd to continue")
			return "budget_cap", nil
		}
		if err := r.applyCommands(ctx); err != nil {
			return "", err
		}
		if base, err = r.syncBase(ctx, base); err != nil {
			return "", err
		}
		if !r.blocked() && r.g.HasWork() && len(r.roster.Alive()) > 0 {
			r.round++
			if err := r.g.PlayRound(ctx, r.round); err != nil {
				return "", err
			}
			r.refreshWaiting()
			if err := r.maybeNextGeneration(ctx); err != nil {
				return "", err
			}
			continue
		}
		select {
		case <-ctx.Done():
		case <-r.wake:
		case <-time.After(idlePoll):
		}
	}
}

func (r *Runner) setMeta(gen, round int) {
	m := r.writer.Meta()
	m.Generation, m.Round = gen, round
	r.writer.SetMeta(m)
}

func (r *Runner) setBanner(s string) {
	r.mu.Lock()
	r.banner = s
	r.mu.Unlock()
	if s != "" {
		r.logf("workspace %s: %s", r.id, s)
	}
}

// Banner is a problem the user should see (a rebase conflict, the budget).
func (r *Runner) Banner() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.banner
}

func (r *Runner) blocked() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.banner != ""
}

// refreshWaiting publishes what waits for the user (read by API calls).
func (r *Runner) refreshWaiting() {
	aw, cl := map[string]bool{}, map[string]bool{}
	for _, id := range r.g.Awaiting() {
		aw[id] = true
	}
	for _, id := range r.g.DisputedClaims() {
		cl[id] = true
	}
	r.mu.Lock()
	r.awaiting, r.disputed = aw, cl
	r.mu.Unlock()
}

// applyCommands applies the queued user actions in order.
func (r *Runner) applyCommands(ctx context.Context) error {
	r.mu.Lock()
	cmds := r.cmds
	r.cmds = nil
	r.mu.Unlock()
	for _, c := range cmds {
		var err error
		switch c.kind {
		case "ticket":
			err = r.createTicket(ctx, c)
		case "decide":
			err = r.g.Decide(ctx, c.id, c.accept, c.text)
		case "claim":
			err = r.g.ResolveClaim(ctx, c.id, c.accept)
		case "bug":
			err = r.userBug(ctx, c.id, c.text)
		}
		if errors.Is(err, work.ErrNotAwaiting) {
			r.logf("workspace %s: %s %s: %v", r.id, c.kind, c.id, err)
			err = nil
		}
		if err != nil {
			return fmt.Errorf("workspace: %s %s: %w", c.kind, c.id, err)
		}
	}
	if len(cmds) > 0 {
		r.refreshWaiting()
	}
	return nil
}

// createTicket opens a confirmed request as a feature ticket; the client is
// minted its bounty (Workspace: per request).
func (r *Runner) createTicket(ctx context.Context, c command) error {
	d := c.ticket
	if err := r.rec.Record(ctx, events.ActorUser, events.TicketCreated{TicketID: c.id, Kind: "feature", Title: d.Title,
		Difficulty: d.Difficulty, Bounty: d.Bounty, Deps: []string{}, Description: d.Description,
		AcceptanceCriteria: d.AcceptanceCriteria}); err != nil {
		return err
	}
	if err := r.market.AddTicket(ctx, market.Ticket{ID: c.id, Title: d.Title, Description: d.Description,
		Difficulty: d.Difficulty, Bounty: d.Bounty}); err != nil {
		return err
	}
	r.g.AddTicket(work.BoardTicket{ID: c.id, Title: d.Title, Description: d.Description,
		AcceptanceCriteria: d.AcceptanceCriteria, Difficulty: d.Difficulty, Deps: []string{}, Kind: "feature"})
	return nil
}

// userBug attributes a reported bug to the merge of the ticket, claws back
// the payment and opens a fix ticket with the user's text.
func (r *Runner) userBug(ctx context.Context, ticketID, text string) error {
	r.mu.Lock()
	commit := r.tickets[ticketID].merged
	r.mu.Unlock()
	if err := r.rec.Record(ctx, events.ActorUser, events.UserBugReport{TicketID: ticketID, Text: text}); err != nil {
		return err
	}
	bug, err := r.judge.UserBug(ctx, commit, text)
	if err != nil {
		return err
	}
	if _, err := r.market.Clawback(ctx, bug.ID, bug.AttemptID, bug.Fix.ID); err != nil && !errors.Is(err, market.ErrUnknownAttempt) {
		return err
	}
	if err := r.market.AddTicket(ctx, market.Ticket{ID: bug.Fix.ID, Title: bug.Fix.Title, Description: bug.Fix.Description,
		Difficulty: bug.Fix.Difficulty, Bounty: bug.Fix.Bounty}); err != nil {
		return err
	}
	r.mu.Lock()
	r.tickets[bug.Fix.ID] = &ticketInfo{title: bug.Fix.Title, difficulty: bug.Fix.Difficulty}
	r.mu.Unlock()
	r.g.AddTicket(work.BoardTicket{ID: bug.Fix.ID, Title: bug.Fix.Title, Description: bug.Fix.Description,
		Difficulty: bug.Fix.Difficulty, Deps: []string{}, Kind: "fix"})
	return nil
}

// onMerged pushes branch gauntlet/<ticket> (the integration branch at the
// merge) to the user's repository. A failed push is shown, not fatal.
func (r *Runner) onMerged(ctx context.Context, ticketID, _, commit string) error {
	r.mu.Lock()
	if t := r.tickets[ticketID]; t != nil {
		t.merged = commit
	} else {
		r.tickets[ticketID] = &ticketInfo{merged: commit}
	}
	r.mu.Unlock()
	branch := "gauntlet/" + ticketID
	if err := r.clone.PushNewBranch(ctx, commit, branch); err != nil {
		if errors.Is(err, gitx.ErrBranchExists) {
			r.logf("workspace %s: not pushing %s: %v", r.id, branch, err)
			return nil
		}
		r.logf("workspace %s: push %s failed: %v", r.id, branch, err)
		return nil
	}
	r.pushed[ticketID] = branch
	r.logf("workspace %s: pushed %s (%s)", r.id, branch, short(commit))
	return nil
}

// syncBase fetches base_branch and, if it moved, replays the integration
// branch onto it. A conflict pauses the rounds with a banner until the base
// moves again.
func (r *Runner) syncBase(ctx context.Context, last string) (string, error) {
	base, err := r.clone.Fetch(ctx, r.w.BaseBranch)
	if err != nil {
		return last, fmt.Errorf("fetch %s: %w", r.w.BaseBranch, err)
	}
	if base == last {
		return last, nil
	}
	old, err := r.clone.RevParse(ctx, r.w.IntegrationBranch)
	if err != nil {
		return last, err
	}
	tip, conflicts, err := r.clone.Replay(ctx, r.w.IntegrationBranch, last, base)
	if err != nil {
		return last, err
	}
	if len(conflicts) > 0 {
		r.setBanner(fmt.Sprintf("rebase: %s changed and %s no longer applies on it (conflicts in %v); "+
			"rounds are paused until the base branch changes", r.w.BaseBranch, r.w.IntegrationBranch, conflicts))
		return base, nil
	}
	if err := r.clone.UpdateBranch(ctx, r.w.IntegrationBranch, tip, old); err != nil {
		return last, err
	}
	r.setBanner("")
	r.logf("workspace %s: rebased %s onto %s (%s)", r.id, r.w.IntegrationBranch, r.w.BaseBranch, short(base))
	return base, r.judge.Baseline(ctx, tip)
}

func short(c string) string {
	if len(c) > 10 {
		return c[:10]
	}
	return c
}

// startGeneration begins a rolling generation, carrying unmerged tickets.
func (r *Runner) startGeneration(ctx context.Context, gen int, carry []carried) error {
	r.gen, r.round = gen, 0
	r.setMeta(gen, 0)
	seq, err := r.store.LastSeq(ctx)
	if err != nil {
		return err
	}
	r.genStart = seq + 1
	r.fitness = market.NewFitness()
	r.popStart = r.population()
	tip, err := r.clone.RevParse(ctx, r.w.IntegrationBranch)
	if err != nil {
		return err
	}
	ids := make([]string, len(carry))
	for i, c := range carry {
		ids[i] = c.t.ID
	}
	if err := r.rec.Record(ctx, events.ActorSystem, events.GenerationStarted{Generation: gen, BaseCommit: tip, TicketIDs: ids}); err != nil {
		return err
	}
	agents := make([]string, len(r.popStart))
	for i, a := range r.popStart {
		agents[i] = a.ID
	}
	if err := r.market.StartGeneration(ctx, agents, nil); err != nil {
		return err
	}
	env, err := r.env(gen)
	if err != nil {
		return err
	}
	if r.g, err = work.NewGeneration(env, gen, nil); err != nil {
		return err
	}
	for _, c := range carry {
		t := c.t
		if err := r.rec.Record(ctx, events.ActorSystem, events.TicketCreated{TicketID: t.ID, Kind: t.Kind, Title: t.Title,
			Difficulty: t.Difficulty, Bounty: c.bounty, Deps: append([]string{}, t.Deps...), Description: t.Description,
			AcceptanceCriteria: t.AcceptanceCriteria}); err != nil {
			return err
		}
		if err := r.market.AddTicket(ctx, market.Ticket{ID: t.ID, Title: t.Title, Description: t.Description,
			Difficulty: t.Difficulty, Bounty: c.bounty}); err != nil {
			return err
		}
		r.g.AddTicket(t)
	}
	r.logf("workspace %s: generation %d with %d agents", r.id, gen, len(r.popStart))
	return nil
}

type carried struct {
	t      work.BoardTicket
	bounty int64
}

// maybeNextGeneration ends the generation after generation_size merged
// tickets (docs/evolution.md, "Workspace mode generations"), once nothing
// waits for the user.
func (r *Runner) maybeNextGeneration(ctx context.Context) error {
	if r.g.MergedCount() < r.w.Evolution.GenerationSize || len(r.g.Awaiting()) > 0 {
		return nil
	}
	var carry []carried
	for _, t := range r.g.Unmerged() {
		mt, _ := r.market.Ticket(t.ID)
		carry = append(carry, carried{t: t, bounty: mt.Bounty})
	}
	res, err := r.generationResult(ctx, r.gen)
	if err != nil {
		return err
	}
	if err := r.market.EndGeneration(ctx); err != nil {
		return err
	}
	if err := r.rec.Record(ctx, events.ActorSystem, events.GenerationEnded{Generation: r.gen, Stats: res.stats}); err != nil {
		return err
	}
	if err := r.nextPopulation(ctx, r.gen+1, res); err != nil {
		return err
	}
	return r.startGeneration(ctx, r.gen+1, carry)
}

// env is the round-loop environment of a generation.
func (r *Runner) env(gen int) (*work.Env, error) {
	gdir := filepath.Join(r.dir, fmt.Sprintf("g%d", gen))
	wt, scratch := filepath.Join(gdir, "worktrees"), filepath.Join(gdir, "scratch")
	for _, d := range []string{wt, scratch} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	sb := r.o.Global.Sandbox
	return &work.Env{Store: r.obs, Writer: r.writer, Rec: r.rec, Market: r.market, Ledger: r.ledger, Meter: r.meter,
		Judge: r.judge, Repo: r.clone, Runtime: r.runtime, Reviewer: r.review, Subs: r.subs, Stats: r.stats,
		Bids: r.bidClient, Engine: r.o.Docker, Image: r.image, Limits: r.limits, Roster: r.roster, RNG: r.rng("auction"),
		Fitness: func(agentID string) int64 { return r.fitness.Of(agentID) }, OnMerged: r.onMerged,
		Cfg: work.Config{MaxParallel: sb.MaxParallel, AttemptTimeout: sb.AttemptTimeout.Std(),
			AttemptCeiling: ledger.USDToCredits(r.w.Budget.PerRequestMaxUSD), MaxRounds: 1 << 30,
			GateRetries: r.w.Economy.GateRetries, SeasonCap: ledger.USDToCredits(r.w.Budget.MaxUSD), WorktreeDir: wt, Scratch: scratch,
			Branch: r.w.IntegrationBranch, UserApproval: r.w.RequireUserApproval,
			TicketCap: ledger.USDToCredits(r.w.Budget.PerRequestMaxUSD)},
	}, nil
}
