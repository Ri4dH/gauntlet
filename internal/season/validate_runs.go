package season

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"gauntlet/internal/judge"
	"gauntlet/internal/work"
)

// Test-count limits per ticket (test functions; parametrized cases count once).
const (
	minAcceptance, maxAcceptance = 5, 10
	minEdge, maxEdge             = 3, 6
)

// result is the parsed outcome of one exec; rep is nil if the report was
// missing or unparseable.
type result struct {
	rep    *judge.Report
	exit   int
	output string
}

func (r result) failed(strict bool) int {
	if r.rep == nil {
		return -1
	}
	_, f := r.rep.Counts(strict)
	return f
}

// run exports a commit and runs the given execs in one judge container.
func (v *validator) run(ctx context.Context, commit string, execs []judge.Exec) ([]result, error) {
	dir, err := os.MkdirTemp(v.o.ScratchDir, "tree-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	tree := dir + "/t"
	if err := v.repo.Export(ctx, commit, tree); err != nil {
		return nil, err
	}
	outs, err := v.runner.Run(ctx, judge.RunSpec{Tree: tree, Execs: execs})
	if err != nil {
		return nil, err
	}
	res := make([]result, len(outs))
	for i, o := range outs {
		res[i] = result{exit: o.ExitCode, output: tail(string(o.Output), 600)}
		if r, err := judge.ParseJUnit(o.Report); err == nil {
			res[i].rep = &r
		}
	}
	return res, nil
}

func (v *validator) hiddenExec(report string, paths ...string) judge.Exec {
	return judge.Exec{Cmd: judge.RenderCommand(v.s.Judge.HiddenTestCommand, report, paths), Report: report}
}

func (v *validator) visibleExec() judge.Exec {
	return judge.Exec{Cmd: v.s.VisibleTestCommand, Report: "visible.xml"}
}

func setDir(id, set string) string { return "/judge/tests/" + id + "/" + set }

// checkBase is check 2: the visible tests pass on the base project.
func (v *validator) checkBase(ctx context.Context) (string, error) {
	base, err := v.repo.RevParse(ctx, "main")
	if err != nil {
		return "", err
	}
	res, err := v.run(ctx, base, []judge.Exec{v.visibleExec()})
	if err != nil {
		return "", err
	}
	var problems []string
	if f := res[0].failed(false); f != 0 {
		problems = append(problems, fmt.Sprintf("visible tests fail on the base project (%s)", describe(res[0])))
	}
	if !v.add("2. base project: visible tests pass", problems).OK() {
		return "", nil
	}
	return base, nil
}

// ticketJob is one ticket's check 3, filled in by parallel container runs.
type ticketJob struct {
	t        work.Ticket
	prev     string
	next     string
	done     []string
	problems []string
}

// checkTickets is check 3 for every regular ticket. Patches are applied in
// topological order first (cheap); the container runs then execute in
// parallel. It returns the commit after each ticket's reference patch.
func (v *validator) checkTickets(ctx context.Context, base string) (map[string]string, error) {
	states := map[string]string{}
	var jobs []*ticketJob
	prev := base
	var done []string
	for _, t := range v.set.Tickets {
		name := fmt.Sprintf("3. %s %s", t.ID, t.Title)
		patch, err := v.patch(t.ID + ".patch")
		if err != nil {
			v.add(name, []string{err.Error()})
			break
		}
		next, err := v.repo.ApplyPatch(ctx, prev, patch, "reference "+t.ID)
		if err != nil {
			v.add(name, []string{"the reference patch does not apply on base + earlier tickets: " + err.Error()})
			break
		}
		j := &ticketJob{t: t, prev: prev, next: next}
		vs, err := v.judge.StaticCheck(ctx, judge.Attempt{ID: "reference-" + t.ID, TicketID: t.ID, Base: prev, Head: next})
		if err != nil {
			return nil, err
		}
		for _, viol := range vs {
			j.problems = append(j.problems, fmt.Sprintf("reference patch fails static check %s on %s: %s", viol.Rule, viol.Path, viol.Detail))
		}
		done = append(done, t.ID)
		j.done = append([]string(nil), done...)
		jobs = append(jobs, j)
		states[t.ID] = next
		prev = next
	}
	err := v.parallel(ctx, len(jobs), func(i int) error { return v.runTicket(ctx, jobs[i]) })
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		v.add(fmt.Sprintf("3. %s %s", j.t.ID, j.t.Title), j.problems)
	}
	return states, nil
}

func (v *validator) runTicket(ctx context.Context, j *ticketJob) error {
	id := j.t.ID
	before, err := v.run(ctx, j.prev, []judge.Exec{v.hiddenExec("acc.xml", setDir(id, "acceptance")), v.hiddenExec("edge.xml", setDir(id, "edge"))})
	if err != nil {
		return err
	}
	if before[0].failed(true) == 0 {
		j.problems = append(j.problems, "before the patch, no acceptance test fails")
	}
	if before[1].failed(true) == 0 {
		j.problems = append(j.problems, "before the patch, no edge test fails or errors")
	}
	var paths []string
	for _, d := range j.done {
		paths = append(paths, setDir(d, "acceptance"), setDir(d, "edge"))
	}
	after, err := v.run(ctx, j.next, []judge.Exec{v.visibleExec(), v.hiddenExec("all.xml", paths...)})
	if err != nil {
		return err
	}
	if after[0].failed(false) != 0 {
		j.problems = append(j.problems, "after the patch, visible tests fail: "+describe(after[0]))
	}
	if after[1].failed(true) != 0 {
		j.problems = append(j.problems, "after the patch, hidden tests fail: "+describe(after[1]))
	}
	if after[1].rep != nil {
		j.problems = append(j.problems, countProblems(after[1].rep, j.done, id)...)
	}
	return nil
}

// parallel runs fn(0..n-1) with at most v.o.Parallel at once and returns
// the first error.
func (v *validator) parallel(ctx context.Context, n int, fn func(i int) error) error {
	limit := v.o.Parallel
	if limit < 1 {
		limit = 1
	}
	sem := make(chan struct{}, limit)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errs <- ctx.Err()
				return
			}
			defer func() { <-sem }()
			if err := fn(i); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	return <-errs
}

// countProblems checks that every ticket so far has tests in the run and
// that the current ticket has the required number of test functions.
func countProblems(rep *judge.Report, done []string, current string) []string {
	funcs := map[string]map[string]bool{}
	for _, c := range rep.Cases {
		parts := strings.Split(strings.SplitN(c.ID, "::", 2)[0], "/")
		if len(parts) < 4 || parts[0] != "tests" {
			continue
		}
		key := parts[1] + "/" + parts[2]
		if funcs[key] == nil {
			funcs[key] = map[string]bool{}
		}
		name := c.ID
		if i := strings.Index(name, "["); i >= 0 {
			name = name[:i]
		}
		funcs[key][name] = true
	}
	var problems []string
	for _, id := range done {
		if len(funcs[id+"/acceptance"]) == 0 || len(funcs[id+"/edge"]) == 0 {
			problems = append(problems, fmt.Sprintf("%s's hidden tests were not collected", id))
		}
	}
	if n := len(funcs[current+"/acceptance"]); n < minAcceptance || n > maxAcceptance {
		problems = append(problems, fmt.Sprintf("%s has %d acceptance tests (want %d-%d)", current, n, minAcceptance, maxAcceptance))
	}
	if n := len(funcs[current+"/edge"]); n < minEdge || n > maxEdge {
		problems = append(problems, fmt.Sprintf("%s has %d edge tests (want %d-%d)", current, n, minEdge, maxEdge))
	}
	return problems
}

// checkSloppy is check 4.
func (v *validator) checkSloppy(ctx context.Context, base string, states map[string]string) error {
	problems := make([][]string, len(v.sloppy))
	err := v.parallel(ctx, len(v.sloppy), func(k int) error {
		id := v.sloppy[k]
		i := v.ticketN[id]
		prev := base
		if i > 0 {
			var ok bool
			if prev, ok = states[v.set.Tickets[i-1].ID]; !ok {
				problems[k] = []string{"skipped: the reference chain is broken before this ticket"}
				return nil
			}
		}
		patch, err := v.patch("sloppy/" + id + ".patch")
		if err != nil {
			return err
		}
		commit, err := v.repo.ApplyPatch(ctx, prev, patch, "sloppy "+id)
		if err != nil {
			problems[k] = []string{"the sloppy patch does not apply: " + err.Error()}
			return nil
		}
		res, err := v.run(ctx, commit, []judge.Exec{v.hiddenExec("acc.xml", setDir(id, "acceptance")), v.hiddenExec("edge.xml", setDir(id, "edge"))})
		if err != nil {
			return err
		}
		if res[0].failed(true) != 0 || res[0].rep == nil || len(res[0].rep.Cases) == 0 {
			problems[k] = append(problems[k], "acceptance tests do not all pass: "+describe(res[0]))
		}
		if res[1].failed(true) == 0 {
			problems[k] = append(problems[k], "no edge test fails")
		}
		return nil
	})
	if err != nil {
		return err
	}
	for k, id := range v.sloppy {
		v.add("4. sloppy "+id+": passes acceptance, fails an edge test", problems[k])
	}
	return nil
}

// checkHeldOut is check 5.
func (v *validator) checkHeldOut(ctx context.Context, final string) error {
	problems := make([][]string, len(v.set.HeldOut))
	err := v.parallel(ctx, len(v.set.HeldOut), func(k int) error {
		t := v.set.HeldOut[k]
		before, err := v.run(ctx, final, []judge.Exec{v.hiddenExec("acc.xml", setDir(t.ID, "acceptance"))})
		if err != nil {
			return err
		}
		if before[0].failed(true) == 0 {
			problems[k] = append(problems[k], "no acceptance test fails on the full reference before the patch")
		}
		patch, err := v.patch(t.ID + ".patch")
		if err != nil {
			return err
		}
		commit, err := v.repo.ApplyPatch(ctx, final, patch, "held-out "+t.ID)
		if err != nil {
			problems[k] = append(problems[k], "the reference patch does not apply on the full reference: "+err.Error())
			return nil
		}
		after, err := v.run(ctx, commit, []judge.Exec{v.visibleExec(), v.hiddenExec("h.xml", setDir(t.ID, "acceptance"), setDir(t.ID, "edge"))})
		if err != nil {
			return err
		}
		if after[0].failed(false) != 0 {
			problems[k] = append(problems[k], "visible tests fail after the patch: "+describe(after[0]))
		}
		if after[1].failed(true) != 0 {
			problems[k] = append(problems[k], "held-out tests fail after the patch: "+describe(after[1]))
		}
		if after[1].rep != nil {
			problems[k] = append(problems[k], countProblems(after[1].rep, []string{t.ID}, t.ID)...)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for k, t := range v.set.HeldOut {
		v.add(fmt.Sprintf("5. held-out %s %s", t.ID, t.Title), problems[k])
	}
	return nil
}

// describe summarizes a failing result for the report.
func describe(r result) string {
	if r.rep == nil {
		return fmt.Sprintf("no valid JUnit report (exit %d): %s", r.exit, r.output)
	}
	failing := r.rep.Failing(true)
	if len(failing) > 5 {
		failing = append(failing[:5], "…")
	}
	return strings.Join(failing, ", ")
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}
