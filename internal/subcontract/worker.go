package subcontract

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"gauntlet/internal/evolution"
	"gauntlet/internal/gitx"
	"gauntlet/internal/runtime"
	"gauntlet/internal/sandbox"
)

// Budgets registers per-attempt budgets (meter.Meter).
type Budgets interface {
	SetBudget(key string, limit int64)
	ClearBudget(key string)
}

// BuiltinWorker runs a subcontractor's attempt with the builtin runtime in a
// fresh, no-network agent container, on a worktree branched from the
// contractor's snapshot. The subcontractor gets no subcontract tool.
type BuiltinWorker struct {
	Runtime  runtime.Runtime
	Engine   sandbox.Engine
	Image    string
	Limits   sandbox.Limits
	Repo     *gitx.Repo
	Budgets  Budgets
	Genome   func(agentID string) (evolution.Genome, bool)
	Progress func(attemptID, agentID string) runtime.ProgressSink
	Scratch  string
}

type worktreeWorkspace struct{ wt *gitx.Worktree }

func (w worktreeWorkspace) Root() string                             { return w.wt.Path }
func (w worktreeWorkspace) Diff(ctx context.Context) (string, error) { return w.wt.Diff(ctx) }

// Work implements Worker.
func (w *BuiltinWorker) Work(ctx context.Context, job Job) (WorkResult, error) {
	g, ok := w.Genome(job.AgentID)
	if !ok {
		return WorkResult{}, fmt.Errorf("subcontract: unknown agent %s", job.AgentID)
	}
	dir, err := os.MkdirTemp(w.Scratch, "sub-")
	if err != nil {
		return WorkResult{}, err
	}
	defer os.RemoveAll(dir)
	cleanup := context.WithoutCancel(ctx)
	wt, err := w.Repo.CreateWorktree(ctx, filepath.Join(dir, "work"), "sub/"+job.AttemptID, job.Base)
	if err != nil {
		return WorkResult{}, err
	}
	defer wt.Remove(cleanup) //nolint:errcheck // best effort; the branch keeps the commit
	ph, err := sandbox.WriteGitPlaceholder(filepath.Join(dir, "meta"))
	if err != nil {
		return WorkResult{}, err
	}
	h, release, err := runtime.StartAgent(ctx, w.Engine, w.Runtime, runtime.ProvisionRequest{AttemptID: job.AttemptID, AgentID: job.AgentID,
		Genome: g}, w.Image, wt.Path, ph, w.Limits, map[string]string{"gauntlet.role": "subcontract", "gauntlet.attempt": job.AttemptID})
	if err != nil {
		return WorkResult{}, fmt.Errorf("subcontract: start container: %w", err)
	}
	defer release()
	defer h.Close(cleanup) //nolint:errcheck // best effort

	w.Budgets.SetBudget(job.AttemptID, job.Budget)
	defer w.Budgets.ClearBudget(job.AttemptID)
	res, err := w.Runtime.Run(ctx, runtime.AttemptSpec{
		AttemptID: job.AttemptID, AgentID: job.AgentID, Genome: g, Ticket: job.Ticket,
		Container: h, Workspace: worktreeWorkspace{wt}, Budget: job.Budget, Price: job.Price,
	}, w.Progress(job.AttemptID, job.AgentID))
	if err != nil {
		return WorkResult{}, err
	}
	if !res.Submitted {
		return WorkResult{FailReason: res.FailReason, Summary: res.Summary}, nil
	}
	head, err := wt.Commit(ctx, "subcontract "+job.AttemptID)
	if err != nil {
		return WorkResult{}, err
	}
	return WorkResult{Submitted: true, Summary: res.Summary, Head: head}, nil
}
