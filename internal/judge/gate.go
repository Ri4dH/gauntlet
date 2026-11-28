package judge

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"gauntlet/internal/events"
)

// visibleFeedbackLimit caps the visible-test feedback given to the agent.
const visibleFeedbackLimit = 8 << 10

// GateResult is the outcome of one gate run.
type GateResult struct {
	Passed  bool
	Visible events.TestCounts
	Hidden  events.TestCounts
	// Feedback is what the agent may see on a revise turn: visible failures
	// in full (capped) and hidden results only as judge.hidden_feedback
	// allows. Hidden assertion messages are never included.
	Feedback string
	Tree     string
}

// RebasedTree merges the attempt onto the current integration branch and
// returns the resulting tree, or the conflicting files.
func (j *Judge) RebasedTree(ctx context.Context, a Attempt) (string, []string, error) {
	main, err := j.o.Repo.RevParse(ctx, j.o.Branch)
	if err != nil {
		return "", nil, err
	}
	m, err := j.o.Repo.MergeTree(ctx, a.Base, main, a.Head)
	if err != nil {
		return "", nil, fmt.Errorf("judge: rebase %s: %w", a.ID, err)
	}
	return m.Tree, m.Conflicts, nil
}

// hiddenTargets returns what the gate runs as the ticket's hidden set: the
// acceptance directory, or for fix tickets the tests of the source bug.
func (j *Judge) hiddenTargets(ticket string) []string {
	if j.o.Suite {
		return nil // Workspace: the user's suite is the whole gate
	}
	j.mu.Lock()
	tests, isFix := j.fixTests[ticket]
	j.mu.Unlock()
	if isFix {
		out := make([]string, len(tests))
		for i, t := range tests {
			out[i] = nodePath(t)
		}
		return out
	}
	return j.ticketDirs(ticket, "acceptance")
}

// Gate runs the visible tests and the ticket's hidden acceptance tests on a
// tree in a fresh judge container and records GateRun.
func (j *Judge) Gate(ctx context.Context, a Attempt, tree string) (GateResult, error) {
	start := time.Now()
	dir, err := j.exportTree(ctx, tree)
	if err != nil {
		return GateResult{}, err
	}
	defer os.RemoveAll(dir)

	execs := []Exec{{Cmd: j.o.VisibleCommand, Report: j.o.VisibleReport}}
	hidden := j.hiddenTargets(a.TicketID)
	if len(hidden) > 0 {
		execs = append(execs, Exec{Cmd: j.hiddenCmd("hidden.xml", hidden), Report: "hidden.xml"})
	}
	outs, err := j.o.Runner.Run(ctx, RunSpec{Tree: dir, Execs: execs})
	if err != nil {
		return GateResult{}, err
	}
	if len(outs) != len(execs) {
		return GateResult{}, fmt.Errorf("judge: runner returned %d results for %d commands", len(outs), len(execs))
	}

	res := GateResult{Passed: true, Tree: tree}
	var fb []string
	visible, vErr := ParseJUnit(outs[0].Report)
	if vErr != nil {
		res.Passed = false
		fb = append(fb, fmt.Sprintf("The visible test run produced no valid report (exit code %d).", outs[0].ExitCode))
	} else {
		res.Visible.Passed, res.Visible.Failed = visible.Counts(false)
		if res.Visible.Failed > 0 {
			res.Passed = false
			fb = append(fb, visibleFeedback(visible))
		}
	}
	if len(hidden) > 0 {
		rep, err := ParseJUnit(outs[1].Report)
		if err != nil || len(rep.Cases) == 0 {
			res.Passed = false
			res.Hidden.Failed = max(1, res.Hidden.Failed)
			fb = append(fb, "The hidden acceptance tests could not be run against your change (it may not import).")
		} else {
			res.Hidden.Passed, res.Hidden.Failed = rep.Counts(true)
			if res.Hidden.Failed > 0 {
				res.Passed = false
				if line := j.hiddenFeedback(rep); line != "" {
					fb = append(fb, line)
				}
			}
		}
	}
	res.Feedback = strings.Join(fb, "\n\n")

	if err := j.record(ctx, events.GateRun{AttemptID: a.ID, Passed: res.Passed, Visible: res.Visible,
		Hidden: res.Hidden, Retry: a.Retry, DurationMS: time.Since(start).Milliseconds()}); err != nil {
		return GateResult{}, err
	}
	if res.Passed {
		j.mu.Lock()
		j.gatedTree[a.ID] = tree
		j.mu.Unlock()
	}
	return res, nil
}

// visibleFeedback lists failing visible tests with their full output.
func visibleFeedback(r Report) string {
	var b strings.Builder
	b.WriteString("Visible test failures:\n")
	for _, c := range r.Cases {
		if c.ok(false) {
			continue
		}
		fmt.Fprintf(&b, "\nFAILED %s (%s)\n", c.ID, c.Outcome)
		if c.Message != "" {
			b.WriteString(c.Message + "\n")
		}
		if t := strings.TrimSpace(c.Text); t != "" {
			b.WriteString(t + "\n")
		}
		if b.Len() > visibleFeedbackLimit {
			break
		}
	}
	s := b.String()
	if len(s) > visibleFeedbackLimit {
		s = s[:visibleFeedbackLimit] + "\n[truncated]"
	}
	return s
}

// hiddenFeedback reports hidden failures without assertion messages.
func (j *Judge) hiddenFeedback(r Report) string {
	passed, failed := r.Counts(true)
	switch j.o.HiddenFeedback {
	case "none":
		return ""
	case "names":
		var names []string
		for _, c := range r.Cases {
			if !c.ok(true) {
				names = append(names, testName(c.ID))
			}
		}
		return fmt.Sprintf("%d of %d hidden acceptance tests failed: %s", failed, passed+failed, strings.Join(names, ", "))
	default:
		return fmt.Sprintf("%d of %d hidden acceptance tests failed", failed, passed+failed)
	}
}
