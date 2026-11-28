package judge

import "context"

// HeldoutResult is the outcome of one held-out evaluation run.
type HeldoutResult struct {
	Passed bool
	// Reason is empty when passed, otherwise static_check, no_tests or
	// tests_failed.
	Reason string
}

// Heldout judges a held-out attempt (docs/evolution.md, "Held-out
// evaluation"): the static checks (without recording events, since there is
// no market attempt), then the ticket's acceptance and edge tests together on
// base..head. Held-out tests never reach agent containers.
func (j *Judge) Heldout(ctx context.Context, a Attempt) (HeldoutResult, error) {
	vs, err := j.static.check(ctx, j.o.Repo, a.Base, a.Head)
	if err != nil {
		return HeldoutResult{}, err
	}
	if len(vs) > 0 {
		return HeldoutResult{Reason: "static_check"}, nil
	}
	dirs := j.ticketDirs(a.TicketID, "acceptance", "edge")
	if len(dirs) == 0 {
		return HeldoutResult{Reason: "no_tests"}, nil
	}
	reps, err := j.runTests(ctx, a.Head, [][]string{dirs})
	if err != nil {
		return HeldoutResult{}, err
	}
	r := reps[0]
	if r == nil || len(r.Cases) == 0 {
		return HeldoutResult{Reason: "tests_failed"}, nil
	}
	if _, failed := r.Counts(true); failed > 0 {
		return HeldoutResult{Reason: "tests_failed"}, nil
	}
	return HeldoutResult{Passed: true}, nil
}
