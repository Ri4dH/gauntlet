package work

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"gauntlet/internal/events"
	"gauntlet/internal/evolution"
	"gauntlet/internal/gitx"
	"gauntlet/internal/judge"
	"gauntlet/internal/review"
	"gauntlet/internal/runtime"
	"gauntlet/internal/sandbox"
	"gauntlet/internal/subcontract"
)

// attempt is one awarded attempt during a round.
type attempt struct {
	id, agentID, ticketID string
	raceGroup             string
	order                 int // award order; also the participant order
	price, budget         int64
	genome                evolution.Genome
	view                  runtime.TicketView
	wt                    *gitx.Worktree
	h                     sandbox.Handle
	release               func() // undoes the runtime's provisioning
	sink                  *runtime.EventSink
	session               *runtime.Session
	tools                 runtime.ToolHost
	turn                  *Turn // set during the parallel phase
	buf                   *events.Buffer

	head, summary string
	retries       int
	gate          judge.GateResult
	fail          string // AttemptFailed reason once decided ("" while alive)
	note          evolution.Failure
	merged        string            // merge commit
	disputed      []review.Disputed // Workspace: claims the author disputed
}

func (a *attempt) judgeAttempt() judge.Attempt {
	return judge.Attempt{ID: a.id, TicketID: a.ticketID, AgentID: a.agentID, Title: a.view.Title,
		Summary: a.summary, Base: a.wt.Base, Head: a.head, Retry: a.retries}
}

type worktreeWS struct{ wt *gitx.Worktree }

func (w worktreeWS) Root() string                             { return w.wt.Path }
func (w worktreeWS) Diff(ctx context.Context) (string, error) { return w.wt.Diff(ctx) }

// turnHost runs subcontract calls through the round's Turns while the
// attempt runs in the parallel phase, so their order is deterministic.
type turnHost struct {
	inner runtime.ToolHost
	a     *attempt
}

func (h turnHost) Subcontract(ctx context.Context, req runtime.SubcontractRequest) (runtime.SubcontractResult, error) {
	t := h.a.turn
	if t == nil {
		return h.inner.Subcontract(ctx, req)
	}
	var res runtime.SubcontractResult
	err := t.Exclusive(ctx, func() error {
		var err error
		res, err = h.inner.Subcontract(ctx, req)
		return err
	})
	return res, err
}

// prepare creates the attempt's worktree from main and its tool host. It
// runs sequentially, before the parallel phase.
func (g *Generation) prepare(ctx context.Context, a *attempt) error {
	wt, err := g.env.Repo.CreateWorktree(ctx, filepath.Join(g.env.Cfg.WorktreeDir, a.id), "attempt/"+a.id, g.env.Cfg.Branch)
	if err != nil {
		return fmt.Errorf("work: worktree for %s: %w", a.id, err)
	}
	a.wt = wt
	a.sink = runtime.NewEventSink(g.env.Rec, a.id, a.agentID, 0)
	if g.env.Subs != nil {
		if host := g.env.Subs.Host(subcontract.Contract{AttemptID: a.id, AgentID: a.agentID, TicketID: a.ticketID,
			Difficulty: a.view.Difficulty, Price: a.price, Genome: a.genome, Worktree: wt}); host != nil {
			a.tools = turnHost{inner: host, a: a}
		}
	}
	return nil
}

// startContainer starts the attempt's agent container (see runtime.StartAgent).
func (g *Generation) startContainer(ctx context.Context, a *attempt) error {
	h, release, err := runtime.StartAgent(ctx, g.env.Engine, g.env.Runtime,
		runtime.ProvisionRequest{AttemptID: a.id, AgentID: a.agentID, Genome: a.genome}, g.env.Image, a.wt.Path, g.placeholder,
		g.env.Limits, map[string]string{"gauntlet.role": "attempt", "gauntlet.attempt": a.id})
	if err != nil {
		return fmt.Errorf("work: start container for %s: %w", a.id, err)
	}
	a.h, a.release = h, release
	return nil
}

// runTurn runs the agent once (the first turn, or a revise turn with
// feedback) and commits the worktree if it submitted. It records
// AttemptSubmitted. A false return with a nil error means the agent failed;
// a.fail is then set when the caller decides.
func (g *Generation) runTurn(ctx context.Context, a *attempt, fb []runtime.Feedback) (bool, string, error) {
	tctx, cancel := ctx, context.CancelFunc(func() {})
	if g.env.Cfg.AttemptTimeout > 0 {
		tctx, cancel = context.WithTimeout(ctx, g.env.Cfg.AttemptTimeout)
	}
	res, err := g.env.Runtime.Run(tctx, runtime.AttemptSpec{AttemptID: a.id, AgentID: a.agentID, Genome: a.genome,
		Ticket: a.view, Container: a.h, Workspace: worktreeWS{a.wt}, Budget: a.budget, Price: a.price,
		Feedback: fb, Tools: a.tools, Session: a.session}, a.sink)
	cancel()
	if res.Session != nil {
		a.session = res.Session
	}
	if err != nil {
		if ctx.Err() != nil {
			return false, "", ctx.Err()
		}
		return false, "", fmt.Errorf("work: run %s: %w", a.id, err)
	}
	if !res.Submitted {
		reason := res.FailReason
		if reason == "" {
			reason = runtime.FailNoSubmission
		}
		return false, reason, nil
	}
	head, err := a.wt.Commit(ctx, "attempt "+a.id)
	if err != nil {
		return false, "", fmt.Errorf("work: commit %s: %w", a.id, err)
	}
	a.head, a.summary = head, res.Summary
	st, err := g.env.Repo.DiffStat(ctx, a.wt.Base, head)
	if err != nil {
		return false, "", err
	}
	err = g.env.Rec.Record(ctx, events.AgentActor(a.agentID), events.AttemptSubmitted{AttemptID: a.id,
		Summary: clipRunes(res.Summary, 1000), FilesChanged: len(st.Files), LinesAdded: st.Added, LinesRemoved: st.Removed,
		BaseCommit: a.wt.Base, HeadCommit: head})
	return err == nil, "", err
}

// gateLoop runs static checks and the gate, with revise turns on gate
// failures up to economy.gate_retries. It leaves a.fail set on failure. A
// conflict with main is left for the merge queue.
func (g *Generation) gateLoop(ctx context.Context, a *attempt) error {
	for {
		ja := a.judgeAttempt()
		vs, err := g.env.Judge.StaticCheck(ctx, ja)
		if err != nil {
			return err
		}
		if len(vs) > 0 {
			a.fail = "static_check"
			a.note = evolution.Failure{Kind: "static_check", Summary: violationSummary(vs)}
			return nil
		}
		tree, conflicts, err := g.env.Judge.RebasedTree(ctx, ja)
		if err != nil {
			return err
		}
		if len(conflicts) > 0 {
			return nil
		}
		gr, err := g.env.Judge.Gate(ctx, ja, tree)
		if err != nil {
			return err
		}
		a.gate = gr
		if gr.Passed {
			return nil
		}
		a.note = evolution.Failure{Kind: "gate", Summary: clipRunes(gr.Feedback, 300)}
		if ok, err := g.retry(ctx, a, runtime.Feedback{Kind: runtime.FeedbackGate, Text: gr.Feedback}, "gate"); err != nil || !ok {
			return err
		}
	}
}

// retry takes a revise turn if the attempt has gate retries left; otherwise
// it fails the attempt with reason. It reports whether a new submission was
// made.
func (g *Generation) retry(ctx context.Context, a *attempt, fb runtime.Feedback, reason string) (bool, error) {
	if a.retries >= g.env.Cfg.GateRetries {
		a.fail = reason
		return false, nil
	}
	a.retries++
	ok, failReason, err := g.runTurn(ctx, a, []runtime.Feedback{fb})
	if err != nil {
		return false, err
	}
	if !ok {
		a.fail = failReason
		return false, nil
	}
	return true, nil
}

// work is the parallel phase of one attempt: container, first turn, then
// static checks and the gate with its retries. Events go to a.buf.
func (g *Generation) work(ctx context.Context, a *attempt) error {
	if err := g.startContainer(ctx, a); err != nil {
		return err
	}
	ok, reason, err := g.runTurn(ctx, a, nil)
	if err != nil {
		return err
	}
	if !ok {
		a.fail = reason
		return nil
	}
	return g.gateLoop(ctx, a)
}

// cleanup releases the attempt's container, worktree and budget.
func (g *Generation) cleanup(ctx context.Context, a *attempt) {
	ctx = context.WithoutCancel(ctx)
	if a.h != nil {
		a.h.Close(ctx) //nolint:errcheck // best effort
	}
	if a.release != nil {
		a.release()
	}
	if a.wt != nil {
		a.wt.Remove(ctx) //nolint:errcheck // best effort; the branch keeps the commits
	}
	g.ticketSpent[a.ticketID] += g.env.Meter.BudgetSpent(a.id)
	g.env.Meter.ClearBudget(a.id)
}

func violationSummary(vs []events.Violation) string {
	parts := make([]string, 0, len(vs))
	for _, v := range vs {
		parts = append(parts, v.Rule+" "+v.Path)
	}
	return clipRunes(strings.Join(parts, "; "), 300)
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
