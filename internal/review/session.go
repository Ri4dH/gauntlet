package review

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"gauntlet/internal/evolution"
	"gauntlet/internal/judge"
	"gauntlet/internal/runtime"
	"gauntlet/internal/sandbox"
)

// Budgets registers per-session budgets (meter.Meter).
type Budgets interface {
	SetBudget(key string, limit int64)
	ClearBudget(key string)
}

// Trees gives the rebased tree of an attempt and exports trees (the judge).
type Trees interface {
	RebasedTree(ctx context.Context, a judge.Attempt) (string, []string, error)
}

// Exporter writes a tree to a directory (gitx.Repo).
type Exporter interface {
	Export(ctx context.Context, treeish, dir string) error
}

// BuiltinSession runs reviews with the builtin runtime in a fresh,
// no-network container with a read-only copy of the rebased tree.
type BuiltinSession struct {
	Runtime  runtime.Runtime
	Engine   sandbox.Engine
	Image    string
	Limits   sandbox.Limits
	Trees    Trees
	Export   Exporter
	Budgets  Budgets
	Genome   func(reviewerID string) (evolution.Genome, bool)
	Progress func(attemptID, reviewerID string) runtime.ProgressSink
	Scratch  string
}

type staticWorkspace struct{ root string }

func (w staticWorkspace) Root() string                         { return w.root }
func (w staticWorkspace) Diff(context.Context) (string, error) { return "", nil }

// Review implements Session.
func (s *BuiltinSession) Review(ctx context.Context, req SessionRequest) (json.RawMessage, error) {
	g, ok := s.Genome(req.ReviewerID)
	if !ok {
		return nil, fmt.Errorf("review: unknown reviewer %s", req.ReviewerID)
	}
	tree, conflicts, err := s.Trees.RebasedTree(ctx, req.Attempt)
	if err != nil {
		return nil, err
	}
	if len(conflicts) > 0 {
		return nil, nil // nothing to review against current main
	}
	base, err := os.MkdirTemp(s.Scratch, "review-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(base)
	dir := filepath.Join(base, "tree")
	if err := s.Export.Export(ctx, tree, dir); err != nil {
		return nil, err
	}
	h, err := s.Engine.Start(ctx, sandbox.Spec{
		Image: s.Image, Mounts: []sandbox.Mount{{Source: dir, Target: "/work", ReadOnly: true}},
		Network: sandbox.NetworkNone, Workdir: "/work", Limits: s.Limits,
		Env:    []string{"PYTHONDONTWRITEBYTECODE=1", "PYTHONPYCACHEPREFIX=/tmp/pycache"},
		Labels: map[string]string{"gauntlet.role": "review", "gauntlet.attempt": req.Attempt.ID},
	})
	if err != nil {
		return nil, fmt.Errorf("review: start container: %w", err)
	}
	defer h.Close(context.WithoutCancel(ctx)) //nolint:errcheck // best effort

	key := runtime.ReviewBudgetKey(req.Attempt.ID, req.ReviewerID)
	s.Budgets.SetBudget(key, req.Budget)
	defer s.Budgets.ClearBudget(key)
	res, err := s.Runtime.Run(ctx, runtime.AttemptSpec{
		AttemptID: req.Attempt.ID, AgentID: req.ReviewerID, Genome: g, Ticket: req.Ticket,
		Container: h, Workspace: staticWorkspace{root: dir}, Budget: req.Budget,
		Mode: runtime.ModeReview, ReviewContext: req.Context,
	}, s.Progress(req.Attempt.ID, req.ReviewerID))
	if err != nil {
		return nil, err
	}
	if !res.Submitted {
		return nil, nil
	}
	return res.Final, nil
}
