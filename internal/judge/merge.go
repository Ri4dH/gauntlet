package judge

import (
	"context"
	"fmt"
	"strings"

	"gauntlet/internal/events"
)

// MergeResult is the outcome of the merge queue for one attempt.
type MergeResult struct {
	Merged    bool
	Commit    string
	Conflicts []string
	// Gate is set when main had moved and the re-run gate failed.
	Gate *GateResult
}

// Merge squash-merges an attempt onto the integration branch: rebase (a
// three-way tree merge onto the current main), re-gate if main moved since
// the attempt's gate passed, then commit with Gauntlet trailers. It records
// MergeConflict, or MergeSucceeded and TicketMerged.
func (j *Judge) Merge(ctx context.Context, a Attempt) (MergeResult, error) {
	main, err := j.o.Repo.RevParse(ctx, j.o.Branch)
	if err != nil {
		return MergeResult{}, err
	}
	m, err := j.o.Repo.MergeTree(ctx, a.Base, main, a.Head)
	if err != nil {
		return MergeResult{}, fmt.Errorf("judge: merge %s: %w", a.ID, err)
	}
	if len(m.Conflicts) > 0 {
		if err := j.record(ctx, events.MergeConflict{AttemptID: a.ID, Files: m.Conflicts}); err != nil {
			return MergeResult{}, err
		}
		return MergeResult{Conflicts: m.Conflicts}, nil
	}
	j.mu.Lock()
	gated := j.gatedTree[a.ID]
	j.mu.Unlock()
	if gated != m.Tree {
		g, err := j.Gate(ctx, a, m.Tree)
		if err != nil {
			return MergeResult{}, err
		}
		if !g.Passed {
			return MergeResult{Gate: &g}, nil
		}
	}
	commit, err := j.o.Repo.CommitTree(ctx, m.Tree, main, commitMessage(a))
	if err != nil {
		return MergeResult{}, fmt.Errorf("judge: commit %s: %w", a.ID, err)
	}
	if err := j.o.Repo.UpdateBranch(ctx, j.o.Branch, commit, main); err != nil {
		return MergeResult{}, fmt.Errorf("judge: advance %s: %w", j.o.Branch, err)
	}
	j.mu.Lock()
	j.merged = append(j.merged, mergedTicket{TicketID: a.TicketID, Commit: commit, AttemptID: a.ID, AgentID: a.AgentID})
	delete(j.gatedTree, a.ID)
	j.mu.Unlock()
	if err := j.record(ctx, events.MergeSucceeded{AttemptID: a.ID, TicketID: a.TicketID, Commit: commit}); err != nil {
		return MergeResult{}, err
	}
	if err := j.record(ctx, events.TicketMerged{TicketID: a.TicketID, AttemptID: a.ID, Commit: commit}); err != nil {
		return MergeResult{}, err
	}
	return MergeResult{Merged: true, Commit: commit}, nil
}

// commitMessage is the squash commit message with the Gauntlet trailers.
func commitMessage(a Attempt) string {
	title := strings.TrimSpace(strings.SplitN(a.Title, "\n", 2)[0])
	if title == "" {
		title = "ticket"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s\n\n", a.TicketID, title)
	if s := strings.TrimSpace(a.Summary); s != "" {
		// Lines that look like trailers would be parsed as ours: indent them.
		for _, line := range strings.Split(s, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "Gauntlet-") {
				line = "  " + line
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "Gauntlet-Attempt: %s\nGauntlet-Agent: %s\nGauntlet-Ticket: %s\n", a.ID, a.AgentID, a.TicketID)
	return b.String()
}
