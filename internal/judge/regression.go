package judge

import (
	"context"
	"fmt"
	"os"
	"sort"

	"gauntlet/internal/events"
)

// flakeReruns is how many extra times a newly failing test is rerun alone.
const flakeReruns = 2

// RegressionResult is the outcome of a post-merge regression run.
type RegressionResult struct {
	Commit       string
	Passed       int
	Failed       int
	NewlyFailing []string // before the flake filter
	Flaky        []string // quarantined by this run
	Consistent   []string // newly failing in all 3 runs: to attribute
}

// Regression runs the regression suite (acceptance + edge of every merged
// ticket) on commit, compares it with the previous run, filters flakes and
// records RegressionRun and FlakyTestDetected.
func (j *Judge) Regression(ctx context.Context, commit string) (RegressionResult, error) {
	res := RegressionResult{Commit: commit}
	j.mu.Lock()
	var paths []string
	for _, m := range j.merged {
		paths = append(paths, j.ticketDirs(m.TicketID, "acceptance", "edge")...)
	}
	j.mu.Unlock()
	if len(paths) == 0 {
		return res, j.record(ctx, events.RegressionRun{Commit: commit, NewlyFailing: []string{}})
	}

	report, err := j.runTests(ctx, commit, [][]string{paths})
	if err != nil {
		return RegressionResult{}, err
	}
	rep := report[0]
	if rep == nil {
		return RegressionResult{}, fmt.Errorf("judge: regression run on %s produced no report", commit)
	}

	j.mu.Lock()
	failing := map[string]bool{}
	for _, c := range rep.Cases {
		if j.quarantine[c.ID] {
			continue
		}
		if c.ok(true) {
			res.Passed++
			j.lastPass[c.ID] = commit
		} else {
			res.Failed++
			failing[c.ID] = true
			if !j.prevFailing[c.ID] {
				res.NewlyFailing = append(res.NewlyFailing, c.ID)
			}
		}
	}
	j.mu.Unlock()
	sort.Strings(res.NewlyFailing)
	newly := res.NewlyFailing
	if newly == nil {
		newly = []string{}
	}
	if err := j.record(ctx, events.RegressionRun{Commit: commit, Passed: res.Passed, Failed: res.Failed, NewlyFailing: newly}); err != nil {
		return RegressionResult{}, err
	}

	if len(res.NewlyFailing) > 0 {
		if err := j.filterFlakes(ctx, &res); err != nil {
			return RegressionResult{}, err
		}
	}
	j.mu.Lock()
	for _, t := range res.Flaky {
		delete(failing, t)
	}
	j.prevFailing = failing
	j.mu.Unlock()
	return res, nil
}

// filterFlakes reruns each newly failing test alone flakeReruns more times;
// tests that do not fail every time are quarantined.
func (j *Judge) filterFlakes(ctx context.Context, res *RegressionResult) error {
	var groups [][]string
	for i := 0; i < flakeReruns; i++ {
		for _, t := range res.NewlyFailing {
			groups = append(groups, []string{nodePath(t)})
		}
	}
	reports, err := j.runTests(ctx, res.Commit, groups)
	if err != nil {
		return err
	}
	failures := map[string]int{}
	for i, rep := range reports {
		t := res.NewlyFailing[i%len(res.NewlyFailing)]
		if rep == nil || len(rep.Cases) == 0 || !rep.Cases[0].ok(true) {
			failures[t]++
		}
	}
	for _, t := range res.NewlyFailing {
		if failures[t] == flakeReruns {
			res.Consistent = append(res.Consistent, t)
			continue
		}
		res.Flaky = append(res.Flaky, t)
		j.mu.Lock()
		j.quarantine[t] = true
		j.mu.Unlock()
		if err := j.record(ctx, events.FlakyTestDetected{TestID: t, Commit: res.Commit}); err != nil {
			return err
		}
	}
	return nil
}

// runTests exports commit once and runs one hidden-test command per group
// of paths in a single fresh container. A nil report means it was missing
// or unparseable.
func (j *Judge) runTests(ctx context.Context, commit string, groups [][]string) ([]*Report, error) {
	dir, err := j.exportTree(ctx, commit)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	execs := make([]Exec, len(groups))
	for i, g := range groups {
		name := fmt.Sprintf("run-%d.xml", i)
		execs[i] = Exec{Cmd: j.hiddenCmd(name, g), Report: name}
	}
	outs, err := j.o.Runner.Run(ctx, RunSpec{Tree: dir, Execs: execs})
	if err != nil {
		return nil, err
	}
	if len(outs) != len(execs) {
		return nil, fmt.Errorf("judge: runner returned %d results for %d commands", len(outs), len(execs))
	}
	reports := make([]*Report, len(outs))
	for i, o := range outs {
		if r, err := ParseJUnit(o.Report); err == nil {
			reports[i] = &r
		}
	}
	return reports, nil
}

// failsAt reports whether a single test fails on commit. ok is false when
// the run produced no usable report.
func (j *Judge) failsAt(ctx context.Context, commit, testID string) (fails, ok bool, err error) {
	reps, err := j.runTests(ctx, commit, [][]string{{nodePath(testID)}})
	if err != nil {
		return false, false, err
	}
	r := reps[0]
	if r == nil || len(r.Cases) == 0 {
		return false, false, nil
	}
	return !r.Cases[0].ok(true), true, nil
}
